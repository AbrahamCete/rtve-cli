package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("ENOSPC")
}

func newMockRTVEServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/videos.json":
			if r.URL.Query().Get("offset") == "4" {
				_, _ = w.Write([]byte(`{"page":{"items":[
					{"id":"17364801","title":"Vivienda","description":"<p>Desc</p>","htmlUrl":"https://www.rtve.es/v/17364801/","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1"}}
				],"number":1,"size":2,"offset":4,"total":96,"totalPages":48,"numElements":1}}`))
				return
			}
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364801","title":"Vivienda \u001b[31mROJO\u001b[0m \u202eBIDI","description":"<p>Desc</p>","htmlUrl":"https://www.rtve.es/v/17364801/","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1"}}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/programas/1622/videos.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364801","title":"Vivienda","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1"}}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/17364801.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364801","title":"Vivienda, palabra del año","description":"<p>Texto limpio</p>","htmlUrl":"https://www.rtve.es/v/17364801/","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1"}}
			],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/999999.json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html>404</html>"))
		case "/api/videos/17364801/subtitulos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": map[string]any{
					"items": []map[string]string{
						{"src": srvURL + "/resources/vtt/7/0/1797517769707.vtt", "lang": "es"},
					},
					"number": 1, "size": 1, "offset": 0, "total": 1, "totalPages": 1, "numElements": 1,
				},
			})
		case "/api/videos/212121/subtitulos":
			items := make([]map[string]string, 21)
			for i := 0; i < 21; i++ {
				items[i] = map[string]string{
					"src":  fmt.Sprintf("%s/resources/vtt/7/0/t%d.vtt", srvURL, i),
					"lang": fmt.Sprintf("l%02d", i),
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": map[string]any{"items": items, "number": 1, "size": 21, "offset": 0, "total": 21, "totalPages": 1, "numElements": 21},
			})
		case "/api/videos/303030/subtitulos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": map[string]any{
					"items": []map[string]string{
						{"src": srvURL + "/resources/vtt/7/0/empty.vtt", "lang": "en"},
					},
					"number": 1, "size": 1, "offset": 0, "total": 1, "totalPages": 1, "numElements": 1,
				},
			})
		case "/resources/vtt/7/0/empty.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\nNOTE empty\n"))
		case "/resources/vtt/7/0/1797517769707.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHola RTVE\n"))
		case "/api/programas.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","title":"La historia","description":"Serie","language":"es","channel":{"id":"310","title":"La 2"}}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/programas/1032696.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","title":"La historia","description":"Serie","language":"es","channel":{"id":"310","title":"La 2"}}
			],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/noticias.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"16112592","title":"Titular","summary":"<p>Resumen</p>","publicationDate":"17-12-2026 10:00:00","mainCategory":"Actualidad","sign":{"firma":"RTVE"}}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/cadenas.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2","htmlUrl":"https://www.rtve.es/alacarta/tve/la2/"}
			],"number":1,"size":20,"offset":0,"total":20,"totalPages":1,"numElements":1}}`))
		case "/api/medios.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"850","uid":"MED_TVE","title":"TVE","permalink":"tve","htmlUrl":"https://www.rtve.es/television/"}
			],"number":1,"size":20,"offset":0,"totalPages":1,"numElements":1}}`))
		default:
			if strings.HasPrefix(r.URL.Path, "/resources/vtt/") {
				w.Header().Set("Content-Type", "text/vtt")
				_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nCue text\n"))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srvURL = srv.URL
	return srv
}

func TestEffectiveHumanFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "default false", args: []string{"videos"}, want: false},
		{name: "true flag", args: []string{"videos", "--human"}, want: true},
		{name: "explicit false", args: []string{"videos", "--human", "--human=false"}, want: false},
		{name: "after double dash ignored", args: []string{"videos", "--", "--human"}, want: false},
		{name: "single dash numeric true", args: []string{"-human=1"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffectiveHumanFlag(tt.args); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAppCommandsAndAuditRegressions(t *testing.T) {
	var calls atomic.Int32
	srv := newMockRTVEServer(t, &calls)
	defer srv.Close()

	tests := []struct {
		name           string
		args           []string
		wantCode       int
		wantStdoutSub  string
		wantStderrSub  string
		forbidStdout   string
		forbidStderr   string
		failStdout     bool
		expectMCPCalls int
		expectZeroHTTP bool
	}{
		{name: "no args prints usage", args: nil, wantCode: ExitOK, wantStdoutSub: "Usage:"},
		{name: "help topic videos", args: []string{"help", "videos"}, wantCode: ExitOK, wantStdoutSub: "rtve videos"},
		{name: "help help succeeds (L07)", args: []string{"help", "help"}, wantCode: ExitOK, wantStdoutSub: "Usage: rtve help"},
		{name: "help unknown topic", args: []string{"help", "bogus"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments"},
		{name: "version json", args: []string{"version"}, wantCode: ExitOK, wantStdoutSub: `"name": "rtve-cli"`},
		{name: "version human", args: []string{"version", "--human"}, wantCode: ExitOK, wantStdoutSub: "rtve-cli 1.2.3"},
		{name: "unknown command", args: []string{"nope"}, wantCode: ExitUsage, wantStderrSub: "unknown command"},
		{name: "videos json escapes BiDi controls (M15)", args: []string{"videos", "--size", "5"}, wantCode: ExitOK, wantStdoutSub: `\u202e`, forbidStdout: "\u202e"},
		{name: "videos human sanitizes ANSI and BiDi", args: []string{"videos", "--human"}, wantCode: ExitOK, wantStdoutSub: "Vivienda ROJO BIDI", forbidStdout: "\x1b[31m"},
		{name: "videos by program", args: []string{"videos", "--program", "1622"}, wantCode: ExitOK, wantStdoutSub: `"program_id": "1622"`},
		{name: "M07: videos --size 0 rejected pre-IO", args: []string{"videos", "--size", "0"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments", expectZeroHTTP: true},
		{name: "M07: videos --page=0 rejected pre-IO", args: []string{"videos", "--page=0"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments", expectZeroHTTP: true},
		{name: "M07: videos --size 010 octal rejected", args: []string{"videos", "--size", "010"}, wantCode: ExitUsage, wantStderrSub: "leading zeros", expectZeroHTTP: true},
		{name: "M07: videos --size 0x10 hex rejected", args: []string{"videos", "--size", "0x10"}, wantCode: ExitUsage, wantStderrSub: "base-10", expectZeroHTTP: true},
		{name: "M07: videos --size 1_0 underscore rejected", args: []string{"videos", "--size", "1_0"}, wantCode: ExitUsage, wantStderrSub: "base-10", expectZeroHTTP: true},
		{name: "L03: earlier empty --filter= fails even if later valid", args: []string{"videos", "--filter=", "--filter=esp"}, wantCode: ExitUsage, wantStderrSub: "--filter must not be empty", expectZeroHTTP: true},
		{name: "L03: earlier empty --program= fails even if later valid", args: []string{"videos", "--program=", "--program=1622"}, wantCode: ExitUsage, wantStderrSub: "--program must not be empty", expectZeroHTTP: true},
		{name: "L03: earlier empty --lang= fails even if later valid", args: []string{"subtitles", "17364801", "--lang=", "--lang=es"}, wantCode: ExitUsage, wantStderrSub: "--lang must not be empty", expectZeroHTTP: true},
		{name: "L02: invalid lang es--en rejected pre-IO", args: []string{"subtitles", "17364801", "--lang=es--en"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments", expectZeroHTTP: true},
		{name: "L02: non-ASCII lang İE rejected pre-IO", args: []string{"subtitles", "17364801", "--lang=\u0130E"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments", expectZeroHTTP: true},
		{name: "video detail json", args: []string{"video", "17364801"}, wantCode: ExitOK, wantStdoutSub: "Texto limpio"},
		{name: "video 404 exit 3", args: []string{"video", "999999"}, wantCode: ExitNotFound, wantStderrSub: `"code": "not_found"`},
		{name: "video invalid id exit 2", args: []string{"video", "abc"}, wantCode: ExitUsage, wantStderrSub: "invalid_arguments", expectZeroHTTP: true},
		{name: "subtitles json text-only omits cues", args: []string{"subtitles", "17364801", "--lang", "es", "--text"}, wantCode: ExitOK, wantStdoutSub: "Hola RTVE", forbidStdout: `"cues":`},
		{name: "L06: subtitles --human --text sends truncation warning to stderr", args: []string{"subtitles", "212121", "--lang", "all", "--text", "--human"}, wantCode: ExitOK, wantStdoutSub: "Cue text", wantStderrSub: "Warning: truncated subtitle track download to 20 tracks"},
		{name: "programs json", args: []string{"programs", "--size", "5"}, wantCode: ExitOK, wantStdoutSub: "La historia"},
		{name: "program detail human", args: []string{"program", "1032696", "--human"}, wantCode: ExitOK, wantStdoutSub: "La historia"},
		{name: "news human", args: []string{"news", "--human"}, wantCode: ExitOK, wantStdoutSub: "Titular"},
		{name: "L05: channels --filter --human renders Note and fetched/upstream counts", args: []string{"channels", "--filter", "La", "--human"}, wantCode: ExitOK, wantStdoutSub: "Note: RTVE public REST endpoints"},
		{name: "channels media json omits absent total", args: []string{"channels", "--media"}, wantCode: ExitOK, wantStdoutSub: `"kind": "media"`, forbidStdout: `"total":`},
		{name: "channels media human omits absent upstream total", args: []string{"channels", "--media", "--human"}, wantCode: ExitOK, wantStdoutSub: "RTVE Media Groups (showing 1 of 1 fetched)", forbidStdout: "upstream total"},
		{name: "videos page 3 human renders remaining-from-offset and Note", args: []string{"videos", "--size", "2", "--page", "3", "--human"}, wantCode: ExitOK, wantStdoutSub: "upstream remaining from offset 96", forbidStdout: "upstream total"},
		{name: "subtitles --human --text sends fallback and empty-cue warnings to stderr", args: []string{"subtitles", "303030", "--text", "--human"}, wantCode: ExitOK, wantStderrSub: "0 cues"},
		{name: "mcp rejects args", args: []string{"mcp", "extra"}, wantCode: ExitUsage, wantStderrSub: "mcp does not accept arguments"},
		{name: "mcp runs runner", args: []string{"mcp"}, wantCode: ExitOK, expectMCPCalls: 1},
		{name: "stdout write failure returns exit 1", args: []string{"version"}, failStdout: true, wantCode: ExitUpstream, wantStderrSub: "ENOSPC"},
		{name: "stderr escapes BiDi in JSON errors", args: []string{"video", "bad\u202eid"}, wantCode: ExitUsage, wantStderrSub: `\u202e`, forbidStderr: "\u202e"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			beforeCalls := calls.Load()
			var outBuf, errBuf bytes.Buffer
			var stdout io.Writer = &outBuf
			if tt.failStdout {
				stdout = failingWriter{}
			}
			mcpCalls := 0
			app := &App{
				Version: "1.2.3",
				Client:  rtve.NewClient(rtve.WithBaseURL(srv.URL), rtve.WithRetryDelay(0)),
				Stdin:   strings.NewReader(""),
				Stdout:  stdout,
				Stderr:  &errBuf,
				RunMCP: func(ctx context.Context, client *rtve.Client, in io.Reader, out io.Writer) error {
					mcpCalls++
					return nil
				},
			}
			code := app.Run(context.Background(), tt.args)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tt.wantCode, outBuf.String(), errBuf.String())
			}
			if tt.expectZeroHTTP && calls.Load() != beforeCalls {
				t.Fatalf("expected 0 HTTP calls, got %d", calls.Load()-beforeCalls)
			}
			if tt.wantStdoutSub != "" && !strings.Contains(outBuf.String(), tt.wantStdoutSub) {
				t.Fatalf("stdout %q missing %q", outBuf.String(), tt.wantStdoutSub)
			}
			if tt.wantStderrSub != "" && !strings.Contains(errBuf.String(), tt.wantStderrSub) {
				t.Fatalf("stderr %q missing %q", errBuf.String(), tt.wantStderrSub)
			}
			if tt.forbidStdout != "" && strings.Contains(outBuf.String(), tt.forbidStdout) {
				t.Fatalf("stdout %q must not contain %q", outBuf.String(), tt.forbidStdout)
			}
			if tt.forbidStderr != "" && strings.Contains(errBuf.String(), tt.forbidStderr) {
				t.Fatalf("stderr %q must not contain %q", errBuf.String(), tt.forbidStderr)
			}
			if mcpCalls != tt.expectMCPCalls {
				t.Fatalf("mcpCalls = %d, want %d", mcpCalls, tt.expectMCPCalls)
			}
		})
	}
}
