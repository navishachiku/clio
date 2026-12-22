package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/linhn0617/clio/internal/registry"
)

// withFakeDefaultSource swaps the registry so its primary source is
// "custom-default" (not "claude-code"), restoring the original Seed on
// cleanup. Used to prove each handler's omitted "source" covers every source
// (registry.DefaultFilter) rather than a hardcoded or primary-source filter.
func withFakeDefaultSource(t *testing.T) {
	t.Helper()
	orig := registry.Seed
	t.Cleanup(func() { registry.Seed = orig })
	registry.Seed = []registry.Entry{
		{Name: "custom-default", RootDir: func() (string, error) { return "", nil }},
		{Name: "codex", RootDir: func() (string, error) { return "", nil }},
	}
}

func TestHandleListSessionsDefaultCoversEverySource(t *testing.T) {
	withFakeDefaultSource(t)
	d := testDB(t)
	addSessionWithSource(t, d, "cd1", "/p", "custom-default")
	addSessionWithSource(t, d, "cx1", "/p", "codex")

	m := resultJSON(t, call(t, handleListSessions(d, nil), map[string]any{}))
	if rows, _ := m["sessions"].([]any); len(rows) != 2 {
		t.Fatalf("expected both sources without an explicit source, got %d: %v", len(rows), rows)
	}
	m = resultJSON(t, call(t, handleListSessions(d, nil), map[string]any{"source": "custom-default"}))
	if rows, _ := m["sessions"].([]any); len(rows) != 1 {
		t.Fatalf("expected an explicit source to filter, got %d: %v", len(rows), rows)
	}
}

func TestHandleSearchDefaultCoversEverySource(t *testing.T) {
	withFakeDefaultSource(t)
	d := testDB(t)
	addSessionWithSource(t, d, "cd1", "/p", "custom-default")
	addMsg(t, d, "cd1", 1, "user", "widget gadget")
	addSessionWithSource(t, d, "cx1", "/p", "codex")
	addMsg(t, d, "cx1", 1, "user", "widget gadget")

	m := resultJSON(t, call(t, handleSearch(d, nil), map[string]any{"query": "widget"}))
	if rows, _ := m["results"].([]any); len(rows) != 2 {
		t.Fatalf("expected hits from both sources, got %d: %v", len(rows), rows)
	}
}

func TestHandleActivitySummaryDefaultCoversEverySource(t *testing.T) {
	withFakeDefaultSource(t)
	d := testDB(t)
	addSessionWithSource(t, d, "cd1", "/p", "custom-default")
	addSessionWithSource(t, d, "cx2", "/q", "codex")

	m := resultJSON(t, call(t, handleActivitySummary(d, nil), map[string]any{"group_by": "project"}))
	if buckets, _ := m["buckets"].([]any); len(buckets) != 2 {
		t.Fatalf("expected a bucket per project across both sources, got %d: %v", len(buckets), buckets)
	}
}

func TestHandleAskDefaultCoversEverySource(t *testing.T) {
	withFakeDefaultSource(t)
	d := testDB(t)
	addSessionWithSource(t, d, "cd1", "/p", "custom-default")
	addMsg(t, d, "cd1", 1, "user", "authentication bug repro")
	addSessionWithSource(t, d, "cx1", "/p", "codex")
	addMsg(t, d, "cx1", 1, "user", "authentication bug repro")

	m := resultJSON(t, call(t, handleAsk(d, nil), map[string]any{"question": "authentication bug"}))
	if groups, _ := m["groups"].([]any); len(groups) != 2 {
		t.Fatalf("expected a group per source, got %d: %v", len(groups), groups)
	}
}

func TestHandleReadSessionDefaultCoversEverySource(t *testing.T) {
	withFakeDefaultSource(t)
	d := testDB(t)
	// Non-exact prefixes: ResolvePrefix's exact-match fast path ignores source,
	// so the prefix-match path is where the default scope applies.
	addSessionWithSource(t, d, "cd1-full", "/p", "custom-default")
	addSessionWithSource(t, d, "cx1-full", "/p", "codex")

	for prefix, want := range map[string]string{"cd1": "cd1-full", "cx1": "cx1-full"} {
		r := call(t, handleReadSession(d, nil), map[string]any{"uuid": prefix})
		if r.IsError {
			t.Fatalf("prefix %q should resolve without an explicit source, got error: %+v", prefix, r)
		}
		sess, _ := resultJSON(t, r)["session"].(map[string]any)
		if sess["uuid"] != want {
			t.Errorf("prefix %q resolved to %v, want %s", prefix, sess["uuid"], want)
		}
	}
	r := call(t, handleReadSession(d, nil), map[string]any{"uuid": "cx1", "source": "custom-default"})
	if !r.IsError {
		t.Fatal("an explicit source must still scope the prefix lookup")
	}
}

// An ambiguous read_session prefix lists candidates with the same RFC 3339
// times every other MCP tool returns.
func TestHandleReadSessionAmbiguousUsesRFC3339(t *testing.T) {
	d := testDB(t)
	ts := time.Date(2026, 10, 1, 9, 30, 0, 0, time.Local).Unix()
	for _, u := range []string{"amb-1", "amb-2"} {
		if _, err := d.Exec(`INSERT INTO sessions(uuid, project_path, source_file, started_at, ended_at, turn_count, title, source) VALUES (?,?,?,?,?,?,?,?)`,
			u, "/p", u+".jsonl", ts, ts, 1, "t", "claude-code"); err != nil {
			t.Fatal(err)
		}
	}
	r := call(t, handleReadSession(d, nil), map[string]any{"uuid": "amb", "source": "claude-code"})
	if !r.IsError || len(r.Content) == 0 {
		t.Fatalf("want an error result, got %+v", r)
	}
	text := r.Content[0].(mcp.TextContent).Text
	if !strings.Contains(text, tsString(ts)) || !strings.Contains(text, "amb-1") || strings.Contains(text, time.Unix(ts, 0).Format("2006-01-02 15:04")) {
		t.Fatalf("want RFC 3339 candidate times:\n%s", text)
	}
}
