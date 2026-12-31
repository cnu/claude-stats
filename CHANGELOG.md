# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/),
and this project adheres to [Semantic Versioning](https://semver.org/).

## [0.5.0] - 2026-12-31

### Added

- `wrapped` command — your year in review, as text, JSON, or Markdown. `--include` combines database dumps from other machines and counts messages that are on several machines once.
- `wrapped --format png` makes an image to share on social media, in portrait or `--landscape`. It has no project names.

### Fixed

- `export dump` could miss recent data that was still in SQLite's write-ahead log (`claude-stats.db-wal`). Backups made with earlier versions can be incomplete if claude-stats was running or did not exit cleanly.

### Changed

- The "Ingested N new/updated files" message before the TUI starts goes to stderr.

## [0.4.1] - 2026-12-31

**Token and cost totals decrease, typically by about half.** Earlier versions counted the usage of one API message several times. After you upgrade, back up with `claude-stats export dump -o backup.db`, run `claude-stats ingest`, then run `claude-stats recalc` once.

### Added

- `ingest` and the TUI dashboard show a notice if older messages still need `recalc`.

### Fixed

- Claude Code writes one API message as several JSONL lines that each repeat its usage. The usage is now counted once, also when a resumed session copies the lines into another file.
- Subagent messages were dropped when the parent session file changed and the subagent files did not.
- Ingest of some resumed sessions failed with `FOREIGN KEY constraint failed`.
- Tool uses were stored again each time a subagent file was re-ingested.
- Re-ingest of changed sessions was slow on large databases, because of a missing index.

### Changed

- `recalc` corrects double-counted usage on rows from earlier versions. The JSONL files are not needed.
- Database schema version 3 adds a `messages.api_message_id` column. Existing databases are migrated automatically, and the next ingest reads every JSONL file again.
- Ingest updates messages in place, and no longer deletes stored messages that are missing from the JSONL file.

## [0.4.0] - 2026-10-13

Fetches the latest model pricing and fixes wrong costs for new and recent Claude models.

### Added

- Latest model pricing is downloaded from the LiteLLM price list before `ingest` and the TUI auto-ingest, and cached for 24 hours in `pricing.json` next to the database. Falls back to the cached copy, then the built-in table.
- `recalc` command — reprices all stored messages from the token counts in the database and updates session and daily totals. Does not need the JSONL files.
- `--offline` global flag (`CLAUDE_STATS_OFFLINE`) to skip the pricing download.

### Fixed

- `claude-opus-5`, `claude-opus-5-5`, `claude-sonnet-5-5`, `claude-fable-5-1`, `claude-haiku-5-5`, and other recent models were priced as Sonnet 4 and logged an `unknown model` warning for every message.
- Opus 4.5 / 4.6 were priced at $15 / $75 instead of $5 / $25, and Haiku 4.5 at $0.80 / $4 instead of $1 / $5.
- The `unknown model` warning is now logged once per model, and unknown models use the newest model of the same family instead of Sonnet.
- Model IDs with date, `[1m]`, Bedrock, or Vertex suffixes now match their base model.

### Changed

- Database schema version 2 adds a `messages.cost_recorded` column. Existing databases are migrated automatically. Run `claude-stats recalc` once to fix costs stored by earlier versions.

## [0.3.0] - 2026-07-16

Adds full-transcript search and single-session transcript export.

### Added

- `search` command — full-transcript keyword search across sessions (including subagent transcripts) to find a session ID for `claude --resume`. Searches message text, thinking blocks, and tool inputs; supports `--project`, `--limit`, `--format`, and `--case-sensitive`.
- `export session <session-id>` command and TUI `e` key — export a single session transcript as Markdown.

## [0.2.0] - 2026-03-08

First feature-complete release. Adds an interactive TUI dashboard, natural language queries, data export, and subagent cost tracking.

### Added

- **TUI dashboard** with 6 interactive tabs:
  - Dashboard — summary cards, 7-day cost chart, model breakdown
  - Sessions — scrollable list with drill-down into message details
  - Costs — daily/weekly/monthly charts, top sessions, project breakdown, cache efficiency
  - Projects — project list with cost/session stats, drill into sessions
  - Heatmap — activity grid by day-of-week and hour (messages or cost)
  - Query — interactive natural language and SQL query interface with history
- **Natural language query engine** with 23 patterns — ask questions like "cost today", "top 5 models", "most expensive session", or "busiest day" from the CLI or TUI
- **Export command** with three subcommands:
  - `export sessions` — all sessions as CSV or JSON
  - `export cost-summary` — Markdown or JSON cost report with monthly trends, model breakdown, and project costs
  - `export dump` — SQLite database backup
- **Subagent ingestion** — automatically detects and ingests Claude Code subagent files, merging their token usage and costs into the parent session (subagent costs are not reflected in parent session token counts and can represent the majority of API spend)
- **Shell completions** for bash, zsh, and fish (`claude-stats completion <shell>`)
- **Environment variable configuration** — `CLAUDE_STATS_DB`, `CLAUDE_STATS_CLAUDE_DIR`, `CLAUDE_STATS_TIMEZONE`, `CLAUDE_STATS_VERBOSE`, and `NO_COLOR`
- **User documentation** — 6 detailed guides covering getting started, TUI usage, commands, queries, configuration, and the data model
- GitHub Actions workflow to sync docs to the GitHub wiki
- Pre-commit hook running go vet, tests, and golangci-lint

### Fixed

- Session duration now computed from first/last message timestamps instead of summing individual durations
- Duplicate message UUIDs in JSONL files (streaming updates) no longer cause ingestion failures
- Added pricing for claude-sonnet-4-5, claude-opus-4-5-20251101, and synthetic/internal models

## [0.1.2] - 2026-03-07

### Fixed

- Resolved linter errors and GoReleaser deprecation warnings

## [0.1.1] - 2026-03-07

### Changed

- Switched from manual release workflow to GoReleaser for cross-platform builds and Homebrew distribution

## [0.1.0] - 2026-03-07

Initial release. Core functionality for ingesting and querying Claude Code usage data.

### Added

- **JSONL parser** — stream-based, lenient parsing of Claude Code session files with support for all content block types (text, tool use, thinking)
- **SQLite storage** — normalized schema with sessions, messages, tool uses, daily stats, and ingestion tracking
- **Ingest command** — incremental file scanning with `--full`, `--dry-run`, `--since`, and `--project` filters
- **Query command** — raw SQL queries with `--format table|json|csv` and `--limit`
- **Model pricing engine** — embedded pricing tables for Opus, Sonnet, and Haiku model families with automatic cost calculation from token counts
- **Version command** — prints version, build date, Go version, and OS/architecture

[0.5.0]: https://github.com/cnu/claude-stats/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/cnu/claude-stats/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/cnu/claude-stats/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/cnu/claude-stats/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/cnu/claude-stats/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/cnu/claude-stats/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/cnu/claude-stats/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/cnu/claude-stats/releases/tag/v0.1.0
