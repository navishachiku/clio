# clio Usage Guide / 使用教學

Complete usage guide for clio — bilingual (English / 繁體中文). Commands and flags
are shared; prose is given in both languages.

完整使用教學，中英對照。指令與參數共用，說明文字提供雙語。

> **What is clio?** It indexes Claude Code's session history
> (`~/.claude/projects/*.jsonl`) into a local SQLite + FTS5 database and exposes it
> two ways: a terminal **CLI** for searching/reading past conversations, and an
> **MCP server** that lets Claude Code query its own history mid-conversation.
> Local-first, read-only against your `.claude` data, secrets redacted at ingest.
>
> **clio 是什麼？** 它把 Claude Code 的對話歷史（`~/.claude/projects/*.jsonl`）索引進
> 本機 SQLite + FTS5，提供兩種用法：終端機 **CLI** 搜尋/閱讀過去對話，以及 **MCP
> server** 讓 Claude Code 在對話中反查自己的歷史。本機優先、對 `.claude` 唯讀、
> ingest 時自動遮蔽機密。

---

## 1. Install / 安裝

**Prebuilt (recommended)** — download the asset for your platform from the
[latest release](https://github.com/linhn0617/clio/releases/latest)
(macOS/Linux `amd64`+`arm64`, Windows `amd64`), put it on your `PATH`, verify
against `SHASUMS256.txt`.

**預編譯（推薦）** —— 從 [latest release](https://github.com/linhn0617/clio/releases/latest)
下載你平台的檔案（macOS/Linux `amd64`+`arm64`、Windows `amd64`），放進 `PATH`，
用 `SHASUMS256.txt` 驗證。

**Or via `go install`** / **或用 `go install`：**

```bash
go install github.com/linhn0617/clio/cmd/clio@latest
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`. Verify / 確認：

```bash
clio --version
clio --help
```

---

## 2. Quick start / 快速開始

```bash
clio install-mcp
```

EN: Builds the full index from `~/.claude/projects/` (with progress), then — only
if indexing succeeds — registers clio in `~/.claude.json` atomically (preserving
your other MCP servers, and leaving a `.bak` of the previous version for manual
recovery). Then **restart Claude Code**.

中文：從 `~/.claude/projects/` 建立完整索引（顯示進度），**只有索引成功**才把 clio
atomic 寫進 `~/.claude.json`（保留你其他的 MCP server，並留下改寫前版本的 `.bak`
供手動復原）。接著**重開 Claude Code**。

---

## 3. Inside Claude Code (MCP) / 在 Claude Code 裡使用

After restarting, just ask in natural language — Claude calls clio over MCP:

重開後直接用自然語言問，Claude 會透過 MCP 呼叫 clio：

> "What did we work on last week?" / 「上週我們做了什麼？」
> "How did we fix that auth bug?" / 「之前那個 auth bug 怎麼修的？」
> "Find where we discussed the DB migration." / 「找一下我們討論資料庫遷移的地方。」

The MCP server exposes five tools / MCP server 提供五個工具：

| Tool | English | 中文 |
|------|---------|------|
| `search` | Full-text search across all conversations (tool output excluded by default) | 跨所有對話全文搜尋（預設排除 tool output） |
| `ask` | Cited evidence bundle answering a question (windowed excerpts grouped by session) for Claude to synthesize from | 回答問題的帶引用證據包（依 session 分組的加窗片段），交給 Claude 合成 |
| `list_sessions` | List sessions by date/project/turn, or file touched / tool used / command run (subagent children excluded by default; `include_subagents` includes them) | 依日期/專案/turn，或動過的檔／用過的工具／跑過的指令列出 session（子代理子項預設不列入；`include_subagents` 會列入） |
| `activity_summary` | Counts by day/project, or most-used files/commands/tools/patterns/URLs | 依天/專案，或最常動的檔/指令/工具/pattern/URL 統計 |
| `read_session` | Read one session in full, paginated; reports a parent's subagents (`include_subagents` inlines their messages) | 分頁讀取單一 session 全文；回報母體的子代理（`include_subagents` 連訊息一起內嵌） |

While Claude Code runs, clio's MCP server watches `~/.claude/projects/` and keeps
the index current automatically — you never run anything manually.

Claude Code 開著時，clio 的 MCP server 會即時監看 `~/.claude/projects/`，自動保持
索引最新，你完全不用手動跑。

---

## 4. CLI reference / CLI 指令參考

### `clio search <query>` — full-text search / 全文搜尋

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--since` | Only results since this time (`7d`, `12h`, `30m`, `YYYY-MM-DD`) | 只看這時間之後 | — |
| `--project` | Filter by project path prefix | 依專案路徑前綴過濾 | — |
| `--role` | Filter by role (`user`\|`assistant`) | 依角色過濾 | — |
| `--limit` | Maximum number of results | 結果上限 | `20` |
| `--include-tool-output` | Include tool output in results | 連 tool 輸出一起搜 | `false` |
| `--json` | Output JSON | JSON 輸出 | `false` |

```bash
clio search "資料驗證"                      # CJK works / 中文可
clio search "auth bug" --since 7d
clio search "panic" --project myapp
clio search "TODO" --role user --limit 50
clio search "race" --include-tool-output
clio search "lease" --since 7d --json       # machine-readable / 機器可讀
```

Example output / 範例輸出:

```
2f4d1a81  2026-05-23 12:27  clio  [assistant]
    …#2、[flock] 鎖死 …
```

```json
[
  {
    "MessageID": 59379,
    "SessionUUID": "2f4d1a81-71c4-40c7-90fd-a4fb7c95223d",
    "ProjectPath": "/Users/lin/Herd/clio",
    "Role": "assistant",
    "TS": 1779519278,
    "Snippet": "… Re[lease]。幫你釐…",
    "Score": 6.88
  }
]
```

### `clio ask <question>` — answer from history / 從歷史回答

Retrieval-only: clio finds the most relevant excerpts (windowed in their
surrounding turns, grouped by session, cited) and prints them — it does not
generate an answer. Over MCP, Claude synthesizes from the bundle.

只檢索：clio 找出最相關的片段（含前後 turn、依 session 分組、附引用）印出來，本身
不生成答案；透過 MCP 時由 Claude 從證據包合成。

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--project` | Limit to a project path prefix | 限定專案路徑前綴 | all / 全部 |
| `--since` | Only consider sessions since this time | 只考慮此時間後的 session | — |
| `--limit` | Max sessions in the bundle | 最多幾個 session | `6` |
| `--window` | Dialogue turns each side of a match | 命中前後各幾個對話 turn | `2` |
| `--max-tokens` | Max estimated tokens in the bundle's excerpt text (clamped to 200–8000) | 證據包片段文字的最大估計 token 數（夾限在 200–8000） | `2000` |
| `--json` | Output the bundle as JSON | 以 JSON 輸出 | `false` |

```bash
clio ask "how did we fix the auth bug"
clio ask "資料庫遷移的設計" --since 30d --window 3
clio ask "rate limiter" --project myapp --json
clio ask "big feature investigation" --max-tokens 500 --json
```

### `clio list` — browse sessions / 瀏覽 session

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--since` | Only sessions since this time | 只看這時間之後的 session | — |
| `--project` | Filter by project path (the path itself and anything beneath it) | 依專案路徑過濾（該路徑及其底下） | — |
| `--min-turns` | Only sessions with at least this many turns | 至少這麼多 turn 的 session | `0` |
| `--limit` | Maximum number of sessions | session 上限 | `50` |
| `--include-subagents` | Also list subagent child sessions (hidden by default; see [Subagents](#subagents--子代理)) | 連子代理子 session 一起列（預設隱藏；見 [子代理](#subagents--子代理)） | `false` |
| `--json` | Output JSON | JSON 輸出 | `false` |

```bash
clio list --since 14d --limit 8
clio list --project myapp --min-turns 10
clio list --include-subagents             # show the agent-… child sessions too
clio list --json
```

Example output / 範例輸出 (subagents are hidden; a parent shows its count / 子代理隱藏，母體顯示數量):

```
2f4d1a81  2026-05-23 19:48   36 turns  clio  claude --continue  (+42 subagents)
ffe5096c  2026-06-17 23:29    6 turns  lin  幫我找一下 obsidian-vault 的資料夾在哪
```

### `clio show <session-uuid-or-prefix>` — read a full session / 讀完整對話

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--format` | Output format (`markdown`\|`json`\|`raw`) | 輸出格式 | `markdown` |
| `--no-tool-output` | Omit tool output | 省略 tool 輸出 | `false` |
| `--include-subagents` | Also inline this session's subagent transcripts | 連同此 session 的子代理逐字稿一起內嵌 | `false` |

EN: The argument accepts a full session UUID or an unambiguous prefix (e.g. the
short id shown by `list`/`search`).
中文：參數接受完整 session UUID 或不會混淆的前綴（例如 `list`/`search` 顯示的短 id）。

```bash
clio show 2f4d1a81                           # markdown (default)
clio show 2f4d1a81 --format json
clio show 2f4d1a81 --format raw              # original JSONL events / 原始事件
clio show 2f4d1a81 --no-tool-output
```

### `clio tui` — interactive dashboard / 互動式儀表板

A full-screen terminal dashboard over the same index, **read-only**. Four tabs,
each with a list on the left and a detail pane on the right (what the pane shows
depends on the tab — see below).

全螢幕的終端機儀表板，唯讀地跑在同一個索引上。四個分頁，左邊清單、右邊是對應的細節窗格
（窗格內容依分頁而定，見下）。

| Tab / 分頁 | English | 中文 |
|------|---------|------|
| **Search** | Live full-text search (debounced); the selected hit is highlighted in its surrounding turns | 即時全文搜尋（防抖）；選中的命中在前後 turn 中高亮 |
| **Browse** | Recent sessions; a parent that spawned subagents shows `▸+N` and expands to a message preview of the selection | 最近的 session；有子代理的母 session 顯示 `▸+N`，可展開；右邊預覽選取的訊息 |
| **Activity** | Top files / commands / tools; drill into the sessions behind each entry | 最常動的檔／指令／工具；鑽進每項背後的 session |
| **Ask** | A question's cited evidence groups with their windowed excerpts | 問題的帶引用證據組與加窗片段 |

| Key / 按鍵 | Action / 動作 |
|-----|--------|
| `Tab` / `Shift-Tab`, or `1`-`4` | Switch tabs (digits work on Browse/Activity) / 切換分頁（數字鍵在 Browse/Activity 有效） |
| `↑` `↓` | Move the selection, on any tab / 移動選取（任一分頁） |
| `j` / `k` | Move the selection on Browse/Activity (query text on Search/Ask) / 在 Browse/Activity 移動選取（在 Search/Ask 是查詢文字） |
| `Enter` | On Browse, expand/collapse a parent's subagents / 在 Browse 展開或收合子代理 |
| `Esc` / `Ctrl-C` | Quit, from any tab / 離開（任一分頁） |
| `q` | Quit on Browse/Activity (it is query text on Search/Ask) / 在 Browse/Activity 離開（在 Search/Ask 是查詢文字） |

`clio tui` takes no flags and opens like `search`: a quick incremental catch-up
first (or it defers to a running MCP server), and if no index exists yet it exits
with a hint to run `clio index`.

`clio tui` 不吃旗標，開啟方式跟 `search` 一樣：先做一次增量補進度（若有在跑的 MCP
server 就交給它），若還沒有索引會提示你先跑 `clio index`。

```bash
clio tui
```

### Subagents / 子代理

Claude Code's Task tool spawns **subagents** (e.g. `general-purpose`, `Explore`),
each with its own transcript file. clio links a subagent transcript to the
conversation that spawned it and hides it from listings by default, so your
history stays uncluttered while the subagent's work stays searchable.

Claude Code 的 Task 工具會派出**子代理**（例如 `general-purpose`、`Explore`），每個
都有自己的逐字稿。clio 把子代理的逐字稿連到「派出它的那場對話」底下，並在清單中預設
隱藏，所以歷史清單不被洗版，子代理做的事也照樣搜得到。

- **`clio list`** hides subagents by default and tags a parent with `(+N subagents)`; `--include-subagents` lists them too. (A subagent whose parent isn't in the current listing — filtered out by `--since`/`--project` or past the `--limit` — is still shown, so recent work is never lost.)
- **`clio show <parent>`** lists the parent's subagents (id · type · title); `--include-subagents` inlines their transcripts (subject to `--limit`). `clio show <agent-id>` reads one subagent, with a header naming its parent and type.
- **`clio search`** still finds subagent content and labels such hits with `↳<type>`.
- **TUI Browse** nests a parent's subagents beneath it (`Enter` to expand/collapse); a subagent whose parent isn't on the current page appears as its own row.
- **MCP** mirrors this: `list_sessions` and `read_session` take an `include_subagents` parameter, and `search` results carry `parent_session` / `agent_type`.

- **`clio list`**：預設隱藏子代理，並在母 session 標 `(+N subagents)`；`--include-subagents` 連子代理一起列。（若某子代理的母體不在當前清單裡——被 `--since`/`--project` 濾掉或超出 `--limit`——它仍會顯示，近期工作不會遺漏。）
- **`clio show <母體>`**：列出該母體的子代理（id · 類型 · 標題）；`--include-subagents` 內嵌它們的逐字稿（受 `--limit` 限制）。`clio show <agent-id>` 讀單一子代理，並在開頭標明其母體與類型。
- **`clio search`**：照樣搜得到子代理內容，並把這類命中標上 `↳<類型>`。
- **TUI Browse**：把子代理巢狀在母體底下（`Enter` 展開／收合）；母體不在當頁的子代理會自成一列。
- **MCP**：同步支援 —— `list_sessions`、`read_session` 接受 `include_subagents` 參數，`search` 結果帶 `parent_session` / `agent_type`。

### `clio activity` — what you worked on / 你做了什麼

Summarize indexed activity. `clio search` and `clio list` also accept
`--touched <path>`, `--tool <name>`, and `--ran <substring>` to filter by it.

統整索引到的活動。`clio search` 與 `clio list` 也可用 `--touched <路徑>`、
`--tool <名稱>`、`--ran <子字串>` 依活動過濾。

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--by` | Group by `file`\|`command`\|`tool`\|`pattern`\|`url` | 依類別分組 | `file` |
| `--since` | Period start | 期間起點 | — |
| `--project` | Filter by project path (the path itself and anything beneath it) | 依專案路徑過濾（該路徑及其底下） | — |

```bash
clio activity --by file --since 7d        # files touched most / 最常動的檔
clio activity --by command --since 30d    # commands run most / 最常跑的指令
clio list --touched src/auth.ts           # sessions that edited a file / 編輯過某檔的 session
clio search "panic" --ran "go test"       # matches from sessions that ran a command
```

### `clio usage` — token usage / token 用量

Session-level token usage from the same indexed files, sectioned **per
source** — token counts from different tools use different tokenizers and are
not comparable, so no cross-source grand total is ever printed. No dollar
amounts anywhere: raw token counts only. Only `--by session` rows can be
opened directly (`clio show <uuid>`); project/model rows show a drill-down
command instead. Sessions indexed before this feature need a one-time
backfill: `clio index --full`.

各 session 的 token 用量，**按來源分節**——不同工具的 tokenizer 不同、數字
不可互比，因此永遠不會印跨來源總和。全程只有原始 token 數、沒有任何金額。
只有 `--by session` 的列可直接 `clio show <uuid>` 開啟；project/model 列
改附 drill-down 指令。升級前索引的 session 需一次性回填：`clio index --full`。

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--by` | Group by `session`\|`project`\|`model` | 分組方式 | `session` |
| `--since` | Only sessions active since | 期間起點 | — |
| `--project` | Filter by project path prefix | 依專案前綴過濾 | — |
| `--source` | One source, or `all` | 來源過濾 | `all` |
| `--quota` | Show last-observed quota snapshots | 顯示額度快照 | off |
| `--model` | Only sessions with usage attributed to this model | 依模型過濾 | — |

```bash
clio usage --since 7d                     # top sessions by tokens / 最燒 token 的 session
clio usage --by project --since 30d       # per-project totals / 各專案用量
clio usage --quota                        # last-observed quota snapshots / 額度快照
```

`--quota` prints **last-observed** rate-limit snapshots extracted from session
files (currently only Codex persists these). They are never live readings:
every line shows its observation age, and a snapshot older than its own window
— or whose reset time has passed — renders as STALE. Quota data is CLI-only
and never exposed over MCP. A `[stale]` marker on usage rows means the file's
last usage scan failed and values are last-known, not current.

`--quota` 印的是從 session 檔抽出的**最後觀測**額度快照（目前只有 Codex 會
落盤）。它永遠不是即時數據：每行都標觀測時間，超過自身窗口或重置時間已過
的快照會標 STALE。額度資料只在 CLI 顯示、永不經 MCP 暴露。用量列上的
`[stale]` 代表該檔最近一次 usage 掃描失敗，數值是最後已知、非當前。

### `clio prune-raw` — reclaim space / 回收空間

Blank stored `raw_json` (used only by `clio show --format raw|json`) for OLD
sessions whose raw form is **restorable** from the source file. This is a
reversible cache eviction — `clio index --full` re-derives the raw form (with a
raw-retention window set, run `clio config raw-retention off` first) — so
search, content, token usage, and activity data are untouched. Only sessions
whose indexed snapshot still matches the on-disk file (size+mtime+offset, and a
verified — not aborted — ingest) are pruned; anything unverifiable is skipped
and counted by reason. Space is freed inside the DB immediately but the file
shrinks on disk only with `--vacuum` (or a later VACUUM).

清空舊 session 的 `raw_json`（只有 `clio show --format raw|json` 用到），前提是
其原始檔還在、可還原——這是**可還原的快取驅逐**（`clio index --full` 會重建；若設了 raw-retention，先 `clio config raw-retention off`），
搜尋、內容、token 用量、活動資料都不動。只 prune「索引快照仍與磁碟檔一致
（size+mtime+offset 且非中止的 ingest）」的 session；無法確認的一律跳過並依原因
計數。空間在 DB 內立即釋放，但檔案要 `--vacuum`（或之後 VACUUM）才會縮小。

| Flag | English | 中文 | Default |
|------|---------|------|---------|
| `--older-than` | Prune sessions older than this (14d, 30d, 12h, YYYY-MM-DD) | 早於此的 session | required |
| `--dry-run` | Report only; write nothing (wins over --vacuum) | 只報告不寫入 | off |
| `--vacuum` | VACUUM after pruning to shrink the file | prune 後 VACUUM 縮檔 | off |
| `--source` | One source, or `all` | 來源過濾 | `claude-code` (prune-raw writes, so it keeps the primary source) |
| `--project` | Only sessions under this project prefix | 依專案前綴過濾 | — |

```bash
clio prune-raw --older-than 30d --dry-run     # preview / 預覽
clio prune-raw --older-than 30d --vacuum      # prune + shrink on disk / 回收
clio index --full                             # restore raw form (if raw-retention is set: clio config raw-retention off first) / 還原（若設了 raw-retention，先 off）
```

After upgrading, a session becomes prunable only once a `clio index --full` has
re-validated it (existing rows are fail-closed until then). `clio show
--format raw|json` on a pruned session prints a note and the restore command
instead of blank lines; `--format markdown` is unaffected.

升級後，session 要先經一次 `clio index --full` 重新驗證才可 prune（既有列在此前
一律 fail-closed）。prune 過的 session 跑 `clio show --format raw|json` 會印提示與
還原指令而非空行；`--format markdown` 不受影響。

### `clio config raw-retention` — keep raw_json for a rolling window / 滾動保留 raw_json

Set once, and clio keeps `raw_json` only for sessions whose last activity is
inside the window: every ingest (index, `--full`, MCP, watcher) stores older
sessions without it, and `clio index` blanks sessions that aged past it, with the
same restorability checks as `clio prune-raw`. While `clio mcp` is running,
`clio index` does nothing; the MCP leader runs the same sweep once when it starts,
so MCP-only use is covered. Search, content, usage and
activity data are untouched. The window rolls, so a date is rejected. The file
shrinks on disk only with `clio prune-raw --vacuum`. A stored value that no
longer parses is treated as off (raw kept); `clio index` and `clio doctor` warn.

設定一次後，clio 只為「最後活動在視窗內」的 session 保留 `raw_json`：每次 ingest
（index、`--full`、MCP、watcher）寫入較舊的 session 時就不存，`clio index` 結尾也會把
之後才變舊的 session 清空（可還原檢查與 `clio prune-raw` 相同）。`clio mcp` 執行中時
`clio index` 不做任何事；改由 MCP leader 每次啟動時清一次，只用 MCP 的人同樣涵蓋。搜尋、內容、用量、
活動資料都不動。視窗會滾動，所以不接受日期。檔案要 `clio prune-raw --vacuum` 才會縮小。
存的值若無法解析就當作關閉（保留 raw），`clio index` 與 `clio doctor` 會警告。

```bash
clio config raw-retention          # print the window, or off / 印出目前設定或 off
clio config raw-retention 14d      # keep 14 days / 保留 14 天
clio config raw-retention off      # turn off / 關閉
clio index --full                  # after off: restore raw_json / 關閉後還原 raw_json
```

### `clio index` — (re)build the index / 建立索引

| Flag | English | 中文 |
|------|---------|------|
| `--full` | Force a full re-index instead of incremental | 強制從頭重建（而非增量） |
| `--purge-missing` | Delete indexed sessions whose transcript no longer exists (kept by default); refused when many went missing within 24h (inclusive) of each other | 刪除逐字稿已不存在的已索引 session（預設保留）；24 小時內（含）大量消失時會拒絕 |
| `--force` | With `--purge-missing`: delete even then | 搭配 `--purge-missing`：仍照樣刪除 |

```bash
clio index            # incremental / 增量
clio index --full     # rebuild from scratch / 從頭重建
```

### `clio file-history <path>` — who touched this file / 誰動過這個檔

```bash
clio file-history internal/search/rank.go          # sessions that read/edited it, newest first / 讀過或改過它的 session，最新在前
clio file-history internal/search/rank.go --since 30d --limit 5
```

```
clio — past sessions that touched /Users/lin/Herd/clio/internal/search/rank.go
  - 2026-09-06 10:36  https://github.com/thedotmack/claude-mem 看一下這個 repo 專案與我的 cl… (a11f08b2)  Read
(Details: clio show <id>, or the clio MCP read_session tool.)
```

EN: exact path match (relative paths resolve against the working directory); subagent
activity rolls up to the parent session; prints nothing (exit 0) when the file has no
indexed history. With `--hook` it reads a Claude Code PreToolUse payload from stdin
instead and answers in hook JSON — that is what `install-hook` registers.

中文：路徑精確比對（相對路徑以工作目錄解析）；子代理的活動併到父 session；檔案沒有索引
紀錄時不印任何東西（exit 0）。加 `--hook` 時改從 stdin 讀 Claude Code 的 PreToolUse
payload、以 hook JSON 回答——`install-hook` 註冊的就是這個形式。

### Other commands / 其他指令

```bash
clio install-mcp      # index + register MCP in ~/.claude.json / 索引並註冊 MCP
clio uninstall-mcp    # remove clio from ~/.claude.json (keeps your data) / 移除整合（不刪資料）
clio recall           # recent-activity digest, headed by the last session's closing message / 近況摘要，開頭是上一個 session 的收尾訊息
clio recall --tail-runes 0            # ...without that closing-message section / 不要收尾訊息那一節
clio install-hook     # opt in: recall at SessionStart + file-history before each Read / 啟用：開場 recall ＋ 讀檔前的 file-history
clio install-hook --no-file-context   # recall hook only (also removes a file-history hook installed earlier) / 只裝 recall hook（並移除先前裝的 file-history hook）
clio uninstall-hook   # remove both clio hooks / 移除 clio 的兩個 hook
clio doctor           # diagnose paths, DB integrity, ingest health / 健康檢查
clio mcp              # run the stdio MCP server (Claude Code launches this) / 跑 MCP server（通常由 Claude Code 啟動）
```

`clio doctor` example / 範例:

```
[ok  ] claude projects dir    /Users/lin/.claude/projects
[ok  ] db integrity           ok
[ok  ] fts index              32057 messages / 32057 fts rows
[ok  ] raw retention          off
[ok  ] ingest coverage        301 files on disk, 301 tracked
[ok  ] db size                db 342.0 MB, ~2.5x source
```

---

## 5. How indexing stays current / 索引如何保持最新

EN:
- **MCP server running** (Claude Code open): a file watcher live-ingests new
  activity; nothing to run manually.
- **MCP server not running**: each CLI command does a quick incremental catch-up
  before querying. Run `clio index` to force one; `clio index --full` rebuilds.
- Short queries (1–2 chars, e.g. most CJK words) fall back to a substring scan,
  since the trigram FTS index needs 3+ characters. Note the asymmetry with
  `clio ask`: ask extracts terms from your question and deliberately drops a
  lone CJK character (too broad to be useful evidence), so a single-character
  ask finds nothing — use `clio search` for single-character lookups.

中文：
- **MCP server 執行中**（Claude Code 開著）：file watcher 即時 ingest 新活動，不用手動跑。
- **MCP server 沒在跑**：每個 CLI 指令查詢前會做快速增量補抓。可用 `clio index` 強制；
  `clio index --full` 從頭重建。
- 短查詢（1–2 字，例如多數中文詞）會 fallback 到子字串掃描，因為 trigram FTS 索引
  需要 3 字以上。注意與 `clio ask` 的不對稱：ask 從問題抽取關鍵詞時會刻意丟棄
  單一漢字（範圍太廣、不構成有用證據），所以單字的 ask 查不到東西——單字查詢
  請用 `clio search`。

---

## 6. Multiple sessions at once / 多個 session 同時開

EN: You can open multiple Claude Code windows/tabs at the same time; each runs its
own `clio mcp` and all work. One instance is elected leader (via an OS-`flock`
lease) and runs the watcher; the others share the same index and serve reads from
a read-only connection. If the leader exits, another takes over automatically. No
action needed.

中文：你可以同時開多個 Claude Code 視窗/分頁，每個都跑自己的 `clio mcp` 且全部正常。
其中一個會被選為 leader（用 OS-`flock` lease）負責 watcher，其餘共享同一份索引、
以唯讀連線服務查詢。leader 關掉時別人自動接手。你不用做任何事。

---

## 7. Data & privacy / 資料與隱私

EN:
- DB at `~/Library/Application Support/clio/db.sqlite` (macOS) or
  `~/.local/share/clio/db.sqlite` (Linux), `0600` permissions.
- Read-only against `~/.claude/projects/`; your original files are never modified.
- Secret patterns (API keys, tokens, private keys, `.env` lines) are redacted at
  ingest, in both searchable text and the stored raw event.
- `<private>…</private>` in a prompt or a file Claude reads removes the whole
  element (content included) from the index — searchable text, stored raw event
  and session title. Claude Code still saw it; the transcript file is untouched.
  Literal open/close pairs inside one message, nesting allowed; already-indexed
  sessions need `clio index --full`.
- The SessionStart hook injects the previous session's closing message verbatim
  (not a summary; `clio recall --tail-runes 0` disables that section) and the
  PreToolUse hook injects session titles; both come from your own index only.
- All local; no telemetry, no cloud sync.
- `install-mcp`/`install-hook`/`uninstall-*` *do* rewrite `~/.claude.json` /
  `~/.claude/settings.json` (read-modify-atomic-write, with a `.bak` of the
  pre-mutation content — see above). Values are preserved exactly, including
  integers and decimals written by other tools, but re-serializing a JSON
  object always sorts its keys alphabetically, so unrelated top-level (and
  nested-object) keys may appear reordered after a mutation even though
  their values are untouched.

中文：
- DB 位於 `~/Library/Application Support/clio/db.sqlite`（macOS）或
  `~/.local/share/clio/db.sqlite`（Linux），權限 `0600`。
- 對 `~/.claude/projects/` 唯讀；絕不修改你的原始檔。
- ingest 時遮蔽機密（API key、token、private key、`.env` 行），可搜尋文字與儲存的
  原始事件都會處理。
- prompt 或 Claude 讀到的檔案裡的 `<private>…</private>` 會把整個元素（含內容）從索引
  拿掉——可搜尋文字、儲存的原始事件與 session 標題。Claude Code 本身還是看過；逐字稿檔
  不動。限同一則訊息內的字面開閉標籤，可巢狀；已索引的 session 要 `clio index --full`。
- SessionStart hook 注入的是上一個 session 收尾訊息的原文（不是摘要；`clio recall
  --tail-runes 0` 可關掉那一節），PreToolUse hook 注入的是 session 標題；都只來自你自己
  的索引。
- 全部本機；無遙測、無雲端同步。
- `install-mcp`/`install-hook`/`uninstall-*` **會**改寫 `~/.claude.json` /
  `~/.claude/settings.json`（read-modify-atomic-write，並保留改動前內容的
  `.bak`，見上）。數值本身會完整保留（含其他工具寫入的大整數與小數），但
  re-serialize JSON object 時 key 一律按字母排序，所以改動後不相關的
  top-level（與巢狀 object 的）key 順序可能會變，即使其值完全沒被動到。

---

## 8. Troubleshooting / 疑難排解

| Symptom / 症狀 | Fix / 解法 |
|---|---|
| CJK/short query finds nothing / 中文或短詞搜不到 | 1–2 chars fall back to substring scan; add more characters or quote a phrase. / 1–2 字會走子字串掃描，多打幾字或用引號。 |
| clio tools not in Claude Code / Claude Code 裡沒有 clio 工具 | Run `clio install-mcp` and **restart** Claude Code; check with `/mcp`; run `clio doctor`. / 跑 `clio install-mcp` 並**重開**；用 `/mcp` 確認；`clio doctor` 檢查。 |
| Index looks stale / wrong / 索引看起來舊或怪 | `clio index` (incremental) or `clio index --full` (rebuild); `clio doctor` to diagnose. / `clio index` 或 `clio index --full`；`clio doctor` 診斷。 |

---

## 9. Cheat sheet / 速查表

```bash
clio install-mcp                                  # set up (index + register MCP)
clio search "<query>" [--since 7d] [--project X] [--role user|assistant] [--touched P] [--tool T] [--ran S] [--limit N] [--json]
clio ask "<question>" [--since 7d] [--project X] [--limit N] [--window N] [--max-tokens N] [--json]
clio list [--since 7d] [--project X] [--min-turns N] [--touched P] [--tool T] [--ran S] [--limit N] [--json]
clio show <uuid-or-prefix> [--format markdown|json|raw] [--no-tool-output]
clio activity --by file|command|tool|pattern|url [--since 7d] [--project X]
clio index [--full]                              # (re)index manually
clio config raw-retention [14d|off]              # rolling raw_json retention (restore: clio config raw-retention off, then clio index --full)
clio recall [--tail-runes N]                     # recent-activity digest (current project), headed by the last session's closing message
clio file-history <path> [--since 7d] [--limit N] # sessions that touched a file, newest first
clio doctor                                      # health check
clio uninstall-mcp                               # remove MCP integration
clio install-hook [--no-file-context] / uninstall-hook   # opt in/out of the SessionStart recall + PreToolUse file-history hooks
```
