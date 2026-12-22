# clio

Search and browse your Claude Code conversation history from the terminal — and let Claude search it too.

English | [繁體中文](./README_zh-TW.md)

clio indexes Claude Code's session files (`~/.claude/projects/*.jsonl`) into a local SQLite + FTS5 database and exposes them through two interfaces:

- **CLI** — `clio search` / `clio ask` / `clio list` / `clio show` to search, answer questions over, and read past conversations across all projects, `clio usage` for token usage by session/project/model, or `clio tui` for an interactive dashboard
- **MCP server** — lets Claude Code query its own history in-session ("what did we discuss last week?", "how did we fix that bug?")

It is local-first, read-only against your `.claude` data, and never writes to your original session files.

📖 **Full usage guide (bilingual):** [docs/USAGE.md](./docs/USAGE.md)

## Why not just `grep`?

You *could* `grep ~/.claude/projects/*.jsonl` — but that's exactly what clio is built to do well:

- **Memory across sessions.** A fresh Claude Code session can't see past ones. clio gives Claude (and you) a searchable index of every conversation across every project — not just whatever's open now.
- **Ranked by relevance.** Most queries are ordered by relevance (BM25) and recency, so the conversation you meant rises to the top — instead of every line that merely contains the word, in file order. (Very short queries — 1–2 characters, e.g. some CJK words — fall back to a recency-ordered substring scan.)
- **Signal, not noise.** Tool output (file dumps, command logs) is excluded by default and snippets are trimmed, so you — and Claude's context window — get the relevant lines, not megabytes of JSONL.
- **The right session, exactly.** Sessions resolve by id or unambiguous prefix, so you open the one you meant — not whichever file happened to contain the string.

## Getting started

**1. Install the binary**

**Prebuilt (recommended)** — download the asset for your platform from the [latest release](https://github.com/linhn0617/clio/releases/latest) (current: [**v0.24.0**](https://github.com/linhn0617/clio/releases/tag/v0.24.0); macOS/Linux `amd64`+`arm64`, Windows `amd64`), put it on your `PATH`, and verify it against `SHASUMS256.txt`. The binaries are not
code-signed: on macOS the first run may be blocked by Gatekeeper — allow it under
System Settings → Privacy & Security, or clear the quarantine flag with
`xattr -d com.apple.quarantine <path-to-clio>`.

**Or with `go install`:**

```
go install github.com/linhn0617/clio/cmd/clio@v0.24.0   # or @latest for the newest
```

This drops `clio` into `$(go env GOPATH)/bin` — make sure that's on your `PATH`.

**2. Index your history and register the MCP server**

```
clio install-mcp
```

This does two things, in order:
1. Builds the full index from `~/.claude/projects/` (shows progress).
2. Only if indexing succeeds, registers clio in `~/.claude.json` — atomically, preserving your other MCP servers and leaving a `.bak` of the previous version for manual recovery.

**3. Restart Claude Code**

Then ask it about your past work:

> "What did we work on last week?"
> "How did we fix that auth bug a while back?"
> "Find where we discussed the database migration."

Claude calls clio over MCP to answer. While Claude Code runs, clio's MCP server watches `~/.claude/projects/` and keeps the index current automatically.

**4. (Optional) Use the CLI directly**

```
clio tui                        # interactive dashboard: search/browse/activity/ask
clio search "驗證 流程"          # full-text search (CJK + code)
clio ask "how did we fix that auth bug"   # cited evidence bundle for a question (no generation)
clio list --since 7d --touched auth.ts    # browse recent sessions, filter by activity
clio show <session-id>          # print a full conversation (markdown|json|raw)
clio show <id> --include-subagents         # ...and inline its Claude Code subagent transcripts
clio activity --by file --since 7d         # files touched / commands run / tools used
clio search "race" --source codex          # also index & search OpenAI Codex CLI history (opt-in; default: Claude Code only)
clio activity --by command --source codex  # ...and break down Codex commands / files / tools too
clio search "race" --source agy            # Antigravity CLI (agy) history too (~/.gemini/antigravity-cli/brain)
clio usage --since 30d                     # token usage by session / project / model
clio recall                                # recent-activity digest for the current project (opens with where the last session left off)
clio file-history internal/search/rank.go  # which past sessions read/edited this file, newest first
clio doctor                     # health check, plus hook / MCP / lease / index-freshness checks
clio doctor --quick             # skips the whole-database scans (db integrity, FTS content check, FTS bloat); FTS row counts still compared
clio prune-raw --older-than 30d --vacuum   # reclaim space: blank restorable old raw_json (reversible via index --full; with raw-retention set, run clio config raw-retention off first)
clio config raw-retention 14d   # keep raw_json only for sessions active in the last 14 days, from now on; sessions with no timestamp keep it too (restore: clio config raw-retention off, then clio index --full)
```

To remove the integration later: `clio uninstall-mcp`.

Want Claude to carry context between sessions automatically? Opt in with `clio install-hook` (undo with `clio uninstall-hook`). It registers two Claude Code hooks in `~/.claude/settings.json`:

- **SessionStart → `clio recall`**: each new session opens with the project's recent sessions, files and commands, headed by the *previous session's closing message* (Claude's own last words, verbatim — not a summary, and it may quote whatever that session was reading; `--tail-runes 0` turns that section off).
- **PreToolUse(Read|Bash) → `clio file-history --hook`**: before Claude reads a file, it sees which past sessions touched that file, when, and with which tools. On Bash it fires only when the command names an existing regular file under the working directory (at most 3 files; quoted paths with spaces work; relative paths resolve against the working directory the command started in, so a command that itself contains `cd` is only checked for absolute paths) — any other Bash call exits at once without opening the index, so it costs nothing beyond process start. Skipped when the file has no indexed history or was modified after its last indexed touch; never blocks the call; ~10 ms on a warm index. Re-running `clio install-hook` upgrades an older `Read`-only install.

`clio install-hook --no-file-context` keeps only the recall hook. If you ran `install-hook` with an older clio, run it again to add the file-history hook.

## How indexing stays current

- **MCP server running** (Claude Code open): a file watcher live-ingests new activity; you never run anything manually.
- **MCP server not running**: each CLI command does a quick incremental catch-up before querying. Run `clio index` anytime to force one; `clio index --full` rebuilds from scratch.

Short queries (1-2 characters, e.g. most CJK words) automatically fall back to a substring scan, since the trigram index needs 3+ characters.

### When Claude Code deletes old transcripts

Claude Code deletes session transcripts older than `cleanupPeriodDays` (default **30** days) from `~/.claude/projects/`. Starting with this release clio keeps the indexed copy of a session after its transcript is deleted, so search, `ask`, `show` and usage keep working on older history. To keep the original transcripts as well, raise `cleanupPeriodDays` in `~/.claude/settings.json` (e.g. `"cleanupPeriodDays": 365`). `clio doctor` reports how many sessions are retained this way; `clio index --purge-missing` deletes them from the index (it refuses while `clio mcp` holds the index lock, and refuses when many tracked files went missing within 24 hours of each other (batches more than 24 hours apart count separately), which usually means an unmounted directory rather than deletions — add `--force` to delete anyway).

## MCP tools

When registered via `clio install-mcp`, Claude Code can call:

| Tool | What it does |
|------|--------------|
| `search` | Full-text search, **ranked** by relevance + recency (short queries fall back to a substring scan; tool output excluded by default) |
| `ask` | Answer a question from history: a cited bundle of the most relevant excerpts, windowed in their turns and grouped by session, for Claude to synthesize from; `max_tokens` bounds the bundle's estimated size (default 2000, min 200, max 8000) |
| `list_sessions` | List sessions by date/project/turn count, or by file touched / tool used / command run; subagent children are hidden by default (each parent carries a `subagent_count`), `include_subagents` adds them as rows with `parent_session` / `agent_type` |
| `activity_summary` | Counts by day or project, your most-used files / commands / tools / patterns / URLs ("what did I touch last week?"), or session token usage ("which sessions burned my tokens?") |
| `read_session` | Read one session in full, paginated; reports a parent's subagents (`include_subagents` inlines them) |

Every tool bounds its response to `max_chars` (default 40,000 characters — under Claude Code's 50,000-character spill-to-file threshold; range 4,000–48,000; counted in UTF-16 code units, so an emoji counts as two): rows past the budget are dropped at a row boundary, a single row too large on its own has its text (message content, excerpt, snippet, title or value) truncated with a `… [truncated N chars]` marker, and the response carries `truncated: true` plus a `next` hint. `read_session` also takes `last_n` (read the end of a session) and `around_sequence` (a window centred on a message `seq`); `offset`, `last_n` and `around_sequence` are mutually exclusive, and the response reports `total`.

Retrieval quality (ranking, FTS/LIKE tiering, `ask` grouping and windowing) is protected end to end by a deterministic regression suite over a small bilingual fixture corpus (`internal/eval`, runs under plain `go test ./...`).

## Privacy

- Read-only access to `~/.claude/projects/`; original files are never modified.
- Secret redaction is pattern-based and best-effort: high-signal shapes (API keys, tokens, private keys, `.env` lines) are redacted at ingest time, in both the searchable text and the stored raw event. Free-form secrets that match no known pattern are not caught.
- **`<private>…</private>` opt-out**: wrap any span of a prompt (or of a file Claude reads) in a literal `<private>` … `</private>` pair and clio drops the whole element, content included, from the searchable text, the stored raw event and the session title. Claude Code itself still saw it; only clio's index is affected, and the original transcript file is never edited. Supported form: literal open/close pairs inside one message, nesting allowed (an element split across two message blocks, an HTML-escaped tag, or `<private/>` is left as-is). Sessions indexed by an older clio keep their text until `clio index --full`.
- **Claude Code harness text is not indexed as yours**: `<system-reminder>`, `<task-notification>`, relayed `<agent-message>` and `<local-command-caveat>` elements that Claude Code writes into user messages are dropped from the searchable text and the session title (the stored raw event keeps them). Only whole elements whose tags start and end a line are removed, so a tag you mention in a sentence stays. Sessions indexed by an older clio keep that text until `clio index --full`.
- The `recall` hook injects the previous session's closing message verbatim and the `file-history` hook injects session titles; both read only your own index.
- Registering clio as an MCP server is an all-or-nothing grant: any client you register it with can read your entire indexed history through its tools.
- All data stays on your machine; no telemetry, no cloud sync. The database lives at `~/Library/Application Support/clio/db.sqlite` (macOS) or `~/.local/share/clio/db.sqlite` (Linux), with `0600` permissions.

## License

[MIT](./LICENSE)
