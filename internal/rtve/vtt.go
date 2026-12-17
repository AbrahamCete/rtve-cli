package rtve

import (
	"fmt"
	"html"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ValidateSubtitleURL enforces strict SSRF protection on upstream subtitle track URLs.
// The target URL must match the exact 3-tuple origin (scheme, hostname, canonical port)
// of baseRaw (or be a root-relative path under /resources/vtt/), contain no credentials,
// queries, fragments, or traversal segments, and resolve under /resources/vtt/*.vtt.
func ValidateSubtitleURL(baseRaw, src string) (string, error) {
	baseU, err := url.Parse(strings.TrimSpace(baseRaw))
	if err != nil || baseU.Scheme == "" || baseU.Host == "" {
		return "", &UpstreamError{Message: "invalid configured base origin for subtitle validation"}
	}
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return "", &UpstreamError{Message: "subtitle track URL is empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &UpstreamError{Message: "subtitle track URL must not contain a fragment"}
	}
	if strings.Contains(trimmed, "\\") {
		return "", &UpstreamError{Message: "subtitle track URL contains disallowed backslash"}
	}
	if strings.HasPrefix(trimmed, "//") {
		return "", &UpstreamError{Message: "subtitle track URL must not be protocol-relative"}
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &UpstreamError{Message: "subtitle track URL is malformed"}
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

	var resolved *url.URL
	if !u.IsAbs() {
		if !strings.HasPrefix(trimmed, "/") || u.Host != "" {
			return "", &UpstreamError{Message: "relative subtitle track URL must start with /resources/vtt/"}
		}
		resolved = &url.URL{
			Scheme: baseU.Scheme,
			Host:   baseU.Host,
			Path:   u.Path,
		}
	} else {
		if !equalFoldASCII(u.Scheme, "http") && !equalFoldASCII(u.Scheme, "https") {
			return "", &UpstreamError{Message: "subtitle track URL must use http or https"}
		}
		if !equalFoldASCII(baseU.Scheme, u.Scheme) ||
			!equalFoldASCII(baseU.Hostname(), u.Hostname()) ||
			canonicalPort(baseU) != canonicalPort(u) {
			return "", &UpstreamError{Message: "subtitle track URL origin does not match allowed RTVE origin (blocked)"}
		}
		resolved = u
	}

	rawPath := resolved.EscapedPath()
	if strings.Contains(resolved.Path, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") || strings.Contains(strings.ToLower(rawPath), "%2f") {
		return "", &UpstreamError{Message: "subtitle track URL path traversal blocked"}
	}
	cleaned := path.Clean(resolved.Path)
	if !strings.HasPrefix(cleaned, "/resources/vtt/") || !strings.HasSuffix(strings.ToLower(cleaned), ".vtt") {
		return "", &UpstreamError{Message: "subtitle track URL path must be under /resources/vtt/*.vtt (blocked)"}
	}
	return resolved.String(), nil
}

// ParseWebVTT parses a WebVTT subtitle file into structured cues and a clean plain-text transcript.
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
		return nil, "", &UpstreamError{Message: "invalid WebVTT document: missing WEBVTT signature"}
	}

	// Skip header block (optional metadata lines until first blank line).
	i := 1
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
		i++
	}

	cues := make([]SubtitleCue, 0)
	transcriptLines := make([]string, 0)

	for i < len(lines) {
		// Skip blank lines between blocks.
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		if i >= len(lines) {
			break
		}

		// Collect non-empty lines belonging to one block.
		blockStart := i
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			i++
		}
		block := lines[blockStart:i]
		if len(block) == 0 {
			continue
		}

		firstTrim := strings.TrimSpace(block[0])
		if isIgnoredVTTBlock(firstTrim) {
			continue
		}

		timingIdx := -1
		if strings.Contains(block[0], "-->") {
			timingIdx = 0
		} else if len(block) > 1 && strings.Contains(block[1], "-->") {
			timingIdx = 1
		}
		if timingIdx < 0 {
			continue
		}

		startStr, endStr, startMS, endMS, ok := parseVTTTimingLine(block[timingIdx])
		if !ok {
			continue
		}

		payloadLines := block[timingIdx+1:]
		cleanedParts := make([]string, 0, len(payloadLines))
		for _, pl := range payloadLines {
			cleaned := cleanVTTCueLine(pl)
			if cleaned != "" {
				cleanedParts = append(cleanedParts, cleaned)
			}
		}
		cueText := strings.Join(cleanedParts, " ")
		if cueText == "" {
			continue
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
	if !strings.HasPrefix(line, "WEBVTT") {
		return false
	}
	if len(line) == len("WEBVTT") {
		return true
	}
	next := line[len("WEBVTT")]
	return next == ' ' || next == '\t'
}

func isIgnoredVTTBlock(firstLine string) bool {
	if firstLine == "NOTE" || strings.HasPrefix(firstLine, "NOTE ") || strings.HasPrefix(firstLine, "NOTE\t") {
		return true
	}
	if firstLine == "STYLE" || strings.HasPrefix(firstLine, "STYLE ") || strings.HasPrefix(firstLine, "STYLE\t") {
		return true
	}
	if firstLine == "REGION" || strings.HasPrefix(firstLine, "REGION ") || strings.HasPrefix(firstLine, "REGION\t") {
		return true
	}
	return false
}

func parseVTTTimingLine(line string) (string, string, int64, int64, bool) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return "", "", 0, 0, false
	}
	startTok := strings.TrimSpace(parts[0])
	endFields := strings.Fields(parts[1])
	if len(endFields) == 0 {
		return "", "", 0, 0, false
	}
	endTok := endFields[0]

	startMS, startNorm, ok1 := parseVTTTimestamp(startTok)
	endMS, endNorm, ok2 := parseVTTTimestamp(endTok)
	if !ok1 || !ok2 {
		return "", "", 0, 0, false
	}
	return startNorm, endNorm, startMS, endMS, true
}

func parseVTTTimestamp(tok string) (int64, string, bool) {
	tok = strings.ReplaceAll(tok, ",", ".")
	dotParts := strings.Split(tok, ".")
	if len(dotParts) != 2 || len(dotParts[1]) != 3 {
		return 0, "", false
	}
	ms, err := strconv.Atoi(dotParts[1])
	if err != nil || ms < 0 || ms > 999 {
		return 0, "", false
	}
	hms := strings.Split(dotParts[0], ":")
	var h, m, s int
	switch len(hms) {
	case 2:
		m, err = strconv.Atoi(hms[0])
		if err != nil {
			return 0, "", false
		}
		s, err = strconv.Atoi(hms[1])
		if err != nil {
			return 0, "", false
		}
	case 3:
		h, err = strconv.Atoi(hms[0])
		if err != nil {
			return 0, "", false
		}
		m, err = strconv.Atoi(hms[1])
		if err != nil {
			return 0, "", false
		}
		s, err = strconv.Atoi(hms[2])
		if err != nil {
			return 0, "", false
		}
	default:
		return 0, "", false
	}
	if h < 0 || m < 0 || m > 59 || s < 0 || s > 59 {
		return 0, "", false
	}
	totalMS := ((int64(h)*60+int64(m))*60+int64(s))*1000 + int64(ms)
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
