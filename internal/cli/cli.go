package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/AbrahamCete/rtve-cli/internal/rtve"
)

const defaultCommandTimeout = 25 * time.Second

// App encapsulates CLI dependencies for testable execution.
type App struct {
	Version string
	Client  *rtve.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *rtve.Client, in io.Reader, out io.Writer) error
}

// strictDecimalFlag enforces strict base-10 positive integer grammar (no 0, 010, 0x10, 1_0, +1)
// and validates range [min, max] on EVERY occurrence (M07, L03).
type strictDecimalFlag struct {
	name string
	val  int
	min  int
	max  int
}

func (f *strictDecimalFlag) String() string { return strconv.Itoa(f.val) }

func (f *strictDecimalFlag) Set(raw string) error {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return fmt.Errorf("--%s must be a base-10 integer between %d and %d", f.name, f.min, f.max)
	}
	if len(raw) > 1 && raw[0] == '0' {
		return fmt.Errorf("--%s must be a base-10 integer without leading zeros (got %q)", f.name, raw)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return fmt.Errorf("--%s must be a base-10 integer between %d and %d (got %q)", f.name, f.min, f.max, raw)
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < int64(f.min) || n > int64(f.max) {
		return fmt.Errorf("--%s must be between %d and %d (got %q)", f.name, f.min, f.max, raw)
	}
	f.val = int(n)
	return nil
}

// validatedStringFlag validates EVERY occurrence of a string flag during parsing (L03),
// preventing a later valid flag from masking an earlier empty or invalid occurrence.
type validatedStringFlag struct {
	name     string
	val      string
	validate func(string) (string, error)
}

func (f *validatedStringFlag) String() string { return f.val }

func (f *validatedStringFlag) Set(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("--%s must not be empty", f.name)
	}
	if f.validate != nil {
		v, err := f.validate(raw)
		if err != nil {
			return err
		}
		f.val = v
		return nil
	}
	f.val = raw
	return nil
}

// positiveDurationFlag validates positive Go durations on EVERY occurrence (L03).
type positiveDurationFlag struct {
	name string
	val  time.Duration
}

func (f *positiveDurationFlag) String() string { return f.val.String() }

func (f *positiveDurationFlag) Set(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("--%s must not be empty", f.name)
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid --%s %q: %v", f.name, raw, err)
	}
	if d <= 0 {
		return fmt.Errorf("--%s must be greater than 0", f.name)
	}
	f.val = d
	return nil
}

// Run executes the CLI command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = rtve.NewClient()
	}
	if a.Version == "" {
		a.Version = "dev"
	}

	if len(args) == 0 {
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return writeError(a.Stderr, EffectiveHumanFlag(rest), &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q for %s", rest[0], cmd)})
		}
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	case "help":
		return a.runHelp(rest)
	case "version", "--version":
		return a.runVersion(rest)
	case "videos":
		return a.runVideos(ctx, rest)
	case "video":
		return a.runVideo(ctx, rest)
	case "subtitles":
		return a.runSubtitles(ctx, rest)
	case "programs":
		return a.runPrograms(ctx, rest)
	case "program":
		return a.runProgram(ctx, rest)
	case "news":
		return a.runNews(ctx, rest)
	case "channels":
		return a.runChannels(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	default:
		return writeError(a.Stderr, EffectiveHumanFlag(args), &rtve.ValidationError{Message: fmt.Sprintf("unknown command %q (run 'rtve help' for usage)", cmd)})
	}
}

func (a *App) runHelp(args []string) int {
	if len(args) == 0 {
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}
	if len(args) > 1 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &rtve.ValidationError{Message: "help accepts at most one command name"})
	}
	if strings.HasPrefix(args[0], "-") {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &rtve.ValidationError{Message: fmt.Sprintf("unknown flag %q for help", args[0])})
	}
	text, ok := commandHelpText(args[0])
	if !ok {
		return writeError(a.Stderr, false, &rtve.ValidationError{Message: fmt.Sprintf("unknown help topic %q", args[0])})
	}
	if _, err := io.WriteString(a.Stdout, text); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVersion(args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("version")
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, nil)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}
	if human {
		if _, err := fmt.Fprintf(a.Stdout, "rtve-cli %s\n", sanitizeText(a.Version)); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, map[string]string{"name": "rtve-cli", "version": a.Version}); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &rtve.ValidationError{Message: fmt.Sprintf("mcp does not accept arguments (got %q)", args[0])})
	}
	if a.RunMCP == nil {
		return writeError(a.Stderr, false, fmt.Errorf("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVideos(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("videos")
	sizeFlag := &strictDecimalFlag{name: "size", val: 20, min: 1, max: 60}
	pageFlag := &strictDecimalFlag{name: "page", val: 1, min: 1, max: 10000}
	programFlag := &validatedStringFlag{
		name: "program",
		validate: func(s string) (string, error) {
			return rtve.ValidateID(s, "program_id")
		},
	}
	filterFlag := &validatedStringFlag{
		name: "filter",
		validate: func(s string) (string, error) {
			return rtve.ValidateFilter(s, false)
		},
	}
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var human bool

	fs.Var(sizeFlag, "size", "items per page (1-60)")
	fs.Var(pageFlag, "page", "1-based page number (translated to offset)")
	fs.Var(programFlag, "program", "optional numeric RTVE program ID")
	fs.Var(filterFlag, "filter", "optional client-side filter on the fetched page")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--size": true, "-size": true,
		"--page": true, "-page": true,
		"--program": true, "-program": true,
		"--filter": true, "-filter": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}

	opts := rtve.VideoListOptions{
		Size:      sizeFlag.val,
		Page:      pageFlag.val,
		ProgramID: programFlag.val,
		Filter:    filterFlag.val,
	}
	if _, err := rtve.ValidateVideoListOptions(opts); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	res, err := a.Client.ListVideos(reqCtx, opts)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderVideosHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVideo(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("video")
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, map[string]bool{"--timeout": true, "-timeout": true})
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: "video requires exactly one numeric <id> argument"})
	}
	if _, err := rtve.ValidateID(pos[0], "video id"); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	v, err := a.Client.GetVideo(reqCtx, pos[0])
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderVideoDetailHuman(a.Stdout, v); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, v); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runSubtitles(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("subtitles")
	langFlag := &validatedStringFlag{
		name:     "lang",
		validate: rtve.ValidateLang,
	}
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var (
		textOnly bool
		human    bool
	)
	fs.Var(langFlag, "lang", "language code (e.g. es, en, gl, ca, eu, es-419) or 'all'")
	fs.BoolVar(&textOnly, "text", false, "omit per-cue timestamps and emit plain transcript text")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	boolFlags := map[string]bool{
		"--human": true, "-human": true,
		"--text": true, "-text": true,
	}
	valFlags := map[string]bool{
		"--lang": true, "-lang": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: "subtitles requires exactly one numeric <video-id> argument"})
	}
	if _, err := rtve.ValidateID(pos[0], "video_id"); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	res, err := a.Client.GetSubtitles(reqCtx, pos[0], rtve.SubtitleOptions{Lang: langFlag.val, TextOnly: textOnly})
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		// L06: In --human --text mode, keep transcript stdout clean while emitting truncation warnings on sanitized stderr.
		if textOnly && len(res.Warnings) > 0 {
			for _, warn := range res.Warnings {
				_, _ = fmt.Fprintf(a.Stderr, "Warning: %s\n", sanitizeText(warn))
			}
		}
		if err := renderSubtitlesHuman(a.Stdout, res, textOnly); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runPrograms(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("programs")
	sizeFlag := &strictDecimalFlag{name: "size", val: 20, min: 1, max: 60}
	pageFlag := &strictDecimalFlag{name: "page", val: 1, min: 1, max: 10000}
	filterFlag := &validatedStringFlag{
		name: "filter",
		validate: func(s string) (string, error) {
			return rtve.ValidateFilter(s, false)
		},
	}
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var human bool

	fs.Var(sizeFlag, "size", "items per page (1-60)")
	fs.Var(pageFlag, "page", "1-based page number (sent as page=N to programas.json)")
	fs.Var(filterFlag, "filter", "optional client-side filter on the fetched page")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--size": true, "-size": true,
		"--page": true, "-page": true,
		"--filter": true, "-filter": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}

	opts := rtve.ListOptions{Size: sizeFlag.val, Page: pageFlag.val, Filter: filterFlag.val}
	if _, err := rtve.ValidateListOptions(opts); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	res, err := a.Client.ListPrograms(reqCtx, opts)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderProgramsHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runProgram(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("program")
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, map[string]bool{"--timeout": true, "-timeout": true})
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: "program requires exactly one numeric <id> argument"})
	}
	if _, err := rtve.ValidateID(pos[0], "program id"); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	p, err := a.Client.GetProgram(reqCtx, pos[0])
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderProgramDetailHuman(a.Stdout, p); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, p); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runNews(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("news")
	sizeFlag := &strictDecimalFlag{name: "size", val: 20, min: 1, max: 60}
	pageFlag := &strictDecimalFlag{name: "page", val: 1, min: 1, max: 10000}
	filterFlag := &validatedStringFlag{
		name: "filter",
		validate: func(s string) (string, error) {
			return rtve.ValidateFilter(s, false)
		},
	}
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var human bool

	fs.Var(sizeFlag, "size", "items per page (1-60)")
	fs.Var(pageFlag, "page", "1-based page number (translated to offset)")
	fs.Var(filterFlag, "filter", "optional client-side filter on the fetched page")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--size": true, "-size": true,
		"--page": true, "-page": true,
		"--filter": true, "-filter": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}

	opts := rtve.ListOptions{Size: sizeFlag.val, Page: pageFlag.val, Filter: filterFlag.val}
	if _, err := rtve.ValidateListOptions(opts); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	res, err := a.Client.ListNews(reqCtx, opts)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderNewsHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runChannels(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("channels")
	filterFlag := &validatedStringFlag{
		name: "filter",
		validate: func(s string) (string, error) {
			return rtve.ValidateFilter(s, false)
		},
	}
	timeoutFlag := &positiveDurationFlag{name: "timeout", val: defaultCommandTimeout}
	var (
		media bool
		human bool
	)
	fs.BoolVar(&media, "media", false, "list RTVE media groups (medios.json) instead of channels (cadenas.json)")
	fs.Var(filterFlag, "filter", "optional client-side filter on the fetched catalog")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.Var(timeoutFlag, "timeout", "request timeout")

	boolFlags := map[string]bool{
		"--human": true, "-human": true,
		"--media": true, "-media": true,
	}
	valFlags := map[string]bool{
		"--filter": true, "-filter": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &rtve.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}

	opts := rtve.ChannelListOptions{Media: media, Filter: filterFlag.val}
	if _, err := rtve.ValidateChannelListOptions(opts); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeoutFlag.val)
	defer cancel()
	res, err := a.Client.ListChannels(reqCtx, opts)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderChannelsHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// EffectiveHumanFlag mirrors Go's flag bool parsing (strconv.ParseBool, respecting "--")
// so parse-error and early-env-error formatting match success formatting identically.
func EffectiveHumanFlag(args []string) bool {
	human := false
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if tok == "--human" || tok == "-human" {
			human = true
			continue
		}
		if strings.HasPrefix(tok, "--human=") || strings.HasPrefix(tok, "-human=") {
			idx := strings.IndexByte(tok, '=')
			if v, err := strconv.ParseBool(tok[idx+1:]); err == nil {
				human = v
			}
		}
	}
	return human
}

// parseFlags allows flags and positional arguments in any order, strictly enforces "--",
// rejects option-looking tokens after value-taking flags, and delegates per-occurrence
// validation to typed flag.Value implementations (M07, L03).
func parseFlags(fs *flag.FlagSet, args []string, boolFlags, valFlags map[string]bool) ([]string, error) {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			posArgs = append(posArgs, tok)
			continue
		}
		if tok == "-h" || tok == "--help" {
			return nil, &rtve.ValidationError{Message: fmt.Sprintf("run 'rtve help %s' for command usage", fs.Name())}
		}
		if strings.Contains(tok, "=") {
			flagArgs = append(flagArgs, tok)
			continue
		}
		if boolFlags[tok] {
			flagArgs = append(flagArgs, tok)
			continue
		}
		if valFlags[tok] {
			if i+1 >= len(args) {
				return nil, &rtve.ValidationError{Message: fmt.Sprintf("flag %s requires a value", tok)}
			}
			next := args[i+1]
			if next == "--" || (strings.HasPrefix(next, "-") && next != "-") {
				return nil, &rtve.ValidationError{Message: fmt.Sprintf("flag %s requires a value (got option %q; pass %s=%s for a literal leading dash)", tok, next, tok, next)}
			}
			flagArgs = append(flagArgs, tok, next)
			i++
			continue
		}
		return nil, &rtve.ValidationError{Message: fmt.Sprintf("unknown flag %q", tok)}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, &rtve.ValidationError{Message: err.Error()}
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

func writeUsage(w io.Writer) error {
	const usage = `rtve — Spain RTVE public REST API CLI & read-only stdio MCP server

Usage:
  rtve <command> [arguments] [flags]

Commands:
  videos                          List RTVE videos (global or scoped to --program <id>)
  video <id>                      Fetch metadata for one RTVE video by numeric ID
  subtitles <video-id>            Download and parse WebVTT subtitles (es/en/gl/ca/eu)
  programs                        List RTVE programs
  program <id>                    Fetch metadata for one RTVE program by numeric ID
  news                            List RTVE news articles
  channels                        List RTVE channels (cadenas) or media groups (--media)
  mcp                             Run read-only JSON-RPC 2.0 MCP server over stdio
  version                         Print CLI version
  help [command]                  Show general or per-command help (plain text)

Common flags:
  --human                         Terminal-safe human output (default: JSON on data & version commands)
  --timeout <duration>            Request timeout (default: 25s)

Exit codes:
  0  Success
  1  Upstream, network, rate-limit (403/429), malformed response, or stdout write error
  2  Invalid arguments, flags, IDs, or invalid RTVE_BASE_URL
  3  Video, program, or subtitle track not found
`
	_, err := io.WriteString(w, usage)
	return err
}

func commandHelpText(cmd string) (string, bool) {
	switch cmd {
	case "videos":
		return "Usage: rtve videos [--size 1..60] [--page 1..10000] [--program <id>] [--filter <text>] [--human] [--timeout 25s]\n" +
			"List RTVE videos (default size 20, page 1). Pagination sends size & offset=(page-1)*size.\n" +
			"Note: when offset > 0, RTVE reports remaining items/pages from offset (surfaced as upstream_remaining_total/upstream_remaining_pages with a warning).\n" +
			"Note: --filter (max 200 chars) filters the fetched page client-side (RTVE ignores server-side search).\n", true
	case "video":
		return "Usage: rtve video <id> [--human] [--timeout 25s]\n" +
			"Fetch detailed metadata for one RTVE video by numeric ID.\n", true
	case "subtitles":
		return "Usage: rtve subtitles <video-id> [--lang <code|all>] [--text] [--human] [--timeout 25s]\n" +
			"Download and parse same-origin WebVTT subtitle tracks from RTVE (/resources/vtt/*.vtt).\n" +
			"Defaults to 'es' if available (otherwise falls back to first track with a warning); --lang all downloads up to 20 tracks (16 MiB total cap).\n" +
			"Use --text to omit per-cue timestamps (warnings go to stderr in --human --text mode).\n", true
	case "programs":
		return "Usage: rtve programs [--size 1..60] [--page 1..10000] [--filter <text>] [--human] [--timeout 25s]\n" +
			"List RTVE programs (default size 20, page 1). Pagination sends page=N&size=S (programas.json ignores offset).\n" +
			"Note: --filter (max 200 chars) filters the fetched page client-side.\n", true
	case "program":
		return "Usage: rtve program <id> [--human] [--timeout 25s]\n" +
			"Fetch detailed metadata for one RTVE program by numeric ID.\n", true
	case "news":
		return "Usage: rtve news [--size 1..60] [--page 1..10000] [--filter <text>] [--human] [--timeout 25s]\n" +
			"List RTVE news articles (default size 20, page 1). Pagination sends size & offset=(page-1)*size.\n" +
			"Note: --filter (max 200 chars) filters the fetched page client-side.\n", true
	case "channels":
		return "Usage: rtve channels [--media] [--filter <text>] [--human] [--timeout 25s]\n" +
			"List RTVE broadcast channels (cadenas.json) or media groups (--media -> medios.json), paginating across catalog pages (up to 20 pages / 500 items).\n" +
			"Note: --filter (max 200 chars) filters the fetched catalog client-side.\n", true
	case "mcp":
		return "Usage: rtve mcp\nRun the strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout.\n", true
	case "version":
		return "Usage: rtve version [--human]\nPrint the CLI version.\n", true
	case "help":
		return "Usage: rtve help [command]\nShow general usage or help for a command: videos, video, subtitles, programs, program, news, channels, mcp, version, help.\n", true
	default:
		return "", false
	}
}
