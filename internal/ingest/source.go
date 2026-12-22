package ingest

import (
	"os"
	"strings"

	"github.com/linhn0617/clio/internal/config"
	"github.com/linhn0617/clio/internal/model"
)

// Source is a pluggable ingestion adapter for one agent tool's transcripts. It owns
// file ownership, the canonical session id, the extra roots to walk, and the
// whole-file parse + session-metadata aggregation. The incremental/commit/FTS/redact
// machinery is shared and format-agnostic. Exactly one source owns any discovered
// file; the claude-code source is the fallback, consulted last.
type Source interface {
	Name() string
	Owns(path string) bool
	SessionIDFromPath(path string) string
	// Roots returns extra directories this source contributes to a full scan, beyond
	// the Claude Code projects dir passed to IngestAll. The claude-code source returns
	// none (it is walked via that projects dir).
	Roots() ([]string, error)
	// ParseFile parses one source file region into a session and its messages. It owns
	// the per-line parse and metadata aggregation for its format.
	ParseFile(ing *Ingester, f *os.File, startOffset int64, startSeq int, path string) (parseResult, error)
	// WholeFileReplay reports whether this source's files must be reconstructed by a
	// full replay from offset 0 rather than resumed from a stored byte offset (e.g. an
	// op-log format where a later record can overwrite earlier state). Claude Code and
	// Codex are true append-only event streams and return false. No built-in source
	// returns true today (the Gemini adapter that did was removed); the mechanism is kept
	// as generic SPI.
	WholeFileReplay() bool
}

// parseResult is one source file parsed into a session and its messages.
type parseResult struct {
	Session  model.Session
	Messages []model.Message
	ClioIDs  []string // clio MCP tool_use ids to exclude from the index (claude-code only)
	Consumed int64
	Unparsed int64
	// Usage is this pass's token-usage extraction (nil = source produced none;
	// treated as a no-op). Populated by every built-in source; a usage failure
	// never fails the parse — text indexing is the product, usage an enrichment.
	Usage *usageResult
}

// claudeCodeSource ingests Claude Code transcripts (~/.claude/projects/**/*.jsonl,
// including subagent transcripts). It is the default/fallback source: its parse logic
// is the existing streamParse, unchanged.
type claudeCodeSource struct{}

func (claudeCodeSource) Name() string { return model.SourceClaudeCode }

// Owns matches any .jsonl path; the claude-code source is the fallback, so more
// specific sources (e.g. codex) are consulted first by sourceFor.
func (claudeCodeSource) Owns(path string) bool { return strings.HasSuffix(path, ".jsonl") }

func (claudeCodeSource) SessionIDFromPath(path string) string { return sessionUUIDFromPath(path) }

func (claudeCodeSource) Roots() ([]string, error) { return nil, nil }

func (claudeCodeSource) WholeFileReplay() bool { return false }

func (claudeCodeSource) ParseFile(ing *Ingester, f *os.File, startOffset int64, startSeq int, path string) (parseResult, error) {
	parser := NewParser(startSeq)
	if excluded, err := ing.loadExcludedToolUses(); err != nil {
		ing.log.Warn("load excluded tool uses failed", "err", err)
	} else {
		parser.Seed(excluded)
	}
	msgs, sess, consumed, unparsed, err := ing.streamParse(f, startOffset, parser, path)
	if err != nil {
		return parseResult{}, err
	}
	// Usage pass over the committed complete-line watermark [0, startOffset+consumed).
	// Whole-file by design: the messages table is a filtered subset (clio-MCP
	// tool-use events are dropped yet still carry usage), so the original file is
	// the only complete state. Runs here — outside the write transaction.
	// No tail shortcut: literal last-wins means even a usage-less tail line can
	// change the aggregate (it tombstones an earlier same-uuid entry), so every
	// touch rescans. Cost is bounded by the tail-ingest gate.
	usage := scanClaudeUsage(f, startOffset+consumed, path, ing.log)
	usage.Rows = fillSessionUUID(usage.Rows, sess.UUID)
	return parseResult{Session: sess, Messages: msgs, ClioIDs: parser.ClioToolUseIDs(), Consumed: consumed, Unparsed: unparsed, Usage: usage}, nil
}

// pathUnderAny reports whether path lies within any of roots.
func pathUnderAny(path string, roots []string) bool {
	for _, r := range roots {
		if pathUnder(path, r) {
			return true
		}
	}
	return false
}

// sourceFor returns the registered source that owns path (more specific sources first;
// the claude-code fallback owns any remaining .jsonl), or nil when none does.
func (ing *Ingester) sourceFor(path string) Source {
	for _, s := range ing.sources {
		if s.Owns(path) {
			return s
		}
		if c, ok := s.(treeClaimer); ok && c.ClaimsUnder(path) {
			return nil // inside a source's own tree but not one of its transcripts
		}
	}
	return nil
}

// treeClaimer is implemented by a source whose root holds other .jsonl files that
// are not transcripts (agy keeps chunk copies and scratch files next to them).
// Without it, the claude-code fallback would index those files as Claude sessions.
type treeClaimer interface {
	ClaimsUnder(path string) bool
}

// WalkFiles returns the .jsonl files under root that a registered source owns, so
// files a source keeps out of the claude-code fallback are not counted or queued.
func (ing *Ingester) WalkFiles(root string) ([]string, error) {
	files, err := WalkSessionFiles(root, ing.log)
	if err != nil {
		return nil, err
	}
	out := files[:0]
	for _, f := range files {
		if ing.sourceFor(f) != nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// addAgySource registers the Antigravity CLI source rooted at its brain dir, only
// when that directory exists (see addCodexSource).
func (ing *Ingester) addAgySource() {
	root, err := config.AgyBrainDir()
	if err != nil {
		ing.log.Warn("agy brain dir unavailable", "err", err)
		return
	}
	if fi, statErr := os.Stat(root); statErr != nil || !fi.IsDir() {
		return
	}
	ing.AddSource(agySource{root: root})
}

// extraRoots is the union of registered sources' extra roots, for IngestAll and
// PurgeMissing to span every source. A source whose root is unavailable is skipped
// (logged), never treated as an error.
func (ing *Ingester) extraRoots() []string {
	var out []string
	for _, s := range ing.sources {
		roots, err := s.Roots()
		if err != nil {
			ing.log.Warn("source roots unavailable", "source", s.Name(), "err", err)
			continue
		}
		out = append(out, roots...)
	}
	return out
}

// ExtraRoots returns the registered sources' extra roots (beyond the Claude Code
// projects dir), so the watcher can live-watch every source.
func (ing *Ingester) ExtraRoots() []string { return ing.extraRoots() }

// addCodexSource registers the Codex CLI source rooted at ~/.codex/sessions, but only
// when that directory exists. Codex not being installed is not an error: the source is
// simply not registered, so nothing is walked, watched, or purged for it. Unexported:
// production callers get this via NewWithBuiltinSources; tests inject a codexSource
// with a controlled root directly via AddSource, so a second, real-environment
// registration here would risk pulling in the host's actual ~/.codex/sessions.
func (ing *Ingester) addCodexSource() {
	root, err := config.CodexSessionsDir()
	if err != nil {
		ing.log.Warn("codex sessions dir unavailable", "err", err)
		return
	}
	if fi, statErr := os.Stat(root); statErr != nil || !fi.IsDir() {
		return
	}
	ing.AddSource(codexSource{root: root})
}
