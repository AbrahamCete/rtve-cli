package rtve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is the public RTVE REST API origin.
	DefaultBaseURL = "https://www.rtve.es"

	defaultHTTPTimeout = 25 * time.Second
	defaultRetryDelay  = 400 * time.Millisecond
	maxRetryAfterSecs  = 5
	maxRetryAfterDelay = time.Duration(maxRetryAfterSecs) * time.Second
	maxRedirects       = 4
	maxJSONBytes       = 16 << 20 // 16 MiB decompressed JSON safety cap
	maxVTTBytes        = 8 << 20  // 8 MiB decompressed WebVTT safety cap
	userAgent          = "rtve-cli/0.1 (+https://github.com/AbrahamCete/rtve-cli)"
)

type nonRetryableError struct {
	err error
}

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream origin (loopback-only when coming from env).
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// WithHTTPClient injects a custom *http.Client (tests/custom transport).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the transient retry backoff (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the current clock for deterministic tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// ValidateLoopbackBaseURL strictly validates an RTVE_BASE_URL override for local testing only.
// Rejects non-loopback hosts, Unicode lookalikes, unbracketed IPv6 authorities,
// userinfo, queries, ForceQuery, fragments, and empty ports.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "RTVE_BASE_URL is not a valid URL"}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", &ValidationError{Message: "RTVE_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not include a fragment"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "RTVE_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "RTVE_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "RTVE_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "RTVE_BASE_URL has an invalid port"}
		}
	}
	if !isLoopbackHost(host) {
		return "", &ValidationError{Message: "RTVE_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	if strings.Contains(host, "%") {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Client is a hardened read-only HTTP client for RTVE's public REST API.
type Client struct {
	baseURL    string
	httpClient *http.Client
	retryDelay time.Duration
	nowFunc    func() time.Time
}

// NewClient constructs a hardened read-only RTVE client.
// Request timeouts follow the caller's context deadline (falling back to 25s when unset).
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: makeRedirectChecker(c.baseURL),
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = makeRedirectChecker(c.baseURL)
		c.httpClient = &cloned
	}
	return c
}

func canonicalPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if equalFoldASCII(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// makeRedirectChecker enforces strict 3-tuple RFC 6454 origin parity (scheme, host, port).
func makeRedirectChecker(baseRaw string) func(req *http.Request, via []*http.Request) error {
	baseU, _ := url.Parse(baseRaw)
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream exceeded redirect limit"}}
		}
		orig := baseU
		if orig == nil && len(via) > 0 {
			orig = via[0].URL
		}
		if orig == nil || req.URL == nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified"}}
		}
		if !equalFoldASCII(orig.Scheme, req.URL.Scheme) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-scheme redirect (blocked)"}}
		}
		if !equalFoldASCII(orig.Hostname(), req.URL.Hostname()) || canonicalPort(orig) != canonicalPort(req.URL) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-origin redirect (blocked)"}}
		}
		if req.URL.User != nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained credentials (blocked)"}}
		}
		return nil
	}
}

func buildPaginationQuery(page, size int) (string, int) {
	offset := (page - 1) * size
	q := url.Values{}
	q.Set("size", strconv.Itoa(size))
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	return q.Encode(), offset
}

// ListVideos returns a paginated page of RTVE videos (all videos or one program's videos).
func (c *Client) ListVideos(ctx context.Context, opts VideoListOptions) (*VideoListResult, error) {
	norm, err := ValidateVideoListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, offset := buildPaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/videos.json?" + qs
	route := "videos_list"
	map404 := false
	if norm.ProgramID != "" {
		endpoint = fmt.Sprintf("%s/api/programas/%s/videos.json?%s", c.baseURL, norm.ProgramID, qs)
		route = "program_videos_" + norm.ProgramID
		map404 = true
	}

	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, map404)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawVideo]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned invalid JSON schema", route)}
	}

	videos := make([]Video, 0, len(env.Page.Items))
	for _, item := range env.Page.Items {
		v := normalizeVideo(item)
		var progTitle string
		if v.Program != nil {
			progTitle = v.Program.Title
		}
		if matchesFilter(norm.Filter, v.Title, v.LongTitle, v.Description, progTitle, v.ID) {
			videos = append(videos, v)
		}
	}

	pi := PageInfo{
		Page:          norm.Page,
		Size:          norm.Size,
		Offset:        offset,
		Total:         env.Page.Total,
		TotalPages:    env.Page.TotalPages,
		FetchedOnPage: len(env.Page.Items),
		Returned:      len(videos),
	}
	var warnings []string
	if norm.Filter != "" {
		pi.FilteredClientSide = true
		pi.FilterQuery = norm.Filter
		pi.FilterScope = "fetched_page"
		warnings = append(warnings, clientFilterNote)
	}

	return &VideoListResult{
		ProgramID: norm.ProgramID,
		Page:      pi,
		Videos:    videos,
		Warnings:  warnings,
		Source:    sourceRTVE,
	}, nil
}

// GetVideo fetches detailed metadata for one RTVE video by numeric ID.
func (c *Client) GetVideo(ctx context.Context, id string) (*Video, error) {
	validID, err := ValidateID(id, "video id")
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/api/videos/%s.json", c.baseURL, validID)
	body, err := c.getPayload(ctx, endpoint, "video_"+validID, "application/json", maxJSONBytes, true, true)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawVideo]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE video %s returned invalid JSON schema", validID)}
	}
	if len(env.Page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("video %s not found on RTVE", validID)}
	}
	v := normalizeVideo(env.Page.Items[0])
	return &v, nil
}

// GetSubtitles fetches available subtitle tracks for one RTVE video and parses the selected WebVTT file(s).
func (c *Client) GetSubtitles(ctx context.Context, videoID string, opts SubtitleOptions) (*SubtitlesResult, error) {
	validID, err := ValidateID(videoID, "video_id")
	if err != nil {
		return nil, err
	}
	reqLang, err := ValidateLang(opts.Lang)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/api/videos/%s/subtitulos", c.baseURL, validID)
	body, err := c.getPayload(ctx, endpoint, "subtitles_"+validID, "application/json", maxJSONBytes, true, true)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawSubtitleItem]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE subtitles for video %s returned invalid JSON schema", validID)}
	}
	if len(env.Page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("video %s has no subtitle tracks available on RTVE", validID)}
	}

	avail := make([]string, 0, len(env.Page.Items))
	seenLang := make(map[string]bool, len(env.Page.Items))
	for _, it := range env.Page.Items {
		l := strings.ToLower(strings.TrimSpace(it.Lang))
		if l != "" && !seenLang[l] {
			seenLang[l] = true
			avail = append(avail, l)
		}
	}

	selected := selectSubtitleItems(env.Page.Items, reqLang)
	if len(selected) == 0 {
		return nil, &NotFoundError{
			Message: fmt.Sprintf("subtitle language %q not available for video %s (available: %s)", reqLang, validID, strings.Join(avail, ", ")),
		}
	}

	var warnings []string
	if len(selected) > maxVTTTracks {
		selected = selected[:maxVTTTracks]
		warnings = append(warnings, fmt.Sprintf("truncated subtitle track download to %d tracks", maxVTTTracks))
	}

	// Validate all selected VTT URLs strictly against same-origin + /resources/vtt/*.vtt BEFORE any VTT HTTP I/O.
	resolvedURLs := make([]string, len(selected))
	for i, it := range selected {
		safeURL, err := ValidateSubtitleURL(c.baseURL, it.Src)
		if err != nil {
			return nil, err
		}
		resolvedURLs[i] = safeURL
	}

	tracks := make([]SubtitleTrack, 0, len(selected))
	for i, it := range selected {
		lang := strings.ToLower(strings.TrimSpace(it.Lang))
		vttBody, err := c.getPayload(ctx, resolvedURLs[i], fmt.Sprintf("vtt_%s_%s", validID, lang), "text/vtt, text/plain;q=0.9", maxVTTBytes, false, true)
		if err != nil {
			return nil, err
		}
		cues, transcript, err := ParseWebVTT(vttBody)
		if err != nil {
			return nil, err
		}
		tr := SubtitleTrack{
			Lang:     lang,
			Src:      resolvedURLs[i],
			CueCount: len(cues),
			Text:     transcript,
		}
		if !opts.TextOnly {
			tr.Cues = cues
		}
		tracks = append(tracks, tr)
	}

	return &SubtitlesResult{
		VideoID:            validID,
		RequestedLang:      reqLang,
		AvailableLanguages: avail,
		TrackCount:         len(tracks),
		Tracks:             tracks,
		Warnings:           warnings,
		Source:             sourceRTVE,
	}, nil
}

func selectSubtitleItems(items []rawSubtitleItem, reqLang string) []rawSubtitleItem {
	if reqLang == "all" {
		return items
	}
	if reqLang == "" {
		// Default to Spanish ("es") when present; otherwise pick the first available track.
		for _, it := range items {
			if equalFoldASCII(strings.TrimSpace(it.Lang), "es") {
				return []rawSubtitleItem{it}
			}
		}
		return items[:1]
	}
	for _, it := range items {
		if equalFoldASCII(strings.TrimSpace(it.Lang), reqLang) {
			return []rawSubtitleItem{it}
		}
	}
	return nil
}

// ListPrograms returns a paginated page of RTVE programs.
func (c *Client) ListPrograms(ctx context.Context, opts ListOptions) (*ProgramListResult, error) {
	norm, err := ValidateListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, offset := buildPaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/programas.json?" + qs
	body, err := c.getPayload(ctx, endpoint, "programs_list", "application/json", maxJSONBytes, true, false)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawProgram]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: "RTVE programs list returned invalid JSON schema"}
	}

	programs := make([]Program, 0, len(env.Page.Items))
	for _, item := range env.Page.Items {
		p := normalizeProgram(item)
		var chTitle string
		if p.Channel != nil {
			chTitle = p.Channel.Title
		}
		if matchesFilter(norm.Filter, p.Title, p.Name, p.LongTitle, p.Description, chTitle, p.ID) {
			programs = append(programs, p)
		}
	}

	pi := PageInfo{
		Page:          norm.Page,
		Size:          norm.Size,
		Offset:        offset,
		Total:         env.Page.Total,
		TotalPages:    env.Page.TotalPages,
		FetchedOnPage: len(env.Page.Items),
		Returned:      len(programs),
	}
	var warnings []string
	if norm.Filter != "" {
		pi.FilteredClientSide = true
		pi.FilterQuery = norm.Filter
		pi.FilterScope = "fetched_page"
		warnings = append(warnings, clientFilterNote)
	}

	return &ProgramListResult{
		Page:     pi,
		Programs: programs,
		Warnings: warnings,
		Source:   sourceRTVE,
	}, nil
}

// GetProgram fetches detailed metadata for one RTVE program by numeric ID.
func (c *Client) GetProgram(ctx context.Context, id string) (*Program, error) {
	validID, err := ValidateID(id, "program id")
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/api/programas/%s.json", c.baseURL, validID)
	body, err := c.getPayload(ctx, endpoint, "program_"+validID, "application/json", maxJSONBytes, true, true)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawProgram]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE program %s returned invalid JSON schema", validID)}
	}
	if len(env.Page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("program %s not found on RTVE", validID)}
	}
	p := normalizeProgram(env.Page.Items[0])
	return &p, nil
}

// ListNews returns a paginated page of RTVE news articles.
func (c *Client) ListNews(ctx context.Context, opts ListOptions) (*NewsListResult, error) {
	norm, err := ValidateListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, offset := buildPaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/noticias.json?" + qs
	body, err := c.getPayload(ctx, endpoint, "news_list", "application/json", maxJSONBytes, true, false)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawNews]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: "RTVE news list returned invalid JSON schema"}
	}

	articles := make([]NewsArticle, 0, len(env.Page.Items))
	for _, item := range env.Page.Items {
		n := normalizeNews(item)
		if matchesFilter(norm.Filter, n.Title, n.LongTitle, n.AnteTitle, n.Summary, n.Category, n.Author, n.ID) {
			articles = append(articles, n)
		}
	}

	pi := PageInfo{
		Page:          norm.Page,
		Size:          norm.Size,
		Offset:        offset,
		Total:         env.Page.Total,
		TotalPages:    env.Page.TotalPages,
		FetchedOnPage: len(env.Page.Items),
		Returned:      len(articles),
	}
	var warnings []string
	if norm.Filter != "" {
		pi.FilteredClientSide = true
		pi.FilterQuery = norm.Filter
		pi.FilterScope = "fetched_page"
		warnings = append(warnings, clientFilterNote)
	}

	return &NewsListResult{
		Page:     pi,
		Articles: articles,
		Warnings: warnings,
		Source:   sourceRTVE,
	}, nil
}

// ListChannels returns RTVE broadcast channels (cadenas.json) or media groups (medios.json).
func (c *Client) ListChannels(ctx context.Context, opts ChannelListOptions) (*ChannelListResult, error) {
	norm, err := ValidateChannelListOptions(opts)
	if err != nil {
		return nil, err
	}
	endpoint := c.baseURL + "/api/cadenas.json"
	route := "channels_list"
	kind := "channels"
	if norm.Media {
		endpoint = c.baseURL + "/api/medios.json"
		route = "media_list"
		kind = "media"
	}

	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, false)
	if err != nil {
		return nil, err
	}
	var env rawEnvelope[rawChannel]
	if err := json.Unmarshal(body, &env); err != nil || env.Page == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned invalid JSON schema", route)}
	}

	channels := make([]Channel, 0, len(env.Page.Items))
	for _, item := range env.Page.Items {
		ch := normalizeChannel(item)
		if matchesFilter(norm.Filter, ch.Title, ch.UID, ch.Permalink, ch.ID) {
			channels = append(channels, ch)
		}
	}

	return &ChannelListResult{
		Kind:               kind,
		Count:              len(channels),
		Total:              len(env.Page.Items),
		FilteredClientSide: norm.Filter != "",
		FilterQuery:        norm.Filter,
		Channels:           channels,
		Source:             sourceRTVE,
	}, nil
}

func (c *Client) getPayload(ctx context.Context, endpoint, routeLabel, accept string, maxBytes int, expectJSON, map404 bool) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHTTPTimeout)
		defer cancel()
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, retryWait, err := c.doSingleGET(ctx, endpoint, routeLabel, accept, maxBytes, expectJSON, map404)
		if err == nil {
			return body, nil
		}
		lastErr = err

		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, nr.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == 0 {
			wait := retryWait
			if wait < 0 {
				return nil, err
			}
			if wait == 0 {
				wait = c.retryDelay
			}
			if wait > 0 {
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
					return nil, err
				}
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}
	}
	return nil, lastErr
}

func (c *Client) doSingleGET(ctx context.Context, endpoint, routeLabel, accept string, maxBytes int, expectJSON, map404 bool) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("failed to build request for %s", routeLabel)}}
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, -1, nr
		}
		if isMalformedRedirectError(err) {
			return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("upstream returned malformed redirect target on %s", routeLabel)}}
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, 0, context.DeadlineExceeded
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("network error fetching %s", routeLabel)}
	}
	defer resp.Body.Close()

	// Classify 403/429 immediately at headers without reading body or retrying.
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Blocked:    true,
			RetryAfter: ra,
			Message:    fmt.Sprintf("RTVE blocked or rate-limited %s (HTTP %d)", routeLabel, resp.StatusCode),
		}}
	}

	if resp.StatusCode == http.StatusNotFound && map404 {
		return nil, -1, &nonRetryableError{err: &NotFoundError{
			Message: fmt.Sprintf("RTVE resource not found (%s)", routeLabel),
		}}
	}

	if resp.StatusCode == http.StatusServiceUnavailable {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		wait, ok := parseBoundedRetryAfter(ra, c.nowFunc())
		if !ok {
			return nil, -1, &nonRetryableError{err: &UpstreamError{
				StatusCode: resp.StatusCode,
				RetryAfter: ra,
				Message:    fmt.Sprintf("RTVE service unavailable on %s (HTTP 503)", routeLabel),
			}}
		}
		return nil, wait, &UpstreamError{
			StatusCode: resp.StatusCode,
			RetryAfter: ra,
			Message:    fmt.Sprintf("RTVE service unavailable on %s (HTTP 503)", routeLabel),
		}
	}

	if resp.StatusCode == http.StatusInternalServerError || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout {
		return nil, 0, &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("RTVE upstream server error on %s (HTTP %d)", routeLabel, resp.StatusCode),
		}
	}

	if resp.StatusCode != http.StatusOK {
		return nil, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("RTVE returned unexpected HTTP %d on %s", resp.StatusCode, routeLabel),
		}}
	}

	limited := io.LimitReader(resp.Body, int64(maxBytes)+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		return nil, 0, &UpstreamError{Message: fmt.Sprintf("interrupted response reading %s", routeLabel)}
	}
	if len(body) > maxBytes {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("RTVE response for %s exceeded %d-byte safety limit", routeLabel, maxBytes)}}
	}
	if !utf8.Valid(body) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("RTVE response for %s contained invalid UTF-8", routeLabel)}}
	}

	if !expectJSON {
		return body, 0, nil
	}

	trimmed := trimJSONWhitespace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("RTVE response for %s was not a valid JSON object", routeLabel)}}
	}
	return trimmed, 0, nil
}

func trimJSONWhitespace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

func isMalformedRedirectError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		msg := strings.ToLower(urlErr.Err.Error())
		if strings.Contains(msg, "location") || strings.Contains(msg, "invalid url escape") || strings.Contains(msg, "missing protocol scheme") || strings.Contains(msg, "invalid port") {
			return true
		}
	}
	return false
}

// parseBoundedRetryAfter parses RFC 9110 Retry-After (unsigned delay-seconds or HTTP-date).
func parseBoundedRetryAfter(val string, now time.Time) (time.Duration, bool) {
	if val == "" {
		return 0, true
	}
	allDigits := true
	for i := 0; i < len(val); i++ {
		if val[i] < '0' || val[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		secs, err := strconv.ParseUint(val, 10, 64)
		if err != nil || secs > maxRetryAfterSecs {
			return -1, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(val); err == nil {
		d := t.Sub(now)
		if d < 0 {
			return 0, true
		}
		if d > maxRetryAfterDelay {
			return -1, false
		}
		return d, true
	}
	return -1, false
}
