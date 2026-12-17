package rtve

import (
	"fmt"
	"html"
	"strings"
	"sync"
	"time"
	"unicode"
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
func ValidateID(raw, label string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not be empty", label)}
	}
	if len(id) > 20 {
		return "", &ValidationError{Message: fmt.Sprintf("%s %q is too long (max 20 digits)", label, id)}
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return "", &ValidationError{Message: fmt.Sprintf("invalid %s %q: must contain only ASCII digits", label, id)}
		}
	}
	return id, nil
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
	out.Filter = strings.TrimSpace(out.Filter)
	if out.Filter != "" && foldText(out.Filter) == "" {
		return out, &ValidationError{Message: fmt.Sprintf("invalid filter %q: must contain letters or digits", out.Filter)}
	}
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
		ProgramID: strings.TrimSpace(opts.ProgramID),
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
	out.Filter = strings.TrimSpace(out.Filter)
	if out.Filter != "" && foldText(out.Filter) == "" {
		return out, &ValidationError{Message: fmt.Sprintf("invalid filter %q: must contain letters or digits", out.Filter)}
	}
	return out, nil
}

// ValidateLang validates an optional subtitle language code ("", "all", or BCP-47-like ASCII tag).
func ValidateLang(raw string) (string, error) {
	lang := strings.ToLower(strings.TrimSpace(raw))
	if lang == "" || lang == "all" {
		return lang, nil
	}
	if len(lang) < 2 || len(lang) > 12 {
		return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q", raw)}
	}
	for i := 0; i < len(lang); i++ {
		c := lang[i]
		isLetter := c >= 'a' && c <= 'z'
		isHyphen := c == '-' && i > 0 && i < len(lang)-1
		if !isLetter && !isHyphen {
			return "", &ValidationError{Message: fmt.Sprintf("invalid language code %q: use an ISO code like es, en, gl, ca, eu, or 'all'", raw)}
		}
	}
	return lang, nil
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
	// Verify wall clock round-trip to avoid silently accepting nonexistent spring-forward times.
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
		if c == '>' {
			if inTag {
				inTag = false
				continue
			}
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

func matchesFilter(needle string, fields ...string) bool {
	if needle == "" {
		return true
	}
	fn := foldText(needle)
	if fn == "" {
		return true
	}
	for _, f := range fields {
		if f != "" && strings.Contains(foldText(f), fn) {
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
		ID:                 strings.TrimSpace(string(r.ID)),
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
		ID:                  strings.TrimSpace(string(r.ID)),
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
		ID:                  strings.TrimSpace(string(r.ID)),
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
		ID:           strings.TrimSpace(string(r.ID)),
		UID:          strings.TrimSpace(r.UID),
		Title:        strings.TrimSpace(r.Title),
		Permalink:    strings.TrimSpace(r.Permalink),
		HTMLURL:      strings.TrimSpace(r.HTMLURL),
		HTMLShortURL: strings.TrimSpace(r.HTMLShortURL),
		MedioRef:     strings.TrimSpace(r.MedioRef),
		URI:          strings.TrimSpace(r.URI),
	}
}
