package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

type blockingWriter struct {
	started chan struct{}
	unblock chan struct{}
	mu      sync.Mutex
	buf     bytes.Buffer
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.unblock
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *blockingWriter) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newMCPMockServer(t *testing.T, slowDelay time.Duration, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if slowDelay > 0 && r.URL.Path == "/api/cadenas.json" {
			select {
			case <-time.After(slowDelay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/videos.json":
			if r.URL.Query().Get("offset") == "2" {
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"17364802","title":"Video Page 2","publicationDate":"17-12-2026 15:00:00","duration":60000,"language":"es"}],"number":1,"size":2,"offset":2,"total":98,"totalPages":49,"numElements":1}}`))
				return
			}
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"17364801","title":"Vivienda","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es"}],"number":1,"size":2,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/programas/1622/videos.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"17364801","title":"Vivienda TD1","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1"}}],"number":1,"size":2,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/17364801.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"17364801","title":"Vivienda","description":"<p>Detalle</p>","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es"}],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/999999.json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html>404</html>"))
		case "/api/videos/17364801/subtitulos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": map[string]any{
					"items": []map[string]string{
						{"src": srvURL + "/resources/vtt/7/0/1797517769707.vtt", "lang": "es"},
						{"src": srvURL + "/resources/vtt/8/2/1797517769728.vtt", "lang": "en"},
					},
					"number": 1, "size": 2, "offset": 0, "total": 2, "totalPages": 1, "numElements": 2,
				},
			})
		case "/resources/vtt/7/0/1797517769707.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHola RTVE\n"))
		case "/resources/vtt/8/2/1797517769728.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHello RTVE\n"))
		case "/api/programas.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1032696","title":"La historia","language":"es"}],"number":1,"size":2,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/noticias.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"16112592","title":"Titular RTVE","publicationDate":"17-12-2026 10:00:00","mainCategory":"Actualidad"}],"number":1,"size":2,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/cadenas.json":
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"350","uid":"RAD_R3","title":"Radio 3","permalink":"radio3"}],"number":2,"size":1,"offset":1,"total":2,"totalPages":2,"numElements":1}}`))
				return
			}
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"}],"number":1,"size":1,"offset":0,"total":2,"totalPages":2,"numElements":1}}`))
		case "/api/medios.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"850","uid":"MED_TVE","title":"TVE","permalink":"tve"}],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srvURL = srv.URL
	return srv
}

func runSession(t *testing.T, client *rtve.Client, lines ...string) []map[string]any {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	if err := ServeStdio(context.Background(), client, "1.0.0", strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON response line %q: %v", line, err)
		}
		resps = append(resps, m)
	}
	return resps
}

const initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`

func TestMCPHandshakeAndAllSixTools(t *testing.T) {
	var calls atomic.Int32
	srv := newMCPMockServer(t, 0, &calls)
	defer srv.Close()
	client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

	resps := runSession(t, client,
		`{"jsonrpc":"2.0","id":0,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3.0,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":"pre","method":"tools/list"}`,
		initLine,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"size":2,"page":1,"program_id":"1622"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"rtve_get_video","arguments":{"id":"17364801"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"rtve_get_subtitles","arguments":{"video_id":"17364801","lang":"all","text_only":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"rtve_list_programs","arguments":{"size":2,"filter":"historia"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"rtve_list_news","arguments":{"size":2}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{"media":true}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"rtve_get_video","arguments":{"id":"999999"}}}`,
	)

	byID := map[string]map[string]any{}
	for _, r := range resps {
		b, _ := json.Marshal(r["id"])
		byID[string(b)] = r
	}

	if byID["0"]["error"] != nil {
		t.Fatalf("pre-init ping should succeed: %+v", byID["0"])
	}
	// L04: integral float spelling 3.0 is accepted as valid numeric JSON-RPC id
	if byID["3"]["error"] != nil {
		t.Fatalf("numeric ID 3 / 3.0 should succeed: %+v", byID["3"])
	}
	if byID[`"pre"`]["error"] == nil {
		t.Fatalf("pre-init tools/list should fail: %+v", byID[`"pre"`])
	}
	initRes := byID["1"]["result"].(map[string]any)
	if initRes["protocolVersion"] != "2025-06-18" {
		t.Fatalf("unexpected protocolVersion: %+v", initRes)
	}

	toolsRes := byID["2"]["result"].(map[string]any)
	tools := toolsRes["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(tools))
	}
	for _, rawTool := range tools {
		td := rawTool.(map[string]any)
		ann := td["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != true {
			t.Fatalf("tool %v has wrong annotations: %+v", td["name"], ann)
		}
	}

	for _, id := range []string{"4", "5", "6", "7", "8"} {
		r := byID[id]
		if r == nil || r["error"] != nil {
			t.Fatalf("tool call id=%s failed: %+v", id, r)
		}
		res := r["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("tool call id=%s returned isError: %+v", id, res)
		}
	}

	nfRes := byID["9"]["result"].(map[string]any)
	if nfRes["isError"] != true {
		t.Fatalf("expected isError=true on 404, got %+v", nfRes)
	}
	txt := nfRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, `"not_found"`) {
		t.Fatalf("expected not_found code in tool error, got %s", txt)
	}
}

func TestMCPPR355Remediations(t *testing.T) {
	srv := newMCPMockServer(t, 0, nil)
	defer srv.Close()
	client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

	resps := runSession(t, client,
		initLine,
		`{"jsonrpc":"2.0","id":101,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{"filter":"Radio 3"}}}`,
		`{"jsonrpc":"2.0","id":102,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"size":2,"page":2}}}`,
	)
	byID := map[string]map[string]any{}
	for _, r := range resps {
		b, _ := json.Marshal(r["id"])
		byID[string(b)] = r
	}

	chTxt := byID["101"]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(chTxt, `"Radio 3"`) || !strings.Contains(chTxt, `"pages_fetched": 2`) {
		t.Fatalf("expected MCP rtve_list_channels to find Radio 3 across 2 pages, got: %s", chTxt)
	}

	vidTxt := byID["102"]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(vidTxt, `"upstream_remaining_total": 98`) || strings.Contains(vidTxt, `"total":`) {
		t.Fatalf("expected MCP rtve_list_videos page 2 to surface upstream_remaining_total without unqualified total, got: %s", vidTxt)
	}
}

func TestMCPHardeningAndSchemaAlignment(t *testing.T) {
	var calls atomic.Int32
	srv := newMCPMockServer(t, 0, &calls)
	defer srv.Close()
	client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

	resps := runSession(t, client,
		initLine,
		`{bad json`,
		`{"jsonrpc":"2.0","id":10,"method":"ping","ext":{"a":1,"a":2}}`,
		`{"jsonrpc":"2.0","id":11,"method":"ping","params":{"_meta":{"progressToken":true}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"size":2.5}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"unknown":1}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"rtve_get_video","arguments":{"id":"../cadenas"}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"rtve_unknown","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"no_such_method"}`,
		// M12: whitespace-padded IDs, lang, and punctuation-only/oversized filter MUST fail with -32602 and 0 HTTP calls
		`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"rtve_get_video","arguments":{"id":" 7 "}}}`,
		`{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"program_id":" 7\t"}}}`,
		`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"rtve_get_subtitles","arguments":{"video_id":" 7 "}}}`,
		`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"rtve_get_subtitles","arguments":{"video_id":"7","lang":" es "}}}`,
		`{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"rtve_get_subtitles","arguments":{"video_id":"7","lang":"es--en"}}}`,
		`{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"filter":"***"}}}`,
		`{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"rtve_list_videos","arguments":{"filter":"`+strings.Repeat("x", rtve.MaxFilterRunes+1)+`"}}}`,
		// M09: unpaired UTF-16 surrogate ID rejected with -32600
		`{"jsonrpc":"2.0","id":"\ud878","method":"ping"}`,
	)

	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls on validation errors, got %d", calls.Load())
	}

	wantErrCodes := map[string]float64{
		"10": -32600,
		"11": -32602,
		"12": -32602,
		"13": -32602,
		"14": -32602,
		"15": -32602,
		"16": -32601,
		"17": -32602,
		"18": -32602,
		"19": -32602,
		"20": -32602,
		"21": -32602,
		"22": -32602,
		"23": -32602,
	}
	found := map[string]float64{}
	nullErrCount := 0
	for _, r := range resps {
		b, _ := json.Marshal(r["id"])
		if errObj, ok := r["error"].(map[string]any); ok {
			if string(b) == "null" {
				nullErrCount++
			}
			found[string(b)] = errObj["code"].(float64)
		}
	}
	for id, wantCode := range wantErrCodes {
		if found[id] != wantCode {
			t.Fatalf("id=%s got error code %v, want %v", id, found[id], wantCode)
		}
	}
	if nullErrCount < 2 {
		t.Fatalf("expected at least 2 null-id errors (bad json + unpaired surrogate id), got %d", nullErrCount)
	}
}

func TestMCPAuditLifecycleRegressions(t *testing.T) {
	t.Run("M08: malformed cancellation extension with duplicate keys does NOT cancel in-flight call", func(t *testing.T) {
		srv := newMCPMockServer(t, 120*time.Millisecond, nil)
		defer srv.Close()
		client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

		pr, pw := io.Pipe()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- ServeStdio(context.Background(), client, "1.0.0", pr, &out)
		}()

		_, _ = io.WriteString(pw, initLine+"\n")
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`+"\n")
		time.Sleep(25 * time.Millisecond)
		// Malformed extension duplicate key must be silently ignored and must NOT cancel id=10!
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":10},"ext":{"arr":[{"x":1,"x":2}]}}`+"\n")
		_ = pw.Close()

		if err := <-done; err != nil {
			t.Fatalf("ServeStdio error: %v", err)
		}
		if !strings.Contains(out.String(), `"id":10`) || !strings.Contains(out.String(), `La 2`) {
			t.Fatalf("id=10 was wrongly canceled by malformed notification; out=%s", out.String())
		}
	})

	t.Run("M09 & L04: unpaired surrogate cancel does not alias U+FFFD, while 1e2 cancels 100", func(t *testing.T) {
		srv := newMCPMockServer(t, 150*time.Millisecond, nil)
		defer srv.Close()
		client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

		pr, pw := io.Pipe()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- ServeStdio(context.Background(), client, "1.0.0", pr, &out)
		}()

		_, _ = io.WriteString(pw, initLine+"\n")
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":"\ufffd","method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`+"\n")
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":100,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`+"\n")
		time.Sleep(30 * time.Millisecond)
		// Unpaired surrogate must NOT cancel "\ufffd" (M09)
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"\ud878"}}`+"\n")
		// Integral scientific spelling 1e2 MUST cancel 100 (L04)
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1e2}}`+"\n")
		_ = pw.Close()

		if err := <-done; err != nil {
			t.Fatalf("ServeStdio error: %v", err)
		}
		got := out.String()
		if !strings.Contains(got, `"\ufffd"`) && !strings.Contains(got, "\"\ufffd\"") {
			t.Fatalf("valid U+FFFD request was wrongly canceled by unpaired surrogate; out=%s", got)
		}
		if strings.Contains(got, `"id":100`) {
			t.Fatalf("id=100 should have been canceled by requestId:1e2; out=%s", got)
		}
	})

	t.Run("M10: HTTP transport context.DeadlineExceeded maps to MCP timeout error", func(t *testing.T) {
		hc := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			}),
		}
		client := rtve.NewClient(rtve.WithBaseURL("http://127.0.0.1:1"), rtve.WithHTTPClient(hc), rtve.WithRetryDelay(0))

		resps := runSession(t, client,
			initLine,
			`{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`,
		)
		if len(resps) < 2 {
			t.Fatalf("expected 2 responses, got %+v", resps)
		}
		res := resps[1]["result"].(map[string]any)
		if res["isError"] != true {
			t.Fatalf("expected isError=true, got %+v", res)
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, `"code": "timeout"`) {
			t.Fatalf("expected structured timeout code on HTTP DeadlineExceeded, got: %s", txt)
		}
	})

	t.Run("M11: stalled stdout honors single bounded EOF drain deadline instead of hanging", func(t *testing.T) {
		bw := &blockingWriter{started: make(chan struct{}), unblock: make(chan struct{})}
		defer close(bw.unblock)

		in := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
		opts := serveOptions{
			toolTimeout:          time.Second,
			eofDrainTimeout:      80 * time.Millisecond,
			writeShutdownTimeout: 50 * time.Millisecond,
		}
		start := time.Now()
		err := serveStdio(context.Background(), rtve.NewClient(), "1.0.0", strings.NewReader(in), bw, opts)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on stalled stdout EOF drain, got %v", err)
		}
		if elapsed > 800*time.Millisecond {
			t.Fatalf("EOF drain took too long (%v), expected ~80ms", elapsed)
		}
	})

	t.Run("L11: cancellation received while blocked waiting to enqueue suppresses reply", func(t *testing.T) {
		bw := &blockingWriter{started: make(chan struct{}), unblock: make(chan struct{})}
		srv := newMCPMockServer(t, 0, nil)
		defer srv.Close()
		client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

		pr, pw := io.Pipe()
		done := make(chan error, 1)
		opts := serveOptions{
			toolTimeout:          2 * time.Second,
			eofDrainTimeout:      2 * time.Second,
			writeShutdownTimeout: 100 * time.Millisecond,
			maxQueuedBytes:       128, // tiny byte budget so 2nd item blocks in enqueue
		}
		go func() {
			done <- serveStdio(context.Background(), client, "1.0.0", pr, bw, opts)
		}()

		_, _ = io.WriteString(pw, initLine+"\n")
		<-bw.started
		// Fill the tiny 128-byte queue with one ping response (it will occupy the queue while writer is blocked on initLine)
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":"pad-12345678901234567890123456789012345678901234567890123456789012345678901234567890","method":"ping"}`+"\n")
		time.Sleep(20 * time.Millisecond)
		// Now launch tool call id=200; its HTTP response completes fast but blocks in enqueueChecked waiting for queue byte budget.
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":200,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`+"\n")
		time.Sleep(40 * time.Millisecond)
		// Cancel id=200 while it is blocked waiting to enqueue!
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":200}}`+"\n")
		time.Sleep(30 * time.Millisecond)
		close(bw.unblock)
		_ = pw.Close()

		if err := <-done; err != nil {
			t.Fatalf("serveStdio error: %v", err)
		}
		if strings.Contains(bw.String(), `"id":200`) {
			t.Fatalf("L11 regression: canceled tool 200 still emitted reply after blocked enqueue: %s", bw.String())
		}
	})

	t.Run("server deadline returns structured timeout tool error", func(t *testing.T) {
		srv := newMCPMockServer(t, 300*time.Millisecond, nil)
		defer srv.Close()
		client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

		in := initLine + "\n" + `{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}` + "\n"
		var out bytes.Buffer
		opts := serveOptions{
			toolTimeout:          50 * time.Millisecond,
			eofDrainTimeout:      2 * time.Second,
			writeShutdownTimeout: 100 * time.Millisecond,
		}
		if err := serveStdio(context.Background(), client, "1.0.0", strings.NewReader(in), &out, opts); err != nil {
			t.Fatalf("serveStdio error: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) < 2 {
			t.Fatalf("expected 2 responses, got: %s", out.String())
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(lines[1]), &resp); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		res := resp["result"].(map[string]any)
		if res["isError"] != true {
			t.Fatalf("expected isError=true on deadline timeout, got: %+v", res)
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, `"code": "timeout"`) {
			t.Fatalf("expected structured timeout tool error, got text: %s", txt)
		}
	})

	t.Run("context cancel exits promptly even when stdout stalls", func(t *testing.T) {
		bw := &blockingWriter{started: make(chan struct{}), unblock: make(chan struct{})}
		defer close(bw.unblock)

		pr, pw := io.Pipe()
		defer pw.Close()
		ctx, cancel := context.WithCancel(context.Background())

		done := make(chan error, 1)
		go func() {
			opts := serveOptions{
				toolTimeout:          time.Second,
				eofDrainTimeout:      time.Second,
				writeShutdownTimeout: 50 * time.Millisecond,
			}
			done <- serveStdio(ctx, rtve.NewClient(), "1.0.0", pr, bw, opts)
		}()

		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
		<-bw.started
		cancel()

		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatal("ServeStdio did not exit promptly on context cancellation with stalled stdout")
		}
	})
}
