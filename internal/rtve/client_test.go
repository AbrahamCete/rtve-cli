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
		if ch.Count != 1 || ch.FetchedCount != 2 || ch.Total != 142 || ch.FilterScope != "fetched_catalog" || len(ch.Warnings) == 0 {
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
	t.Logf("live videos: total=%d first=%s %q", videos.Page.Total, videos.Videos[0].ID, videos.Videos[0].Title)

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
	t.Logf("live programs distinct pages: total=%d p1=%s p2=%s p3=%s",
		p1.Page.Total, p1.Programs[0].ID, p2.Programs[0].ID, p3.Programs[0].ID)

	news, err := c.ListNews(ctx, ListOptions{Size: 3, Page: 1})
	if err != nil || len(news.Articles) == 0 {
		t.Fatalf("ListNews live failed: %v", err)
	}
	t.Logf("live news: total=%d first=%s %q", news.Page.Total, news.Articles[0].ID, news.Articles[0].Title)

	ch, err := c.ListChannels(ctx, ChannelListOptions{})
	if err != nil || len(ch.Channels) == 0 {
		t.Fatalf("ListChannels live failed: %v", err)
	}
	t.Logf("live channels: count=%d total=%d", len(ch.Channels), ch.Total)

	med, err := c.ListChannels(ctx, ChannelListOptions{Media: true})
	if err != nil || len(med.Channels) == 0 {
		t.Fatalf("ListChannels(media) live failed: %v", err)
	}
	t.Logf("live media: count=%d total=%d", len(med.Channels), med.Total)

	sub, err := c.GetSubtitles(ctx, "17364801", SubtitleOptions{Lang: "es"})
	if err != nil {
		t.Fatalf("GetSubtitles live failed: %v", err)
	}
	if len(sub.Tracks) != 1 || len(sub.Tracks[0].Cues) == 0 || sub.Tracks[0].Text == "" {
		t.Fatalf("expected non-empty live Spanish VTT cues, got %+v", sub)
	}
	t.Logf("live subtitles 17364801: available=%v es_cues=%d", sub.AvailableLanguages, len(sub.Tracks[0].Cues))
}
