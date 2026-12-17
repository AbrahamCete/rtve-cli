package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

type blockingWriter struct {
	started chan struct{}
	unblock chan struct{}
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.unblock
	return len(p), nil
}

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
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"}],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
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

	for _, id := range []string{"3", "4", "5", "6", "7", "8"} {
		r := byID[id]
		if r == nil || r["error"] != nil {
			t.Fatalf("tool call id=%s failed: %+v", id, r)
		}
		res := r["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("tool call id=%s returned isError: %+v", id, res)
		}
	}

	// id=9 is 404 -> structured isError with code=not_found
	nfRes := byID["9"]["result"].(map[string]any)
	if nfRes["isError"] != true {
		t.Fatalf("expected isError=true on 404, got %+v", nfRes)
	}
	txt := nfRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, `"not_found"`) {
		t.Fatalf("expected not_found code in tool error, got %s", txt)
	}
}

func TestMCPHardeningAndValidation(t *testing.T) {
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
	)

	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls on validation errors, got %d", calls.Load())
	}

	wantErrCodes := map[string]float64{
		"10": -32600, // duplicate key in extension
		"11": -32602, // invalid _meta.progressToken
		"12": -32602, // fractional integer
		"13": -32602, // unknown argument
		"14": -32602, // invalid video ID pre-IO
		"15": -32602, // unknown tool
		"16": -32601, // unknown method
	}
	found := map[string]float64{}
	for _, r := range resps {
		b, _ := json.Marshal(r["id"])
		if errObj, ok := r["error"].(map[string]any); ok {
			found[string(b)] = errObj["code"].(float64)
		}
	}
	for id, wantCode := range wantErrCodes {
		if found[id] != wantCode {
			t.Fatalf("id=%s got error code %v, want %v", id, found[id], wantCode)
		}
	}
}

func TestMCPTimeoutAndCancelAndInflightCollision(t *testing.T) {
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

	t.Run("client cancel suppresses response and inflight duplicate id rejected", func(t *testing.T) {
		srv := newMCPMockServer(t, 400*time.Millisecond, nil)
		defer srv.Close()
		client := rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0))

		pr, pw := io.Pipe()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- ServeStdio(context.Background(), client, "1.0.0", pr, &out)
		}()

		_, _ = io.WriteString(pw, initLine+"\n")
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":30,"method":"tools/call","params":{"name":"rtve_list_channels","arguments":{}}}`+"\n")
		time.Sleep(40 * time.Millisecond)
		// Duplicate in-flight ID on ping should be rejected with -32600
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":30,"method":"ping"}`+"\n")
		time.Sleep(20 * time.Millisecond)
		// Cancel id=30
		_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":30,"reason":"user abort"}}`+"\n")
		_ = pw.Close()

		if err := <-done; err != nil {
			t.Fatalf("ServeStdio error: %v", err)
		}
		got := out.String()
		if !strings.Contains(got, "duplicate in-flight request id") {
			t.Fatalf("expected duplicate in-flight id rejection, got: %s", got)
		}
		if strings.Contains(got, `"La 2"`) {
			t.Fatalf("canceled tool call should not emit success response, got: %s", got)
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
