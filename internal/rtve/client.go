package rtve

import (
	"bytes"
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
	maxVTTBytes        = 8 << 20  // 8 MiB per-track decompressed WebVTT cap
	maxTotalVTTBytes   = 16 << 20 // 16 MiB aggregate per-call decompressed WebVTT cap
	userAgent          = "rtve-cli/0.1 (+https://github.com/AbrahamCete/rtve-cli)"
)

type vttPolicyContextKey struct{}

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
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.Host != "" {
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = canonicalAuthority(u)
			c.baseURL = strings.TrimRight(u.String(), "/")
			if isLoopbackHost(u.Hostname()) {
				c.loopbackOnly = true
			}
			return
		}
		c.baseURL = trimmed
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
// Canonicalizes scheme and loopback host to lowercase, and rejects non-loopback hosts,
// Unicode lookalikes, unbracketed IPv6 authorities, userinfo, queries, ForceQuery, fragments,
// and empty ports.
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
	if !equalFoldASCII(u.Scheme, "http") && !equalFoldASCII(u.Scheme, "https") {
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
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = canonicalAuthority(u)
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

func makeLoopbackDialContext() func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport rejected malformed address"}}
		}
		if ip := net.ParseIP(host); ip != nil {
			if !ip.IsLoopback() {
				return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport blocked non-loopback address"}}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		if !equalFoldASCII(host, "localhost") {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport blocked non-loopback host"}}
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, &UpstreamError{Message: "loopback transport failed to resolve localhost"}
		}
		var lastErr error
		for _, ipAddr := range ips {
			if !ipAddr.IP.IsLoopback() {
				return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport blocked non-loopback DNS result"}}
			}
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, &UpstreamError{Message: "loopback transport could not connect to localhost"}
	}
}

// Client is a hardened read-only HTTP client for RTVE's public REST API.
type Client struct {
	baseURL      string
	loopbackOnly bool
	httpClient   *http.Client
	retryDelay   time.Duration
	nowFunc      func() time.Time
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
		if c.loopbackOnly {
			// H02: Ensure loopback test overrides NEVER route through environment proxies on any hop
			// and only dial loopback IP addresses.
			tr.Proxy = nil
			tr.DialContext = makeLoopbackDialContext()
		}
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

// makeRedirectChecker enforces strict 3-tuple RFC 6454 origin parity (scheme, host, port)
// and re-applies the full subtitle URL policy on every redirect hop during VTT fetches (M01).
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
		// Canonicalize redirect host casing (e.g. LoCalHoSt -> localhost) to prevent proxy/host discrepancies.
		req.URL.Scheme = strings.ToLower(req.URL.Scheme)
		req.URL.Host = canonicalAuthority(req.URL)

		if req.Context().Value(vttPolicyContextKey{}) != nil {
			// Also inspect the raw Location header of the preceding response so dot-segments or
			// percent-escapes normalized by net/http before CheckRedirect cannot slip past M01/M02.
			if req.Response != nil {
				if loc := strings.TrimSpace(req.Response.Header.Get("Location")); loc != "" {
					if _, err := ValidateSubtitleURL(baseRaw, loc); err != nil {
						return &nonRetryableError{err: &UpstreamError{Message: "upstream VTT redirect target violated subtitle URL policy (blocked)"}}
					}
				}
			}
			if _, err := ValidateSubtitleURL(baseRaw, req.URL.String()); err != nil {
				return &nonRetryableError{err: &UpstreamError{Message: "upstream VTT redirect target violated subtitle URL policy (blocked)"}}
			}
		}
		return nil
	}
}

func buildOffsetPaginationQuery(page, size int) (string, int) {
	offset := (page - 1) * size
	q := url.Values{}
	q.Set("size", strconv.Itoa(size))
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	return q.Encode(), offset
}

// buildPagePaginationQuery builds page-based query params for endpoints like programas.json
// that honor page=N&size=S and ignore offset (H01).
func buildPagePaginationQuery(page, size int) (string, int) {
	offset := (page - 1) * size
	q := url.Values{}
	q.Set("size", strconv.Itoa(size))
	q.Set("page", strconv.Itoa(page))
	return q.Encode(), offset
}

// decodeBoundedPage streams RTVE's {"page": {"items": [...], ...}} envelope, enforcing
// non-null page/items, non-negative pagination integers, non-null object rows, and strict
// item cardinality caps BEFORE allocating typed slices beyond maxItems (H03, M03).
func decodeBoundedPage[T any](body []byte, maxItems int, routeLabel string, validateItem func(*T) error) (*rawPage[T], error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed JSON", routeLabel)}
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned non-object JSON root", routeLabel)}
	}

	var pageRaw json.RawMessage
	hasPage := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed JSON", routeLabel)}
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed JSON key", routeLabel)}
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed JSON value", routeLabel)}
		}
		if key == "page" {
			pageRaw = val
			hasPage = true
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned unterminated JSON object", routeLabel)}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned unexpected trailing JSON tokens", routeLabel)}
	}

	if !hasPage {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s missing required page object", routeLabel)}
	}
	trimmedPage := trimJSONWhitespace(pageRaw)
	if len(trimmedPage) == 0 || trimmedPage[0] != '{' {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s page field must be a JSON object", routeLabel)}
	}

	pdec := json.NewDecoder(bytes.NewReader(trimmedPage))
	ptok, err := pdec.Token()
	if err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed page object", routeLabel)}
	}
	if delim, ok := ptok.(json.Delim); !ok || delim != '{' {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s page field must be a JSON object", routeLabel)}
	}

	result := &rawPage[T]{}
	hasItems := false

	for pdec.More() {
		keyTok, err := pdec.Token()
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed page key", routeLabel)}
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned non-string page key", routeLabel)}
		}

		switch key {
		case "items":
			hasItems = true
			arrTok, err := pdec.Token()
			if err != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed page.items", routeLabel)}
			}
			delim, ok := arrTok.(json.Delim)
			if !ok || delim != '[' {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s page.items must be a JSON array", routeLabel)}
			}
			items := make([]T, 0)
			for pdec.More() {
				if len(items) >= maxItems {
					return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s exceeded maximum item limit (%d)", routeLabel, maxItems)}
				}
				var elemRaw json.RawMessage
				if err := pdec.Decode(&elemRaw); err != nil {
					return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed item in page.items", routeLabel)}
				}
				et := trimJSONWhitespace(elemRaw)
				if len(et) == 0 || et[0] != '{' {
					return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s page.items entries must be JSON objects", routeLabel)}
				}
				var item T
				if err := json.Unmarshal(et, &item); err != nil {
					return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s item failed schema validation", routeLabel)}
				}
				if validateItem != nil {
					if err := validateItem(&item); err != nil {
						return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s item invalid: %s", routeLabel, err.Error())}
					}
				}
				items = append(items, item)
			}
			endTok, err := pdec.Token()
			if err != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned unterminated page.items array", routeLabel)}
			}
			if d, ok := endTok.(json.Delim); !ok || d != ']' {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned unterminated page.items array", routeLabel)}
			}
			result.Items = items

		case "number", "size", "offset", "total", "totalPages", "numElements":
			var numRaw json.RawMessage
			if err := pdec.Decode(&numRaw); err != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned invalid page.%s", routeLabel, key)}
			}
			nt := trimJSONWhitespace(numRaw)
			if bytes.Equal(nt, []byte("null")) {
				switch key {
				case "number":
					result.Number = nil
				case "size":
					result.Size = nil
				case "offset":
					result.Offset = nil
				case "total":
					result.Total = nil
				case "totalPages":
					result.TotalPages = nil
				case "numElements":
					result.NumElements = nil
				}
				continue
			}
			n, err := ParseExactJSONInt64(nt)
			if err != nil || n < 0 || n > int64(mathMaxInt) {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s page.%s must be a non-negative integer", routeLabel, key)}
			}
			v := int(n)
			switch key {
			case "number":
				result.Number = &v
			case "size":
				result.Size = &v
			case "offset":
				result.Offset = &v
			case "total":
				result.Total = &v
			case "totalPages":
				result.TotalPages = &v
			case "numElements":
				result.NumElements = &v
			}

		default:
			var discard json.RawMessage
			if err := pdec.Decode(&discard); err != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned malformed page field", routeLabel)}
			}
		}
	}
	if _, err := pdec.Token(); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s returned unterminated page object", routeLabel)}
	}
	if !hasItems {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE %s missing required page.items array", routeLabel)}
	}
	return result, nil
}

const mathMaxInt = int(^uint(0) >> 1)

func validateRawVideo(v *rawVideo) error {
	if v.ID == "" {
		return errors.New("missing video id")
	}
	return nil
}

func validateRawProgram(p *rawProgram) error {
	if p.ID == "" {
		return errors.New("missing program id")
	}
	return nil
}

func validateRawNews(n *rawNews) error {
	if n.ID == "" {
		return errors.New("missing news id")
	}
	return nil
}

func validateRawChannel(ch *rawChannel) error {
	if ch.ID == "" {
		return errors.New("missing channel id")
	}
	return nil
}

func validateRawSubtitle(s *rawSubtitleItem) error {
	if strings.TrimSpace(s.Lang) == "" {
		return errors.New("subtitle track missing lang")
	}
	if strings.TrimSpace(s.Src) == "" {
		return errors.New("subtitle track missing src")
	}
	return nil
}

func validateOffsetPageMetadata(feedLabel string, reqPage, reqOffset int, pageNumber, pageOffset *int) (int, []string) {
	reportedOffset := reqOffset
	var warnings []string
	if pageOffset != nil {
		reportedOffset = *pageOffset
		if *pageOffset != reqOffset {
			warnings = append(warnings, fmt.Sprintf("requested %s offset %d (page %d), upstream returned offset %d", feedLabel, reqOffset, reqPage, *pageOffset))
		}
	} else if reqOffset > 0 {
		warnings = append(warnings, fmt.Sprintf("requested %s offset %d (page %d), but upstream omitted page.offset", feedLabel, reqOffset, reqPage))
	}
	if pageNumber != nil && *pageNumber > 0 && *pageNumber != 1 && *pageNumber != reqPage {
		warnings = append(warnings, fmt.Sprintf("requested %s page %d (offset %d), upstream returned unexpected page number %d", feedLabel, reqPage, reqOffset, *pageNumber))
	}
	return reportedOffset, warnings
}

// ListVideos returns a paginated page of RTVE videos (all videos or one program's videos).
func (c *Client) ListVideos(ctx context.Context, opts VideoListOptions) (*VideoListResult, error) {
	norm, err := ValidateVideoListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, offset := buildOffsetPaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/videos.json?" + qs
	route := "videos_list"
	map404 := false
	if norm.ProgramID != "" {
		endpoint = fmt.Sprintf("%s/api/programas/%s/videos.json?%s", c.baseURL, norm.ProgramID, qs)
		route = "program_videos_" + norm.ProgramID
		map404 = true
	}

	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, map404, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, norm.Size, route, validateRawVideo)
	if err != nil {
		return nil, err
	}

	foldedNeedle := foldText(norm.Filter)
	videos := make([]Video, 0, len(page.Items))
	for _, item := range page.Items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v := normalizeVideo(item)
		var progTitle string
		if v.Program != nil {
			progTitle = v.Program.Title
		}
		if matchesFolded(foldedNeedle, v.Title, v.LongTitle, v.Description, progTitle, v.ID) {
			videos = append(videos, v)
		}
	}

	reportedOffset, warnings := validateOffsetPageMetadata("videos", norm.Page, offset, page.Number, page.Offset)

	pi := PageInfo{
		Page:          norm.Page,
		Size:          norm.Size,
		Offset:        reportedOffset,
		FetchedOnPage: len(page.Items),
		Returned:      len(videos),
	}
	if reportedOffset > 0 {
		pi.UpstreamRemainingTotal = page.Total
		pi.UpstreamRemainingPages = page.TotalPages
		if page.Total != nil || page.TotalPages != nil {
			warnings = append(warnings, fmt.Sprintf("RTVE videos endpoints report remaining items/pages after offset (offset=%d) rather than an unshifted global total; page.total and page.total_pages are omitted in favor of upstream_remaining_total/upstream_remaining_pages", reportedOffset))
		}
	} else {
		pi.Total = page.Total
		pi.TotalPages = page.TotalPages
	}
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
	route := "video_" + validID
	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, true, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, 1, route, validateRawVideo)
	if err != nil {
		return nil, err
	}
	if len(page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("video %s not found on RTVE", validID)}
	}
	v := normalizeVideo(page.Items[0])
	if canonicalNumericID(v.ID) != canonicalNumericID(validID) {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE video detail returned mismatched id %q for requested id %q", v.ID, validID)}
	}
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
	route := "subtitles_" + validID
	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, true, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, maxSubtitleMeta, route, validateRawSubtitle)
	if err != nil {
		return nil, err
	}
	if len(page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("video %s has no subtitle tracks available on RTVE", validID)}
	}

	avail := make([]string, 0, len(page.Items))
	seenLang := make(map[string]bool, len(page.Items))
	for _, it := range page.Items {
		l := strings.ToLower(strings.TrimSpace(it.Lang))
		if l != "" && !seenLang[l] {
			seenLang[l] = true
			avail = append(avail, l)
		}
	}

	selected, fellBack := selectSubtitleItems(page.Items, reqLang)
	if len(selected) == 0 {
		return nil, &NotFoundError{
			Message: fmt.Sprintf("subtitle language %q not available for video %s (available: %s)", reqLang, validID, strings.Join(avail, ", ")),
		}
	}

	var warnings []string
	if fellBack {
		fallbackLang := strings.ToLower(strings.TrimSpace(selected[0].Lang))
		warnings = append(warnings, fmt.Sprintf("default language 'es' not available; fell back to %q", fallbackLang))
	}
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
	remainingBudget := maxTotalVTTBytes
	for i, it := range selected {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if remainingBudget <= 0 {
			return nil, &UpstreamError{Message: fmt.Sprintf("aggregate subtitle download for video %s exceeded %d-byte safety limit", validID, maxTotalVTTBytes)}
		}
		trackLimit := maxVTTBytes
		if remainingBudget < trackLimit {
			trackLimit = remainingBudget
		}
		lang := strings.ToLower(strings.TrimSpace(it.Lang))
		vttBody, err := c.getPayload(ctx, resolvedURLs[i], fmt.Sprintf("vtt_%s_%s", validID, lang), "text/vtt, text/plain;q=0.9", trackLimit, false, true, true)
		if err != nil {
			return nil, err
		}
		remainingBudget -= len(vttBody)
		cues, transcript, err := ParseWebVTT(vttBody)
		if err != nil {
			return nil, err
		}
		if len(cues) == 0 {
			warnings = append(warnings, fmt.Sprintf("subtitle track %q contained 0 cues (empty WebVTT transcript)", lang))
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

func selectSubtitleItems(items []rawSubtitleItem, reqLang string) ([]rawSubtitleItem, bool) {
	if reqLang == "all" {
		return items, false
	}
	if reqLang == "" {
		for _, it := range items {
			if equalFoldASCII(strings.TrimSpace(it.Lang), "es") {
				return []rawSubtitleItem{it}, false
			}
		}
		return items[:1], true
	}
	for _, it := range items {
		if equalFoldASCII(strings.TrimSpace(it.Lang), reqLang) {
			return []rawSubtitleItem{it}, false
		}
	}
	return nil, false
}

// ListPrograms returns a paginated page of RTVE programs.
// Uses page=N&size=S because RTVE's programas.json ignores offset and advances cleanly on page (H01).
func (c *Client) ListPrograms(ctx context.Context, opts ListOptions) (*ProgramListResult, error) {
	norm, err := ValidateListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, logicalOffset := buildPagePaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/programas.json?" + qs
	body, err := c.getPayload(ctx, endpoint, "programs_list", "application/json", maxJSONBytes, true, false, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, norm.Size, "programs_list", validateRawProgram)
	if err != nil {
		return nil, err
	}

	foldedNeedle := foldText(norm.Filter)
	programs := make([]Program, 0, len(page.Items))
	for _, item := range page.Items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := normalizeProgram(item)
		var chTitle string
		if p.Channel != nil {
			chTitle = p.Channel.Title
		}
		if matchesFolded(foldedNeedle, p.Title, p.Name, p.LongTitle, p.Description, chTitle, p.ID) {
			programs = append(programs, p)
		}
	}

	reportedPage := norm.Page
	if page.Number != nil && *page.Number > 0 {
		reportedPage = *page.Number
	}
	pi := PageInfo{
		Page:          reportedPage,
		Size:          norm.Size,
		Offset:        logicalOffset,
		Total:         page.Total,
		TotalPages:    page.TotalPages,
		FetchedOnPage: len(page.Items),
		Returned:      len(programs),
	}
	var warnings []string
	if page.Number != nil && *page.Number > 0 && *page.Number != norm.Page {
		warnings = append(warnings, fmt.Sprintf("requested programs page %d, upstream returned page %d", norm.Page, *page.Number))
	}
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
	route := "program_" + validID
	body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, true, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, 1, route, validateRawProgram)
	if err != nil {
		return nil, err
	}
	if len(page.Items) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("program %s not found on RTVE", validID)}
	}
	p := normalizeProgram(page.Items[0])
	if canonicalNumericID(p.ID) != canonicalNumericID(validID) {
		return nil, &UpstreamError{Message: fmt.Sprintf("RTVE program detail returned mismatched id %q for requested id %q", p.ID, validID)}
	}
	return &p, nil
}

// ListNews returns a paginated page of RTVE news articles.
func (c *Client) ListNews(ctx context.Context, opts ListOptions) (*NewsListResult, error) {
	norm, err := ValidateListOptions(opts)
	if err != nil {
		return nil, err
	}
	qs, offset := buildOffsetPaginationQuery(norm.Page, norm.Size)
	endpoint := c.baseURL + "/api/noticias.json?" + qs
	body, err := c.getPayload(ctx, endpoint, "news_list", "application/json", maxJSONBytes, true, false, false)
	if err != nil {
		return nil, err
	}
	page, err := decodeBoundedPage(body, norm.Size, "news_list", validateRawNews)
	if err != nil {
		return nil, err
	}

	foldedNeedle := foldText(norm.Filter)
	articles := make([]NewsArticle, 0, len(page.Items))
	for _, item := range page.Items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n := normalizeNews(item)
		if matchesFolded(foldedNeedle, n.Title, n.LongTitle, n.AnteTitle, n.Summary, n.Category, n.Author, n.ID) {
			articles = append(articles, n)
		}
	}

	reportedOffset, warnings := validateOffsetPageMetadata("news", norm.Page, offset, page.Number, page.Offset)

	pi := PageInfo{
		Page:          norm.Page,
		Size:          norm.Size,
		Offset:        reportedOffset,
		Total:         page.Total,
		TotalPages:    page.TotalPages,
		FetchedOnPage: len(page.Items),
		Returned:      len(articles),
	}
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

// ListChannels returns RTVE broadcast channels (cadenas.json) or media groups (medios.json),
// paginating across all catalog pages up to maxCatalogPages / maxCatalogItems and deduplicating by ID.
func (c *Client) ListChannels(ctx context.Context, opts ChannelListOptions) (*ChannelListResult, error) {
	norm, err := ValidateChannelListOptions(opts)
	if err != nil {
		return nil, err
	}
	baseEndpoint := c.baseURL + "/api/cadenas.json"
	route := "channels_list"
	kind := "channels"
	if norm.Media {
		baseEndpoint = c.baseURL + "/api/medios.json"
		route = "media_list"
		kind = "media"
	}

	allChannels := make([]Channel, 0)
	seenIDs := make(map[string]bool)
	var (
		upstreamTotal  *int
		upstreamPages  *int
		pagesFetched   int
		partialCatalog bool
		warnings       []string
	)

	for pageNum := 1; pageNum <= maxCatalogPages; pageNum++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		qs, _ := buildPagePaginationQuery(pageNum, catalogPageSize)
		endpoint := baseEndpoint + "?" + qs
		body, err := c.getPayload(ctx, endpoint, route, "application/json", maxJSONBytes, true, false, false)
		if err != nil {
			return nil, err
		}
		page, err := decodeBoundedPage(body, maxCatalogItems, route, validateRawChannel)
		if err != nil {
			return nil, err
		}

		if pageNum == 1 {
			upstreamTotal = page.Total
			upstreamPages = page.TotalPages
			if page.Number != nil && *page.Number != 1 {
				warnings = append(warnings, fmt.Sprintf("requested %s page 1, upstream returned page %d", kind, *page.Number))
			}
		}

		if pageNum > 1 && page.Number != nil && *page.Number != pageNum {
			partialCatalog = true
			warnings = append(warnings, fmt.Sprintf("catalog pagination stopped: requested %s page %d, upstream returned page %d; results may be incomplete", kind, pageNum, *page.Number))
			break
		}
		pagesFetched++

		if len(page.Items) == 0 {
			if pageNum > 1 && upstreamPages != nil && pageNum <= *upstreamPages {
				partialCatalog = true
				warnings = append(warnings, fmt.Sprintf("catalog pagination stopped early on %s page %d: upstream returned 0 items despite total_pages=%d; results may be incomplete", kind, pageNum, *upstreamPages))
			}
			break
		}

		addedThisPage := 0
		hitItemCap := false
		for _, item := range page.Items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			ch := normalizeChannel(item)
			canonID := canonicalNumericID(ch.ID)
			if seenIDs[canonID] {
				continue
			}
			if len(allChannels) >= maxCatalogItems {
				hitItemCap = true
				break
			}
			seenIDs[canonID] = true
			allChannels = append(allChannels, ch)
			addedThisPage++
		}
		if hitItemCap {
			partialCatalog = true
			warnings = append(warnings, fmt.Sprintf("catalog truncated at %d-item safety cap; some entries may be missing", maxCatalogItems))
			break
		}
		if pageNum > 1 && addedThisPage == 0 {
			partialCatalog = true
			warnings = append(warnings, fmt.Sprintf("catalog pagination stopped on %s page %d: upstream returned only duplicate entries; results may be incomplete", kind, pageNum))
			break
		}

		if upstreamPages != nil && *upstreamPages > 0 {
			if pageNum >= *upstreamPages {
				break
			}
			if pageNum == maxCatalogPages {
				partialCatalog = true
				warnings = append(warnings, fmt.Sprintf("catalog truncated at %d-page safety cap (upstream total_pages=%d); some entries may be missing", maxCatalogPages, *upstreamPages))
				break
			}
			continue
		}

		// upstream totalPages is absent or 0: check whether the page filled its size or total exceeds fetched items.
		effectivePageSize := catalogPageSize
		if page.Size != nil && *page.Size > 0 {
			effectivePageSize = *page.Size
		}
		if upstreamTotal != nil && len(allChannels) >= *upstreamTotal {
			break
		}
		if len(page.Items) >= effectivePageSize {
			partialCatalog = true
			warnings = append(warnings, fmt.Sprintf("catalog may be incomplete: upstream omitted total_pages while page %d reached page size (%d); some entries may be missing", pageNum, effectivePageSize))
		} else if upstreamTotal != nil && len(allChannels) < *upstreamTotal {
			partialCatalog = true
			warnings = append(warnings, fmt.Sprintf("catalog may be incomplete: fetched %d items but upstream reported total=%d without total_pages", len(allChannels), *upstreamTotal))
		}
		break
	}

	foldedNeedle := foldText(norm.Filter)
	channels := make([]Channel, 0, len(allChannels))
	for _, ch := range allChannels {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if matchesFolded(foldedNeedle, ch.Title, ch.UID, ch.Permalink, ch.ID) {
			channels = append(channels, ch)
		}
	}

	res := &ChannelListResult{
		Kind:           kind,
		Count:          len(channels),
		FetchedCount:   len(allChannels),
		PagesFetched:   pagesFetched,
		Total:          upstreamTotal,
		TotalPages:     upstreamPages,
		PartialCatalog: partialCatalog,
		Channels:       channels,
		Warnings:       warnings,
		Source:         sourceRTVE,
	}
	if norm.Filter != "" {
		res.FilteredClientSide = true
		res.FilterQuery = norm.Filter
		res.FilterScope = "fetched_catalog"
		res.Warnings = append(res.Warnings, catalogFilterNote)
	}
	return res, nil
}

func (c *Client) getPayload(ctx context.Context, endpoint, routeLabel, accept string, maxBytes int, expectJSON, map404, enforceVTTPolicy bool) ([]byte, error) {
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
		body, retryWait, err := c.doSingleGET(ctx, endpoint, routeLabel, accept, maxBytes, expectJSON, map404, enforceVTTPolicy)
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

func (c *Client) doSingleGET(ctx context.Context, endpoint, routeLabel, accept string, maxBytes int, expectJSON, map404, enforceVTTPolicy bool) ([]byte, time.Duration, error) {
	reqCtx := ctx
	if enforceVTTPolicy {
		reqCtx = context.WithValue(ctx, vttPolicyContextKey{}, struct{}{})
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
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
