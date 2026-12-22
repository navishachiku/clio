package ingest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const agyTestID = "67a21a24-614c-4f3d-9eaf-b3fc0ff13f17"

// agyFixture lays out an agy home: <dir>/history.jsonl and <dir>/brain/<id>/... .
// It returns the brain root and the transcript path.
func agyFixture(t *testing.T, transcript string) (root, path string) {
	t.Helper()
	dir := t.TempDir()
	root = filepath.Join(dir, "brain")
	logs := filepath.Join(root, agyTestID, ".system_generated", "logs")
	mustWrite(t, filepath.Join(logs, agyTranscriptName), transcript)
	// The same log split into a chunk, plus scratch work: neither is a conversation.
	mustWrite(t, filepath.Join(logs, "chunks", "transcript_full", "00000000.jsonl"), transcript)
	mustWrite(t, filepath.Join(root, agyTestID, "scratch", "notes.jsonl"), `{"type":"user","message":{"role":"user","content":"scratch"}}`+"\n")
	mustWrite(t, filepath.Join(root, agyTestID, "stray.jsonl"), `{"type":"user","message":{"role":"user","content":"stray"}}`+"\n")
	mustWrite(t, filepath.Join(dir, "history.jsonl"),
		`{"display":"older prompt","timestamp":1,"workspace":"/Users/dev"}`+"\n"+
			`{"conversationId":"`+agyTestID+`","display":"fix it","timestamp":2,"workspace":"/Users/dev/myproj"}`+"\n")
	return root, filepath.Join(logs, agyTranscriptName)
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const agyTranscript = `{"step_index":"0","source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-22T06:40:17Z","content":"<USER_REQUEST>\nadd an agy source to clio\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-22T14:40:17+08:00.\n</ADDITIONAL_METADATA>\n<USER_SETTINGS_CHANGE>\nThe user changed setting Model Selection.\n</USER_SETTINGS_CHANGE>"}
{"step_index":"1","source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-22T06:40:18Z","model":"gemini-helium-medium","input_tokens":"1000","cache_read_tokens":"400","output_tokens":"50","thinking":"Need to read the adapter first.","tool_calls":[{"name":"read_file","args":{"Path":"/Users/dev/myproj/source.go"}},{"name":"run_command","args":{"CommandLine":"go test ./...","WaitMsBeforeAsync":500}}]}
{"step_index":"2","source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-22T06:40:20Z","content":"package ingest // file body"}
{"step_index":"3","source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-22T06:40:21Z","content":"Reminder: work efficiently."}
{"step_index":"4","source":"SYSTEM","type":"ERROR_MESSAGE","status":"ERROR","created_at":"2026-12-22T06:40:22Z","error":"HTTP 503"}
{"step_index":"5","source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-22T06:40:23Z","content":"# Resuming from a compaction"}
{"step_index":"6","source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-22T06:40:30Z","model":"gemini-helium-medium","input_tokens":"2000","cache_read_tokens":"0","output_tokens":"70","content":"The agy adapter is done."}
`

func TestAgySourceIngest(t *testing.T) {
	root, _ := agyFixture(t, agyTranscript)
	database := openTestDB(t)
	ing := New(database, nil)
	ing.AddSource(agySource{root: root})
	if _, err := ing.IngestAll(context.Background(), t.TempDir(), false); err != nil {
		t.Fatal(err)
	}

	var sessions int
	database.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if sessions != 1 {
		t.Fatalf("sessions=%d want 1 (chunk copy, scratch and stray .jsonl must not be indexed as Claude sessions)", sessions)
	}
	var src, pp, title string
	if err := database.QueryRow(`SELECT source, COALESCE(project_path,''), COALESCE(title,'') FROM sessions WHERE uuid=?`, agyTestID).Scan(&src, &pp, &title); err != nil {
		t.Fatalf("agy session not indexed: %v", err)
	}
	if src != "agy" || pp != "/Users/dev/myproj" || title != "add an agy source to clio" {
		t.Fatalf("session = (%q, %q, %q), want agy, project from history.jsonl, unwrapped title", src, pp, title)
	}

	roleCount := func(role string) int {
		var n int
		database.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_uuid=? AND role=?`, agyTestID, role).Scan(&n)
		return n
	}
	want := map[string]int{"user": 1, "thinking": 1, "assistant": 1, "tool_use": 2, "tool_result": 1}
	for role, n := range want {
		if got := roleCount(role); got != n {
			t.Errorf("%s messages=%d want %d (system, error and checkpoint steps are skipped)", role, got, n)
		}
	}
	var user string
	database.QueryRow(`SELECT content FROM messages WHERE session_uuid=? AND role='user'`, agyTestID).Scan(&user)
	if user != "add an agy source to clio" {
		t.Fatalf("user content=%q, want only the <USER_REQUEST> body", user)
	}

	targets := map[string]bool{}
	rows, err := database.Query(`SELECT kind, value FROM tool_targets`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		targets[k+":"+v] = true
	}
	rows.Close()
	for _, w := range []string{"file:/Users/dev/myproj/source.go", "command:go test ./...", "tool:read_file", "tool:run_command"} {
		if !targets[w] {
			t.Errorf("missing tool target %s (have %v)", w, targets)
		}
	}

	var in, out, cache, total int64
	var mdl string
	if err := database.QueryRow(`SELECT model, input_tokens, output_tokens, cache_read_tokens, total_tokens FROM session_usage WHERE session_uuid=?`, agyTestID).Scan(&mdl, &in, &out, &cache, &total); err != nil {
		t.Fatalf("usage row: %v", err)
	}
	if mdl != "gemini-helium-medium" || in != 3000 || out != 120 || cache != 400 || total != 3120 {
		t.Fatalf("usage = %s in=%d out=%d cache=%d total=%d, want per-call sums", mdl, in, out, cache, total)
	}
}

func TestAgySourceResumesAfterPartialLine(t *testing.T) {
	lines := strings.SplitAfter(agyTranscript, "\n")
	head := strings.Join(lines[:3], "")
	last := lines[6]
	root, path := agyFixture(t, head+last[:40]) // last step still being written
	database := openTestDB(t)
	ing := New(database, nil)
	ing.AddSource(agySource{root: root})
	ctx := context.Background()
	if _, err := ing.IngestAll(ctx, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	count := func(role string) int {
		var n int
		database.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_uuid=? AND role=?`, agyTestID, role).Scan(&n)
		return n
	}
	if count("assistant") != 0 {
		t.Fatalf("a partial line must not be indexed")
	}
	mustWrite(t, path, head+last)
	if _, err := ing.IngestAll(ctx, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	if count("assistant") != 1 || count("user") != 1 {
		t.Fatalf("after completion: assistant=%d user=%d, want 1 and 1 (no duplicates)", count("assistant"), count("user"))
	}
	var in int64
	database.QueryRow(`SELECT input_tokens FROM session_usage WHERE session_uuid=?`, agyTestID).Scan(&in)
	if in != 3000 {
		t.Fatalf("input_tokens=%d want 3000 after the tail is ingested", in)
	}
}

func TestAgyPaths(t *testing.T) {
	root := filepath.Join("/h", "brain")
	s := agySource{root: root}
	good := filepath.Join(root, agyTestID, ".system_generated", "logs", agyTranscriptName)
	if !s.Owns(good) || s.SessionIDFromPath(good) != agyTestID {
		t.Fatalf("Owns/SessionIDFromPath reject the transcript path")
	}
	for _, p := range []string{
		filepath.Join(root, agyTestID, ".system_generated", "logs", "chunks", "transcript_full", "00000000.jsonl"),
		filepath.Join(root, agyTestID, ".system_generated", "logs", "chunks", agyTranscriptName),
		filepath.Join(root, "x", agyTestID, ".system_generated", "logs", agyTranscriptName),
		filepath.Join("/elsewhere", agyTestID, ".system_generated", "logs", agyTranscriptName),
	} {
		if s.Owns(p) {
			t.Errorf("Owns(%s) = true, want false", p)
		}
	}
}
