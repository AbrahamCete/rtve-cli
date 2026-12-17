# rtve-cli

Zero-dependency Go CLI and strictly read-only stdio MCP server for Spain's public broadcaster **RTVE** REST JSON API (`www.rtve.es/api`) — videos, programs, news, broadcast channels and media groups, and multilingual WebVTT subtitles (`es`, `en`, `gl`, `ca`, `eu`).

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` standalone binaries (statically linked on Linux; linked only to standard OS libraries on macOS and Windows) with embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

## Quick start

```bash
go install github.com/AbrahamCete/rtve-cli/cmd/rtve@latest

# Latest RTVE videos (JSON by default; pass --human for terminal-safe output)
rtve videos --size 5 --human

# Videos belonging to one program (by numeric program ID)
rtve videos --program 141390 --size 5 --human

# Fetch metadata for one video
rtve video 17364801 --human

# Download and parse WebVTT subtitles (defaults to Spanish if available)
rtve subtitles 17364801 --lang es --human
rtve subtitles 17364801 --lang es --text --human
rtve subtitles 17364801 --lang all

# Browse RTVE programs, news, broadcast channels, and media groups
rtve programs --size 5 --page 2 --human
rtve program 1032696 --human
rtve news --size 5 --human
rtve channels --human
rtve channels --media --human
```

All **data commands** and `version` output structured **JSON** to `stdout` by default (`help` / `--help` / no arguments output plain text; `mcp` speaks newline-delimited JSON-RPC 2.0 over stdio). Pass `--human` for terminal-safe output sanitized against ANSI escapes, ASCII/C1 control characters, and Unicode BiDi/line controls. JSON output on both `stdout` and `stderr` also `\uXXXX`-escapes DEL, C1, BiDi, and Unicode line/paragraph controls while preserving decoded JSON values.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `rtve videos` | List RTVE videos (globally or scoped to `--program <id>`) | `--size 1..60`, `--page 1..10000`, `--program <id>`, `--filter <text>`, `--human`, `--timeout` |
| `rtve video <id>` | Fetch metadata for one RTVE video by numeric ID | `--human`, `--timeout` |
| `rtve subtitles <video-id>` | Download and parse same-origin WebVTT subtitle tracks | `--lang <code\|all>`, `--text`, `--human`, `--timeout` |
| `rtve programs` | List RTVE TV and radio programs | `--size 1..60`, `--page 1..10000`, `--filter <text>`, `--human`, `--timeout` |
| `rtve program <id>` | Fetch metadata for one RTVE program by numeric ID | `--human`, `--timeout` |
| `rtve news` | List RTVE news articles | `--size 1..60`, `--page 1..10000`, `--filter <text>`, `--human`, `--timeout` |
| `rtve channels` | List RTVE broadcast channels (`cadenas.json`) or media groups (`medios.json`) | `--media`, `--filter <text>`, `--human`, `--timeout` |
| `rtve mcp` | Start the read-only stdio MCP server | — |
| `rtve version` | Print CLI version (JSON by default) | `--human` |
| `rtve help [command]` | Show general or per-command plain-text help (including `help help`) | — |

Numeric pagination flags (`--size`, `--page`) require strict base-10 positive integers within their advertised ranges (explicit `0`, octal `010`, hex `0x10`, or underscores `1_0` fail with exit `2` before any network I/O). Empty or invalid string/duration flag occurrences fail immediately even when overridden by a later flag.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, rate-limit (`403`/`429`), malformed response, SSRF/redirect block, or stdout write / closed-pipe (`EPIPE`) error |
| `2` | Invalid arguments, flags, numeric IDs, language tags, `--timeout <= 0`, or invalid/blank `RTVE_BASE_URL` |
| `3` | Video, program, or requested subtitle track not found |

Errors are emitted on `stderr` as structured JSON by default (or sanitized plain text with `--human`, including early `RTVE_BASE_URL` validation errors). On Unix, `SIGPIPE` is ignored so writing to a closed stdout pipe returns exit `1` cleanly instead of terminating via signal 13.

## MCP server (`rtve mcp`)

`rtve mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdio (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call`, enforces RFC 8259 JSON whitespace, recursive duplicate-key and nesting-depth (64) validation across the entire envelope and `params` before dispatching either requests or notifications (silently discarding malformed no-ID notifications), typed `_meta.progressToken` (`string | number`), strict UTF-8 and unpaired UTF-16 surrogate rejection on string IDs, bounded exact integral ID and parameter validation (`ParseExactJSONInt64`, accepting mathematical integer spellings like `3.0` or `1e2` while preserving raw IDs), active in-flight request ID collision rejection across all methods, a 10 MiB per-line input frame cap, bounded concurrency (4 running / 16 in-flight) with explicit structured `timeout` tool errors on both tool deadlines and HTTP-layer `context.DeadlineExceeded`, request-cancellation-aware outbound queueing bounded by both count (32) and queued bytes (32 MiB), a single shared 5-second EOF drain deadline across workers and writer flush, and prompt shutdown on `SIGTERM` even if stdout is stalled.

```json
{
  "mcpServers": {
    "rtve": {
      "command": "rtve",
      "args": ["mcp"]
    }
  }
}
```

Exposed read-only tools (`readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):

- `rtve_list_videos` — List RTVE videos globally or scoped to one numeric `program_id` (offset-based pagination)
- `rtve_get_video` — Fetch metadata for one RTVE video by numeric `id`
- `rtve_get_subtitles` — Download and parse same-origin WebVTT subtitle tracks for a `video_id`
- `rtve_list_programs` — List RTVE programs with channel metadata (`page=N&size=S` pagination)
- `rtve_list_news` — List RTVE news articles with normalized timestamps and summaries (offset-based pagination)
- `rtve_list_channels` — List RTVE broadcast channels (`cadenas.json`) or media groups (`medios.json`)

## Data source, honest limits, and security guards

- **Upstream source**: Keyless public HTTP `GET` endpoints served by **RTVE** under `https://www.rtve.es/api/` (`videos.json`, `videos/{id}.json`, `videos/{id}/subtitulos`, `programas.json`, `programas/{id}.json`, `programas/{id}/videos.json`, `noticias.json`, `cadenas.json`, `medios.json`) and same-origin WebVTT files under `https://www.rtve.es/resources/vtt/`.
- **Endpoint-specific pagination & offset-shifted video totals**: RTVE's `programas.json` ignores `offset` and advances cleanly on `page=N&size=S` with unshifted `total` and `total_pages`. `videos.json`, `programas/{id}/videos.json`, and `noticias.json` clamp `page>=3` back to page 2 and advance cleanly on `offset=(page-1)*size&size=S`. On `videos.json` and `programas/{id}/videos.json`, RTVE subtracts `offset` from both `page.total` and `page.totalPages` (reporting remaining items/pages from `offset`, e.g. `offset=40` yields `total = T - 40`), whereas `noticias.json` returns unshifted global `total` and `totalPages`. When `offset > 0` on videos endpoints, `rtve-cli` omits `page.total` and `page.total_pages`, surfaces `upstream_remaining_total` and `upstream_remaining_pages`, and appends an explicit warning. On `videos` and `noticias`, returned `page.offset` (and unexpected `page.number`) are checked against the requested offset and emit a warning if RTVE silently clamped or ignored pagination.
- **Multi-page channel/media catalogs & no invented totals**: `channels` (`cadenas.json`) and `channels --media` (`medios.json`) paginate across all pages (`page=1..totalPages`, `size=60`) up to a **20-page / 500-item** safety cap, verify `page.number` advancement, and deduplicate by ID so `--filter` does not silently miss entries on later pages. If the catalog is truncated by a safety cap, stalls on non-advancing/duplicate pages, or omits `totalPages` while filling a page, `partial_catalog: true` and an explicit warning are emitted. Across all endpoints, absent or `null` upstream `total` / `totalPages` are omitted (`nil`, never invented from item counts or defaulted to `0`), while an explicit upstream `0` is preserved.
- **Honest client-side filtering (`--filter`)**: RTVE's public REST endpoints ignore `q`/`name`/`search` query parameters server-side. `--filter` (capped at 200 characters, requiring at least one letter or digit) performs accent- and case-insensitive filtering client-side only — marked `filtered_client_side: true` with `filter_scope: "fetched_page"` on paginated feeds or `filter_scope: "fetched_catalog"` (alongside `fetched_count`, `pages_fetched`, and upstream `total` when present) on channels/media, plus an explicit warning in JSON and `--human` output.
- **WebVTT subtitles, caps, fallback & empty-cue warnings**: Many RTVE videos (such as music clips) have no subtitle tracks and `/subtitulos` returns `items: []`. `rtve-cli` never fabricates transcripts: it returns exit code `3` (`not_found`) when a video has zero subtitle tracks or when an explicit `--lang` is unavailable (listing all available languages in the error message). When `--lang` is omitted and `'es'` is absent, falling back to the first available track appends an explicit warning; valid WebVTT files containing `0` cues also emit an explicit warning instead of silently returning empty text. `--lang all` downloads up to **20 tracks** within a **16 MiB aggregate VTT byte budget** (8 MiB per track) and **50,000 cues per track**; in `--human --text` mode, all warnings are emitted on sanitized `stderr` so `stdout` remains pure transcript text. Malformed WebVTT files (invalid timestamps, reversed/zero-length cues, or embedded timing lines) fail strictly with exit `1` (`upstream_error`).
- **Strict JSON & entity validation**: `page.items` cardinality is bounded during streaming JSON decode (max requested page size for feeds, max 1 for detail routes, max 500 for channels/media, max 100 for subtitle metadata). Missing/null `page.items`, null rows, non-integral IDs, negative totals, missing subtitle `lang`/`src`, and mismatched IDs on `video <id>`/`program <id>` fail strictly as `upstream_error` (exit `1`), never as `not_found` or fabricated blank records.
- **Europe/Madrid timestamps**: RTVE emits wall-clock dates as `dd-MM-yyyy HH:mm:ss` in `Europe/Madrid`. `rtve-cli` normalizes them to RFC 3339 using embedded `time/tzdata` alongside the raw upstream string, while rejecting nonexistent spring-forward DST wall times.
- **SSRF & redirect protection**: All selected (capped) subtitle `src` URLs are preflight-validated before any VTT download, and the full subtitle URL policy is re-enforced on **every redirect hop**: exact 3-tuple origin parity (`scheme`, `hostname`, `canonical port`) with the configured base URL, no credentials/query/fragment/backslash/control characters/forbidden percent-escapes (`%2f`, `%5c`, `%2e`, `%00`), and exact canonical path match under `/resources/vtt/*.vtt`. All HTTP requests enforce a 3-tuple same-origin redirect guard (non-retryable, never leaking redirect targets), header-level `403`/`429` handling without retries, and bounded `503 Retry-After` (<= 5s).
- **Direct-only loopback test override**: `RTVE_BASE_URL` accepts only ASCII `localhost` or loopback IPs (`127.0.0.1`, bracketed `[::1]`) without credentials, queries, fragments, or empty ports (explicitly blank/whitespace fails closed with exit `2`). When configured, scheme/host are canonicalized to lowercase, environment proxies are disabled (`Proxy: nil`), and a loopback-only dialer enforces direct loopback connections across all hops.

## Development and verification

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...

# Opt-in live verification against www.rtve.es
RTVE_LIVE=1 go test -race -v -count=1 ./internal/rtve
```

## License

MIT — see [LICENSE](LICENSE).
