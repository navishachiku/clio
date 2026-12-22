package ingest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/linhn0617/clio/internal/model"
)

// agyTranscriptName is the one file per Antigravity CLI conversation that clio
// indexes: <brain>/<conversation-id>/.system_generated/logs/transcript_full.jsonl.
// It is an append-only step log. The same directory tree also holds
// chunks/transcript_full/NNNNNNNN.jsonl (a byte-for-byte split of the same log),
// scratch files and uploads; none of those are conversations.
const agyTranscriptName = "transcript_full.jsonl"

// agySource ingests Antigravity CLI (agy) transcripts under ~/.gemini/antigravity-cli/brain.
type agySource struct {
	root string // the brain dir
}

func (agySource) Name() string { return model.SourceAgy }

// Owns matches <root>/<id>/.system_generated/logs/transcript_full.jsonl.
func (s agySource) Owns(path string) bool {
	return s.root != "" && agySessionDir(s.root, path) != ""
}

// ClaimsUnder reports that every other file under the brain dir belongs to agy
// too, so the claude-code fallback never indexes agy's chunk copies or scratch
// .jsonl files as Claude sessions.
func (s agySource) ClaimsUnder(path string) bool {
	return s.root != "" && pathUnder(path, s.root)
}

// SessionIDFromPath returns the conversation directory name.
func (s agySource) SessionIDFromPath(path string) string {
	return agySessionDir(s.root, path)
}

// agySessionDir returns the conversation id when path is root/<id>/.system_generated/logs/transcript_full.jsonl.
func agySessionDir(root, path string) string {
	if filepath.Base(path) != agyTranscriptName {
		return ""
	}
	logs := filepath.Dir(path)
	gen := filepath.Dir(logs)
	conv := filepath.Dir(gen)
	if filepath.Base(logs) != "logs" || filepath.Base(gen) != ".system_generated" {
		return ""
	}
	if root != "" && filepath.Clean(filepath.Dir(conv)) != filepath.Clean(root) {
		return ""
	}
	return dirName(conv)
}

func (s agySource) Roots() ([]string, error) {
	if s.root == "" {
		return nil, nil
	}
	return []string{s.root}, nil
}

func (agySource) WholeFileReplay() bool { return false }

// agyStep is one line of transcript_full.jsonl. Token counts are decimal strings.
type agyStep struct {
	Type      string          `json:"type"`
	CreatedAt string          `json:"created_at"`
	Content   string          `json:"content"`
	Thinking  string          `json:"thinking"`
	ToolCalls []agyToolCall   `json:"tool_calls"`
	Model     string          `json:"model"`
	Input     json.RawMessage `json:"input_tokens"`
	CacheRead json.RawMessage `json:"cache_read_tokens"`
	Output    json.RawMessage `json:"output_tokens"`
}

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// ParseFile parses an agy transcript from startOffset. Indexed: the user's request
// (USER_INPUT, unwrapped from <USER_REQUEST>), model replies and their thinking and
// tool calls (PLANNER_RESPONSE), and tool results (GENERIC). Skipped as harness
// noise: SYSTEM_MESSAGE reminders, ERROR_MESSAGE transport errors and CHECKPOINT
// compaction summaries.
func (s agySource) ParseFile(ing *Ingester, f *os.File, startOffset int64, startSeq int, path string) (parseResult, error) {
	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return parseResult{}, err
	}
	sess := model.Session{UUID: s.SessionIDFromPath(path), SourceFile: path, Source: model.SourceAgy}
	sess.ProjectPath = agyWorkspace(s.root, sess.UUID)
	var msgs []model.Message
	var consumed, unparsed int64
	seq := startSeq

	// raw is the redacted source line, stored on every message the line yields
	// (as the Claude path does for a multi-block event).
	var raw string
	add := func(ts int64, role, content string, tcs []model.ToolCall, targets []model.ToolTarget) {
		content = strings.TrimSpace(content)
		if content == "" && len(tcs) == 0 {
			return
		}
		msgs = append(msgs, model.Message{
			SessionUUID: sess.UUID,
			Seq:         seq,
			TS:          ts,
			Role:        role,
			Content:     truncateForFTS(redactString(content)),
			RawJSON:     raw,
			ToolCalls:   tcs,
			Targets:     targets,
		})
		seq++
	}

	r := bufio.NewReaderSize(f, readBufBytes)
	for {
		data, n, terminated, overCap, err := readCappedLine(r, maxLineBytes)
		if err != nil && err != io.EOF {
			return parseResult{}, err
		}
		if !terminated {
			break // a step still being written: resumed next pass
		}
		consumed += int64(n)
		if overCap {
			ing.log.Warn("skip over-cap line", "file", path, "bytes", n)
			unparsed++
			continue
		}
		line := bytes.TrimSuffix(data, []byte("\n"))
		if len(line) == 0 {
			continue
		}
		var st agyStep
		if err := json.Unmarshal(line, &st); err != nil {
			ing.log.Warn("skip malformed agy line", "file", path, "err", err)
			unparsed++
			continue
		}
		ts := parseTS(st.CreatedAt)
		if ts != 0 {
			if sess.StartedAt == 0 || ts < sess.StartedAt {
				sess.StartedAt = ts
			}
			if ts > sess.EndedAt {
				sess.EndedAt = ts
			}
		}
		switch st.Type {
		case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC":
			raw = string(redactJSON(line))
		}
		switch st.Type {
		case "USER_INPUT":
			text := agyUserText(st.Content)
			if text == "" {
				continue
			}
			add(ts, model.RoleUser, text, nil, nil)
			if sess.Title == "" {
				sess.Title = titleFrom(redactString(text))
			}
		case "PLANNER_RESPONSE":
			if st.Thinking != "" {
				add(ts, model.RoleThinking, st.Thinking, nil, nil)
			}
			add(ts, model.RoleAssistant, st.Content, nil, nil)
			for _, tc := range st.ToolCalls {
				if tc.Name == "" || strings.HasPrefix(tc.Name, clioMCPToolPrefix) {
					continue
				}
				var rm redactMemo
				summary := agyToolSummary(tc.Name, tc.Args, &rm)
				add(ts, model.RoleToolUse, strings.TrimSpace(tc.Name+" "+summary),
					[]model.ToolCall{{ToolName: tc.Name, ParamsSummary: summary}}, agyExtractTargets(tc.Name, tc.Args, &rm))
			}
		case "GENERIC":
			add(ts, model.RoleToolResult, st.Content, nil, nil)
		}
	}

	usage := scanAgyUsage(f, startOffset+consumed, path, ing)
	usage.Rows = fillSessionUUID(usage.Rows, sess.UUID)
	return parseResult{Session: sess, Messages: msgs, Consumed: consumed, Unparsed: unparsed, Usage: usage}, nil
}

// agyUserText returns the text inside <USER_REQUEST>…</USER_REQUEST>. agy appends
// harness blocks (<ADDITIONAL_METADATA>, <USER_SETTINGS_CHANGE>, <SKILL>, <PLAN>)
// after it; those are not what the user typed. Content without the wrapper is
// returned as-is.
func agyUserText(c string) string {
	_, rest, ok := strings.Cut(c, "<USER_REQUEST>")
	if !ok {
		return strings.TrimSpace(c)
	}
	body, _, _ := strings.Cut(rest, "</USER_REQUEST>")
	return strings.TrimSpace(body)
}

// agyCommandTarget maps an agy tool call to the command or file it acted on.
//   - run_command                     → its CommandLine.
//   - read_file, write_file, edit_file → its Path.
func agyCommandTarget(name string, args json.RawMessage) (kind, value string, ok bool) {
	var a struct {
		CommandLine string `json:"CommandLine"`
		Path        string `json:"Path"`
	}
	if json.Unmarshal(args, &a) != nil {
		return "", "", false
	}
	switch name {
	case "run_command":
		if v := strings.TrimSpace(a.CommandLine); v != "" {
			return model.TargetCommand, v, true
		}
	case "read_file", "write_file", "edit_file":
		if v := strings.TrimSpace(a.Path); v != "" {
			return model.TargetFile, v, true
		}
	}
	return "", "", false
}

func agyExtractTargets(name string, args json.RawMessage, rm *redactMemo) []model.ToolTarget {
	out := []model.ToolTarget{{Kind: model.TargetTool, Value: name}}
	if kind, value, ok := agyCommandTarget(name, args); ok {
		out = append(out, model.ToolTarget{Kind: kind, Value: capValue(rm.redact(value))})
	}
	return out
}

func agyToolSummary(name string, args json.RawMessage, rm *redactMemo) string {
	if _, value, ok := agyCommandTarget(name, args); ok {
		return trimToValidUTF8(firstLine(rm.redact(value), 200))
	}
	return ""
}

// agyWorkspace looks the conversation up in agy's prompt history
// (<brain>/../history.jsonl), whose newer entries carry {conversationId, workspace}.
// Transcripts themselves record no working directory, so conversations without a
// history entry (older ones, and ones synced from other machines) get no project.
func agyWorkspace(root, id string) string {
	if root == "" || id == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(filepath.Dir(root), "history.jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()
	needle := []byte(id)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	for sc.Scan() {
		if !bytes.Contains(sc.Bytes(), needle) {
			continue
		}
		var h struct {
			ConversationID string `json:"conversationId"`
			Workspace      string `json:"workspace"`
		}
		if json.Unmarshal(sc.Bytes(), &h) == nil && h.ConversationID == id && h.Workspace != "" {
			return h.Workspace
		}
	}
	return ""
}

// scanAgyUsage sums per-model token counts over the complete-line prefix
// [0, limit) of the transcript. Each PLANNER_RESPONSE carries its own call's
// counts (not a running total), so the session aggregate is a plain sum; a whole
// prefix pass keeps it a pure function of the file, like the Claude path.
// input_tokens is taken to include cache_read_tokens (Gemini API convention), so
// the total is input+output.
func scanAgyUsage(f *os.File, limit int64, path string, ing *Ingester) *usageResult {
	res := &usageResult{}
	if limit <= 0 {
		res.Outcome = usageDelete
		return res
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		ing.log.Warn("usage scan seek failed", "file", path, "err", err)
		res.Outcome = usageScanFailed
		return res
	}
	acc := newUsageAcc(model.SourceAgy)
	r := bufio.NewReaderSize(io.LimitReader(f, limit), usageReadBufBytes)
	for {
		data, _, terminated, overCap, err := readCappedLine(r, maxLineBytes)
		if err != nil && err != io.EOF {
			ing.log.Warn("usage scan read failed", "file", path, "err", err)
			res.Outcome = usageScanFailed
			return res
		}
		if !terminated {
			break
		}
		if overCap || !bytes.Contains(data, []byte(`"PLANNER_RESPONSE"`)) {
			continue
		}
		var st agyStep
		if json.Unmarshal(data, &st) != nil || st.Type != "PLANNER_RESPONSE" {
			res.Skipped++
			continue
		}
		in, okIn := agyTokens(st.Input)
		out, okOut := agyTokens(st.Output)
		cache, _ := agyTokens(st.CacheRead)
		if !okIn && !okOut {
			continue
		}
		row := acc.row(st.Model)
		row.InputTokens += in
		row.OutputTokens += out
		row.CacheRead += cache
		row.TotalTokens += in + out
	}
	res.Rows = acc.finish("", false)
	res.Outcome = usageReplace
	if len(res.Rows) == 0 {
		res.Outcome = usageDelete
	}
	return res
}

// agyTokens reads a token count written as a decimal string ("22851") or a number.
func agyTokens(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return n, err == nil
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	return 0, false
}
