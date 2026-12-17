package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

// sanitizeText removes ANSI escape sequences (CSI/OSC/ESC), ASCII/C1 control chars,
// Unicode BiDi overrides/isolates/marks, and Unicode line/paragraph separators.
func sanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			if i+1 < len(runes) {
				next := runes[i+1]
				if next == '[' {
					i += 2
					for i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e) {
						i++
					}
					continue
				}
				if next == ']' {
					i += 2
					for i < len(runes) {
						if runes[i] == 0x07 {
							break
						}
						if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
							i++
							break
						}
						i++
					}
					continue
				}
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		if r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	// M15: Escape DEL, C1, BiDi, and Unicode line/paragraph controls in JSON stdout
	// so decoded JSON strings remain identical while raw stdout stays terminal/log safe.
	_, err := w.Write(escapeJSONDisplayControls(buf.Bytes()))
	return err
}

func fallbackDash(s string) string {
	c := sanitizeText(strings.TrimSpace(s))
	if c == "" {
		return "-"
	}
	return c
}

func formatDuration(sec int64) string {
	if sec <= 0 {
		return "-"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func shortDate(rfc, raw string) string {
	if len(rfc) >= 16 {
		return sanitizeText(rfc[:10] + " " + rfc[11:16])
	}
	return fallbackDash(raw)
}

func formatPageTotalSuffix(p rtve.PageInfo) string {
	if p.Total != nil {
		return fmt.Sprintf("; upstream total %d", *p.Total)
	}
	if p.UpstreamRemainingTotal != nil {
		return fmt.Sprintf("; upstream remaining from offset %d", *p.UpstreamRemainingTotal)
	}
	return ""
}

func renderVideosHuman(w io.Writer, res *rtve.VideoListResult) error {
	var buf bytes.Buffer
	totalSuffix := formatPageTotalSuffix(res.Page)
	header := fmt.Sprintf("RTVE Videos (page %d, size %d, showing %d of %d fetched%s)",
		res.Page.Page, res.Page.Size, res.Page.Returned, res.Page.FetchedOnPage, totalSuffix)
	if res.ProgramID != "" {
		header = fmt.Sprintf("RTVE Program %s Videos (page %d, size %d, showing %d of %d fetched%s)",
			sanitizeText(res.ProgramID), res.Page.Page, res.Page.Size, res.Page.Returned, res.Page.FetchedOnPage, totalSuffix)
	}
	fmt.Fprintln(&buf, header)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(warn))
	}
	if len(res.Videos) == 0 {
		fmt.Fprintln(&buf, "No videos match the current query.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-10s  %-16s  %8s  %-22s  %s\n", "ID", "PUBLISHED", "DURATION", "PROGRAM", "TITLE")
	for _, v := range res.Videos {
		prog := "-"
		if v.Program != nil && v.Program.Title != "" {
			prog = truncate(sanitizeText(v.Program.Title), 22)
		}
		fmt.Fprintf(&buf, "%-10s  %-16s  %8s  %-22s  %s\n",
			sanitizeText(v.ID),
			shortDate(v.PublicationDate, v.PublicationDateRaw),
			formatDuration(v.DurationSeconds),
			prog,
			sanitizeText(v.Title),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderVideoDetailHuman(w io.Writer, v *rtve.Video) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Video %s — %s\n", sanitizeText(v.ID), sanitizeText(v.Title))
	if v.LongTitle != "" && v.LongTitle != v.Title {
		fmt.Fprintf(&buf, "Long title:   %s\n", sanitizeText(v.LongTitle))
	}
	if v.Program != nil {
		fmt.Fprintf(&buf, "Program:      %s (id %s)\n", sanitizeText(v.Program.Title), sanitizeText(v.Program.ID))
	}
	fmt.Fprintf(&buf, "Published:    %s\n", fallbackDash(v.PublicationDate))
	fmt.Fprintf(&buf, "Duration:     %s (%d ms)\n", formatDuration(v.DurationSeconds), v.DurationMS)
	fmt.Fprintf(&buf, "Language:     %s\n", fallbackDash(v.Language))
	if v.AgeRange != "" {
		fmt.Fprintf(&buf, "Age rating:   %s\n", sanitizeText(v.AgeRange))
	}
	if v.PubState != nil {
		fmt.Fprintf(&buf, "State:        %s (%s)\n", fallbackDash(v.PubState.Code), fallbackDash(v.PubState.Description))
	}
	if v.HTMLURL != "" {
		fmt.Fprintf(&buf, "URL:          %s\n", sanitizeText(v.HTMLURL))
	}
	if v.Description != "" {
		fmt.Fprintf(&buf, "Description:  %s\n", sanitizeText(v.Description))
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderSubtitlesHuman(w io.Writer, res *rtve.SubtitlesResult, textOnly bool) error {
	var buf bytes.Buffer
	if textOnly {
		for i, tr := range res.Tracks {
			if len(res.Tracks) > 1 {
				if i > 0 {
					fmt.Fprintln(&buf)
				}
				fmt.Fprintf(&buf, "=== [%s] ===\n", sanitizeText(tr.Lang))
			}
			for _, line := range strings.Split(tr.Text, "\n") {
				fmt.Fprintln(&buf, sanitizeText(line))
			}
		}
		_, err := w.Write(buf.Bytes())
		return err
	}

	fmt.Fprintf(&buf, "RTVE Subtitles — Video %s (available: %s)\n",
		sanitizeText(res.VideoID), sanitizeText(strings.Join(res.AvailableLanguages, ", ")))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(warn))
	}
	for _, tr := range res.Tracks {
		fmt.Fprintf(&buf, "\nTrack [%s] — %d cue(s)\n", sanitizeText(tr.Lang), tr.CueCount)
		for _, cue := range tr.Cues {
			fmt.Fprintf(&buf, "  [%s --> %s] %s\n", sanitizeText(cue.Start), sanitizeText(cue.End), sanitizeText(cue.Text))
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderProgramsHuman(w io.Writer, res *rtve.ProgramListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "RTVE Programs (page %d, size %d, showing %d of %d fetched%s)\n",
		res.Page.Page, res.Page.Size, res.Page.Returned, res.Page.FetchedOnPage, formatPageTotalSuffix(res.Page))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(warn))
	}
	if len(res.Programs) == 0 {
		fmt.Fprintln(&buf, "No programs match the current query.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-10s  %-14s  %-4s  %s\n", "ID", "CHANNEL", "LANG", "TITLE")
	for _, p := range res.Programs {
		ch := "-"
		if p.Channel != nil && p.Channel.Title != "" {
			ch = truncate(sanitizeText(p.Channel.Title), 14)
		}
		fmt.Fprintf(&buf, "%-10s  %-14s  %-4s  %s\n",
			sanitizeText(p.ID),
			ch,
			fallbackDash(p.Language),
			sanitizeText(p.Title),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderProgramDetailHuman(w io.Writer, p *rtve.Program) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Program %s — %s\n", sanitizeText(p.ID), sanitizeText(p.Title))
	if p.UID != "" {
		fmt.Fprintf(&buf, "UID:          %s\n", sanitizeText(p.UID))
	}
	if p.Channel != nil {
		fmt.Fprintf(&buf, "Channel:      %s (id %s)\n", sanitizeText(p.Channel.Title), sanitizeText(p.Channel.ID))
	}
	fmt.Fprintf(&buf, "Language:     %s\n", fallbackDash(p.Language))
	if p.AgeRange != "" {
		fmt.Fprintf(&buf, "Age rating:   %s\n", sanitizeText(p.AgeRange))
	}
	if p.HTMLURL != "" {
		fmt.Fprintf(&buf, "URL:          %s\n", sanitizeText(p.HTMLURL))
	}
	if p.Description != "" {
		fmt.Fprintf(&buf, "Description:  %s\n", sanitizeText(p.Description))
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderNewsHuman(w io.Writer, res *rtve.NewsListResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "RTVE News (page %d, size %d, showing %d of %d fetched%s)\n",
		res.Page.Page, res.Page.Size, res.Page.Returned, res.Page.FetchedOnPage, formatPageTotalSuffix(res.Page))
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(warn))
	}
	if len(res.Articles) == 0 {
		fmt.Fprintln(&buf, "No news articles match the current query.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-10s  %-16s  %-24s  %s\n", "ID", "PUBLISHED", "CATEGORY", "TITLE")
	for _, a := range res.Articles {
		fmt.Fprintf(&buf, "%-10s  %-16s  %-24s  %s\n",
			sanitizeText(a.ID),
			shortDate(a.PublicationDate, a.PublicationDateRaw),
			truncate(fallbackDash(a.Category), 24),
			sanitizeText(a.Title),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderChannelsHuman(w io.Writer, res *rtve.ChannelListResult) error {
	var buf bytes.Buffer
	label := "Channels"
	if res.Kind == "media" {
		label = "Media Groups"
	}
	totalSuffix := ""
	if res.Total != nil {
		totalSuffix = fmt.Sprintf("; upstream total %d", *res.Total)
	}
	fmt.Fprintf(&buf, "RTVE %s (showing %d of %d fetched%s)\n", label, res.Count, res.FetchedCount, totalSuffix)
	for _, warn := range res.Warnings {
		fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(warn))
	}
	if len(res.Channels) == 0 {
		fmt.Fprintln(&buf, "No entries match the current query.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-8s  %-14s  %-24s  %s\n", "ID", "UID", "TITLE", "URL")
	for _, ch := range res.Channels {
		fmt.Fprintf(&buf, "%-8s  %-14s  %-24s  %s\n",
			sanitizeText(ch.ID),
			truncate(fallbackDash(ch.UID), 14),
			truncate(sanitizeText(ch.Title), 24),
			fallbackDash(ch.HTMLURL),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}
