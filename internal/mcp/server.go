// Package mcp exposes clio's index to Claude Code over the stdio MCP protocol.
package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/linhn0617/clio/internal/db"
	"github.com/linhn0617/clio/internal/registry"
)

// sourceDescription builds the "<prefix>: claude-code (default), codex, or
// all"-style prose used by a tool's "source" parameter description: every
// registered source name (registry.Names(), in Seed order, the default
// source marked "(default)") plus the "all" filter value. Generated from the
// registry rather than a hardcoded per-tool sentence, so a source added to
// the registry appears in every tool's description without editing this
// file (codex review P1 finding #1).
func sourceDescription(prefix string) string {
	return prefix + ": " + strings.Join(registry.Names(), ", ") + ", or " + registry.All + " (default)"
}

// sourceOptions returns the "source" parameter's description, enum, and
// default, all derived from the source registry rather than hardcoded per
// tool (design.md D5): one helper feeds all five read tools, so a source
// added to the registry appears in every tool's enum and description
// without editing this file. prefix is the tool-specific lead-in
// (e.g. "Which tool's history"); sourceDescription appends the registry-
// derived name list.
func sourceOptions(prefix string) []mcp.PropertyOption {
	return []mcp.PropertyOption{
		mcp.Description(sourceDescription(prefix)),
		mcp.Enum(registry.EnumValues()...),
		mcp.DefaultString(registry.DefaultFilter()),
	}
}

// maxCharsDescription is shared by all five tools' max_chars parameter.
var maxCharsDescription = fmt.Sprintf("Max characters (UTF-16 code units, so an emoji counts 2) in the serialized response (default %d, min %d, max %d); rows beyond it are dropped, an oversized single row has its text cut, and the response carries truncated=true plus a next hint", defaultMaxChars, minMaxChars, maxMaxChars)

// NewServer builds an MCP server with clio's four tools registered. beforeRead,
// if non-nil, runs before each read tool serves (used by followers for a
// best-effort catch-up; it receives the request ctx and must return promptly
// once it is cancelled). It must never block indefinitely or panic.
func NewServer(database *db.DB, version string, beforeRead func(context.Context)) *server.MCPServer {
	s := server.NewMCPServer(
		"clio", version,
		server.WithToolCapabilities(false),
		server.WithRecovery(),
		server.WithInstructions("clio exposes your Claude Code conversation history. Use `ask` to get a cited bundle of past excerpts answering a question (then synthesize the answer yourself), `search` to find past discussions, `read_session` to read one in full, `list_sessions` to browse, and `activity_summary` for what you worked on over a period."),
	)

	// All five tools query the local session index — read-only, non-destructive,
	// non-open-world. Without these annotations, MCP clients default to the
	// least-safe assumption (destructive + open-world) and surface scary tags.
	s.AddTool(mcp.NewTool("search",
		mcp.WithDescription("Full-text search across all past Claude Code conversations. Returns ranked snippets; tool output is excluded unless include_tool_output is true."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search terms; supports phrases in double quotes")),
		mcp.WithString("since", mcp.Description("Only results since this time: 7d, 12h, 30m, or YYYY-MM-DD")),
		mcp.WithString("project", mcp.Description("Filter by project path prefix")),
		mcp.WithString("role", mcp.Description("Filter by role"), mcp.Enum("user", "assistant")),
		mcp.WithNumber("limit", mcp.Description("Max results (default 10, max 50)"), mcp.DefaultNumber(defaultSearchLimit), mcp.Min(1), mcp.Max(maxSearchLimit)),
		mcp.WithBoolean("include_tool_output", mcp.Description("Include tool output in results"), mcp.DefaultBool(false)),
		mcp.WithNumber("max_chars", mcp.Description(maxCharsDescription), mcp.DefaultNumber(defaultMaxChars), mcp.Min(minMaxChars), mcp.Max(maxMaxChars)),
		mcp.WithString("source", sourceOptions("Which tool's history")...),
	), handleSearch(database, beforeRead))

	s.AddTool(mcp.NewTool("ask",
		mcp.WithDescription("Answer a question from past conversations. Returns a cited evidence bundle — the most relevant excerpts, each with a window of surrounding turns, grouped by session. clio does not generate an answer; synthesize it yourself from the excerpts and cite the session ids."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("question", mcp.Required(), mcp.Description("The natural-language question to answer from history")),
		mcp.WithString("since", mcp.Description("Only consider sessions since: 7d, 12h, 30m, or YYYY-MM-DD")),
		mcp.WithString("project", mcp.Description("Limit to a project path prefix (default: all projects)")),
		mcp.WithNumber("limit", mcp.Description(fmt.Sprintf("Max sessions in the bundle (default %d, max %d)", defaultAskSessions, maxAskSessions)), mcp.DefaultNumber(defaultAskSessions), mcp.Min(1), mcp.Max(maxAskSessions)),
		mcp.WithNumber("max_tokens", mcp.Description(fmt.Sprintf("Max estimated tokens in the bundle's excerpt text (default %d, min %d, max %d)", defaultMaxTokens, minMaxTokens, maxMaxTokens)), mcp.DefaultNumber(defaultMaxTokens), mcp.Min(minMaxTokens), mcp.Max(maxMaxTokens)),
		mcp.WithNumber("max_chars", mcp.Description(maxCharsDescription), mcp.DefaultNumber(defaultMaxChars), mcp.Min(minMaxChars), mcp.Max(maxMaxChars)),
		mcp.WithString("source", sourceOptions("Which tool's history")...),
	), handleAsk(database, beforeRead))

	s.AddTool(mcp.NewTool("list_sessions",
		mcp.WithDescription("List past sessions, most recent first, with optional filters."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("since", mcp.Description("Only sessions since: 7d, 12h, 30m, or YYYY-MM-DD")),
		mcp.WithString("project", mcp.Description("Filter by project path (matches it and anything beneath)")),
		mcp.WithNumber("min_turns", mcp.Description("Only sessions with at least this many user turns"), mcp.DefaultNumber(0)),
		mcp.WithNumber("limit", mcp.Description("Max sessions (default 20, max 50)"), mcp.DefaultNumber(20), mcp.Min(1), mcp.Max(maxSearchLimit)),
		mcp.WithString("touched", mcp.Description("Only sessions whose tool calls touched this path prefix")),
		mcp.WithString("tool", mcp.Description("Only sessions that used this tool, e.g. Bash or mcp__server__name")),
		mcp.WithString("ran", mcp.Description("Only sessions that ran a command containing this substring")),
		mcp.WithBoolean("include_subagents", mcp.Description("Include subagent child sessions (default: top-level only)"), mcp.DefaultBool(false)),
		mcp.WithNumber("max_chars", mcp.Description(maxCharsDescription), mcp.DefaultNumber(defaultMaxChars), mcp.Min(minMaxChars), mcp.Max(maxMaxChars)),
		mcp.WithString("source", sourceOptions("Which tool's history")...),
	), handleListSessions(database, beforeRead))

	s.AddTool(mcp.NewTool("activity_summary",
		mcp.WithDescription("Summarize activity over a period. Group by day/project for session and message counts ('what did I work on last week?'), by file/command/tool/pattern/url for the most frequent files touched, commands run, or tools used, or by usage for session-level token totals ('which sessions burned my tokens?') with ids you can pass to read_session."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("since", mcp.Description("Period start: 7d, 12h, 30m, or YYYY-MM-DD (default 7d)")),
		mcp.WithString("group_by", mcp.Description("Grouping: day or project (counts), file/command/tool/pattern/url (activity), or usage (session token totals)"), mcp.Enum("day", "project", "file", "command", "tool", "pattern", "url", "usage"), mcp.DefaultString("day")),
		mcp.WithString("project", mcp.Description("Filter by project path (matches it and anything beneath; group_by=usage still matches it as a raw prefix)")),
		mcp.WithNumber("limit", mcp.Description("Max rows for file/command/tool/pattern/url grouping (default 30, max 50)"), mcp.DefaultNumber(30), mcp.Min(1), mcp.Max(maxSearchLimit)),
		mcp.WithNumber("max_chars", mcp.Description(maxCharsDescription), mcp.DefaultNumber(defaultMaxChars), mcp.Min(minMaxChars), mcp.Max(maxMaxChars)),
		mcp.WithString("source", sourceOptions("Which tool's history")...),
	), handleActivitySummary(database, beforeRead))

	s.AddTool(mcp.NewTool("read_session",
		mcp.WithDescription("Read a session's messages in full, paginated (from an offset, the last N, or around a seq). Tool output is excluded unless include_tool_output is true."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("uuid", mcp.Required(), mcp.Description("Session uuid or unambiguous prefix")),
		mcp.WithNumber("offset", mcp.Description("Message offset for pagination (mutually exclusive with last_n and around_sequence)"), mcp.DefaultNumber(0), mcp.Min(0)),
		mcp.WithNumber("limit", mcp.Description("Max messages per page (default 50, max 200); with around_sequence the window is centred on that seq (limit/2 messages before it, the rest after, slid back to a full page near the end); with last_n the page is min(last_n, limit)"), mcp.DefaultNumber(defaultReadLimit), mcp.Min(1), mcp.Max(maxReadLimit)),
		mcp.WithNumber("last_n", mcp.Description("Read the last N messages instead of a page from the start (at most limit; mutually exclusive with offset and around_sequence)"), mcp.Min(1), mcp.Max(maxReadLimit)),
		mcp.WithNumber("around_sequence", mcp.Description("Read a window centred on this message seq, 0 to the session's last seq (mutually exclusive with offset and last_n); a seq hidden by include_tool_output=false centres on the next dialogue message and the response carries a note"), mcp.Min(0)),
		mcp.WithBoolean("include_tool_output", mcp.Description("Include tool output / thinking"), mcp.DefaultBool(false)),
		mcp.WithBoolean("include_subagents", mcp.Description("Inline each subagent's messages in the result")),
		mcp.WithNumber("max_chars", mcp.Description(maxCharsDescription), mcp.DefaultNumber(defaultMaxChars), mcp.Min(minMaxChars), mcp.Max(maxMaxChars)),
		mcp.WithString("source", sourceOptions("Source filter for prefix resolution")...),
	), handleReadSession(database, beforeRead))

	return s
}

// Serve runs the server over stdio, blocking until the client disconnects.
//
// Tool calls run on a single worker: mcp-go >= 1.0 defaults to a pool that
// handles calls concurrently, but every clio tool starts with a best-effort
// catch-up ingest against the same SQLite file, and two of those racing
// would contend for the writer lock for no benefit (the tools are read-only
// and local). A pool of one keeps the serial semantics clio had on 0.x.
func Serve(s *server.MCPServer) error {
	return server.ServeStdio(s, server.WithWorkerPoolSize(1))
}
