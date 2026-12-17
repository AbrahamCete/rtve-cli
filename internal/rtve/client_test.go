package rtve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
		{name: "localhost uppercase", raw: "http://LOCALHOST:9000", want: "http://LOCALHOST:9000"},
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

func TestValidateSubtitleURL_SSRFGuard(t *testing.T) {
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
			name: "valid relative vtt path",
			base: "http://127.0.0.1:18080",
			src:  "/resources/vtt/1/2/test.vtt",
			want: "http://127.0.0.1:18080/resources/vtt/1/2/test.vtt",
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
					t.Fatalf("expected SSRF error for %q, got %q", tt.src, got)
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
				"cue-1\r\n00:00:00.000 --> 00:00:02.311 line:71%\r\n\"Una casa es el lugar\r\ndonde uno es esperado\",\r\n\r\n" +
				"00:03.795 --> 00:04.820\r\n<v Speaker><i>pero &amp; sin hogar</i></v>\r\n",
			wantCueCount:   2,
			wantFirstText:  "\"Una casa es el lugar donde uno es esperado\",",
			wantFirstStart: 0,
			wantTranscript: "\"Una casa es el lugar donde uno es esperado\",\npero & sin hogar",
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
			name:           "valid header no cues",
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
			name:    "invalid signature prefix",
			input:   "WEBVTTX\n\n00:00:00.000 --> 00:00:01.000\nhi\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cues, transcript, err := ParseWebVTT([]byte(tt.input))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %d cues", len(cues))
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

func TestParseExactJSONInt64(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{name: "zero", in: "0", want: 0},
		{name: "positive", in: "42", want: 42},
		{name: "negative", in: "-7", want: -7},
		{name: "exponent integer", in: "2e2", want: 200},
		{name: "decimal zero", in: "10.0", want: 10},
		{name: "fractional", in: "10.5", wantErr: true},
		{name: "leading zero", in: "01", wantErr: true},
		{name: "huge exponent", in: "1e50", wantErr: true},
		{name: "too long", in: strings.Repeat("9", 65), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseExactJSONInt64([]byte(tt.in))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %d", tt.in, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got (%d, %v), want (%d, nil)", got, err, tt.want)
			}
		})
	}
}

func TestNormalizeDateMadrid(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantRFC string
	}{
		{name: "winter CET", raw: "17-12-2026 16:52:05", wantRFC: "2026-12-17T16:52:05+01:00"},
		{name: "summer CEST", raw: "15-07-2026 12:30:00", wantRFC: "2026-07-15T12:30:00+02:00"},
		{name: "empty", raw: "", wantRFC: ""},
		{name: "unparseable", raw: "not-a-date", wantRFC: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseMadridDate(tt.raw)
			if got != tt.wantRFC {
				t.Fatalf("got %q, want %q", got, tt.wantRFC)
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
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","uid":"SHO_LAHSER2","name":"La historia","title":"La historia","description":"Serie histórica","htmlUrl":"https://www.rtve.es/play/videos/la-historia/","language":"es","channel":{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"},"pubState":{"code":"ENPUB","description":"En publicación"}}
			],"number":1,"size":10,"offset":0,"total":4672,"totalPages":468,"numElements":1}}`))
		case "/api/programas/1032696.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"1032696","uid":"SHO_LAHSER2","name":"La historia","title":"La historia","description":"Serie histórica","htmlUrl":"https://www.rtve.es/play/videos/la-historia/","language":"es","channel":{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2"}}
			],"number":1,"size":1,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/noticias.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"16112592","title":"Noticia de economía","summary":"<p>Resumen &ntilde;</p>","text":"<p>Cuerpo</p>","htmlUrl":"https://www.rtve.es/noticias/16112592.shtml","publicationDate":"17-12-2026 10:00:00","mainCategory":"Economía","language":"es","sign":{"firma":"Redacción RTVE"}}
			],"number":1,"size":10,"offset":0,"total":500,"totalPages":50,"numElements":1}}`))
		case "/api/cadenas.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"310","uid":"CTV_LA2","title":"La 2","permalink":"la2","htmlUrl":"https://www.rtve.es/alacarta/tve/la2/","medioRef":"https://api.rtve.es/api/medios/850"}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
		case "/api/medios.json":
			_, _ = w.Write([]byte(`{"page":{"items":[
				{"id":"850","uid":"MED_TVE","title":"TVE","permalink":"tve","htmlUrl":"https://www.rtve.es/television/"}
			],"number":1,"size":20,"offset":0,"total":1,"totalPages":1,"numElements":1}}`))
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
		if !res.Page.FilteredClientSide || res.Page.FetchedOnPage != 2 || res.Page.Returned != 1 {
			t.Fatalf("unexpected page meta: %+v", res.Page)
		}
		if res.Videos[0].PublicationDate != "2026-12-17T15:00:00+01:00" {
			t.Fatalf("unexpected RFC3339 date: %q", res.Videos[0].PublicationDate)
		}
		if res.Videos[0].Description != "Palabra & debate." {
			t.Fatalf("unexpected description: %q", res.Videos[0].Description)
		}
		if res.Videos[0].DurationSeconds != 95 {
			t.Fatalf("unexpected duration_seconds: %d", res.Videos[0].DurationSeconds)
		}
	})

	t.Run("list videos by program", func(t *testing.T) {
		res, err := c.ListVideos(context.Background(), VideoListOptions{Size: 5, Page: 1, ProgramID: "141390"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if seenPath != "/api/programas/141390/videos.json" {
			t.Fatalf("unexpected path: %s", seenPath)
		}
		if len(res.Videos) != 1 || res.Videos[0].Program == nil || res.Videos[0].Program.ID != "141390" {
			t.Fatalf("unexpected program videos: %+v", res.Videos)
		}
	})

	t.Run("get video found and 404", func(t *testing.T) {
		v, err := c.GetVideo(context.Background(), "17364801")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if v.Description != `Detalle "real"` {
			t.Fatalf("got description %q", v.Description)
		}
		_, err = c.GetVideo(context.Background(), "999999")
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("subtitles default es, all, missing lang, empty, and ssrf guard", func(t *testing.T) {
		sub, err := c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sub.Tracks) != 1 || sub.Tracks[0].Lang != "es" || sub.Tracks[0].Text != "Hola mundo" {
			t.Fatalf("unexpected default subtitles: %+v", sub)
		}
		if len(sub.AvailableLanguages) != 2 {
			t.Fatalf("expected 2 available languages, got %+v", sub.AvailableLanguages)
		}

		subAll, err := c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{Lang: "all", TextOnly: true})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(subAll.Tracks) != 2 || len(subAll.Tracks[0].Cues) != 0 || subAll.Tracks[1].Text != "Hello world" {
			t.Fatalf("unexpected all text-only subtitles: %+v", subAll)
		}

		_, err = c.GetSubtitles(context.Background(), "17364801", SubtitleOptions{Lang: "fr"})
		var nf *NotFoundError
		if !errors.As(err, &nf) || !strings.Contains(err.Error(), "es") {
			t.Fatalf("expected NotFoundError mentioning available langs, got %v", err)
		}

		_, err = c.GetSubtitles(context.Background(), "17363941", SubtitleOptions{})
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError for empty subtitle tracks, got %v", err)
		}

		_, err = c.GetSubtitles(context.Background(), "777777", SubtitleOptions{})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) {
			t.Fatalf("expected UpstreamError for SSRF cross-origin src, got %T: %v", err, err)
		}
	})

	t.Run("programs, news, channels, media", func(t *testing.T) {
		progs, err := c.ListPrograms(context.Background(), ListOptions{Size: 10, Page: 1, Filter: "historia"})
		if err != nil || len(progs.Programs) != 1 || progs.Programs[0].Channel == nil || progs.Programs[0].Channel.Title != "La 2" {
			t.Fatalf("unexpected programs: %+v, err=%v", progs, err)
		}
		prog, err := c.GetProgram(context.Background(), "1032696")
		if err != nil || prog.ID != "1032696" {
			t.Fatalf("unexpected program detail: %+v, err=%v", prog, err)
		}
		news, err := c.ListNews(context.Background(), ListOptions{Size: 10, Page: 1, Filter: "economia"})
		if err != nil || len(news.Articles) != 1 || news.Articles[0].Summary != "Resumen ñ" || news.Articles[0].Author != "Redacción RTVE" {
			t.Fatalf("unexpected news: %+v, err=%v", news, err)
		}
		ch, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil || len(ch.Channels) != 1 || ch.Kind != "channels" || ch.Channels[0].Title != "La 2" {
			t.Fatalf("unexpected channels: %+v, err=%v", ch, err)
		}
		med, err := c.ListChannels(context.Background(), ChannelListOptions{Media: true})
		if err != nil || len(med.Channels) != 1 || med.Kind != "media" || med.Channels[0].Title != "TVE" {
			t.Fatalf("unexpected media: %+v, err=%v", med, err)
		}
	})
}

func TestClientHardening(t *testing.T) {
	t.Run("429 classified at headers without retry", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.ListChannels(context.Background(), ChannelListOptions{})
		var up *UpstreamError
		if !errors.As(err, &up) || !up.Blocked || up.StatusCode != 429 || up.RetryAfter != "60" {
			t.Fatalf("unexpected error: %#v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call (no retry on 429), got %d", calls.Load())
		}
	})

	t.Run("500 retries once and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":{"items":[],"number":1,"size":20,"offset":0,"total":0,"totalPages":1,"numElements":0}}`))
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err != nil || len(res.Channels) != 0 {
			t.Fatalf("expected success on retry, got %+v, err=%v", res, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 calls, got %d", calls.Load())
		}
	})

	t.Run("cross-origin redirect blocked without retry or leak", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Redirect(w, r, "https://secret-evil.internal/steal", http.StatusFound)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.ListChannels(context.Background(), ChannelListOptions{})
		if err == nil {
			t.Fatal("expected redirect block error")
		}
		if strings.Contains(err.Error(), "secret-evil.internal") {
			t.Fatalf("redirect URL leaked in error: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected non-retryable redirect block (1 call), got %d", calls.Load())
		}
	})

	t.Run("invalid utf8 rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte{0xff, 0xfe, '{', '}'})
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.ListChannels(context.Background(), ChannelListOptions{})
		var up *UpstreamError
		if !errors.As(err, &up) || !strings.Contains(err.Error(), "UTF-8") {
			t.Fatalf("expected UTF-8 UpstreamError, got %v", err)
		}
	})

	t.Run("pre-IO ID validation prevents path traversal", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		for _, bad := range []string{"", "   ", "../cadenas", "123?foo=bar", "abc", "123/456"} {
			if _, err := c.GetVideo(context.Background(), bad); err == nil {
				t.Fatalf("expected validation error for ID %q", bad)
			}
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls for invalid IDs, got %d", calls.Load())
		}
	})
}

func TestClientLive(t *testing.T) {
	if os.Getenv("RTVE_LIVE") != "1" {
		t.Skip("set RTVE_LIVE=1 to run live tests against www.rtve.es")
	}
	c := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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

	progs, err := c.ListPrograms(ctx, ListOptions{Size: 3, Page: 1})
	if err != nil || len(progs.Programs) == 0 {
		t.Fatalf("ListPrograms live failed: %v", err)
	}
	t.Logf("live programs: total=%d first=%s %q", progs.Page.Total, progs.Programs[0].ID, progs.Programs[0].Title)

	news, err := c.ListNews(ctx, ListOptions{Size: 3, Page: 1})
	if err != nil || len(news.Articles) == 0 {
		t.Fatalf("ListNews live failed: %v", err)
	}
	t.Logf("live news: total=%d first=%s %q", news.Page.Total, news.Articles[0].ID, news.Articles[0].Title)

	ch, err := c.ListChannels(ctx, ChannelListOptions{})
	if err != nil || len(ch.Channels) == 0 {
		t.Fatalf("ListChannels live failed: %v", err)
	}
	t.Logf("live channels: count=%d", len(ch.Channels))

	med, err := c.ListChannels(ctx, ChannelListOptions{Media: true})
	if err != nil || len(med.Channels) == 0 {
		t.Fatalf("ListChannels(media) live failed: %v", err)
	}
	t.Logf("live media: count=%d", len(med.Channels))

	sub, err := c.GetSubtitles(ctx, "17364801", SubtitleOptions{Lang: "es"})
	if err != nil {
		t.Fatalf("GetSubtitles live failed: %v", err)
	}
	if len(sub.Tracks) != 1 || len(sub.Tracks[0].Cues) == 0 || sub.Tracks[0].Text == "" {
		t.Fatalf("expected non-empty live Spanish VTT cues, got %+v", sub)
	}
	t.Logf("live subtitles 17364801: available=%v es_cues=%d", sub.AvailableLanguages, len(sub.Tracks[0].Cues))
}
