package rtve

import (
	"fmt"
	"html"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	madridOnce sync.Once
	madridLoc  *time.Location
)

func loadMadridLocation() *time.Location {
	madridOnce.Do(func() {
		loc, err := time.LoadLocation("Europe/Madrid")
		if err != nil {
			loc = time.FixedZone("CET", 3600)
		}
		madridLoc = loc
	})
	return madridLoc
}

// ValidateID strictly validates numeric RTVE resource identifiers before any HTTP I/O.
// Rejects leading/trailing whitespace, non-ASCII characters, or lengths > 20 digits.
func ValidateID(raw, label string) (string, error) {
	if raw == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not be empty", label)}
	}
	if raw != strings.TrimSpace(raw) {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s %q: must not contain leading or trailing whitespace", label, raw)}
	}
	if len(raw) > 20 {
		return "", &ValidationError{Message: fmt.Sprintf("%s %q is too long (max 20 digits)", label, raw)}
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return "", &ValidationError{Message: fmt.Sprintf("invalid %s %q: must contain only ASCII digits", label, raw)}
		}
	}
	return raw, nil
}

// canonicalNumericID normalizes leading zeros so "007" and "7" compare identically.
func canonicalNumericID(id string) string {
	trimmed := strings.TrimLeft(id, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// ValidateFilter validates an optional client-side filter query.
// When strictRaw is true (MCP), leading/trailing whitespace is rejected before trimming.
func ValidateFilter(raw string, strictRaw bool) (string, error) {
	if raw == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(raw)
	if strictRaw && trimmed != raw {
		return "", &ValidationError{Message: "filter must not contain leading or trailing whitespace"}
	}
	if trimmed == "" {
		return "", &ValidationError{Message: "filter must not be blank"}
	}
	if utf8.RuneCountInString(trimmed) > MaxFilterRunes {
		return "", &ValidationError{Message: fmt.Sprintf("filter exceeds maximum length of %d characters", MaxFilterRunes)}
	}
	if foldText(trimmed) == "" {
		return "", &ValidationError{Message: fmt.Sprintf("invalid filter %q: must contain at least one letter or digit", trimmed)}
	}
	return trimmed, nil
}

// ValidateListOptions validates and normalizes pagination and client-side filter options.
func ValidateListOptions(opts ListOptions) (ListOptions, error) {
	out := opts
	if out.Size == 0 {
		out.Size = defaultPageSize
	}
	if out.Size < 1 || out.Size > maxPageSize {
		return out, &ValidationError{Message: fmt.Sprintf("size must be between 1 and %d", maxPageSize)}
	}
	if out.Page == 0 {
		out.Page = 1
	}
	if out.Page < 1 || out.Page > maxPageNumber {
		return out, &ValidationError{Message: fmt.Sprintf("page must be between 1 and %d", maxPageNumber)}
	}
	f, err := ValidateFilter(out.Filter, false)
	if err != nil {
		return out, err
	}
	out.Filter = f
	return out, nil
}

// ValidateVideoListOptions validates video listing options including optional program ID.
func ValidateVideoListOptions(opts VideoListOptions) (VideoListOptions, error) {
	base, err := ValidateListOptions(ListOptions{Size: opts.Size, Page: opts.Page, Filter: opts.Filter})
	if err != nil {
		return opts, err
	}
	out := VideoListOptions{
		Size:      base.Size,
		Page:      base.Page,
		Filter:    base.Filter,
		ProgramID: opts.ProgramID,
	}
	if out.ProgramID != "" {
		id, err := ValidateID(out.ProgramID, "program_id")
		if err != nil {
			return out, err
		}
		out.ProgramID = id
	}
	return out, nil
}

// ValidateChannelListOptions validates channel listing options.
func ValidateChannelListOptions(opts ChannelListOptions) (ChannelListOptions, error) {
	out := opts
	f, err := ValidateFilter(out.Filter, false)
	if err != nil {
		return out, err
	}
	out.Filter = f
	return out, nil
}

// ValidateLang validates an optional subtitle language selector ("", "all", or ASCII language tag
// matching [a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,4})?, e.g. es, en, gl, ca, eu, es-419).
// Checks raw ASCII characters BEFORE lowercasing so non-ASCII lookalikes like "İE" are rejected.
func ValidateLang(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	return validateLangRaw(raw, false)
}

// ValidateLangStrict validates a non-empty MCP subtitle language selector matching
// lowercase ^(all|[a-z]{2,3}(-[a-z0-9]{2,4})?)$ with no leading/trailing whitespace.
func ValidateLangStrict(raw string) (string, error) {
	if raw == "" {
		return "", &ValidationError{Message: "lang must not be empty"}
	}
	return validateLangRaw(raw, true)
}

func validateLangRaw(raw string, lowercaseOnly bool) (string, error) {
	if raw != strings.TrimSpace(raw) {
		return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: must not contain whitespace", raw)}
	}
	// Reject any non-ASCII byte before any case folding (e.g. Turkish dotted İ).
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x80 {
			return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: must be ASCII (e.g. es, en, gl, ca, eu, es-419, or 'all')", raw)}
		}
		if lowercaseOnly && raw[i] >= 'A' && raw[i] <= 'Z' {
			return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: must be lowercase (e.g. es, en, gl, ca, eu, es-419, or 'all')", raw)}
		}
	}
	lower := strings.ToLower(raw)
	if lower == "all" {
		return "all", nil
	}
	parts := strings.Split(lower, "-")
	if len(parts) > 2 {
		return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: expected 2-3 letter ISO code with optional 2-4 char subtag (e.g. es, en, gl, ca, eu, es-419) or 'all'", raw)}
	}
	primary := parts[0]
	if len(primary) < 2 || len(primary) > 3 {
		return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: primary language tag must be 2-3 ASCII letters", raw)}
	}
	for i := 0; i < len(primary); i++ {
		if primary[i] < 'a' || primary[i] > 'z' {
			return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: primary language tag must contain only ASCII letters", raw)}
		}
	}
	if len(parts) == 2 {
		sub := parts[1]
		if len(sub) < 2 || len(sub) > 4 {
			return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: region/variant subtag must be 2-4 ASCII letters or digits", raw)}
		}
		for i := 0; i < len(sub); i++ {
			c := sub[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
				return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: subtag must contain only ASCII letters or digits", raw)}
			}
		}
	}
	return lower, nil
}

// parseMadridDate parses RTVE's "dd-MM-yyyy HH:mm:ss" wall clock in Europe/Madrid to RFC 3339.
// Returns "" if blank, unparseable, or a nonexistent spring-forward DST wall time.
func parseMadridDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	loc := loadMadridLocation()
	t, err := time.ParseInLocation("02-01-2006 15:04:05", s, loc)
	if err != nil {
		return ""
	}
	if t.Format("02-01-2006 15:04:05") != s {
		return ""
	}
	return t.Format(time.RFC3339)
}

// stripHTML removes HTML tags, unescapes HTML entities, and normalizes whitespace.
func stripHTML(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	inTag := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '<' {
			inTag = true
			b.WriteByte(' ')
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

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func foldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã', 'å':
			b.WriteByte('a')
		case 'é', 'è', 'ë', 'ê':
			b.WriteByte('e')
		case 'í', 'ì', 'ï', 'î':
			b.WriteByte('i')
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			b.WriteByte('o')
		case 'ú', 'ù', 'ü', 'û':
			b.WriteByte('u')
		case 'ñ':
			b.WriteByte('n')
		case 'ç':
			b.WriteByte('c')
		default:
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			} else if unicode.IsSpace(r) {
				b.WriteByte(' ')
			}
		}
	}
	return collapseWhitespace(b.String())
}

// matchesFolded matches a pre-folded needle against one or more candidate strings.
func matchesFolded(foldedNeedle string, fields ...string) bool {
	if foldedNeedle == "" {
		return true
	}
	for _, f := range fields {
		if f != "" && strings.Contains(foldText(f), foldedNeedle) {
			return true
		}
	}
	return false
}

func normalizePubState(ps *rawPubState) *PubState {
	if ps == nil {
		return nil
	}
	code := strings.TrimSpace(ps.Code)
	desc := strings.TrimSpace(ps.Description)
	if code == "" && desc == "" {
		return nil
	}
	return &PubState{Code: code, Description: desc}
}

func normalizeVideo(r rawVideo) Video {
	desc := stripHTML(r.Description)
	if desc == "" {
		desc = stripHTML(r.ShortDescription)
	}
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = strings.TrimSpace(r.LongTitle)
	}
	var prog *ProgramRef
	if r.ProgramInfo != nil && (strings.TrimSpace(string(r.ProgramInfo.ID)) != "" || strings.TrimSpace(r.ProgramInfo.Title) != "") {
		prog = &ProgramRef{
			ID:      strings.TrimSpace(string(r.ProgramInfo.ID)),
			Title:   strings.TrimSpace(r.ProgramInfo.Title),
			HTMLURL: strings.TrimSpace(r.ProgramInfo.HTMLURL),
		}
	}
	var durSec int64
	if r.Duration > 0 {
		durSec = r.Duration / 1000
	}
	pubRaw := strings.TrimSpace(r.PublicationDate)
	emRaw := strings.TrimSpace(r.DateOfEmission)
	expRaw := strings.TrimSpace(r.ExpirationDate)
	return Video{
		ID:                 string(r.ID),
		Title:              title,
		LongTitle:          strings.TrimSpace(r.LongTitle),
		ShortTitle:         strings.TrimSpace(r.ShortTitle),
		Description:        desc,
		Language:           strings.TrimSpace(r.Language),
		DurationMS:         r.Duration,
		DurationSeconds:    durSec,
		PublicationDate:    parseMadridDate(pubRaw),
		PublicationDateRaw: pubRaw,
		EmissionDate:       parseMadridDate(emRaw),
		EmissionDateRaw:    emRaw,
		ExpirationDate:     parseMadridDate(expRaw),
		ExpirationDateRaw:  expRaw,
		AgeRange:           strings.TrimSpace(r.AgeRange),
		Program:            prog,
		PubState:           normalizePubState(r.PubState),
		HTMLURL:            strings.TrimSpace(r.HTMLURL),
		HTMLShortURL:       strings.TrimSpace(r.HTMLShortURL),
		URI:                strings.TrimSpace(r.URI),
	}
}

func normalizeProgram(r rawProgram) Program {
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = strings.TrimSpace(r.Name)
	}
	desc := stripHTML(r.Description)
	if desc == "" {
		desc = stripHTML(r.LongDescription)
	}
	var ch *ChannelRef
	if r.Channel != nil && (strings.TrimSpace(string(r.Channel.ID)) != "" || strings.TrimSpace(r.Channel.Title) != "") {
		ch = &ChannelRef{
			ID:        strings.TrimSpace(string(r.Channel.ID)),
			UID:       strings.TrimSpace(r.Channel.UID),
			Title:     strings.TrimSpace(r.Channel.Title),
			Permalink: strings.TrimSpace(r.Channel.Permalink),
			HTMLURL:   strings.TrimSpace(r.Channel.HTMLURL),
		}
	}
	pubRaw := strings.TrimSpace(r.PublicationDate)
	modRaw := strings.TrimSpace(r.ModificationDate)
	return Program{
		ID:                  string(r.ID),
		UID:                 strings.TrimSpace(r.UID),
		Name:                strings.TrimSpace(r.Name),
		Title:               title,
		LongTitle:           strings.TrimSpace(r.LongTitle),
		Description:         desc,
		Permalink:           strings.TrimSpace(r.Permalink),
		Language:            strings.TrimSpace(r.Language),
		LanguageOriginal:    strings.TrimSpace(r.LanguageOriginal),
		AgeRange:            strings.TrimSpace(r.AgeRange),
		PublicationDate:     parseMadridDate(pubRaw),
		PublicationDateRaw:  pubRaw,
		ModificationDate:    parseMadridDate(modRaw),
		ModificationDateRaw: modRaw,
		OutOfEmission:       r.OutOfEmission,
		Channel:             ch,
		PubState:            normalizePubState(r.PubState),
		HTMLURL:             strings.TrimSpace(r.HTMLURL),
		HTMLShortURL:        strings.TrimSpace(r.HTMLShortURL),
		URI:                 strings.TrimSpace(r.URI),
	}
}

func normalizeNews(r rawNews) NewsArticle {
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = strings.TrimSpace(r.LongTitle)
	}
	summary := stripHTML(r.Summary)
	if summary == "" {
		summary = stripHTML(r.FrontSummary)
	}
	var author string
	if r.Sign != nil {
		author = strings.TrimSpace(r.Sign.Firma)
	}
	pubRaw := strings.TrimSpace(r.PublicationDate)
	modRaw := strings.TrimSpace(r.ModificationDate)
	return NewsArticle{
		ID:                  string(r.ID),
		Title:               title,
		LongTitle:           strings.TrimSpace(r.LongTitle),
		AnteTitle:           strings.TrimSpace(r.AnteTitle),
		Summary:             summary,
		Text:                stripHTML(r.Text),
		Category:            strings.TrimSpace(r.MainCategory),
		Author:              author,
		Language:            strings.TrimSpace(r.Language),
		PublicationDate:     parseMadridDate(pubRaw),
		PublicationDateRaw:  pubRaw,
		ModificationDate:    parseMadridDate(modRaw),
		ModificationDateRaw: modRaw,
		PubState:            normalizePubState(r.PubState),
		HTMLURL:             strings.TrimSpace(r.HTMLURL),
		HTMLShortURL:        strings.TrimSpace(r.HTMLShortURL),
		URI:                 strings.TrimSpace(r.URI),
	}
}

func normalizeChannel(r rawChannel) Channel {
	return Channel{
		ID:           string(r.ID),
		UID:          strings.TrimSpace(r.UID),
		Title:        strings.TrimSpace(r.Title),
		Permalink:    strings.TrimSpace(r.Permalink),
		HTMLURL:      strings.TrimSpace(r.HTMLURL),
		HTMLShortURL: strings.TrimSpace(r.HTMLShortURL),
		MedioRef:     strings.TrimSpace(r.MedioRef),
		URI:          strings.TrimSpace(r.URI),
	}
}
