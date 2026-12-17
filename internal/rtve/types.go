package rtve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

const (
	sourceRTVE        = "RTVE — Public REST API (www.rtve.es/api)"
	defaultPageSize   = 20
	maxPageSize       = 60
	maxPageNumber     = 10000
	maxVTTTracks      = 20
	maxCatalogPages   = 20
	catalogPageSize   = maxPageSize
	maxCatalogItems   = 500
	maxSubtitleMeta   = 100
	maxCuesPerTrack   = 50000
	MaxFilterRunes    = 200
	clientFilterNote  = "RTVE public REST endpoints ignore server-side q/search parameters; --filter filters only the currently fetched page client-side."
	catalogFilterNote = "RTVE public REST endpoints ignore server-side search parameters; --filter filters only the fetched catalog client-side."
)

// FlexID unmarshals a required RTVE numeric resource ID from a JSON string of ASCII digits
// or an exact non-negative JSON integer, rejecting floats, negative numbers, null, or blank strings.
type FlexID string

func (f *FlexID) UnmarshalJSON(data []byte) error {
	trimmed := trimJSONWhitespace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("id must not be null")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("invalid string id")
		}
		if !isStrictDigitsID(s) {
			return fmt.Errorf("invalid numeric string id %q", s)
		}
		*f = FlexID(s)
		return nil
	}
	n, err := ParseExactJSONInt64(trimmed)
	if err != nil || n < 0 {
		return fmt.Errorf("id must be a non-negative integer")
	}
	*f = FlexID(strconv.FormatInt(n, 10))
	return nil
}

// OptionalFlexID unmarshals an optional nested RTVE numeric ID (allowing null or empty string).
type OptionalFlexID string

func (f *OptionalFlexID) UnmarshalJSON(data []byte) error {
	trimmed := trimJSONWhitespace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("invalid string id")
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = ""
			return nil
		}
		if !isStrictDigitsID(s) {
			return fmt.Errorf("invalid numeric string id %q", s)
		}
		*f = OptionalFlexID(s)
		return nil
	}
	n, err := ParseExactJSONInt64(trimmed)
	if err != nil || n < 0 {
		return fmt.Errorf("id must be a non-negative integer")
	}
	*f = OptionalFlexID(strconv.FormatInt(n, 10))
	return nil
}

func isStrictDigitsID(s string) bool {
	if len(s) == 0 || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// PageInfo describes pagination metadata returned by RTVE alongside client-side filter transparency.
type PageInfo struct {
	Page                   int    `json:"page"`
	Size                   int    `json:"size"`
	Offset                 int    `json:"offset"`
	Total                  *int   `json:"total,omitempty"`
	TotalPages             *int   `json:"total_pages,omitempty"`
	UpstreamRemainingTotal *int   `json:"upstream_remaining_total,omitempty"`
	UpstreamRemainingPages *int   `json:"upstream_remaining_pages,omitempty"`
	FetchedOnPage          int    `json:"fetched_on_page"`
	Returned               int    `json:"returned"`
	FilteredClientSide     bool   `json:"filtered_client_side,omitempty"`
	FilterQuery            string `json:"filter_query,omitempty"`
	FilterScope            string `json:"filter_scope,omitempty"`
}

// ProgramRef summarizes the parent program attached to a video.
type ProgramRef struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url,omitempty"`
}

// PubState represents an RTVE publication state object.
type PubState struct {
	Code        string `json:"code,omitempty"`
	Description string `json:"description,omitempty"`
}

// ChannelRef summarizes the broadcast channel attached to a program.
type ChannelRef struct {
	ID        string `json:"id"`
	UID       string `json:"uid,omitempty"`
	Title     string `json:"title"`
	Permalink string `json:"permalink,omitempty"`
	HTMLURL   string `json:"html_url,omitempty"`
}

// Video is a normalized RTVE video item.
type Video struct {
	ID                 string      `json:"id"`
	Title              string      `json:"title"`
	LongTitle          string      `json:"long_title,omitempty"`
	ShortTitle         string      `json:"short_title,omitempty"`
	Description        string      `json:"description,omitempty"`
	Language           string      `json:"language,omitempty"`
	DurationMS         int64       `json:"duration_ms,omitempty"`
	DurationSeconds    int64       `json:"duration_seconds,omitempty"`
	PublicationDate    string      `json:"publication_date,omitempty"`
	PublicationDateRaw string      `json:"publication_date_raw,omitempty"`
	EmissionDate       string      `json:"emission_date,omitempty"`
	EmissionDateRaw    string      `json:"emission_date_raw,omitempty"`
	ExpirationDate     string      `json:"expiration_date,omitempty"`
	ExpirationDateRaw  string      `json:"expiration_date_raw,omitempty"`
	AgeRange           string      `json:"age_range,omitempty"`
	Program            *ProgramRef `json:"program,omitempty"`
	PubState           *PubState   `json:"pub_state,omitempty"`
	HTMLURL            string      `json:"html_url,omitempty"`
	HTMLShortURL       string      `json:"html_short_url,omitempty"`
	URI                string      `json:"uri,omitempty"`
}

// VideoListResult is the normalized response for listing RTVE videos.
type VideoListResult struct {
	ProgramID string   `json:"program_id,omitempty"`
	Page      PageInfo `json:"page"`
	Videos    []Video  `json:"videos"`
	Warnings  []string `json:"warnings,omitempty"`
	Source    string   `json:"source"`
}

// Program is a normalized RTVE program item.
type Program struct {
	ID                  string      `json:"id"`
	UID                 string      `json:"uid,omitempty"`
	Name                string      `json:"name,omitempty"`
	Title               string      `json:"title"`
	LongTitle           string      `json:"long_title,omitempty"`
	Description         string      `json:"description,omitempty"`
	Permalink           string      `json:"permalink,omitempty"`
	Language            string      `json:"language,omitempty"`
	LanguageOriginal    string      `json:"language_original,omitempty"`
	AgeRange            string      `json:"age_range,omitempty"`
	PublicationDate     string      `json:"publication_date,omitempty"`
	PublicationDateRaw  string      `json:"publication_date_raw,omitempty"`
	ModificationDate    string      `json:"modification_date,omitempty"`
	ModificationDateRaw string      `json:"modification_date_raw,omitempty"`
	OutOfEmission       *bool       `json:"out_of_emission,omitempty"`
	Channel             *ChannelRef `json:"channel,omitempty"`
	PubState            *PubState   `json:"pub_state,omitempty"`
	HTMLURL             string      `json:"html_url,omitempty"`
	HTMLShortURL        string      `json:"html_short_url,omitempty"`
	URI                 string      `json:"uri,omitempty"`
}

// ProgramListResult is the normalized response for listing RTVE programs.
type ProgramListResult struct {
	Page     PageInfo  `json:"page"`
	Programs []Program `json:"programs"`
	Warnings []string  `json:"warnings,omitempty"`
	Source   string    `json:"source"`
}

// NewsArticle is a normalized RTVE news item.
type NewsArticle struct {
	ID                  string    `json:"id"`
	Title               string    `json:"title"`
	LongTitle           string    `json:"long_title,omitempty"`
	AnteTitle           string    `json:"ante_title,omitempty"`
	Summary             string    `json:"summary,omitempty"`
	Text                string    `json:"text,omitempty"`
	Category            string    `json:"category,omitempty"`
	Author              string    `json:"author,omitempty"`
	Language            string    `json:"language,omitempty"`
	PublicationDate     string    `json:"publication_date,omitempty"`
	PublicationDateRaw  string    `json:"publication_date_raw,omitempty"`
	ModificationDate    string    `json:"modification_date,omitempty"`
	ModificationDateRaw string    `json:"modification_date_raw,omitempty"`
	PubState            *PubState `json:"pub_state,omitempty"`
	HTMLURL             string    `json:"html_url,omitempty"`
	HTMLShortURL        string    `json:"html_short_url,omitempty"`
	URI                 string    `json:"uri,omitempty"`
}

// NewsListResult is the normalized response for listing RTVE news articles.
type NewsListResult struct {
	Page     PageInfo      `json:"page"`
	Articles []NewsArticle `json:"articles"`
	Warnings []string      `json:"warnings,omitempty"`
	Source   string        `json:"source"`
}

// Channel represents a normalized RTVE channel (cadena) or media group (medio).
type Channel struct {
	ID           string `json:"id"`
	UID          string `json:"uid,omitempty"`
	Title        string `json:"title"`
	Permalink    string `json:"permalink,omitempty"`
	HTMLURL      string `json:"html_url,omitempty"`
	HTMLShortURL string `json:"html_short_url,omitempty"`
	MedioRef     string `json:"medio_ref,omitempty"`
	URI          string `json:"uri,omitempty"`
}

// ChannelListResult is the normalized response for listing RTVE channels or media groups.
type ChannelListResult struct {
	Kind               string    `json:"kind"`
	Count              int       `json:"count"`
	FetchedCount       int       `json:"fetched_count"`
	PagesFetched       int       `json:"pages_fetched"`
	Total              *int      `json:"total,omitempty"`
	TotalPages         *int      `json:"total_pages,omitempty"`
	PartialCatalog     bool      `json:"partial_catalog,omitempty"`
	FilteredClientSide bool      `json:"filtered_client_side,omitempty"`
	FilterQuery        string    `json:"filter_query,omitempty"`
	FilterScope        string    `json:"filter_scope,omitempty"`
	Channels           []Channel `json:"channels"`
	Warnings           []string  `json:"warnings,omitempty"`
	Source             string    `json:"source"`
}

// SubtitleCue represents a single timed WebVTT cue.
type SubtitleCue struct {
	Index   int    `json:"index"`
	Start   string `json:"start"`
	End     string `json:"end"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// SubtitleTrack represents one parsed WebVTT subtitle language track.
type SubtitleTrack struct {
	Lang     string        `json:"lang"`
	Src      string        `json:"src"`
	CueCount int           `json:"cue_count"`
	Text     string        `json:"text"`
	Cues     []SubtitleCue `json:"cues,omitempty"`
}

// SubtitlesResult is the normalized response for video subtitles.
type SubtitlesResult struct {
	VideoID            string          `json:"video_id"`
	RequestedLang      string          `json:"requested_lang,omitempty"`
	AvailableLanguages []string        `json:"available_languages"`
	TrackCount         int             `json:"track_count"`
	Tracks             []SubtitleTrack `json:"tracks"`
	Warnings           []string        `json:"warnings,omitempty"`
	Source             string          `json:"source"`
}

// ListOptions controls pagination and client-side page filtering.
type ListOptions struct {
	Size   int
	Page   int
	Filter string
}

// VideoListOptions controls listing videos (global or scoped to one program).
type VideoListOptions struct {
	Size      int
	Page      int
	ProgramID string
	Filter    string
}

// ChannelListOptions controls listing channels or media groups.
type ChannelListOptions struct {
	Media  bool
	Filter string
}

// SubtitleOptions controls subtitle language selection and output granularity.
type SubtitleOptions struct {
	Lang     string // "", "es", "en", "gl", "ca", "eu", "es-419", or "all"
	TextOnly bool
}

// ValidationError signals invalid caller arguments (CLI exit 2, MCP -32602).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError signals that a video, program, or subtitle track was not found (CLI exit 3).
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError signals network, HTTP, rate-limit, redirect, SSRF, or malformed upstream failures (CLI exit 1).
type UpstreamError struct {
	StatusCode int
	Blocked    bool
	RetryAfter string
	Message    string
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Blocked {
		return fmt.Sprintf("upstream rate-limited or blocked request (HTTP %d)", e.StatusCode)
	}
	return fmt.Sprintf("upstream error (HTTP %d)", e.StatusCode)
}

type rawPage[T any] struct {
	Items       []T
	Number      *int
	Size        *int
	Offset      *int
	Total       *int
	TotalPages  *int
	NumElements *int
}

type rawProgramInfo struct {
	ID      OptionalFlexID `json:"id"`
	Title   string         `json:"title"`
	HTMLURL string         `json:"htmlUrl"`
}

type rawPubState struct {
	Code        string `json:"code"`
	Description string `json:"description"`
}

type rawChannelRef struct {
	ID        OptionalFlexID `json:"id"`
	UID       string         `json:"uid"`
	Title     string         `json:"title"`
	Permalink string         `json:"permalink"`
	HTMLURL   string         `json:"htmlUrl"`
}

type rawVideo struct {
	ID               FlexID          `json:"id"`
	Title            string          `json:"title"`
	LongTitle        string          `json:"longTitle"`
	ShortTitle       string          `json:"shortTitle"`
	Description      string          `json:"description"`
	ShortDescription string          `json:"shortDescription"`
	Language         string          `json:"language"`
	Duration         int64           `json:"duration"`
	PublicationDate  string          `json:"publicationDate"`
	DateOfEmission   string          `json:"dateOfEmission"`
	ExpirationDate   string          `json:"expirationDate"`
	AgeRange         string          `json:"ageRange"`
	ProgramInfo      *rawProgramInfo `json:"programInfo"`
	PubState         *rawPubState    `json:"pubState"`
	HTMLURL          string          `json:"htmlUrl"`
	HTMLShortURL     string          `json:"htmlShortUrl"`
	URI              string          `json:"uri"`
}

type rawProgram struct {
	ID               FlexID         `json:"id"`
	UID              string         `json:"uid"`
	Name             string         `json:"name"`
	Title            string         `json:"title"`
	LongTitle        string         `json:"longTitle"`
	Description      string         `json:"description"`
	LongDescription  string         `json:"longDescription"`
	Permalink        string         `json:"permalink"`
	Language         string         `json:"language"`
	LanguageOriginal string         `json:"languageOriginal"`
	AgeRange         string         `json:"ageRange"`
	PublicationDate  string         `json:"publicationDate"`
	ModificationDate string         `json:"modificationDate"`
	OutOfEmission    *bool          `json:"outOfEmission"`
	Channel          *rawChannelRef `json:"channel"`
	PubState         *rawPubState   `json:"pubState"`
	HTMLURL          string         `json:"htmlUrl"`
	HTMLShortURL     string         `json:"htmlShortUrl"`
	URI              string         `json:"uri"`
}

type rawSign struct {
	Firma string `json:"firma"`
}

type rawNews struct {
	ID               FlexID       `json:"id"`
	Title            string       `json:"title"`
	LongTitle        string       `json:"longTitle"`
	AnteTitle        string       `json:"anteTitle"`
	Summary          string       `json:"summary"`
	FrontSummary     string       `json:"frontSummary"`
	Text             string       `json:"text"`
	MainCategory     string       `json:"mainCategory"`
	Language         string       `json:"language"`
	PublicationDate  string       `json:"publicationDate"`
	ModificationDate string       `json:"modificationDate"`
	Sign             *rawSign     `json:"sign"`
	PubState         *rawPubState `json:"pubState"`
	HTMLURL          string       `json:"htmlUrl"`
	HTMLShortURL     string       `json:"htmlShortUrl"`
	URI              string       `json:"uri"`
}

type rawChannel struct {
	ID           FlexID `json:"id"`
	UID          string `json:"uid"`
	Title        string `json:"title"`
	Permalink    string `json:"permalink"`
	HTMLURL      string `json:"htmlUrl"`
	HTMLShortURL string `json:"htmlShortUrl"`
	MedioRef     string `json:"medioRef"`
	URI          string `json:"uri"`
}

type rawSubtitleItem struct {
	Src  string `json:"src"`
	Lang string `json:"lang"`
}

// ParseExactJSONInt64 validates strict RFC 8259 JSON number grammar and parses an exact
// int64 without float64 precision loss, underflow-to-zero, or overflow wrap.
// Resource bounds: token length <= 64 bytes and decimal exponent within [-30, +30].
func ParseExactJSONInt64(trimmed []byte) (int64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid integer token")
	}
	if !isStrictJSONNumber(trimmed) {
		return 0, fmt.Errorf("expected valid JSON number")
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		v, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("integer out of range")
		}
		return v, nil
	}
	s := string(trimmed)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp > 30 || exp < -30 {
			return 0, fmt.Errorf("integer exponent out of supported range")
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid numeric token")
	}
	if !rat.IsInt() {
		return 0, fmt.Errorf("number is not an integer")
	}
	num := rat.Num()
	if !num.IsInt64() {
		return 0, fmt.Errorf("integer out of int64 range")
	}
	return num.Int64(), nil
}

func isStrictJSONNumber(b []byte) bool {
	i := 0
	n := len(b)
	if i < n && b[i] == '-' {
		i++
	}
	if i >= n {
		return false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i == n
}
