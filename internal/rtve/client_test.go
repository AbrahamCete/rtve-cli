package rtve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateLoopbackBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "localhost http", raw: "http://localhost:8080/", want: "http://localhost:8080"},
		{name: "localhost uppercase canonicalized", raw: "HTTP://LOCALHOST:9000", want: "http://localhost:9000"},
		{name: "ipv4 loopback", raw: "http://127.0.0.1:18080", want: "http://127.0.0.1:18080"},
		{name: "ipv6 loopback", raw: "https://[::1]:8443", want: "https://[::1]:8443"},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "non-loopback host", raw: "https://www.rtve.es", wantErr: true},
		{name: "evil host", raw: "http://169.254.169.254", wantErr: true},
		{name: "unicode lookalike", raw: "http://localho\u017ft:8080", wantErr: true},
		{name: "userinfo", raw: "http://user:pass@127.0.0.1:8080", wantErr: true},
		{name: "query", raw: "http://127.0.0.1:8080?x=1", wantErr: true},
		{name: "force query", raw: "http://127.0.0.1:8080?", wantErr: true},
		{name: "fragment", raw: "http://127.0.0.1:8080#frag", wantErr: true},
		{name: "empty port", raw: "http://127.0.0.1:", wantErr: true},
		{name: "invalid port", raw: "http://127.0.0.1:99999", wantErr: true},
		{name: "unbracketed ipv6", raw: "http://::1:8080", wantErr: true},
		{name: "zone id ipv6", raw: "http://[::1%25eth0]:8080", wantErr: true},
		{name: "ftp scheme", raw: "ftp://127.0.0.1:21", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateLoopbackBaseURL(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.raw, got)
				}
				var valErr *ValidationError
				if !errors.As(err, &valErr) {
					t.Fatalf("expected ValidationError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidateSubtitleURL_SSRFAndPathGuard(t *testing.T) {
	tests := []struct {
		name    string
		base    string
		src     string
		want    string
		wantErr bool
	}{
		{
			name: "valid production vtt url",
			base: "https://www.rtve.es",
			src:  "https://www.rtve.es/resources/vtt/7/0/1797517769707.vtt",
			want: "https://www.rtve.es/resources/vtt/7/0/1797517769707.vtt",
		},
		{
			name: "valid explicit default port",
			base: "https://www.rtve.es",
			src:  "https://www.rtve.es:443/resources/vtt/7/0/1797517769707.vtt",
			want: "https://www.rtve.es:443/resources/vtt/7/0/1797517769707.vtt",
		},
		{
			name: "mixed-case localhost canonicalized (H02)",
			base: "http://localhost:18080",
			src:  "http://LoCalHoSt:18080/resources/vtt/1/2/test.vtt",
			want: "http://localhost:18080/resources/vtt/1/2/test.vtt",
		},
		{
			name: "valid relative vtt path",
			base: "http://127.0.0.1:18080",
			src:  "/resources/vtt/1/2/test.vtt",
			want: "http://127.0.0.1:18080/resources/vtt/1/2/test.vtt",
		},
		{
			name:    "relative encoded slash rejected (M02)",
			base:    "http://127.0.0.1:18080",
			src:     "/resources/vtt/a%2fx.vtt",
			wantErr: true,
		},
		{
			name:    "absolute encoded slash rejected (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/a%2Fx.vtt",
			wantErr: true,
		},
		{
			name:    "encoded backslash rejected in relative (M02)",
			base:    "http://127.0.0.1:18080",
			src:     "/resources/vtt/a%5Cx.vtt",
			wantErr: true,
		},
		{
			name:    "encoded backslash rejected in absolute (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/a%5cx.vtt",
			wantErr: true,
		},
		{
			name:    "encoded dot rejected in relative (M02)",
			base:    "http://127.0.0.1:18080",
			src:     "/resources/vtt/%2e/x.vtt",
			wantErr: true,
		},
		{
			name:    "encoded NUL rejected (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/a%00.vtt",
			wantErr: true,
		},
		{
			name:    "trailing slash after .vtt rejected (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/x.vtt/",
			wantErr: true,
		},
		{
			name:    "dot segment after .vtt rejected (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/x.vtt/.",
			wantErr: true,
		},
		{
			name:    "double slash rejected (M02)",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt//x.vtt",
			wantErr: true,
		},
		{
			name:    "cross-origin evil host",
			base:    "https://www.rtve.es",
			src:     "https://evil.example/resources/vtt/1.vtt",
			wantErr: true,
		},
		{
			name:    "cloud metadata ip",
			base:    "https://www.rtve.es",
			src:     "http://169.254.169.254/latest/meta-data/vtt.vtt",
			wantErr: true,
		},
		{
			name:    "scheme downgrade",
			base:    "https://www.rtve.es",
			src:     "http://www.rtve.es/resources/vtt/7/0/1.vtt",
			wantErr: true,
		},
		{
			name:    "port mismatch",
			base:    "http://127.0.0.1:18080",
			src:     "http://127.0.0.1:19999/resources/vtt/1.vtt",
			wantErr: true,
		},
		{
			name:    "userinfo smuggling",
			base:    "https://www.rtve.es",
			src:     "https://user:pass@www.rtve.es/resources/vtt/1.vtt",
			wantErr: true,
		},
		{
			name:    "path traversal escape",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/../../api/videos.json",
			wantErr: true,
		},
		{
			name:    "non-vtt path prefix",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/api/videos/123.vtt",
			wantErr: true,
		},
		{
			name:    "non-vtt extension",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/7/0/secret.txt",
			wantErr: true,
		},
		{
			name:    "query rejected",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/1.vtt?secret=1",
			wantErr: true,
		},
		{
			name:    "fragment rejected",
			base:    "https://www.rtve.es",
			src:     "https://www.rtve.es/resources/vtt/1.vtt#x",
			wantErr: true,
		},
		{
			name:    "file scheme rejected",
			base:    "https://www.rtve.es",
			src:     "file:///resources/vtt/1.vtt",
			wantErr: true,
		},
		{
			name:    "protocol-relative cross-origin rejected",
			base:    "https://www.rtve.es",
			src:     "//evil.example/resources/vtt/1.vtt",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateSubtitleURL(tt.base, tt.src)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected SSRF/path error for %q, got %q", tt.src, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.src, err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseWebVTT(t *testing.T) {
	tests := []struct {
		name           string
		input          string
		wantCueCount   int
		wantFirstText  string
		wantFirstStart int64
		wantTranscript string
		wantErr        bool
	}{
		{
			name: "standard multiline with settings and bom",
			input: "\xef\xbb\xbfWEBVTT\r\nKind: captions\r\nLanguage: es\r\n\r\n" +
				"NOTE\r\nThis is a comment block\r\n\r\n" +
				"STYLE\r\n::cue { color: white; }\r\n\r\n" +
				"REGION\r\nid:r1\r\n\r\n" +
				"cue-1\r\n00:00:00.000 --> 00:00:02.311 line:71%\r\n\"Una casa es el lugar\r\ndonde uno es esperado\",\r\n\r\n" +
				"00:03.795 --> 00:04.820\r\n<v Speaker><i>pero &amp; sin hogar</i></v>\r\n",
			wantCueCount:   2,
			wantFirstText:  "\"Una casa es el lugar donde uno es esperado\",",
			wantFirstStart: 0,
			wantTranscript: "\"Una casa es el lugar donde uno es esperado\",\npero & sin hogar",
		},
		{
			name: "cue IDs starting with STYLE or REGION preserved (L01)",
			input: "WEBVTT\n\n" +
				"STYLE scene\n00:00:00.000 --> 00:00:02.000\nFirst line\n\n" +
				"REGION 1\n00:00:02.000 --> 00:00:04.000\nSecond line\n",
			wantCueCount:   2,
			wantFirstText:  "First line",
			wantFirstStart: 0,
			wantTranscript: "First line\nSecond line",
		},
		{
			name: "vtt timestamp tags stripped",
			input: "WEBVTT - Demo\n\n" +
				"00:01:02.500 --> 00:01:05.000 align:start\n" +
				"<c.yellow>Hola</c> <00:01:03.000>mundo&nbsp;&lt;RTVE&gt;\n",
			wantCueCount:   1,
			wantFirstText:  "Hola mundo <RTVE>",
			wantFirstStart: 62500,
			wantTranscript: "Hola mundo <RTVE>",
		},
		{
			name:           "valid header and NOTE-only empty vtt",
			input:          "WEBVTT\n\nNOTE empty file\n",
			wantCueCount:   0,
			wantTranscript: "",
		},
		{
			name:    "missing WEBVTT signature",
			input:   "<html><body>404</body></html>",
			wantErr: true,
		},
		{
			name:    "signature containing arrow rejected (M06)",
			input:   "WEBVTT 00:00:00.000 --> 00:00:01.000\n\n00:00:01.000 --> 00:00:02.000\nhi\n",
			wantErr: true,
		},
		{
			name:    "end before start rejected (M05)",
			input:   "WEBVTT\n\n00:05.000 --> 00:01.000\nbackwards\n",
			wantErr: true,
		},
		{
			name:    "equal start and end rejected (M05)",
			input:   "WEBVTT\n\n00:01.000 --> 00:01.000\nzero length\n",
			wantErr: true,
		},
		{
			name:    "plus sign and bad widths rejected (M05)",
			input:   "WEBVTT\n\n+1:2.+01 --> 1:3.006\nbad\n",
			wantErr: true,
		},
		{
			name:    "hour overflow rejected (M05)",
			input:   "WEBVTT\n\n2562047788016:00:00.000 --> 2562047788017:00:00.000\noverflow\n",
			wantErr: true,
		},
		{
			name:    "invalid seconds in timing block rejected (M06)",
			input:   "WEBVTT\n\n00:70.000 --> 00:71.000\nshould fail\n",
			wantErr: true,
		},
		{
			name:    "embedded timing line inside payload rejected (M06)",
			input:   "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nFirst\n00:00:02.000 --> 00:00:04.000\nSecond\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cues, transcript, err := ParseWebVTT([]byte(tt.input))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %d cues (%q)", len(cues), transcript)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(cues) != tt.wantCueCount {
				t.Fatalf("got %d cues, want %d", len(cues), tt.wantCueCount)
			}
			if tt.wantCueCount > 0 {
				if cues[0].Text != tt.wantFirstText {
					t.Fatalf("cue[0].Text = %q, want %q", cues[0].Text, tt.wantFirstText)
				}
				if cues[0].StartMS != tt.wantFirstStart {
					t.Fatalf("cue[0].StartMS = %d, want %d", cues[0].StartMS, tt.wantFirstStart)
				}
			}
			if transcript != tt.wantTranscript {
				t.Fatalf("transcript = %q, want %q", transcript, tt.wantTranscript)
			}
		})
	}
}

func TestValidateLang(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		strict  bool
		want    string
		wantErr bool
	}{
		{name: "empty allowed non-strict", in: "", strict: false, want: ""},
		{name: "es", in: "es", strict: true, want: "es"},
		{name: "es-419 allowed (L02)", in: "es-419", strict: true, want: "es-419"},
		{name: "all allowed", in: "all", strict: true, want: "all"},
		{name: "uppercase allowed in CLI", in: "ES", strict: false, want: "es"},
		{name: "uppercase rejected in strict MCP", in: "ES", strict: true, wantErr: true},
		{name: "double hyphen rejected (L02)", in: "es--en", strict: false, wantErr: true},
		{name: "short primary rejected (L02)", in: "a-b", strict: false, wantErr: true},
		{name: "Turkish dotted I rejected before lowercasing (L02)", in: "\u0130E", strict: false, wantErr: true},
		{name: "padded whitespace rejected (M12)", in: " es ", strict: false, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			var err error
			if tt.strict {
				got, err = ValidateLangStrict(tt.in)
			} else {
				got, err = ValidateLang(tt.in)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.in, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}
}

func TestClientEndpointsAndPagination(t *testing.T) {
	var seenQuery string
	var seenPath string
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/videos.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364801","title":"Vivienda, palabra del año","longTitle":"TD1 | Vivienda","description":"<p>Palabra &amp; debate.</p>","htmlUrl":"https://www.rtve.es/play/videos/telediario-1/17364801/","htmlShortUrl":"https://www.rtve.es/v/17364801/","publicationDate":"17-12-2026 15:00:00","dateOfEmission":"17-12-2026 15:00:00","duration":95000,"language":"es","programInfo":{"id":"1622","title":"Telediario 1","htmlUrl":"https://www.rtve.es/play/videos/telediario-1/"},"pubState":{"code":"ENPUB","description":"En publicación"}},
				{"id":"17363941","title":"Canción de música","description":"<p>Otro vídeo</p>","htmlUrl":"https://www.rtve.es/play/videos/benidorm/17363941/","publicationDate":"17-12-2026 16:52:05","duration":184055,"language":"es"}
			],"number":1,"size":2,"offset":4,"total":100,"totalPages":50,"numElements":2}}`))
		case "/api/programas/141390/videos.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364268","title":"Benidorm vídeo","publicationDate":"17-12-2026 12:00:00","duration":60000,"language":"es","programInfo":{"id":"141390","title":"Benidorm Fest"}}
			],"number":1,"size":5,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/17364801.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"17364801","title":"Vivienda, palabra del año","description":"<p>Detalle &quot;real&quot;</p>","htmlUrl":"https://www.rtve.es/play/videos/telediario-1/17364801/","publicationDate":"17-12-2026 15:00:00","duration":95000,"language":"es"}
			],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/7.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"8","title":"Not seven"}],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/videos/999999.json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html>404</html>"))
		case "/api/videos/17364801/subtitulos":
			resp := map[string]any{
				"page": map[string]any{
					"items": []map[string]string{
						{"src": srvURL + "/resources/vtt/7/0/1797517769707.vtt", "lang": "es"},
						{"src": srvURL + "/resources/vtt/8/2/1797517769728.vtt", "lang": "en"},
					},
					"number": 1, "size": 2, "offset": 0, "total": 2, "totalPages": 1, "numElements": 2,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/videos/17363941/subtitulos":
			_, _ = w.Write([]byte(`{"page":{"items":[],"number":1,"size":0,"offset":0,"total":0,"totalPages":1,"numElements":0}}`))
		case "/api/videos/777777/subtitulos":
			_, _ = w.Write([]byte(`{"page":{"items":[{"src":"https://evil.example/resources/vtt/1.vtt","lang":"es"}],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/resources/vtt/7/0/1797517769707.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000 line:71%\nHola mundo\n"))
		case "/resources/vtt/8/2/1797517769728.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHello world\n"))
		case "/api/programas.json":
			pageNum := r.URL.Query().Get("page")
			if pageNum == "3" {
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1032623","title":"Página tres","language":"es"}],"number":3,"size":2,"offset":4,"total":4672,"totalPages":2336,"numElements":1}}`))
				return
			}
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","uid":"SHO_LAHSER2","name":"La historia","title":"La historia","description":"Serie histórica","htmlUrl":"https://www.rtve.es/play/videos/la-historia/","language":"es","channel":{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"},"pubState":{"code":"ENPUB","description":"En publicación"}}
			],"number":1,"size":10,"offset":0,"total":4672,"totalPages":468,"numElements":1}}`))
		case "/api/programas/1032696.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","uid":"SHO_LAHSER2","name":"La historia","title":"La historia","description":"Serie histórica","htmlUrl":"https://www.rtve.es/play/videos/la-historia/","language":"es","channel":{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"}}
			],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/programas/7.json":
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"9","title":"Wrong program"}],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/noticias.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"16112592","title":"Noticia de economía","summary":"<p>Resumen &ntilde;</p>","text":"<p>Cuerpo</p>","htmlUrl":"https://www.rtve.es/noticias/16112592.shtml","publicationDate":"17-12-2026 10:00:00","mainCategory":"Economía","language":"es","sign":{"firma":"Redacción RTVE"}}
			],"number":1,"size":10,"offset":0,"total":500,"totalPages":50,"numElements":1}}`))
		case "/api/cadenas.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2","htmlUrl":"https://www.rtve.es/alacarta/tve/la2/","medioRef":"https://api.rtve.es/api/medios/850"},
				{"id":"747","uid":"CAD_TVE","title":"TVE","permalink":"tve","htmlUrl":"https://www.rtve.es"}
			],"number":1,"size":20,"offset":0,"total":142,"totalPages":8,"numElements":2}}`))
		case "/api/medios.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"850","uid":"MED_TVE","title":"TVE","permalink":"tve","htmlUrl":"https://www.rtve.es/television/"}
			],"number":1,"size":20,"offset":0,"total":5,"totalPages":1,"numElements":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

	t.Run("list videos page 3 translates to offset and filters client-side", func(t *testing.T) {
		res, err := c.ListVideos(context.Background(), VideoListOptions{Size: 2, Page: 3, Filter: "vivienda"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if seenPath != "/api/videos.json" || seenQuery != "offset=4&size=2" {
			t.Fatalf("unexpected request %s?%s", seenPath, seenQuery)
		}
		if len(res.Videos) != 1 || res.Videos[0].ID != "17364801" {
			t.Fatalf("unexpected videos: %+v", res.Videos)
		}
	})

	t.Run("list programs uses page=N&size=S (H01)", func(t *testing.T) {
		res, err := c.ListPrograms(context.Background(), ListOptions{Size: 2, Page: 3})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if seenPath != "/api/programas.json" || seenQuery != "page=3&size=2" {
			t.Fatalf("programas must send page=3&size=2, got %s?%s", seenPath, seenQuery)
		}
		if len(res.Programs) != 1 || res.Programs[0].ID != "1032623" || res.Page.Page != 3 || res.Page.Offset != 4 {
			t.Fatalf("unexpected programs page 3: %+v", res)
		}
	})

	t.Run("detail ID mismatch rejected as UpstreamError (M04)", func(t *testing.T) {
		_, err := c.GetVideo(context.Background(), "7")
		var up *UpstreamError
		if !errors.As(err, &up) {
			t.Fatalf("expected UpstreamError on mismatched video id, got %T: %v", err, err)
		}
		_, err = c.GetProgram(context.Background(), "7")
		if !errors.As(err, &up) {
			t.Fatalf("expected UpstreamError on mismatched program id, got %T: %v", err, err)
		}
	})

	t.Run("channels filter emits scope, fetched_count, upstream total, and warning (L05)", func(t *testing.T) {
		ch, err := c.ListChannels(context.Background(), ChannelListOptions{Filter: "TVE"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ch.Count != 1 || ch.FetchedCount != 2 || ch.Total == nil || *ch.Total != 142 || ch.FilterScope != "fetched_catalog" || len(ch.Warnings) == 0 {
			t.Fatalf("unexpected filtered channels metadata: %+v", ch)
		}
	})

	t.Run("subtitles default es, all, missing lang, empty, and ssrf guard", func(t *testing.T) {
		sub, err := c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{})
		if err != nil || len(sub.Tracks) != 1 || sub.Tracks[0].Lang != "es" {
			t.Fatalf("unexpected default subtitles: %+v err=%v", sub, err)
		}
		subAll, err := c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{Lang: "all", TextOnly: true})
		if err != nil || len(subAll.Tracks) != 2 || len(subAll.Tracks[0].Cues) != 0 {
			t.Fatalf("unexpected all text-only subtitles: %+v err=%v", subAll, err)
		}
		var nf *NotFoundError
		if _, err = c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{Lang: "fr"}); !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %v", err)
		}
		if _, err = c.GetSubtitles(context.Background(), "17363941", SubtitleOptions{}); !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError for empty tracks, got %v", err)
		}
		var upErr *UpstreamError
		if _, err = c.GetSubtitles(context.Background(), "777777", SubtitleOptions{}); !errors.As(err, &upErr) {
			t.Fatalf("expected UpstreamError for SSRF cross-origin src, got %v", err)
		}
	})
}

func TestClientAuditHardeningRegressions(t *testing.T) {
	t.Run("H02: mixed-case LOCALHOST and VTT hop bypass HTTP_PROXY on loopback client", func(t *testing.T) {
		var proxyHits atomic.Int32
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"FROM PROXY"}]}}`))
		}))
		defer proxySrv.Close()

		var appPort string
		appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/cadenas.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"310","title":"Direct App"}],"total":1}}`))
			case "/api/videos/1/subtitulos":
				_, _ = fmt.Fprintf(w, `{"page":{"items":[{"src":"http://LoCalHoSt:%s/resources/vtt/a.vtt","lang":"es"}]}}`, appPort)
			case "/resources/vtt/a.vtt":
				http.Redirect(w, r, fmt.Sprintf("http://LOCALHOST:%s/resources/vtt/b.vtt", appPort), http.StatusFound)
			case "/resources/vtt/b.vtt":
				w.Header().Set("Content-Type", "text/vtt")
				_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nDirect VTT\n"))
			}
		}))
		defer appSrv.Close()
		u, _ := url.Parse(appSrv.URL)
		appPort = u.Port()

		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("NO_PROXY", "")

		base, err := ValidateLoopbackBaseURL("http://LOCALHOST:" + appPort)
		if err != nil {
			t.Fatalf("ValidateLoopbackBaseURL failed: %v", err)
		}
		c := NewClient(WithBaseURL(base), WithRetryDelay(0))

		ch, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil || len(ch.Channels) != 1 || ch.Channels[0].Title != "Direct App" {
			t.Fatalf("channels did not hit direct app: %+v err=%v", ch, err)
		}
		sub, err := c.GetSubtitles(context.Background(), "1", SubtitleOptions{Lang: "es"})
		if err != nil || len(sub.Tracks) != 1 || sub.Tracks[0].Text != "Direct VTT" {
			t.Fatalf("subtitles did not hit direct app: %+v err=%v", sub, err)
		}
		if proxyHits.Load() != 0 {
			t.Fatalf("loopback client escaped to HTTP_PROXY (%d hits)", proxyHits.Load())
		}
	})

	t.Run("H03: streaming item cardinality cap rejects excess rows before full slice growth", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var sb strings.Builder
			sb.WriteString(`{"page":{"items":[`)
			for i := 0; i < 100; i++ {
				if i > 0 {
					sb.WriteByte(',')
				}
				fmt.Fprintf(&sb, `{"id":"%d","title":"v"}`, i+1)
			}
			sb.WriteString(`],"total":100}}`)
			_, _ = w.Write([]byte(sb.String()))
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.ListVideos(context.Background(), VideoListOptions{Size: 1, Page: 1})
		var up *UpstreamError
		if !errors.As(err, &up) || !strings.Contains(err.Error(), "maximum item limit") {
			t.Fatalf("expected UpstreamError on excess items, got %T: %v", err, err)
		}
	})

	t.Run("M01: VTT redirect outside /resources/vtt/*.vtt blocked without leaking target", func(t *testing.T) {
		var secretHits atomic.Int32
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/videos/1/subtitulos":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"page":{"items":[{"src":"%s/resources/vtt/a.vtt","lang":"es"}]}}`, srvURL)
			case "/resources/vtt/a.vtt":
				http.Redirect(w, r, "/elsewhere?secret=1", http.StatusFound)
			case "/elsewhere":
				secretHits.Add(1)
				_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nLEAKED\n"))
			}
		}))
		defer srv.Close()
		srvURL = srv.URL

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.GetSubtitles(context.Background(), "1", SubtitleOptions{Lang: "es"})
		var up *UpstreamError
		if !errors.As(err, &up) {
			t.Fatalf("expected UpstreamError on out-of-subtree VTT redirect, got %T: %v", err, err)
		}
		if strings.Contains(err.Error(), "elsewhere") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("redirect target leaked in error: %v", err)
		}
		if secretHits.Load() != 0 {
			t.Fatalf("forbidden redirect target was fetched %d times", secretHits.Load())
		}
	})

	t.Run("M03: malformed successful JSON mapped to UpstreamError, not not_found", func(t *testing.T) {
		cases := []struct {
			name string
			body string
			call func(*Client) error
		}{
			{
				name: "missing items on video detail",
				body: `{"page":{}}`,
				call: func(c *Client) error { _, err := c.GetVideo(context.Background(), "7"); return err },
			},
			{
				name: "null items on subtitles",
				body: `{"page":{"items":null}}`,
				call: func(c *Client) error {
					_, err := c.GetSubtitles(context.Background(), "7", SubtitleOptions{})
					return err
				},
			},
			{
				name: "null element in items",
				body: `{"page":{"items":[null]}}`,
				call: func(c *Client) error { _, err := c.GetVideo(context.Background(), "7"); return err },
			},
			{
				name: "fractional numeric id rejected",
				body: `{"page":{"items":[{"id":1.5,"title":"bad"}]}}`,
				call: func(c *Client) error {
					_, err := c.ListVideos(context.Background(), VideoListOptions{Size: 1})
					return err
				},
			},
			{
				name: "negative total rejected",
				body: `{"page":{"items":[],"total":-5}}`,
				call: func(c *Client) error {
					_, err := c.ListVideos(context.Background(), VideoListOptions{Size: 1})
					return err
				},
			},
			{
				name: "subtitle missing lang rejected",
				body: `{"page":{"items":[{"src":"/resources/vtt/1.vtt","lang":""}]}}`,
				call: func(c *Client) error {
					_, err := c.GetSubtitles(context.Background(), "7", SubtitleOptions{})
					return err
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
				err := tc.call(c)
				var up *UpstreamError
				if !errors.As(err, &up) {
					t.Fatalf("expected UpstreamError, got %T: %v", err, err)
				}
			})
		}
	})

	t.Run("M13: filter length cap enforced pre-IO", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.ListVideos(context.Background(), VideoListOptions{Size: 1, Filter: strings.Repeat("a", MaxFilterRunes+1)})
		var val *ValidationError
		if !errors.As(err, &val) {
			t.Fatalf("expected ValidationError for oversized filter, got %T: %v", err, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls, got %d", calls.Load())
		}
	})

	t.Run("M14: aggregate VTT byte budget enforced across multiple tracks", func(t *testing.T) {
		bigCue := "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\n" + strings.Repeat("a", 6*1024*1024) + "\n"
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/videos/1/subtitulos":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"page":{"items":[
					{"src":"%s/resources/vtt/1.vtt","lang":"es"},
					{"src":"%s/resources/vtt/2.vtt","lang":"en"},
					{"src":"%s/resources/vtt/3.vtt","lang":"gl"}
				]}}`, srvURL, srvURL, srvURL)
			default:
				w.Header().Set("Content-Type", "text/vtt")
				_, _ = w.Write([]byte(bigCue))
			}
		}))
		defer srv.Close()
		srvURL = srv.URL

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		// 3 * 6 MiB = 18 MiB > 16 MiB aggregate cap
		_, err := c.GetSubtitles(context.Background(), "1", SubtitleOptions{Lang: "all"})
		var up *UpstreamError
		if !errors.As(err, &up) || !strings.Contains(err.Error(), "safety limit") {
			t.Fatalf("expected aggregate VTT safety limit error, got %T: %v", err, err)
		}
	})
}

func TestPR355Remediations(t *testing.T) {
	t.Run("Blocker 1: ListChannels paginates across multiple pages, deduplicates, and finds Radio 3 on page 2", func(t *testing.T) {
		var requestedPages []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/cadenas.json" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			p := r.URL.Query().Get("page")
			requestedPages = append(requestedPages, p)
			w.Header().Set("Content-Type", "application/json")
			switch p {
			case "", "1":
				_, _ = w.Write([]byte(`{"page":{"items":[
					{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"},
					{"id":"747","uid":"CAD_TVE","title":"TVE","permalink":"tve"}
				],"number":1,"size":2,"offset":0,"total":5,"totalPages":3,"numElements":2}}`))
			case "2":
				_, _ = w.Write([]byte(`{"page":{"items":[
					{"id":"747","uid":"CAD_TVE","title":"TVE","permalink":"tve"},
					{"id":"350","uid":"RAD_R3","title":"Radio 3","permalink":"radio3"}
				],"number":2,"size":2,"offset":2,"total":5,"totalPages":3,"numElements":2}}`))
			case "3":
				_, _ = w.Write([]byte(`{"page":{"items":[
					{"id":"417","uid":"RAD_R5","title":"Radio 5","permalink":"radio5"}
				],"number":3,"size":2,"offset":4,"total":5,"totalPages":3,"numElements":1}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.ListChannels(context.Background(), ChannelListOptions{Filter: "Radio 3"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.PagesFetched != 3 {
			t.Fatalf("PagesFetched = %d, want 3 (requested=%v)", res.PagesFetched, requestedPages)
		}
		if res.PartialCatalog {
			t.Fatalf("expected complete catalog, got PartialCatalog=true warnings=%v", res.Warnings)
		}
		if res.FetchedCount != 4 {
			t.Fatalf("FetchedCount = %d, want 4 unique channels after deduplication", res.FetchedCount)
		}
		if res.Count != 1 || len(res.Channels) != 1 || res.Channels[0].Title != "Radio 3" {
			t.Fatalf("expected to find Radio 3 on page 2, got %+v", res.Channels)
		}
		if res.Total == nil || *res.Total != 5 || res.TotalPages == nil || *res.TotalPages != 3 {
			t.Fatalf("unexpected totals: total=%v totalPages=%v", res.Total, res.TotalPages)
		}
	})

	t.Run("Blocker 1: ListChannels enforces maxCatalogPages cap with partial warning", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Query().Get("page")
			if p == "" {
				p = "1"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"page":{"items":[{"id":"%s","title":"Canal %s"}],"number":%s,"size":1,"offset":0,"total":25,"totalPages":25,"numElements":1}}`, p, p, p)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.PagesFetched != maxCatalogPages || !res.PartialCatalog {
			t.Fatalf("expected truncation at %d pages with PartialCatalog=true, got pages=%d partial=%v", maxCatalogPages, res.PagesFetched, res.PartialCatalog)
		}
		if !containsSubstr(res.Warnings, "safety cap") {
			t.Fatalf("expected safety cap warning, got %v", res.Warnings)
		}
	})

	t.Run("Blocker 1: ListChannels stops on non-advancing page.number with partial warning", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"La 1"}],"number":1,"size":1,"offset":0,"total":5,"totalPages":5,"numElements":1}}`))
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 calls before stopping on stalled page number, got %d", calls.Load())
		}
		if !res.PartialCatalog || !containsSubstr(res.Warnings, "returned page 1") {
			t.Fatalf("expected partial catalog warning on non-advancing page, got partial=%v warnings=%v", res.PartialCatalog, res.Warnings)
		}
	})

	t.Run("Blocker 1: ListChannels warns when totalPages is missing and page hits size", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"La 1"},{"id":"2","title":"La 2"}],"number":1,"size":2}}`))
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.PartialCatalog || !containsSubstr(res.Warnings, "total_pages") {
			t.Fatalf("expected partial catalog warning when totalPages missing at full page, got partial=%v warnings=%v", res.PartialCatalog, res.Warnings)
		}
	})

	t.Run("Blocker 1: ListChannels stops on duplicate-only or empty subsequent page with partial warning", func(t *testing.T) {
		dupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"La 1"}],"size":1,"total":3,"totalPages":3}}`))
		}))
		defer dupSrv.Close()

		cDup := NewClient(WithBaseURL(dupSrv.URL), WithRetryDelay(0))
		resDup, err := cDup.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resDup.PartialCatalog || !containsSubstr(resDup.Warnings, "duplicate") {
			t.Fatalf("expected duplicate-only partial warning, got partial=%v warnings=%v", resDup.PartialCatalog, resDup.Warnings)
		}

		emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`{"page":{"items":[],"number":2,"size":1,"total":3,"totalPages":3}}`))
				return
			}
			_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"La 1"}],"number":1,"size":1,"total":3,"totalPages":3}}`))
		}))
		defer emptySrv.Close()

		cEmpty := NewClient(WithBaseURL(emptySrv.URL), WithRetryDelay(0))
		resEmpty, err := cEmpty.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resEmpty.PartialCatalog || !containsSubstr(resEmpty.Warnings, "0 items") {
			t.Fatalf("expected early empty page partial warning, got partial=%v warnings=%v", resEmpty.PartialCatalog, resEmpty.Warnings)
		}
	})

	t.Run("Blocker 2: never invent total or totalPages; distinguish null/absent from explicit 0", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/cadenas.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"310","title":"La 2"}],"number":1,"total":null,"totalPages":null}}`))
			case "/api/medios.json":
				_, _ = w.Write([]byte(`{"page":{"items":[],"number":1,"total":0,"totalPages":0}}`))
			case "/api/videos.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"V1"}],"number":1,"offset":0}}`))
			case "/api/noticias.json":
				_, _ = w.Write([]byte(`{"page":{"items":[],"number":1,"offset":0,"total":0,"totalPages":0}}`))
			}
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

		ch, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil {
			t.Fatalf("ListChannels failed: %v", err)
		}
		if ch.Total != nil || ch.TotalPages != nil {
			t.Fatalf("expected nil Total and TotalPages when null/absent, got total=%v totalPages=%v", ch.Total, ch.TotalPages)
		}
		b, _ := json.Marshal(ch)
		if strings.Contains(string(b), `"total":`) || strings.Contains(string(b), `"total_pages":`) {
			t.Fatalf("absent/null totals must be omitted from JSON, got: %s", string(b))
		}

		med, err := c.ListChannels(context.Background(), ChannelListOptions{Media: true})
		if err != nil {
			t.Fatalf("ListChannels(media) failed: %v", err)
		}
		if med.Total == nil || *med.Total != 0 || med.TotalPages == nil || *med.TotalPages != 0 {
			t.Fatalf("explicit 0 totals must be preserved, got total=%v totalPages=%v", med.Total, med.TotalPages)
		}
		mb, _ := json.Marshal(med)
		if !strings.Contains(string(mb), `"total":0`) || !strings.Contains(string(mb), `"total_pages":0`) {
			t.Fatalf("explicit 0 totals must appear in JSON, got: %s", string(mb))
		}

		vid, err := c.ListVideos(context.Background(), VideoListOptions{Size: 1, Page: 1})
		if err != nil {
			t.Fatalf("ListVideos failed: %v", err)
		}
		if vid.Page.Total != nil || vid.Page.TotalPages != nil {
			t.Fatalf("expected nil Page.Total/TotalPages when omitted, got %+v", vid.Page)
		}

		news, err := c.ListNews(context.Background(), ListOptions{Size: 1, Page: 1})
		if err != nil {
			t.Fatalf("ListNews failed: %v", err)
		}
		if news.Page.Total == nil || *news.Page.Total != 0 || news.Page.TotalPages == nil || *news.Page.TotalPages != 0 {
			t.Fatalf("expected explicit 0 totals preserved on news, got %+v", news.Page)
		}
	})

	t.Run("Blocker 3: videos offset>0 surfaces upstream_remaining_total with warning, while noticias stays unshifted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/videos.json":
				if r.URL.Query().Get("offset") == "40" {
					_, _ = w.Write([]byte(`{"page":{"items":[{"id":"10","title":"V"}],"number":1,"size":20,"offset":40,"total":1026825,"totalPages":51342}}`))
					return
				}
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"V"}],"number":1,"size":20,"offset":0,"total":1026865,"totalPages":51344}}`))
			case "/api/programas/141390/videos.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"20","title":"PV"}],"number":1,"size":5,"offset":5,"total":604,"totalPages":121}}`))
			case "/api/noticias.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"30","title":"N"}],"number":1,"size":20,"offset":40,"total":526583,"totalPages":26330}}`))
			}
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

		v1, err := c.ListVideos(context.Background(), VideoListOptions{Size: 20, Page: 1})
		if err != nil {
			t.Fatalf("ListVideos p1 failed: %v", err)
		}
		if v1.Page.Total == nil || *v1.Page.Total != 1026865 || v1.Page.TotalPages == nil || *v1.Page.TotalPages != 51344 {
			t.Fatalf("expected global total on page 1, got %+v", v1.Page)
		}
		if v1.Page.UpstreamRemainingTotal != nil || len(v1.Warnings) != 0 {
			t.Fatalf("did not expect remaining-only fields or warnings on page 1, got page=%+v warnings=%v", v1.Page, v1.Warnings)
		}

		v3, err := c.ListVideos(context.Background(), VideoListOptions{Size: 20, Page: 3})
		if err != nil {
			t.Fatalf("ListVideos p3 failed: %v", err)
		}
		if v3.Page.Total != nil || v3.Page.TotalPages != nil {
			t.Fatalf("videos page 3 must NOT publish shifted remaining count as unqualified total/total_pages: %+v", v3.Page)
		}
		if v3.Page.UpstreamRemainingTotal == nil || *v3.Page.UpstreamRemainingTotal != 1026825 ||
			v3.Page.UpstreamRemainingPages == nil || *v3.Page.UpstreamRemainingPages != 51342 {
			t.Fatalf("expected upstream_remaining_total=1026825 & upstream_remaining_pages=51342, got %+v", v3.Page)
		}
		if !containsSubstr(v3.Warnings, "remaining") {
			t.Fatalf("expected remaining-items warning on videos offset>0, got %v", v3.Warnings)
		}

		pv2, err := c.ListVideos(context.Background(), VideoListOptions{Size: 5, Page: 2, ProgramID: "141390"})
		if err != nil {
			t.Fatalf("ListVideos program p2 failed: %v", err)
		}
		if pv2.Page.Total != nil || pv2.Page.UpstreamRemainingTotal == nil || *pv2.Page.UpstreamRemainingTotal != 604 {
			t.Fatalf("expected remaining-only total on program videos offset>0, got %+v", pv2.Page)
		}

		n3, err := c.ListNews(context.Background(), ListOptions{Size: 20, Page: 3})
		if err != nil {
			t.Fatalf("ListNews p3 failed: %v", err)
		}
		if n3.Page.Total == nil || *n3.Page.Total != 526583 || n3.Page.TotalPages == nil || *n3.Page.TotalPages != 26330 {
			t.Fatalf("expected unshifted global total on noticias page 3, got %+v", n3.Page)
		}
		if n3.Page.UpstreamRemainingTotal != nil || len(n3.Warnings) != 0 {
			t.Fatalf("noticias page 3 should not emit remaining-total shift warning, got page=%+v warnings=%v", n3.Page, n3.Warnings)
		}
	})

	t.Run("Optional 1: validate returned offset and unexpected page.number in videos and noticias", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/videos.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"1","title":"V"}],"number":1,"size":2,"offset":0,"total":100,"totalPages":50}}`))
			case "/api/noticias.json":
				_, _ = w.Write([]byte(`{"page":{"items":[{"id":"2","title":"N"}],"number":9,"size":2,"offset":2,"total":100,"totalPages":50}}`))
			}
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

		v, err := c.ListVideos(context.Background(), VideoListOptions{Size: 2, Page: 3})
		if err != nil {
			t.Fatalf("ListVideos failed: %v", err)
		}
		if v.Page.Offset != 0 || !containsSubstr(v.Warnings, "offset 4") {
			t.Fatalf("expected clamped offset=0 and mismatch warning, got page=%+v warnings=%v", v.Page, v.Warnings)
		}

		n, err := c.ListNews(context.Background(), ListOptions{Size: 2, Page: 3})
		if err != nil {
			t.Fatalf("ListNews failed: %v", err)
		}
		if n.Page.Offset != 2 || !containsSubstr(n.Warnings, "offset 4") || !containsSubstr(n.Warnings, "page number 9") {
			t.Fatalf("expected offset=2 and offset+number warnings on news, got page=%+v warnings=%v", n.Page, n.Warnings)
		}
	})

	t.Run("Optional 2: subtitle fallback warning and empty-cue VTT warning", func(t *testing.T) {
		var srvURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/videos/100/subtitulos":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"page":{"items":[{"src":"%s/resources/vtt/en.vtt","lang":"en"},{"src":"%s/resources/vtt/gl.vtt","lang":"gl"}]}}`, srvURL, srvURL)
			case "/api/videos/101/subtitulos":
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"page":{"items":[{"src":"%s/resources/vtt/empty.vtt","lang":"es"}]}}`, srvURL)
			case "/resources/vtt/en.vtt":
				w.Header().Set("Content-Type", "text/vtt")
				_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n"))
			case "/resources/vtt/empty.vtt":
				w.Header().Set("Content-Type", "text/vtt")
				_, _ = w.Write([]byte("WEBVTT\n\nNOTE empty subtitles\n"))
			}
		}))
		defer srv.Close()
		srvURL = srv.URL

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

		fb, err := c.GetSubtitles(context.Background(), "100", SubtitleOptions{})
		if err != nil {
			t.Fatalf("GetSubtitles fallback failed: %v", err)
		}
		if len(fb.Tracks) != 1 || fb.Tracks[0].Lang != "en" {
			t.Fatalf("expected fallback to en track, got %+v", fb.Tracks)
		}
		if !containsSubstr(fb.Warnings, "es") || !containsSubstr(fb.Warnings, "en") {
			t.Fatalf("expected explicit fallback warning mentioning es and en, got %v", fb.Warnings)
		}

		emptyRes, err := c.GetSubtitles(context.Background(), "101", SubtitleOptions{Lang: "es"})
		if err != nil {
			t.Fatalf("GetSubtitles empty VTT failed: %v", err)
		}
		if len(emptyRes.Tracks) != 1 || emptyRes.Tracks[0].CueCount != 0 || emptyRes.Tracks[0].Text != "" {
			t.Fatalf("unexpected empty VTT track: %+v", emptyRes.Tracks)
		}
		if !containsSubstr(emptyRes.Warnings, "0 cues") {
			t.Fatalf("expected explicit 0-cue warning, got %v", emptyRes.Warnings)
		}
	})
}

func containsSubstr(list []string, needle string) bool {
	for _, s := range list {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func formatOptInt(p *int) string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%d", *p)
}

func TestLivePaginationAndCatalog(t *testing.T) {
	if os.Getenv("RTVE_LIVE") != "1" {
		t.Skip("set RTVE_LIVE=1 to run live tests against www.rtve.es")
	}
	c := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Verify videos.json offset-subtracted totals vs page 1 global total.
	v1, err := c.ListVideos(ctx, VideoListOptions{Size: 5, Page: 1})
	if err != nil || len(v1.Videos) == 0 {
		t.Fatalf("ListVideos page 1 live failed: %v", err)
	}
	if v1.Page.Total == nil || v1.Page.UpstreamRemainingTotal != nil {
		t.Fatalf("expected global Page.Total on page 1, got %+v", v1.Page)
	}
	v3, err := c.ListVideos(ctx, VideoListOptions{Size: 5, Page: 3})
	if err != nil || len(v3.Videos) == 0 {
		t.Fatalf("ListVideos page 3 live failed: %v", err)
	}
	if v3.Page.Offset != 10 || v3.Page.Total != nil || v3.Page.UpstreamRemainingTotal == nil || !containsSubstr(v3.Warnings, "remaining") {
		t.Fatalf("expected remaining-only total + warning on videos page 3, got page=%+v warnings=%v", v3.Page, v3.Warnings)
	}
	t.Logf("live videos p1.total=%s p3.offset=%d p3.remaining=%s", formatOptInt(v1.Page.Total), v3.Page.Offset, formatOptInt(v3.Page.UpstreamRemainingTotal))

	// Verify noticias.json keeps unshifted global total across offsets.
	n1, err := c.ListNews(ctx, ListOptions{Size: 5, Page: 1})
	if err != nil || len(n1.Articles) == 0 {
		t.Fatalf("ListNews page 1 live failed: %v", err)
	}
	n3, err := c.ListNews(ctx, ListOptions{Size: 5, Page: 3})
	if err != nil || len(n3.Articles) == 0 {
		t.Fatalf("ListNews page 3 live failed: %v", err)
	}
	if n3.Page.Offset != 10 || n3.Page.Total == nil || n3.Page.UpstreamRemainingTotal != nil {
		t.Fatalf("expected unshifted global Page.Total on noticias page 3, got %+v", n3.Page)
	}
	t.Logf("live noticias p1.total=%s p3.offset=%d p3.total=%s", formatOptInt(n1.Page.Total), n3.Page.Offset, formatOptInt(n3.Page.Total))

	// Verify channels & media catalogs fetch cleanly without partial truncation.
	ch, err := c.ListChannels(ctx, ChannelListOptions{})
	if err != nil || len(ch.Channels) == 0 || ch.PartialCatalog {
		t.Fatalf("ListChannels live failed or partial: res=%+v err=%v", ch, err)
	}
	med, err := c.ListChannels(ctx, ChannelListOptions{Media: true})
	if err != nil || len(med.Channels) == 0 || med.PartialCatalog {
		t.Fatalf("ListChannels(media) live failed or partial: res=%+v err=%v", med, err)
	}
	t.Logf("live catalogs: channels=%d (pages=%d, total=%s) media=%d (pages=%d, total=%s)",
		ch.FetchedCount, ch.PagesFetched, formatOptInt(ch.Total),
		med.FetchedCount, med.PagesFetched, formatOptInt(med.Total))
}

func TestClientLive(t *testing.T) {
	if os.Getenv("RTVE_LIVE") != "1" {
		t.Skip("set RTVE_LIVE=1 to run live tests against www.rtve.es")
	}
	c := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	videos, err := c.ListVideos(ctx, VideoListOptions{Size: 3, Page: 1})
	if err != nil {
		t.Fatalf("ListVideos live failed: %v", err)
	}
	if len(videos.Videos) == 0 {
		t.Fatal("expected non-empty live videos")
	}
	t.Logf("live videos: total=%s first=%s %q", formatOptInt(videos.Page.Total), videos.Videos[0].ID, videos.Videos[0].Title)

	videosP3, err := c.ListVideos(ctx, VideoListOptions{Size: 3, Page: 3})
	if err != nil {
		t.Fatalf("ListVideos page 3 live failed: %v", err)
	}
	if videosP3.Page.Total != nil || videosP3.Page.UpstreamRemainingTotal == nil {
		t.Fatalf("expected remaining-only total on live videos page 3, got %+v", videosP3.Page)
	}
	t.Logf("live videos page 3: offset=%d remaining=%s warnings=%v", videosP3.Page.Offset, formatOptInt(videosP3.Page.UpstreamRemainingTotal), videosP3.Warnings)

	vid, err := c.GetVideo(ctx, videos.Videos[0].ID)
	if err != nil {
		t.Fatalf("GetVideo live failed: %v", err)
	}
	if vid.ID != videos.Videos[0].ID {
		t.Fatalf("GetVideo ID mismatch: got %s want %s", vid.ID, videos.Videos[0].ID)
	}

	// H01 regression: verify distinct program IDs across pages 1, 2, and 3!
	p1, err := c.ListPrograms(ctx, ListOptions{Size: 2, Page: 1})
	if err != nil || len(p1.Programs) == 0 {
		t.Fatalf("ListPrograms page 1 live failed: %v", err)
	}
	p2, err := c.ListPrograms(ctx, ListOptions{Size: 2, Page: 2})
	if err != nil || len(p2.Programs) == 0 {
		t.Fatalf("ListPrograms page 2 live failed: %v", err)
	}
	p3, err := c.ListPrograms(ctx, ListOptions{Size: 2, Page: 3})
	if err != nil || len(p3.Programs) == 0 {
		t.Fatalf("ListPrograms page 3 live failed: %v", err)
	}
	if p1.Programs[0].ID == p2.Programs[0].ID || p2.Programs[0].ID == p3.Programs[0].ID || p1.Programs[0].ID == p3.Programs[0].ID {
		t.Fatalf("H01 regression: programs pages did not advance: p1=%s p2=%s p3=%s",
			p1.Programs[0].ID, p2.Programs[0].ID, p3.Programs[0].ID)
	}
	t.Logf("live programs distinct pages: total=%s p1=%s p2=%s p3=%s",
		formatOptInt(p1.Page.Total), p1.Programs[0].ID, p2.Programs[0].ID, p3.Programs[0].ID)

	news, err := c.ListNews(ctx, ListOptions{Size: 3, Page: 1})
	if err != nil || len(news.Articles) == 0 {
		t.Fatalf("ListNews live failed: %v", err)
	}
	t.Logf("live news: total=%s first=%s %q", formatOptInt(news.Page.Total), news.Articles[0].ID, news.Articles[0].Title)

	ch, err := c.ListChannels(ctx, ChannelListOptions{})
	if err != nil || len(ch.Channels) == 0 {
		t.Fatalf("ListChannels live failed: %v", err)
	}
	t.Logf("live channels: count=%d pages=%d total=%s", len(ch.Channels), ch.PagesFetched, formatOptInt(ch.Total))

	med, err := c.ListChannels(ctx, ChannelListOptions{Media: true})
	if err != nil || len(med.Channels) == 0 {
		t.Fatalf("ListChannels(media) live failed: %v", err)
	}
	t.Logf("live media: count=%d pages=%d total=%s", len(med.Channels), med.PagesFetched, formatOptInt(med.Total))

	sub, err := c.GetSubtitles(ctx, "17364801", SubtitleOptions{Lang: "es"})
	if err != nil {
		t.Fatalf("GetSubtitles live failed: %v", err)
	}
	if len(sub.Tracks) != 1 || len(sub.Tracks[0].Cues) == 0 || sub.Tracks[0].Text == "" {
		t.Fatalf("expected non-empty live Spanish VTT cues, got %+v", sub)
	}
	t.Logf("live subtitles 17364801: available=%v es_cues=%d", sub.AvailableLanguages, len(sub.Tracks[0].Cues))
}
