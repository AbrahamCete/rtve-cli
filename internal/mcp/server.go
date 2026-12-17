package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

const (
	defaultProtocolVersion      = "2025-06-18"
	maxFrameBytes               = 10 << 20 // 10 MiB per JSON-RPC line
	maxConcurrentToolCalls      = 4
	maxInflightToolCalls        = 16
	defaultToolTimeout          = 25 * time.Second
	eofDrainTimeout             = 5 * time.Second
	defaultWriteShutdownTimeout = 150 * time.Millisecond
	writerQueueCapacity         = maxInflightToolCalls + 16
	maxQueuedOutputBytes        = 32 << 20 // 32 MiB queued stdout byte budget (M14)
	maxToolResponseBytes        = 16 << 20 // 16 MiB max encoded tool response (M14)
	compactJSONThreshold        = 512 << 10
	maxJSONValidationDepth      = 64
)

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-06-18": true,
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type readEvent struct {
	line     []byte
	tooLarge bool
	err      error
}

type inflightEntry struct {
	token          uint64
	cancel         context.CancelFunc
	clientCanceled *atomic.Bool
}

type serveOptions struct {
	toolTimeout          time.Duration
	eofDrainTimeout      time.Duration
	writeShutdownTimeout time.Duration
	maxQueuedBytes       int
}

func defaultServeOptions() serveOptions {
	return serveOptions{
		toolTimeout:          defaultToolTimeout,
		eofDrainTimeout:      eofDrainTimeout,
		writeShutdownTimeout: defaultWriteShutdownTimeout,
		maxQueuedBytes:       maxQueuedOutputBytes,
	}
}

// outboundQueue bounds outbound JSON-RPC frames by both message count and aggregate bytes (M14),
// and supports cancellation-aware enqueueing so canceled tool calls never commit into a full queue (L11)
// and stdin EOF / SIGTERM deadlines interrupt blocked enqueues cleanly (M11).
type outboundQueue struct {
	mu          sync.Mutex
	maxItems    int
	maxBytes    int
	items       [][]byte
	queuedBytes int
	closed      bool
	hasItem     chan struct{}
	hasSpace    chan struct{}
}

func newOutboundQueue(maxItems, maxBytes int) *outboundQueue {
	if maxBytes <= 0 {
		maxBytes = maxQueuedOutputBytes
	}
	return &outboundQueue{
		maxItems: maxItems,
		maxBytes: maxBytes,
		hasItem:  make(chan struct{}, 1),
		hasSpace: make(chan struct{}, 1),
	}
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (q *outboundQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		signalNonBlocking(q.hasItem)
		signalNonBlocking(q.hasSpace)
	}
	q.mu.Unlock()
}

// enqueue blocks until there is capacity (count & bytes) or one of the cancellation channels fires.
// When canceledCheck returns true at the commit point, enqueue aborts without queuing the frame (L11).
func (q *outboundQueue) enqueue(payload []byte, writerDone <-chan struct{}, abortChs ...<-chan struct{}) (bool, error) {
	return q.enqueueChecked(payload, nil, writerDone, abortChs...)
}

func (q *outboundQueue) enqueueChecked(payload []byte, canceledCheck func() bool, writerDone <-chan struct{}, abortChs ...<-chan struct{}) (bool, error) {
	for {
		q.mu.Lock()
		if canceledCheck != nil && canceledCheck() {
			q.mu.Unlock()
			return false, nil
		}
		if q.closed {
			q.mu.Unlock()
			return false, io.ErrClosedPipe
		}
		fitsCount := len(q.items) < q.maxItems
		fitsBytes := len(q.items) == 0 || q.queuedBytes+len(payload) <= q.maxBytes
		if fitsCount && fitsBytes {
			q.items = append(q.items, payload)
			q.queuedBytes += len(payload)
			signalNonBlocking(q.hasItem)
			q.mu.Unlock()
			return true, nil
		}
		spaceCh := q.hasSpace
		q.mu.Unlock()

		var a0, a1, a2 <-chan struct{}
		if len(abortChs) > 0 {
			a0 = abortChs[0]
		}
		if len(abortChs) > 1 {
			a1 = abortChs[1]
		}
		if len(abortChs) > 2 {
			a2 = abortChs[2]
		}

		select {
		case <-spaceCh:
		case <-writerDone:
			return false, io.ErrClosedPipe
		case <-a0:
			return false, nil
		case <-a1:
			return false, nil
		case <-a2:
			return false, nil
		}
	}
}

func (q *outboundQueue) dequeue(stopCh <-chan struct{}) ([]byte, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			p := q.items[0]
			q.items[0] = nil
			q.items = q.items[1:]
			q.queuedBytes -= len(p)
			signalNonBlocking(q.hasSpace)
			q.mu.Unlock()
			return p, true
		}
		if q.closed {
			q.mu.Unlock()
			return nil, false
		}
		itemCh := q.hasItem
		q.mu.Unlock()

		select {
		case <-itemCh:
		case <-stopCh:
			return nil, false
		}
	}
}

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *rtve.Client, version string, stdin io.Reader, stdout io.Writer) error {
	return serveStdio(ctx, client, version, stdin, stdout, defaultServeOptions())
}

func serveStdio(ctx context.Context, client *rtve.Client, version string, stdin io.Reader, stdout io.Writer, opts serveOptions) error {
	if client == nil {
		client = rtve.NewClient()
	}
	if version == "" {
		version = "dev"
	}
	if opts.toolTimeout <= 0 {
		opts.toolTimeout = defaultToolTimeout
	}
	if opts.eofDrainTimeout <= 0 {
		opts.eofDrainTimeout = eofDrainTimeout
	}
	if opts.writeShutdownTimeout <= 0 {
		opts.writeShutdownTimeout = defaultWriteShutdownTimeout
	}
	if opts.maxQueuedBytes <= 0 {
		opts.maxQueuedBytes = maxQueuedOutputBytes
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	var writeErrMu sync.Mutex
	var fatalWriteErr error
	setWriteErr := func(err error) {
		writeErrMu.Lock()
		if fatalWriteErr == nil {
			fatalWriteErr = err
		}
		writeErrMu.Unlock()
	}
	getWriteErr := func() error {
		writeErrMu.Lock()
		defer writeErrMu.Unlock()
		return fatalWriteErr
	}

	queue := newOutboundQueue(writerQueueCapacity, opts.maxQueuedBytes)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			payload, ok := queue.dequeue(sessionCtx.Done())
			if !ok {
				return
			}
			if _, err := stdout.Write(payload); err != nil {
				setWriteErr(err)
				sessionCancel()
				return
			}
		}
	}()

	// M11: Watch stdin EOF independently so a blocked synchronous send cannot defeat the EOF drain deadline.
	stdinEOF := make(chan struct{})
	eofDeadlineMu := sync.Mutex{}
	var eofDeadline time.Time
	eofExpired := make(chan struct{})

	events := make(chan readEvent, 1)
	go func() {
		readFrames(sessionCtx, stdin, events)
		eofDeadlineMu.Lock()
		eofDeadline = time.Now().Add(opts.eofDrainTimeout)
		eofDeadlineMu.Unlock()
		close(stdinEOF)
		timer := time.NewTimer(opts.eofDrainTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			close(eofExpired)
			sessionCancel()
		case <-writerDone:
		case <-sessionCtx.Done():
		}
	}()

	encodeResp := func(resp rpcResponse) ([]byte, error) {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	sendSync := func(resp rpcResponse) error {
		if err := getWriteErr(); err != nil {
			return err
		}
		payload, err := encodeResp(resp)
		if err != nil {
			return err
		}
		queued, err := queue.enqueue(payload, writerDone, sessionCtx.Done(), eofExpired)
		if err != nil {
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			return err
		}
		if !queued {
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			select {
			case <-eofExpired:
				return context.DeadlineExceeded
			default:
			}
		}
		return nil
	}

	sendToolResult := func(resp rpcResponse, reqDone <-chan struct{}, clientCanceled *atomic.Bool) {
		if getWriteErr() != nil {
			return
		}
		payload, err := encodeResp(resp)
		if err != nil {
			return
		}
		var check func() bool
		if clientCanceled != nil {
			check = clientCanceled.Load
		}
		_, _ = queue.enqueueChecked(payload, check, writerDone, reqDone, sessionCtx.Done(), eofExpired)
	}

	var inflightMu sync.Mutex
	inflight := map[string]inflightEntry{}
	var tokenSeq atomic.Uint64
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	initialized := false

	waitWorkersBounded := func(budget time.Duration) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if budget <= 0 {
			sessionCancel()
			t := time.NewTimer(opts.writeShutdownTimeout)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			}
			return
		}
		timer := time.NewTimer(budget)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			sessionCancel()
			t := time.NewTimer(opts.writeShutdownTimeout)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			}
		case <-timer.C:
			sessionCancel()
			t := time.NewTimer(opts.writeShutdownTimeout)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			}
		}
	}

	// M11: Single shared EOF drain deadline governs workers, enqueue, and writerDone flush.
	shutdown := func(useEOFDrain bool) error {
		if !useEOFDrain {
			sessionCancel()
			waitWorkersBounded(0)
			queue.close()
			timer := time.NewTimer(opts.writeShutdownTimeout)
			defer timer.Stop()
			select {
			case <-writerDone:
			case <-timer.C:
			}
			return getWriteErr()
		}

		eofDeadlineMu.Lock()
		dl := eofDeadline
		eofDeadlineMu.Unlock()
		if dl.IsZero() {
			dl = time.Now().Add(opts.eofDrainTimeout)
		}

		waitWorkersBounded(time.Until(dl))
		queue.close()

		remaining := time.Until(dl)
		if remaining > 0 && sessionCtx.Err() == nil {
			timer := time.NewTimer(remaining)
			defer timer.Stop()
			select {
			case <-writerDone:
				return getWriteErr()
			case <-ctx.Done():
				sessionCancel()
			case <-timer.C:
				sessionCancel()
				if werr := getWriteErr(); werr != nil {
					return werr
				}
				return context.DeadlineExceeded
			}
		}

		timer := time.NewTimer(opts.writeShutdownTimeout)
		defer timer.Stop()
		select {
		case <-writerDone:
		case <-timer.C:
		}
		if werr := getWriteErr(); werr != nil {
			return werr
		}
		select {
		case <-eofExpired:
			return context.DeadlineExceeded
		default:
		}
		return nil
	}

	for {
		var ev readEvent
		var ok bool
		select {
		case <-sessionCtx.Done():
			return shutdown(false)
		case ev, ok = <-events:
			if !ok {
				return shutdown(true)
			}
		}

		if ev.err != nil {
			if werr := shutdown(false); werr != nil {
				return werr
			}
			return ev.err
		}
		if ev.tooLarge {
			if err := sendSync(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)},
			}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		trimmed := trimJSONWhitespace(ev.line)
		if len(trimmed) == 0 {
			continue
		}
		if !utf8.Valid(trimmed) {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: invalid UTF-8"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if !json.Valid(trimmed) {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: malformed JSON"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		if trimmed[0] != '{' {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: expected JSON object"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		raw, err := parseObjectNoDuplicateKeys(trimmed)
		if err != nil {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + err.Error()}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		var jrpc string
		if rawJrpc, ok := raw["jsonrpc"]; !ok || json.Unmarshal(rawJrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be \"2.0\""}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		var method string
		if rawMethod, ok := raw["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: method must be a non-empty string"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		// M08: Run full recursive duplicate-key and nesting-depth checks on ALL non-params
		// extension fields BEFORE dispatching notifications or requests.
		extErr := error(nil)
		for k, v := range raw {
			if k == "jsonrpc" || k == "method" || k == "id" || k == "params" {
				continue
			}
			if err := validateNoDuplicateKeysRecursive(v, 0); err != nil {
				extErr = err
				break
			}
		}

		idRaw, hasID := raw["id"]
		if !hasID {
			// M08: Silently discard malformed notifications (extension duplicate/depth or params duplicate/depth)
			// without mutating in-flight state and without sending any response.
			if extErr != nil {
				continue
			}
			if p, ok := raw["params"]; ok {
				if err := validateNoDuplicateKeysRecursive(p, 0); err != nil {
					continue
				}
			}
			if method == "notifications/cancelled" {
				if p, ok := raw["params"]; ok {
					if key, ok := parseCancelledNotificationParams(p); ok {
						inflightMu.Lock()
						if entry, exists := inflight[key]; exists {
							entry.clientCanceled.Store(true)
							entry.cancel()
						}
						inflightMu.Unlock()
					}
				}
			}
			continue
		}

		idKey, validID := canonicalRequestID(idRaw)
		if !validID {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: id must be a valid string or integer"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		if extErr != nil {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: " + extErr.Error()}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		inflightMu.Lock()
		_, dupInflight := inflight[idKey]
		inflightMu.Unlock()
		if dupInflight {
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		params, hasParams := raw["params"]
		if hasParams {
			if err := validateNoDuplicateKeysRecursive(params, 0); err != nil {
				if serr := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}); serr != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return serr
				}
				continue
			}
		}

		switch method {
		case "initialize":
			if initialized {
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server already initialized"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			resp, okInit := handleInitialize(idRaw, version, params, hasParams)
			if okInit {
				initialized = true
			}
			if err := sendSync(resp); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}

		case "ping":
			if hasParams {
				if err := validateEmptyObjectParams(params); err != nil {
					if serr := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid ping params: " + err.Error()}}); serr != nil {
						if werr := shutdown(false); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}

		case "tools/list":
			if !initialized {
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if hasParams {
				if err := validateToolsListParams(params); err != nil {
					if serr := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/list params: " + err.Error()}}); serr != nil {
						if werr := shutdown(false); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{"tools": listTools()}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}

		case "tools/call":
			if !initialized {
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if !hasParams {
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: missing params"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}

			reqCtx, cancel := context.WithTimeout(sessionCtx, opts.toolTimeout)
			tok := tokenSeq.Add(1)
			clientCanceled := &atomic.Bool{}

			inflightMu.Lock()
			if _, dup := inflight[idKey]; dup {
				inflightMu.Unlock()
				cancel()
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if len(inflight) >= maxInflightToolCalls {
				inflightMu.Unlock()
				cancel()
				if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32000, Message: "server busy: too many concurrent tool calls"}}); err != nil {
					if werr := shutdown(false); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			inflight[idKey] = inflightEntry{token: tok, cancel: cancel, clientCanceled: clientCanceled}
			inflightMu.Unlock()

			idCopy := append(json.RawMessage(nil), idRaw...)
			paramsCopy := append(json.RawMessage(nil), params...)

			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					cancel()
					inflightMu.Lock()
					if cur, exists := inflight[idKey]; exists && cur.token == tok {
						delete(inflight, idKey)
					}
					inflightMu.Unlock()
				}()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-reqCtx.Done():
					if !clientCanceled.Load() && sessionCtx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
						sendToolResult(toolJSONResponse(idCopy, map[string]any{
							"error": map[string]any{
								"code":    "timeout",
								"message": "tool call timed out waiting for execution slot",
							},
						}, true), nil, clientCanceled)
					}
					return
				}

				resp := handleToolCall(reqCtx, client, idCopy, paramsCopy)
				if clientCanceled.Load() || sessionCtx.Err() != nil {
					return
				}
				if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
					sendToolResult(toolJSONResponse(idCopy, map[string]any{
						"error": map[string]any{
							"code":    "timeout",
							"message": "tool call timed out",
						},
					}, true), nil, clientCanceled)
					return
				}
				if reqCtx.Err() != nil {
					return
				}
				// L11: Normal result enqueue is request-cancellation-aware up to the queue commit point.
				sendToolResult(resp, reqCtx.Done(), clientCanceled)
			}()

		default:
			if err := sendSync(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", method)}}); err != nil {
				if werr := shutdown(false); werr != nil {
					return werr
				}
				return err
			}
		}
	}
}

func readFrames(ctx context.Context, r io.Reader, out chan<- readEvent) {
	defer close(out)
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	for {
		buf.Reset()
		tooLarge := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}
			if !tooLarge {
				if buf.Len()+len(chunk) > maxFrameBytes {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(chunk)
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if tooLarge {
						select {
						case out <- readEvent{tooLarge: true}:
						case <-ctx.Done():
						}
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						select {
						case out <- readEvent{line: line}:
						case <-ctx.Done():
						}
					}
					return
				}
				select {
				case out <- readEvent{err: err}:
				case <-ctx.Done():
				}
				return
			}
			ev := readEvent{tooLarge: tooLarge}
			if !tooLarge {
				ev.line = append([]byte(nil), buf.Bytes()...)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			break
		}
	}
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && isJSONWhitespace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && isJSONWhitespace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// hasUnpairedSurrogateEscape detects lone high (0xD800..0xDBFF) or low (0xDC00..0xDFFF)
// UTF-16 \uXXXX escapes inside a raw JSON string token BEFORE Go's lossy json.Unmarshal (M09).
func hasUnpairedSurrogateEscape(raw []byte) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return true
	}
	s := raw[1 : len(raw)-1]
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			continue
		}
		if i+1 >= len(s) {
			return true
		}
		esc := s[i+1]
		if esc != 'u' {
			i++
			continue
		}
		if i+6 > len(s) {
			return true
		}
		u1, err := strconv.ParseUint(string(s[i+2:i+6]), 16, 16)
		if err != nil {
			return true
		}
		if u1 >= 0xDC00 && u1 <= 0xDFFF {
			// Unpaired low surrogate.
			return true
		}
		if u1 >= 0xD800 && u1 <= 0xDBFF {
			// High surrogate MUST be followed immediately by \uXXXX low surrogate.
			if i+12 > len(s) || s[i+6] != '\\' || s[i+7] != 'u' {
				return true
			}
			u2, err := strconv.ParseUint(string(s[i+8:i+12]), 16, 16)
			if err != nil || u2 < 0xDC00 || u2 > 0xDFFF {
				return true
			}
			i += 11
			continue
		}
		i += 5
	}
	return false
}

// canonicalRequestID canonicalizes string IDs (rejecting unpaired UTF-16 surrogates, M09)
// and numeric IDs via bounded exact ParseExactJSONInt64 (accepting 3.0, 100.0, 1e2, -0, L04).
func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		if hasUnpairedSurrogateEscape(trimmed) {
			return "", false
		}
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		n, err := rtve.ParseExactJSONInt64(trimmed)
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

func parseCancelledNotificationParams(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return "", false
	}
	var reqIDRaw json.RawMessage
	var hasReqID bool
	for k, v := range fields {
		switch k {
		case "requestId":
			reqIDRaw = v
			hasReqID = true
		case "reason":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return "", false
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return "", false
			}
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasReqID {
		return "", false
	}
	return canonicalRequestID(reqIDRaw)
}

func parseObjectNoDuplicateKeys(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

func validateNoDuplicateKeysRecursive(raw []byte, depth int) error {
	if depth > maxJSONValidationDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return errors.New("empty JSON value")
	}
	switch trimmed[0] {
	case '{':
		fields, err := parseObjectNoDuplicateKeys(trimmed)
		if err != nil {
			return err
		}
		for _, v := range fields {
			if err := validateNoDuplicateKeysRecursive(v, depth+1); err != nil {
				return err
			}
		}
		return nil
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(trimmed, &elems); err != nil {
			return err
		}
		for _, el := range elems {
			if err := validateNoDuplicateKeysRecursive(el, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		if !json.Valid(trimmed) {
			return errors.New("invalid JSON value")
		}
		return nil
	}
}

func validateMetaObject(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("_meta must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if err := validateNoDuplicateKeysRecursive(v, 1); err != nil {
			return err
		}
		if k == "progressToken" && !isValidProgressToken(v) {
			return errors.New("_meta.progressToken must be a string or number")
		}
	}
	return nil
}

func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		return json.Valid(tv)
	}
	return false
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if k != "_meta" {
			return fmt.Errorf("unexpected parameter %q", k)
		}
		if err := validateMetaObject(v); err != nil {
			return err
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return err
			}
		case "cursor":
			tv := trimJSONWhitespace(v)
			if len(tv) == 0 || tv[0] != '"' {
				return errors.New("cursor must be a string")
			}
			var s string
			if err := json.Unmarshal(tv, &s); err != nil {
				return errors.New("cursor must be a string")
			}
		default:
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	if rawMeta, ok := fields["_meta"]; ok {
		if err := validateMetaObject(rawMeta); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
		}
	}
	rawProto, okProto := fields["protocolVersion"]
	var protoReq string
	if !okProto || len(trimJSONWhitespace(rawProto)) == 0 || trimJSONWhitespace(rawProto)[0] != '"' || json.Unmarshal(rawProto, &protoReq) != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	trimmedCaps := trimJSONWhitespace(rawCaps)
	if !okCaps || len(trimmedCaps) == 0 || trimmedCaps[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	if err := validateNoDuplicateKeysRecursive(trimmedCaps, 0); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities: " + err.Error()}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	if err := validateNoDuplicateKeysRecursive(trimmedClient, 0); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	var clientName string
	if rn, ok := clientFields["name"]; !ok || len(trimJSONWhitespace(rn)) == 0 || trimJSONWhitespace(rn)[0] != '"' || json.Unmarshal(rn, &clientName) != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	var clientVer string
	if rv, ok := clientFields["version"]; !ok || len(trimJSONWhitespace(rv)) == 0 || trimJSONWhitespace(rv)[0] != '"' || json.Unmarshal(rv, &clientVer) != nil || strings.TrimSpace(clientVer) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}

	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "rtve-cli", "version": version},
		},
	}, true
}

func listTools() []toolDefinition {
	ro := toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   true,
	}

	filterProp := func(scope string) map[string]any {
		return map[string]any{
			"type":        "string",
			"minLength":   1,
			"maxLength":   rtve.MaxFilterRunes,
			"pattern":     `^\S(?:.*\S)?$`,
			"description": fmt.Sprintf("Optional accent-insensitive client-side filter (1-%d chars, no leading/trailing whitespace, must include at least one letter or digit) applied only to %s.", rtve.MaxFilterRunes, scope),
		}
	}

	return []toolDefinition{
		{
			Name:        "rtve_list_videos",
			Description: "List RTVE videos (globally or for one numeric program_id) using offset-based pagination (offset=(page-1)*size; for offset>0 RTVE returns remaining counts surfaced as upstream_remaining_total/upstream_remaining_pages) and optional client-side filtering of the fetched page.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"size":       map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Videos per page (1-60, default 20)."},
					"page":       map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "description": "1-based page number translated to upstream offset=(page-1)*size (default 1)."},
					"program_id": map[string]any{"type": "string", "pattern": `^[0-9]{1,20}$`, "description": "Optional numeric RTVE program ID (digits only, no whitespace) to scope videos to one program."},
					"filter":     filterProp("the fetched page (RTVE ignores server-side search parameters)"),
				},
			},
			Annotations: ro,
		},
		{
			Name:        "rtve_get_video",
			Description: "Fetch detailed metadata for one RTVE video by its numeric ID (RFC 3339 Europe/Madrid timestamps, duration, program reference, and plain-text description).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "pattern": `^[0-9]{1,20}$`, "description": "Numeric RTVE video ID (digits only, no whitespace, e.g. 17364801)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "rtve_get_subtitles",
			Description: "Download and parse same-origin WebVTT subtitle tracks for an RTVE video (es, en, gl, ca, eu, es-419, or 'all', up to 20 tracks / 16 MiB total / 50,000 cues per track). Returns structured cues and plain transcript text (with warnings on default 'es' fallback or 0-cue VTT tracks), or not_found if the video has no subtitle tracks.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"video_id"},
				"properties": map[string]any{
					"video_id":  map[string]any{"type": "string", "pattern": `^[0-9]{1,20}$`, "description": "Numeric RTVE video ID (digits only, no whitespace)."},
					"lang":      map[string]any{"type": "string", "minLength": 2, "maxLength": 8, "pattern": `^(all|[a-z]{2,3}(-[a-z0-9]{2,4})?)$`, "description": "Optional lowercase ISO language tag (e.g. es, en, gl, ca, eu, es-419) or 'all' (defaults to es if present, otherwise first available track)."},
					"text_only": map[string]any{"type": "boolean", "description": "When true, omit the per-cue timestamp array and return plain transcript text and cue counts only."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "rtve_list_programs",
			Description: "List RTVE TV and radio programs with channel metadata using page-based pagination (page=N&size=S on programas.json) and optional client-side filtering of the fetched page.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"size":   map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Programs per page (1-60, default 20)."},
					"page":   map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "description": "1-based page number sent directly as page=N to programas.json (default 1)."},
					"filter": filterProp("the fetched page"),
				},
			},
			Annotations: ro,
		},
		{
			Name:        "rtve_list_news",
			Description: "List RTVE news articles with normalized Europe/Madrid timestamps, plain-text summaries, categories, authors, offset-based pagination, and optional client-side filtering of the fetched page.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"size":   map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Articles per page (1-60, default 20)."},
					"page":   map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "description": "1-based page number translated to upstream offset=(page-1)*size (default 1)."},
					"filter": filterProp("the fetched page"),
				},
			},
			Annotations: ro,
		},
		{
			Name:        "rtve_list_channels",
			Description: "List RTVE broadcast channels (cadenas.json) or media groups (medios.json when media=true), paginating across catalog pages (up to 20 pages / 500 items, deduplicated by ID) with optional client-side filtering.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"media":  map[string]any{"type": "boolean", "description": "When true, list RTVE media groups (medios.json) instead of broadcast channels (cadenas.json)."},
					"filter": filterProp("the fetched catalog"),
				},
			},
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
		if bytes.Equal(trimJSONWhitespace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeBool(raw json.RawMessage, name string) (bool, error) {
	trimmed := trimJSONWhitespace(raw)
	if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
		return false, fmt.Errorf("argument %q must be a boolean", name)
	}
	return trimmed[0] == 't', nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := trimJSONWhitespace(raw)
	n, err := rtve.ParseExactJSONInt64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(n), nil
}

func decodeRequiredRawString(fields map[string]json.RawMessage, name string) (string, error) {
	raw, ok := fields[name]
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	s, err := decodeString(raw, name)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return s, nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid arguments: " + msg}}
}

func toolJSONResponse(id json.RawMessage, payload any, isError bool) rpcResponse {
	compact, err := json.Marshal(payload)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	if len(compact) > maxToolResponseBytes {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "response_too_large",
				"message": fmt.Sprintf("tool response exceeded %d-byte safety limit", maxToolResponseBytes),
			},
		}, true)
	}
	out := compact
	if len(compact) <= compactJSONThreshold {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, compact, "", "  "); err == nil && pretty.Len() <= maxToolResponseBytes {
			out = pretty.Bytes()
		}
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: string(out)}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error) rpcResponse {
	var valErr *rtve.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	var nfErr *rtve.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": nfErr.Message,
			},
		}, true)
	}
	var upErr *rtve.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":        code,
				"message":     upErr.Error(),
				"status_code": upErr.StatusCode,
				"retry_after": upErr.RetryAfter,
			},
		}, true)
	}
	// M10: Map HTTP-layer context.DeadlineExceeded to structured timeout tool error even when parent ctx is still live.
	if errors.Is(err, context.DeadlineExceeded) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "timeout",
				"message": "upstream request timed out",
			},
		}, true)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": err.Error(),
		},
	}, true)
}

func decodeListArgs(rawArgs json.RawMessage) (rtve.ListOptions, error) {
	fields, err := parseStrictArgs(rawArgs, map[string]bool{"size": true, "page": true, "filter": true})
	if err != nil {
		return rtve.ListOptions{}, err
	}
	opts := rtve.ListOptions{Size: 20, Page: 1}
	if r, ok := fields["size"]; ok {
		opts.Size, err = decodeIntegral(r, "size", 1, 60)
		if err != nil {
			return opts, err
		}
	}
	if r, ok := fields["page"]; ok {
		opts.Page, err = decodeIntegral(r, "page", 1, 10000)
		if err != nil {
			return opts, err
		}
	}
	if r, ok := fields["filter"]; ok {
		rawFilter, err := decodeString(r, "filter")
		if err != nil {
			return opts, err
		}
		if rawFilter == "" {
			return opts, errors.New("filter must not be empty")
		}
		opts.Filter, err = rtve.ValidateFilter(rawFilter, true)
		if err != nil {
			return opts, err
		}
	}
	return rtve.ValidateListOptions(opts)
}

func handleToolCall(ctx context.Context, client *rtve.Client, id json.RawMessage, rawParams json.RawMessage) rpcResponse {
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	for k, v := range topFields {
		switch k {
		case "name", "arguments":
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
			}
		default:
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("invalid tools/call params: unknown field %q", k)}}
		}
	}
	rawName, okName := topFields["name"]
	var toolName string
	if !okName || len(trimJSONWhitespace(rawName)) == 0 || trimJSONWhitespace(rawName)[0] != '"' || json.Unmarshal(rawName, &toolName) != nil || strings.TrimSpace(toolName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
	}
	rawArgs := topFields["arguments"]

	switch toolName {
	case "rtve_list_videos":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"size": true, "page": true, "program_id": true, "filter": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := rtve.VideoListOptions{Size: 20, Page: 1}
		if r, ok := fields["size"]; ok {
			opts.Size, err = decodeIntegral(r, "size", 1, 60)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["page"]; ok {
			opts.Page, err = decodeIntegral(r, "page", 1, 10000)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["program_id"]; ok {
			rawPID, err := decodeString(r, "program_id")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.ProgramID, err = rtve.ValidateID(rawPID, "program_id")
			if err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["filter"]; ok {
			rawFilter, err := decodeString(r, "filter")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if rawFilter == "" {
				return invalidParamsError(id, "filter must not be empty")
			}
			opts.Filter, err = rtve.ValidateFilter(rawFilter, true)
			if err != nil {
				return mapDomainError(id, err)
			}
		}
		if _, err := rtve.ValidateVideoListOptions(opts); err != nil {
			return mapDomainError(id, err)
		}
		res, err := client.ListVideos(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "rtve_get_video":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"id": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		vidID, err := decodeRequiredRawString(fields, "id")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		if _, err := rtve.ValidateID(vidID, "video id"); err != nil {
			return mapDomainError(id, err)
		}
		v, err := client.GetVideo(ctx, vidID)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, v, false)

	case "rtve_get_subtitles":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"video_id": true, "lang": true, "text_only": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		vidID, err := decodeRequiredRawString(fields, "video_id")
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		if _, err := rtve.ValidateID(vidID, "video_id"); err != nil {
			return mapDomainError(id, err)
		}
		opts := rtve.SubtitleOptions{}
		if r, ok := fields["lang"]; ok {
			rawLang, err := decodeString(r, "lang")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			opts.Lang, err = rtve.ValidateLangStrict(rawLang)
			if err != nil {
				return mapDomainError(id, err)
			}
		}
		if r, ok := fields["text_only"]; ok {
			opts.TextOnly, err = decodeBool(r, "text_only")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.GetSubtitles(ctx, vidID, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "rtve_list_programs":
		opts, err := decodeListArgs(rawArgs)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		res, err := client.ListPrograms(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "rtve_list_news":
		opts, err := decodeListArgs(rawArgs)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		res, err := client.ListNews(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "rtve_list_channels":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"media": true, "filter": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := rtve.ChannelListOptions{}
		if r, ok := fields["media"]; ok {
			opts.Media, err = decodeBool(r, "media")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["filter"]; ok {
			rawFilter, err := decodeString(r, "filter")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if rawFilter == "" {
				return invalidParamsError(id, "filter must not be empty")
			}
			opts.Filter, err = rtve.ValidateFilter(rawFilter, true)
			if err != nil {
				return mapDomainError(id, err)
			}
		}
		if _, err := rtve.ValidateChannelListOptions(opts); err != nil {
			return mapDomainError(id, err)
		}
		res, err := client.ListChannels(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", toolName)}}
	}
}
