package rtve

import (
	"fmt"
	"html"
	"math"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ValidateSubtitleURL enforces strict SSRF and path-integrity protection on upstream subtitle URLs.
// The target URL must match the exact 3-tuple origin (scheme, hostname, canonical port) of baseRaw
// (or be a root-relative path under /resources/vtt/), contain no credentials, queries, fragments,
// forbidden percent-escapes (%2f, %5c, %2e, %00, control bytes), backslashes, trailing slashes,
// or dot segments, and its exact sent path must equal its canonical cleaned /resources/vtt/*.vtt path.
func ValidateSubtitleURL(baseRaw, src string) (string, error) {
	baseU, err := url.Parse(strings.TrimSpace(baseRaw))
	if err != nil || baseU.Scheme == "" || baseU.Host == "" {
		return "", &UpstreamError{Message: "invalid configured base origin for subtitle validation"}
	}
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return "", &UpstreamError{Message: "subtitle track URL is empty"}
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "", &UpstreamError{Message: "subtitle track URL contains control characters"}
		}
	}
	if strings.Contains(trimmed, "#") {
		return "", &UpstreamError{Message: "subtitle track URL must not contain a fragment"}
	}
	if strings.Contains(trimmed, "?") {
		return "", &UpstreamError{Message: "subtitle track URL must not contain query parameters"}
	}
	if strings.Contains(trimmed, "\\") {
		return "", &UpstreamError{Message: "subtitle track URL contains disallowed backslash"}
	}
	if strings.HasPrefix(trimmed, "//") {
		return "", &UpstreamError{Message: "subtitle track URL must not be protocol-relative"}
	}

	var rawPath string
	var resolvedScheme, resolvedHost string

	if strings.HasPrefix(trimmed, "/") {
		// Root-relative path: inspect the raw input directly BEFORE url.Parse/resolution.
		rawPath = trimmed
		resolvedScheme = strings.ToLower(baseU.Scheme)
		resolvedHost = canonicalAuthority(baseU)
		u, err := url.Parse(trimmed)
		if err != nil || u.Host != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return "", &UpstreamError{Message: "relative subtitle track URL is malformed"}
		}
		if err := validateRawVTTPath(rawPath, u.Path); err != nil {
			return "", err
		}
		return resolvedScheme + "://" + resolvedHost + rawPath, nil
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &UpstreamError{Message: "subtitle track URL is malformed"}
	}
	if !u.IsAbs() {
		return "", &UpstreamError{Message: "relative subtitle track URL must start with /resources/vtt/"}
	}
	if u.User != nil {
		return "", &UpstreamError{Message: "subtitle track URL must not contain credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &UpstreamError{Message: "subtitle track URL must not contain query parameters"}
	}
	if u.Fragment != "" {
		return "", &UpstreamError{Message: "subtitle track URL must not contain a fragment"}
	}
	if !equalFoldASCII(u.Scheme, "http") && !equalFoldASCII(u.Scheme, "https") {
		return "", &UpstreamError{Message: "subtitle track URL must use http or https"}
	}
	if !equalFoldASCII(baseU.Scheme, u.Scheme) ||
		!equalFoldASCII(baseU.Hostname(), u.Hostname()) ||
		canonicalPort(baseU) != canonicalPort(u) {
		return "", &UpstreamError{Message: "subtitle track URL origin does not match allowed RTVE origin (blocked)"}
	}

	// Extract raw path slice directly from the original URL after authority to catch any raw escapes.
	schemeSep := strings.Index(trimmed, "://")
	if schemeSep < 0 {
		return "", &UpstreamError{Message: "subtitle track URL is malformed"}
	}
	afterAuthority := trimmed[schemeSep+3:]
	slashIdx := strings.IndexByte(afterAuthority, '/')
	if slashIdx < 0 {
		return "", &UpstreamError{Message: "subtitle track URL path must be under /resources/vtt/*.vtt (blocked)"}
	}
	rawPath = afterAuthority[slashIdx:]
	if err := validateRawVTTPath(rawPath, u.Path); err != nil {
		return "", err
	}

	// Canonicalize scheme and host (lowercasing localhost/host variants for H02) while preserving exact validated path.
	resolvedScheme = strings.ToLower(u.Scheme)
	resolvedHost = canonicalAuthority(u)
	return resolvedScheme + "://" + resolvedHost + rawPath, nil
}

func canonicalAuthority(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		return host + ":" + p
	}
	return host
}

func validateRawVTTPath(rawPath, decodedPath string) error {
	if rawPath == "" || rawPath[0] != '/' {
		return &UpstreamError{Message: "subtitle track URL path must be under /resources/vtt/*.vtt (blocked)"}
	}
	if strings.HasSuffix(rawPath, "/") || strings.Contains(rawPath, "//") {
		return &UpstreamError{Message: "subtitle track URL path must be canonical under /resources/vtt/*.vtt (blocked)"}
	}
	// Inspect every percent-escape in the raw path BEFORE decoding.
	for i := 0; i < len(rawPath); i++ {
		if rawPath[i] == '%' {
			if i+2 >= len(rawPath) {
				return &UpstreamError{Message: "subtitle track URL contains truncated percent-escape"}
			}
			val, err := strconv.ParseUint(rawPath[i+1:i+3], 16, 8)
			if err != nil {
				return &UpstreamError{Message: "subtitle track URL contains invalid percent-escape"}
			}
			b := byte(val)
			if b == '/' || b == '\\' || b == '.' || b < 0x20 || b == 0x7f {
				return &UpstreamError{Message: "subtitle track URL contains forbidden percent-encoded path byte (blocked)"}
			}
			i += 2
		}
	}
	// Check decoded path for control chars, backslashes, or non-canonical dot/slash segments.
	for i := 0; i < len(decodedPath); i++ {
		c := decodedPath[i]
		if c == '\\' || c < 0x20 || c == 0x7f {
			return &UpstreamError{Message: "subtitle track URL decoded path contains forbidden byte (blocked)"}
		}
	}
	if strings.HasSuffix(decodedPath, "/") || strings.Contains(decodedPath, "//") {
		return &UpstreamError{Message: "subtitle track URL path must be canonical (blocked)"}
	}
	for _, seg := range strings.Split(decodedPath, "/") {
		if seg == "." || seg == ".." {
			return &UpstreamError{Message: "subtitle track URL path traversal blocked"}
		}
	}
	cleaned := path.Clean(decodedPath)
	if cleaned != decodedPath {
		return &UpstreamError{Message: "subtitle track URL path is not canonical (blocked)"}
	}
	if !strings.HasPrefix(cleaned, "/resources/vtt/") || !strings.HasSuffix(strings.ToLower(cleaned), ".vtt") {
		return &UpstreamError{Message: "subtitle track URL path must be under /resources/vtt/*.vtt (blocked)"}
	}
	base := path.Base(cleaned)
	if len(base) <= len(".vtt") {
		return &UpstreamError{Message: "subtitle track URL filename is empty"}
	}
	return nil
}

// ParseWebVTT strictly parses a WebVTT subtitle file into structured cues and a clean plain-text transcript.
// Enforces ordered endpoints (end > start), exact ASCII timestamp widths, overflow-safe millisecond
// arithmetic, explicit error reporting on malformed timing blocks or embedded timing lines,
// exact STYLE/REGION header discrimination, and a per-track cue count cap.
func ParseWebVTT(data []byte) ([]SubtitleCue, string, error) {
	if !utf8.Valid(data) {
		return nil, "", &UpstreamError{Message: "WebVTT document contained invalid UTF-8"}
	}
	content := string(data)
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	lines := strings.Split(content, "\n")
	if len(lines) == 0 || !isValidWebVTTSignature(lines[0]) {
		return nil, "", &UpstreamError{Message: "invalid WebVTT document: missing or malformed WEBVTT signature"}
	}

	// Skip header metadata lines until first blank line; header lines must not contain "-->".
	i := 1
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
		if strings.Contains(lines[i], "-->") {
			return nil, "", &UpstreamError{Message: "invalid WebVTT header: unexpected cue timing before blank line"}
		}
		i++
	}

	cues := make([]SubtitleCue, 0)
	transcriptLines := make([]string, 0)

	for i < len(lines) {
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		if i >= len(lines) {
			break
		}

		blockStart := i
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			i++
		}
		block := lines[blockStart:i]
		if len(block) == 0 {
			continue
		}

		firstTrim := strings.TrimSpace(block[0])
		if isVTTCommentBlock(firstTrim) {
			continue
		}
		// Distinguish exact STYLE/REGION metadata headers from cue identifiers like "STYLE scene" or "REGION 1".
		if isVTTMetadataBlock(block) {
			continue
		}

		timingIdx := -1
		if strings.Contains(block[0], "-->") {
			timingIdx = 0
		} else if len(block) > 1 && strings.Contains(block[1], "-->") {
			timingIdx = 1
		}
		if timingIdx < 0 {
			return nil, "", &UpstreamError{Message: "invalid WebVTT cue block: missing timing line"}
		}

		startStr, endStr, startMS, endMS, ok := parseVTTTimingLine(block[timingIdx])
		if !ok {
			return nil, "", &UpstreamError{Message: "invalid WebVTT cue timing"}
		}

		payloadLines := block[timingIdx+1:]
		cleanedParts := make([]string, 0, len(payloadLines))
		for _, pl := range payloadLines {
			if strings.Contains(pl, "-->") {
				return nil, "", &UpstreamError{Message: "invalid WebVTT cue: unexpected timing separator inside cue payload"}
			}
			cleaned := cleanVTTCueLine(pl)
			if cleaned != "" {
				cleanedParts = append(cleanedParts, cleaned)
			}
		}
		cueText := strings.Join(cleanedParts, " ")
		if cueText == "" {
			continue
		}

		if len(cues) >= maxCuesPerTrack {
			return nil, "", &UpstreamError{Message: fmt.Sprintf("WebVTT track exceeded maximum cue limit (%d)", maxCuesPerTrack)}
		}

		cues = append(cues, SubtitleCue{
			Index:   len(cues) + 1,
			Start:   startStr,
			End:     endStr,
			StartMS: startMS,
			EndMS:   endMS,
			Text:    cueText,
		})
		transcriptLines = append(transcriptLines, cueText)
	}

	return cues, strings.Join(transcriptLines, "\n"), nil
}

func isValidWebVTTSignature(line string) bool {
	if strings.Contains(line, "-->") {
		return false
	}
	if !strings.HasPrefix(line, "WEBVTT") {
		return false
	}
	if len(line) == len("WEBVTT") {
		return true
	}
	next := line[len("WEBVTT")]
	return next == ' ' || next == '\t'
}

func isVTTCommentBlock(firstLine string) bool {
	return firstLine == "NOTE" || strings.HasPrefix(firstLine, "NOTE ") || strings.HasPrefix(firstLine, "NOTE\t")
}

// isVTTMetadataBlock recognizes exact WebVTT STYLE and REGION blocks per W3C WebVTT §6.1,
// without misclassifying cue identifiers like "STYLE scene" or "REGION 1" above a timing line.
func isVTTMetadataBlock(block []string) bool {
	first := strings.TrimRight(block[0], " \t")
	if first != "STYLE" && first != "REGION" {
		return false
	}
	if len(block) > 1 && strings.Contains(block[1], "-->") {
		return false
	}
	for _, ln := range block[1:] {
		if strings.Contains(ln, "-->") {
			return false
		}
	}
	return true
}

func parseVTTTimingLine(line string) (string, string, int64, int64, bool) {
	parts := strings.Split(line, "-->")
	if len(parts) != 2 {
		return "", "", 0, 0, false
	}
	startFields := strings.Fields(parts[0])
	if len(startFields) != 1 {
		return "", "", 0, 0, false
	}
	endFields := strings.Fields(parts[1])
	if len(endFields) == 0 {
		return "", "", 0, 0, false
	}

	startMS, startNorm, ok1 := parseVTTTimestamp(startFields[0])
	endMS, endNorm, ok2 := parseVTTTimestamp(endFields[0])
	if !ok1 || !ok2 {
		return "", "", 0, 0, false
	}
	if endMS <= startMS {
		return "", "", 0, 0, false
	}
	return startNorm, endNorm, startMS, endMS, true
}

func isAllASCIIDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseVTTTimestamp(tok string) (int64, string, bool) {
	dotParts := strings.Split(tok, ".")
	if len(dotParts) != 2 || len(dotParts[1]) != 3 || !isAllASCIIDigits(dotParts[1]) {
		return 0, "", false
	}
	ms, err := strconv.ParseInt(dotParts[1], 10, 64)
	if err != nil || ms < 0 || ms > 999 {
		return 0, "", false
	}

	hms := strings.Split(dotParts[0], ":")
	var h, m, s int64
	switch len(hms) {
	case 2:
		if len(hms[0]) != 2 || len(hms[1]) != 2 || !isAllASCIIDigits(hms[0]) || !isAllASCIIDigits(hms[1]) {
			return 0, "", false
		}
		m, err = strconv.ParseInt(hms[0], 10, 64)
		if err != nil {
			return 0, "", false
		}
		s, err = strconv.ParseInt(hms[1], 10, 64)
		if err != nil {
			return 0, "", false
		}
	case 3:
		if len(hms[0]) < 2 || len(hms[1]) != 2 || len(hms[2]) != 2 ||
			!isAllASCIIDigits(hms[0]) || !isAllASCIIDigits(hms[1]) || !isAllASCIIDigits(hms[2]) {
			return 0, "", false
		}
		h, err = strconv.ParseInt(hms[0], 10, 64)
		if err != nil {
			return 0, "", false
		}
		m, err = strconv.ParseInt(hms[1], 10, 64)
		if err != nil {
			return 0, "", false
		}
		s, err = strconv.ParseInt(hms[2], 10, 64)
		if err != nil {
			return 0, "", false
		}
	default:
		return 0, "", false
	}
	if h < 0 || m < 0 || m > 59 || s < 0 || s > 59 {
		return 0, "", false
	}
	// Overflow-checked millisecond conversion: max hours fitting safely in int64 milliseconds.
	const maxSafeHours = (math.MaxInt64 - 3600000) / 3600000
	if h > maxSafeHours {
		return 0, "", false
	}
	totalMS := ((h*60+m)*60+s)*1000 + ms
	norm := fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
	return totalMS, norm, true
}

func cleanVTTCueLine(line string) string {
	var b strings.Builder
	b.Grow(len(line))
	inTag := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '<' {
			inTag = true
			continue
		}
		if c == '>' && inTag {
			inTag = false
			continue
		}
		if !inTag {
			b.WriteByte(c)
		}
	}
	unescaped := html.UnescapeString(b.String())
	unescaped = strings.ReplaceAll(unescaped, "\u00a0", " ")
	return collapseWhitespace(unescaped)
}
