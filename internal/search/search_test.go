package search

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/linhn0617/clio/internal/db"
)

func testDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "s.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func addSession(t *testing.T, d *db.DB, uuid, project string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO sessions(uuid, project_path, source_file, turn_count) VALUES (?,?,?,0)`,
		uuid, project, uuid+".jsonl"); err != nil {
		t.Fatal(err)
	}
}

func addMsg(t *testing.T, d *db.DB, sess string, seq int, role, content string, ts int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO messages(session_uuid, seq, ts, role, content, raw_json) VALUES (?,?,?,?,?,?)`,
		sess, seq, ts, role, content, "{}"); err != nil {
		t.Fatal(err)
	}
}

func addTarget(t *testing.T, d *db.DB, sess, kind, value string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO tool_targets(message_id, session_uuid, ts, kind, value) VALUES (0,?,0,?,?)`,
		sess, kind, value); err != nil {
		t.Fatal(err)
	}
}

func TestSearchFilterBySource(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "cc-1", "/p") // source NULL -> claude-code
	addMsg(t, d, "cc-1", 0, "user", "alpha bravo charlie", time.Now().Unix())
	if _, err := d.Exec(`INSERT INTO sessions(uuid, project_path, source_file, turn_count, source) VALUES ('cx-1','/p','cx-1.jsonl',0,'codex')`); err != nil {
		t.Fatal(err)
	}
	addMsg(t, d, "cx-1", 0, "user", "alpha bravo charlie", time.Now().Unix())
	ctx := context.Background()
	hits := func(o Options) []string {
		o.Query, o.Limit = "alpha bravo charlie", 10
		res, err := Search(ctx, d, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range res {
			out = append(out, r.SessionUUID+":"+r.Source)
		}
		return out
	}
	if got := hits(Options{}); len(got) != 2 {
		t.Fatalf("default (every source): %v want 2", got)
	}
	if got := hits(Options{Source: "claude-code"}); len(got) != 1 || got[0] != "cc-1:claude-code" {
		t.Fatalf("claude-code: %v want [cc-1:claude-code] (NULL source counts as claude-code)", got)
	}
	if got := hits(Options{Source: "codex"}); len(got) != 1 || got[0] != "cx-1:codex" {
		t.Fatalf("codex: %v want [cx-1:codex]", got)
	}
	if got := hits(Options{Source: "all"}); len(got) != 2 {
		t.Fatalf("all: %v want 2", got)
	}
}

// A search hit from a subagent session carries its parent link and type so a
// client can label it; search itself does not filter subagent content out.
func TestSearchResultCarriesSubagentInfo(t *testing.T) {
	d := testDB(t)
	if _, err := d.Exec(`INSERT INTO sessions(uuid, project_path, source_file, turn_count, parent_session, agent_type) VALUES ('agent-z','/p','agent-z.jsonl',0,'parent-z','general-purpose')`); err != nil {
		t.Fatal(err)
	}
	addMsg(t, d, "agent-z", 0, "assistant", "subagentfinding alpha", time.Now().Unix())

	got, err := Search(context.Background(), d, Options{Query: "subagentfinding", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("expected a hit from the subagent session")
	}
	if got[0].ParentSession != "parent-z" || got[0].AgentType != "general-purpose" {
		t.Fatalf("hit should carry parent/type: %+v", got[0])
	}
}

func TestSearchFilterByTool(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p")
	addSession(t, d, "s2", "/p")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "assistant", "fixing the race condition", now)
	addMsg(t, d, "s2", 0, "assistant", "fixing the race condition", now)
	addTarget(t, d, "s1", "tool", "Bash")

	// Both sessions match "race"; only s1 used Bash.
	res, err := Search(context.Background(), d, Options{Query: "race", Tool: "Bash", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].SessionUUID != "s1" {
		t.Fatalf("tool filter: got %+v", res)
	}
}

func TestSearchFilterByTouchedAndRan(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p")
	addSession(t, d, "s2", "/p")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "assistant", "fixing the race condition", now)
	addMsg(t, d, "s2", 0, "assistant", "fixing the race condition", now)
	addTarget(t, d, "s1", "file", "/x/a_b.go") // underscore exercises LIKE escaping
	addTarget(t, d, "s2", "command", "go test ./...")

	res, err := Search(context.Background(), d, Options{Query: "race", Touched: "/x/a_b", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].SessionUUID != "s1" {
		t.Fatalf("touched filter: got %+v", res)
	}

	res2, err := Search(context.Background(), d, Options{Query: "race", Ran: "go test", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2) != 1 || res2[0].SessionUUID != "s2" {
		t.Fatalf("ran filter: got %+v", res2)
	}
}

func TestSearchEmptyQueryErrors(t *testing.T) {
	d := testDB(t)
	if _, err := Search(context.Background(), d, Options{Query: "  "}); err == nil {
		t.Fatal("expected error for empty query")
	}
}

func TestSearchFTS3Char(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "請幫我設計資料庫遷移流程", now)
	addMsg(t, d, "s1", 1, "assistant", "unrelated english text", now)

	res, err := Search(context.Background(), d, Options{Query: "資料庫", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].SessionUUID != "s1" {
		t.Fatalf("expected 1 FTS hit, got %+v", res)
	}
}

// Search results carry the in-session seq of the matched message, so callers
// (e.g. the TUI preview) can window around the actual hit.
func TestSearchPopulatesSeq(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "unrelated preamble", now)
	addMsg(t, d, "s1", 7, "assistant", "the authentication design", now)
	res, err := Search(context.Background(), d, Options{Query: "authentication", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Seq != 7 {
		t.Fatalf("expected the hit to carry seq 7, got %+v", res)
	}
}

func TestSearchCJKShortFallback(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "資料驗證流程很重要", now)

	// 2-char query: trigram can't match, LIKE fallback must.
	res, err := Search(context.Background(), d, Options{Query: "驗證", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("expected LIKE fallback to find 1, got %d", len(res))
	}
}

func TestSearchDialogueOutranksToolOutput(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "how do we handle authentication here", now)
	addMsg(t, d, "s1", 1, "tool_result", "authentication authentication authentication log noise", now)

	res, err := Search(context.Background(), d, Options{Query: "authentication", Limit: 10, IncludeToolOutput: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 2 {
		t.Fatalf("expected both rows, got %d", len(res))
	}
	if res[0].Role != "user" {
		t.Fatalf("expected user message ranked first, got %q", res[0].Role)
	}
}

func TestSearchExcludesToolOutputByDefault(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "tool_result", "matched only in tool output zzztoken", now)

	res, err := Search(context.Background(), d, Options{Query: "zzztoken", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 0 {
		t.Fatalf("tool output should be excluded by default, got %d", len(res))
	}
	res, err = Search(context.Background(), d, Options{Query: "zzztoken", Limit: 10, IncludeToolOutput: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("with include-tool-output expected 1, got %d", len(res))
	}
}

func TestSearchLikeFallbackWithFilters(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/alpha")
	addSession(t, d, "s2", "/p/beta")
	now := time.Now().Unix()
	// 2-char CJK term forces the LIKE path; combine with project + role filters
	// to guard the likeQuery arg-ordering (query terms, then filter args, then limit).
	addMsg(t, d, "s1", 0, "user", "資料驗證很重要", now)
	addMsg(t, d, "s2", 0, "user", "資料驗證很重要", now)
	addMsg(t, d, "s1", 1, "assistant", "資料驗證回覆", now)

	res, err := Search(context.Background(), d, Options{Query: "驗證", ProjectPrefix: "/p/alpha", Role: "user", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].SessionUUID != "s1" || res[0].Role != "user" {
		t.Fatalf("LIKE fallback + filters failed: %+v", res)
	}
}

func TestSearchProjectFilter(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/alpha")
	addSession(t, d, "s2", "/p/beta")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "shared keyword qubit", now)
	addMsg(t, d, "s2", 0, "user", "shared keyword qubit", now)

	res, err := Search(context.Background(), d, Options{Query: "qubit", ProjectPrefix: "/p/alpha", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].SessionUUID != "s1" {
		t.Fatalf("project filter failed: %+v", res)
	}
}

// TestSearchOperatorSafeTerms verifies that FTS-operator characters in query terms
// do not cause syntax errors and match literal content.
func TestSearchOperatorSafeTerms(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "using c++ for performance", now)
	addMsg(t, d, "s1", 1, "user", `"unclosed string literal`, now)
	addMsg(t, d, "s1", 2, "user", "foo OR bar baz", now)
	addMsg(t, d, "s1", 3, "user", "(test expression)", now)

	cases := []struct {
		query   string
		wantHit bool
	}{
		{"c++", true},
		{`"unclosed`, false}, // short (< 3 runes after quote strip)? "unclosed is 8-char: goes FTS. Quoted in MATCH. No error.
		{"foo OR", false},    // "foo" is 3+ runes, "OR" is 2 runes -> hybrid. No error.
		{"(test", false},     // "(test" becomes term "test" after quote stripping? No - terms strips " only. "(" stays.
	}
	_ = cases

	// The main goal: none of these should return an error.
	for _, q := range []string{"c++", `"unclosed`, "foo OR", "(test"} {
		_, err := Search(context.Background(), d, Options{Query: q, Limit: 10, IncludeToolOutput: true})
		if err != nil {
			t.Errorf("query %q returned unexpected error: %v", q, err)
		}
	}

	// c++ should match the message containing "c++"
	res, err := Search(context.Background(), d, Options{Query: "c++", Limit: 10, IncludeToolOutput: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range res {
		if r.SessionUUID == "s1" && r.Role == "user" {
			found = true
		}
	}
	if !found {
		t.Errorf("c++ should have matched 'using c++ for performance', got %+v", res)
	}
}

// TestSearchHybridMixedLength verifies hybrid query: "auth ui" uses FTS for "auth"
// and LIKE for "ui", matching only messages that contain BOTH.
func TestSearchHybridMixedLength(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()

	// Seed many rows so an accidental early-LIMIT would drop the "both terms" match.
	// High-cardinality guard: 60 "auth-only" rows before the target row.
	for i := 0; i < 60; i++ {
		addMsg(t, d, "s1", i, "user", "auth authentication system", now-int64(i))
	}
	// The row that contains BOTH "auth" and "ui" — at seq 60, older timestamp.
	addMsg(t, d, "s1", 60, "user", "auth and ui components together", now-100)
	// A row with only "ui".
	addMsg(t, d, "s1", 61, "user", "ui components only", now-101)

	res, err := Search(context.Background(), d, Options{Query: "auth ui", Limit: 10, IncludeToolOutput: true})
	if err != nil {
		t.Fatalf("hybrid query returned error: %v", err)
	}

	// All returned results must contain "ui" (the short-term LIKE filter).
	for _, r := range res {
		if !strings.Contains(strings.ToLower(r.Snippet), "ui") {
			t.Errorf("result missing 'ui': %q", r.Snippet)
		}
	}

	// The "auth-only" message must NOT be in results.
	for _, r := range res {
		if r.Snippet == "auth authentication system" {
			t.Errorf("auth-only row should be excluded by ui LIKE filter")
		}
	}

	// Must have at least 1 result (the both-terms row).
	if len(res) == 0 {
		t.Fatal("expected at least one result with both 'auth' and 'ui'")
	}
}

// TestSearchAllShortQuery verifies the all-short LIKE path.
func TestSearchAllShortQuery(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "ui panel navigation", now)
	addMsg(t, d, "s1", 1, "user", "something else entirely", now)

	res, err := Search(context.Background(), d, Options{Query: "ui", Limit: 10})
	if err != nil {
		t.Fatalf("all-short query error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 result for 'ui', got %d: %+v", len(res), res)
	}
}

// TestSearchProjectPrefixEscaping verifies that _ in a project prefix is escaped,
// so /x/a_b matches /x/a_b/... but NOT /x/axb.
func TestSearchProjectPrefixEscaping(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/x/a_b")
	addSession(t, d, "s2", "/x/axb")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "authentication service here", now)
	addMsg(t, d, "s2", 0, "user", "authentication service here", now)

	res, err := Search(context.Background(), d, Options{Query: "authentication", ProjectPrefix: "/x/a_b", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.SessionUUID == "s2" {
			t.Errorf("project /x/axb should NOT match prefix /x/a_b (underscore must be escaped)")
		}
	}
	found := false
	for _, r := range res {
		if r.SessionUUID == "s1" {
			found = true
		}
	}
	if !found {
		t.Errorf("project /x/a_b should match prefix /x/a_b, got %+v", res)
	}
}

// TestSearchContentLikeEscaping verifies that % and _ in content terms match literally.
func TestSearchContentLikeEscaping(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "result is 100% correct", now)
	addMsg(t, d, "s1", 1, "user", "file_name is important", now)
	addMsg(t, d, "s1", 2, "user", "nothing special here at all", now)

	// 2-char "%" would normally match everything in LIKE without escaping.
	// But "%" is 1 rune, so it goes to the all-short likeQuery path.
	// With escaping, it should match only messages containing literal %.
	res, err := Search(context.Background(), d, Options{Query: "%", Limit: 10})
	if err != nil {
		t.Fatalf("percent query error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("'%%' should match only 1 message with literal %%, got %d: %+v", len(res), res)
	}

	res, err = Search(context.Background(), d, Options{Query: "_", Limit: 10})
	if err != nil {
		t.Fatalf("underscore query error: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("'_' should match only 1 message with literal _, got %d: %+v", len(res), res)
	}
}

// TestSearchAllPunctuationQuery verifies *** returns without error (all short, no match).
func TestSearchAllPunctuationQuery(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "hello world", now)

	_, err := Search(context.Background(), d, Options{Query: "***", Limit: 10})
	if err != nil {
		t.Errorf("all-punctuation query *** should not error, got: %v", err)
	}
}

// TestSearchQuotedPhraseWithShortTerm verifies "auth flow" ui works (quoted phrase + short term).
func TestSearchQuotedPhraseWithShortTerm(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	// This message has both "auth flow" phrase and "ui".
	addMsg(t, d, "s1", 0, "user", "auth flow and ui components", now)
	// This has "auth flow" but not "ui".
	addMsg(t, d, "s1", 1, "user", "auth flow without other thing", now)

	res, err := Search(context.Background(), d, Options{Query: `"auth flow" ui`, Limit: 10})
	if err != nil {
		t.Fatalf(`"auth flow" ui returned error: %v`, err)
	}
	if len(res) == 0 {
		t.Fatal("expected at least one result for \"auth flow\" ui")
	}
	// Only the message with both "auth flow" and "ui" should appear.
	// The snippet may be truncated by FTS, so check message IDs rather than snippet text.
	// The row with seq=1 ("auth flow without other thing") should NOT be in results.
	// Verify: all results should be seq=0 (the both-terms row).
	for _, r := range res {
		// The seq-1 row content does NOT contain "ui", so it must be excluded.
		// We verify by checking that no result has "without" in its snippet
		// (that phrase is unique to the auth-flow-only row).
		if strings.Contains(r.Snippet, "without") {
			t.Errorf("auth-flow-only row should be excluded by ui LIKE filter, snippet: %q", r.Snippet)
		}
	}
}

// TestSearchExplainQueryPlanUsesFTS verifies the hybrid query uses the FTS virtual table.
func TestSearchExplainQueryPlanUsesFTS(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "authentication ui components", now)

	// Build the same SQL the hybridQuery would use for "auth ui" (long=["auth"], short=["ui"]).
	hybridSQL := `SELECT m.id, m.session_uuid, COALESCE(s.project_path,''), m.role, COALESCE(m.ts,0),
		snippet(messages_fts,0,'[',']','…',10), bm25(messages_fts)
		FROM messages_fts
		JOIN messages m ON m.id = messages_fts.rowid
		LEFT JOIN sessions s ON s.uuid = m.session_uuid
		WHERE messages_fts MATCH ? AND m.content LIKE ? ESCAPE '\' AND m.role IN ('user','assistant')
		ORDER BY bm25(messages_fts) LIMIT ?`

	rows, err := d.Query("EXPLAIN QUERY PLAN "+hybridSQL, `"auth"`, "%ui%", 100)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	defer rows.Close()

	var planLines []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan EXPLAIN row: %v", err)
		}
		planLines = append(planLines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("EXPLAIN rows error: %v", err)
	}

	t.Logf("EXPLAIN QUERY PLAN output:")
	for _, line := range planLines {
		t.Logf("  %s", line)
	}

	hasFTS := false
	hasFullScan := false
	for _, line := range planLines {
		if strings.Contains(line, "messages_fts") {
			hasFTS = true
		}
		// A full scan of the base messages table (not via FTS) would look like "SCAN messages"
		if strings.Contains(line, "SCAN messages ") || line == "SCAN messages" {
			hasFullScan = true
		}
	}

	if !hasFTS {
		t.Errorf("EXPLAIN QUERY PLAN does not reference messages_fts — FTS index not used. Plan: %v", planLines)
	}
	if hasFullScan {
		t.Errorf("EXPLAIN QUERY PLAN shows full SCAN messages — FTS-first not achieved. Plan: %v", planLines)
	}
}

// TestSearchZeroTermQuery verifies that non-empty/non-whitespace input that parses
// to zero terms (only quote characters) does not raise a raw SQL error — it returns
// an empty result set. Guards the codex finding that `"`, `""`, `"""`, ` "" ` slipped
// past the TrimSpace empty-query guard and built malformed `WHERE  AND ...` SQL.
func TestSearchZeroTermQuery(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	addMsg(t, d, "s1", 0, "user", "hello world", now)

	for _, q := range []string{`"`, `""`, `"""`, ` "" `} {
		res, err := Search(context.Background(), d, Options{Query: q, Limit: 10})
		if err != nil {
			t.Errorf("query %q returned unexpected error: %v", q, err)
		}
		if len(res) != 0 {
			t.Errorf("query %q expected empty results, got %d", q, len(res))
		}
		// IncludeToolOutput=true exercises the other role-filter branch.
		res, err = Search(context.Background(), d, Options{Query: q, Limit: 10, IncludeToolOutput: true})
		if err != nil {
			t.Errorf("query %q (IncludeToolOutput) returned unexpected error: %v", q, err)
		}
		if len(res) != 0 {
			t.Errorf("query %q (IncludeToolOutput) expected empty results, got %d", q, len(res))
		}
	}
}

// TestSearchFTSSnippetHasReadableContext guards against the trigram-tokenizer
// snippet bug: messages_fts tokenizes as trigram, so snippet()'s token-count
// argument is ~1 char of context per token, not ~1 word. At the old value (10)
// the ~12-char window doesn't even fit the 14-char matched word "authentication"
// whole, let alone any neighboring context — it comes back as a mid-word
// fragment. At 64 tokens (~66 chars) the window should comfortably fit the
// matched word plus a word of context on each side.
func TestSearchFTSSnippetHasReadableContext(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	content := "the team discussed authentication overhaul today and then " +
		strings.Repeat("continued talking about various unrelated other topics for a very long time to pad this message out well past the token window so truncation kicks in reliably. ", 3)
	addMsg(t, d, "s1", 0, "user", content, now)

	res, err := Search(context.Background(), d, Options{Query: "authentication", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 hit, got %d: %+v", len(res), res)
	}
	snip := res[0].Snippet
	if !strings.Contains(snip, "authentication") {
		t.Fatalf("snippet should contain the full matched word (not a mid-word fragment), got %q", snip)
	}
	if !strings.Contains(snip, "discussed") || !strings.Contains(snip, "overhaul") {
		t.Fatalf("snippet should carry readable context on both sides of the match, got %q", snip)
	}
	if utf8.RuneCountInString(snip) < 30 {
		t.Fatalf("snippet too short to be readable context: %q", snip)
	}
}

// TestSearchLikeSnippetCentersOnHit guards against the LIKE-fallback snippet
// bug: likeQuery used to always emit substr(content,1,160) regardless of
// where the matched term actually occurred, so a hit past the 160th char
// produced a snippet that didn't contain the match at all. The matched term
// here sits well past the first 200 chars.
func TestSearchLikeSnippetCentersOnHit(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	padding := strings.Repeat("filler ", 40) // 280 ASCII runes, no term in it
	content := padding + "找到關鍵字在這裡" + strings.Repeat(" more filler text", 10)
	if utf8.RuneCountInString(padding) < 200 {
		t.Fatalf("test setup: padding too short: %d runes", utf8.RuneCountInString(padding))
	}
	addMsg(t, d, "s1", 0, "user", content, now)

	// 2-char CJK term: below the 3-rune long/short cutoff, forces the LIKE path.
	res, err := Search(context.Background(), d, Options{Query: "關鍵", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 hit, got %d: %+v", len(res), res)
	}
	snip := res[0].Snippet
	if !strings.Contains(snip, "關鍵") {
		t.Fatalf("snippet must contain the matched term, got %q", snip)
	}
	if !strings.HasPrefix(snip, "…") {
		t.Fatalf("snippet should be marked as truncated at the start (match is far past char 160), got %q", snip)
	}
	if !strings.HasSuffix(snip, "…") {
		t.Fatalf("snippet should be marked as truncated at the end, got %q", snip)
	}
}

// TestSearchLikeSnippetCJKRuneBoundary uses dense CJK content (no ASCII
// spaces) on both sides of the match so that any byte-based (rather than
// rune-based) window slicing would corrupt a multi-byte UTF-8 sequence at
// the window edge.
func TestSearchLikeSnippetCJKRuneBoundary(t *testing.T) {
	d := testDB(t)
	addSession(t, d, "s1", "/p/one")
	now := time.Now().Unix()
	before := strings.Repeat("填充內容測試文字", 30) // 240 CJK runes, no term
	after := strings.Repeat("後續補充說明文字", 30)  // 240 CJK runes, no term
	content := before + "驗證" + after
	addMsg(t, d, "s1", 0, "user", content, now)

	res, err := Search(context.Background(), d, Options{Query: "驗證", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("expected 1 hit, got %d: %+v", len(res), res)
	}
	snip := res[0].Snippet
	if !utf8.ValidString(snip) {
		t.Fatalf("snippet corrupted a multi-byte rune at the window edge: %q", snip)
	}
	if !strings.Contains(snip, "驗證") {
		t.Fatalf("snippet must contain the matched term, got %q", snip)
	}
}
