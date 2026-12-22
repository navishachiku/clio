// Package doctor runs health checks over the index, including structural checks
// (DB integrity, FTS sync) and semantic source-of-truth reconciliation that a
// plain integrity check cannot catch (truncated or missing source files).
package doctor

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/linhn0617/clio/internal/db"
	"github.com/linhn0617/clio/internal/ingest"
	"github.com/linhn0617/clio/internal/registry"
	sqlitelib "modernc.org/sqlite"
)

// Result is one check outcome.
type Result struct {
	Name   string
	OK     bool
	Detail string
	// Skipped marks a check that was deliberately not run (--quick). It is OK=true
	// so it never fails the run, but the report shows [skip] instead of ok.
	Skipped bool
	// Integration marks the checks that look outside the index (hooks, MCP, lease,
	// freshness). Their failures carry their own remedy in Detail, so the CLI does not
	// append the index-rebuild hint for them.
	Integration bool
}

// Options tunes RunWith. The zero value is the full run without the Claude Code
// integration checks.
type Options struct {
	// Quick skips every check that scans the whole database — PRAGMA integrity_check,
	// the FTS content integrity-check and the dbstat bloat measurement — which made
	// doctor take over a minute on a ~1 GB index. quick_check is not a substitute: it
	// still walks every page and took about half of the remaining time, so a quick run
	// reports db integrity as skipped and the plain run is the deep check. The cheap
	// FTS row-count comparison still runs.
	Quick bool
	// Integration enables the checks that look outside the index (hooks, MCP
	// registration, lease, freshness). Off by default so Run never reads
	// ~/.claude; the CLI turns it on and supplies the paths. (Run still probes the
	// registry's source roots, e.g. ~/.codex, as it always has.)
	Integration                              bool
	SettingsPath, ClaudeConfigPath, LockPath string
}

// quickSuffix is the detail of every check --quick skips.
const quickSuffix = "skipped (--quick)"

// sqliteDriverName is the driver ftsContentIntegrityOK opens its writable
// connection with; a seam so tests can trace that connection's SQL as well.
var sqliteDriverName = "sqlite"

// Run executes all checks and returns their results.
func Run(database *db.DB, projectsDir, dbPath string) []Result {
	return RunWith(database, projectsDir, dbPath, Options{})
}

// RunWith is Run with options.
func RunWith(database *db.DB, projectsDir, dbPath string, opts Options) []Result {
	var out []Result
	add := func(name string, ok bool, detail string) {
		out = append(out, Result{Name: name, OK: ok, Detail: detail})
	}
	skip := func(name string) {
		out = append(out, Result{Name: name, OK: true, Detail: quickSuffix, Skipped: true})
	}

	var availRoots []string
	// doctor opens read-only, so migrations may not have run yet: a pre-0013 DB has no
	// source_missing_at column, which simply means nothing is retained.
	hasMissingCol := ingestStateHasColumn(database, "source_missing_at")

	// Every non-default (e.g. Codex) registered source's root is optional: report
	// it only when present, and treat its absence as "not installed", never a
	// failure. Iterating the registry (instead of special-casing codex by name)
	// means a third registered source is reported here without editing this
	// function (design.md D7). Resolved up front because whether any is present
	// changes how a missing Claude projects dir is judged below.
	//
	// Uses rs.Exists (not rs.IsDir): doctor's pre-registry semantics
	// (codexPresent) considered a root present whenever os.Stat succeeded,
	// regardless of file type — unlike bootstrap, which additionally requires
	// a directory (registry.NonDefaultRootAvailable; codex review P1 finding #2).
	var otherRoots []registry.RootStatus
	var otherPresentNames []string
	for _, rs := range registry.Roots() {
		if rs.IsDefault {
			continue
		}
		otherRoots = append(otherRoots, rs)
		if rs.Exists {
			otherPresentNames = append(otherPresentNames, rs.Name)
		}
	}

	claudePresent := false
	if _, err := os.Stat(projectsDir); err == nil {
		claudePresent = true
	}
	if ok, note := claudeDirStatus(claudePresent, otherPresentNames); !ok {
		add("claude projects dir", false, fmt.Sprintf("not found: %s", projectsDir))
	} else if claudePresent {
		add("claude projects dir", true, projectsDir)
		availRoots = append(availRoots, projectsDir)
	} else {
		// Missing, but a supported configuration (e.g. Codex-only install): still
		// reported so the absence is visible, but not as a warning.
		add("claude projects dir", true, fmt.Sprintf("not found (%s): %s", note, projectsDir))
	}
	for _, rs := range otherRoots {
		if rs.Exists {
			add(rs.Label, true, rs.Dir)
			availRoots = append(availRoots, rs.Dir)
		}
	}

	// DB integrity: a whole-file scan, so --quick skips it.
	if opts.Quick {
		skip("db integrity")
	} else {
		var integ string
		if err := database.QueryRow(`PRAGMA integrity_check`).Scan(&integ); err != nil {
			add("db integrity", false, err.Error())
		} else {
			add("db integrity", integ == "ok", integ)
		}
	}

	// FTS sync: messages vs fts row counts, then (only when counts match) a
	// content-level integrity check. Row counts alone can't see the index
	// desynced from message content while row bookkeeping stays consistent
	// (see ftsContentIntegrityOK) — a real defect a row-count-only check
	// cannot distinguish from a healthy index. --quick runs the counts only and
	// says so on the same line, on every path, so its rows match a full run's.
	var msgCount, ftsCount int
	msgErr := database.QueryRow(`SELECT count(*) FROM messages`).Scan(&msgCount)
	ftsErr := database.QueryRow(`SELECT count(*) FROM messages_fts`).Scan(&ftsCount)
	quickNote := ""
	if opts.Quick {
		quickNote = ", content check " + quickSuffix
	}
	switch {
	case msgErr != nil || ftsErr != nil:
		e := msgErr
		if e == nil {
			e = ftsErr
		}
		add("fts index", false, e.Error()+quickNote)
	case msgCount != ftsCount:
		add("fts index", false, fmt.Sprintf("%d messages / %d fts rows%s", msgCount, ftsCount, quickNote))
	case opts.Quick:
		add("fts index", true, fmt.Sprintf("%d messages / %d fts rows%s", msgCount, ftsCount, quickNote))
	default:
		if ok, detail, ierr := ftsContentIntegrityOK(dbPath); ierr != nil {
			add("fts index", false, fmt.Sprintf("%d messages / %d fts rows, content check failed: %s", msgCount, ftsCount, ierr.Error()))
		} else if !ok {
			add("fts index", false, fmt.Sprintf("%d messages / %d fts rows, %s", msgCount, ftsCount, detail))
		} else {
			add("fts index", true, fmt.Sprintf("%d messages / %d fts rows, content verified", msgCount, ftsCount))
		}
	}

	// Orphan sessions (no messages).
	var orphans int
	if err := database.QueryRow(`SELECT count(*) FROM sessions s WHERE NOT EXISTS (SELECT 1 FROM messages m WHERE m.session_uuid = s.uuid)`).Scan(&orphans); err != nil {
		add("orphan sessions", false, err.Error())
	} else {
		add("orphan sessions", orphans == 0, fmt.Sprintf("%d sessions with no messages", orphans))
	}

	// Source-of-truth reconciliation: compare ingest_state against the files. Files
	// under a currently-unavailable source root are "preserved" (kept by design),
	// reported separately from genuinely missing files so a stale index isn't read
	// as healthy and an unmounted root isn't read as deletions.
	now := time.Now()
	rec, rerr := reconcile(database, availRoots, now)
	if rerr != nil {
		add("source reconciliation", false, rerr.Error())
	} else {
		detail := fmt.Sprintf("%d missing/unreadable files, %d truncated, %d same-size rewrite(s) needing re-ingest, %d with new unindexed bytes",
			rec.missing, rec.truncated, rec.rewritten, rec.lag)
		if rec.partial > 0 {
			detail += fmt.Sprintf(", %d ending in a partial line (indexed once complete)", rec.partial)
		}
		if rec.preserved > 0 {
			detail += fmt.Sprintf(", %d preserved (source root unavailable)", rec.preserved)
		}
		if rec.retained > 0 {
			detail += fmt.Sprintf(", %d retained (transcript deleted, index kept)", rec.retained)
		}
		// Every category above is a real discrepancy between the index and its source
		// files: none of them may be silently treated as healthy, or doctor would
		// report OK/exit 0 while the detail text itself lists live problems. A partial
		// last line is not one: nothing can index it until its writer finishes it.
		add("source reconciliation", rec.missing == 0 && rec.truncated == 0 && rec.rewritten == 0 && rec.lag == 0, detail)
	}

	// Retained sessions: kept after their transcript was deleted (Claude Code's
	// cleanupPeriodDays). Informational — retention is the intended behaviour.
	var retainedSessions int
	if !hasMissingCol {
		add("retained sessions", true, "0"+retainedSuffix)
	} else if err := database.QueryRow(`SELECT count(*) FROM sessions s JOIN ingest_state i ON i.source_file = s.source_file
		WHERE i.source_missing_at IS NOT NULL`).Scan(&retainedSessions); err != nil {
		add("retained sessions", false, err.Error())
	} else {
		add("retained sessions", true, fmt.Sprintf("%d%s", retainedSessions, retainedSuffix))
	}

	// Cross-source uuid conflicts: files refused at ingest because their uuid is
	// already owned by a different source (recorded durably in source_conflicts).
	var conflicts int
	cerr := database.QueryRow(`SELECT count(*) FROM source_conflicts`).Scan(&conflicts)
	switch {
	case cerr != nil && strings.Contains(cerr.Error(), "no such table"):
		add("source conflicts", true, "0 (pre-migration db)")
	case cerr != nil:
		add("source conflicts", false, cerr.Error())
	case conflicts == 0:
		add("source conflicts", true, "0")
	default:
		add("source conflicts", false, fmt.Sprintf("%d file(s) unindexed due to a cross-source uuid conflict", conflicts))
	}

	// Unparsed lines: complete source lines ingest could not parse (recorded per source).
	// doctor opens the DB read-only, so on a pre-0005 DB the column may not exist yet
	// (migrations run on the next writable open) — treat that as legacy 0, not a failure.
	var unparsed int64
	uerr := database.QueryRow(`SELECT COALESCE(SUM(unparsed_lines),0) FROM ingest_state`).Scan(&unparsed)
	switch {
	case uerr != nil && strings.Contains(uerr.Error(), "no such column"):
		add("unparsed lines", true, "0 (pre-migration db)")
	case uerr != nil:
		add("unparsed lines", false, uerr.Error())
	case unparsed == 0:
		add("unparsed lines", true, "0")
	default:
		add("unparsed lines", false, fmt.Sprintf("%d source lines could not be parsed; after upgrading clio, run `clio index --full`", unparsed))
	}

	// Usage coverage and diagnostics: sessions with a usage aggregate vs total,
	// skipped/unmapped counters, and files whose last usage scan failed (stale —
	// their retained values are last-known, not current). Pre-0011 DBs lack the
	// tables/columns; treat that as legacy, not a failure.
	var usageSessions, totalSessions int64
	uqerr := database.QueryRow(`SELECT
		(SELECT COUNT(DISTINCT session_uuid) FROM session_usage),
		(SELECT COUNT(*) FROM sessions)`).Scan(&usageSessions, &totalSessions)
	switch {
	case uqerr != nil && (strings.Contains(uqerr.Error(), "no such table") || strings.Contains(uqerr.Error(), "no such column")):
		add("usage coverage", true, "n/a (pre-migration db)")
	case uqerr != nil:
		add("usage coverage", false, uqerr.Error())
	default:
		ok := totalSessions == 0 || usageSessions > 0
		detail := fmt.Sprintf("%d/%d sessions have usage data", usageSessions, totalSessions)
		if usageSessions == 0 && totalSessions > 0 {
			detail += "; run `clio index --full` to backfill"
		}
		add("usage coverage", ok, detail)

		var uskip, uunmap, ustale int64
		derr := database.QueryRow(`SELECT COALESCE(SUM(usage_skipped),0), COALESCE(SUM(usage_unmapped),0),
			COALESCE(SUM(CASE WHEN usage_stale != 0 THEN 1 ELSE 0 END),0) FROM ingest_state`).Scan(&uskip, &uunmap, &ustale)
		switch {
		case derr != nil && strings.Contains(derr.Error(), "no such column"):
			// legacy: skip silently, coverage line above already rendered
		case derr != nil:
			add("usage diagnostics", false, derr.Error())
		case uskip == 0 && uunmap == 0 && ustale == 0:
			add("usage diagnostics", true, "0 skipped, 0 unmapped, 0 stale files")
		default:
			add("usage diagnostics", ustale == 0,
				fmt.Sprintf("%d malformed usage events skipped, %d unmapped category occurrences, %d file(s) with stale usage", uskip, uunmap, ustale))
		}
	}

	// Pruned raw_json (clio prune-raw): report the exact pruned-message count and
	// the whole-DB freelist size reclaimable on VACUUM (labeled as whole-DB, not
	// raw-only — the original raw_json lengths are gone after pruning). Pre-0011
	// DBs (no messages table changes) still have raw_json; the query is safe there.
	var prunedMsgs int64
	if perr := database.QueryRow(`SELECT COUNT(*) FROM messages WHERE raw_json = ''`).Scan(&prunedMsgs); perr != nil {
		add("pruned raw_json", false, perr.Error())
	} else if prunedMsgs == 0 {
		add("pruned raw_json", true, "0")
	} else {
		var pageCount, pageSize, freelist int64
		database.QueryRow(`PRAGMA page_count`).Scan(&pageCount)
		database.QueryRow(`PRAGMA page_size`).Scan(&pageSize)
		database.QueryRow(`PRAGMA freelist_count`).Scan(&freelist)
		add("pruned raw_json", true, fmt.Sprintf("%d messages pruned; ~%.1f MB reclaimable on VACUUM (whole-DB freelist, not raw-only)",
			prunedMsgs, float64(freelist*pageSize)/1e6))
	}

	// Raw retention setting (clio config raw-retention). A database migrated by
	// an older clio has no settings table; doctor does not migrate, so that is off.
	switch _, stored, rerr := database.RawRetention(context.Background()); {
	case rerr != nil && strings.Contains(rerr.Error(), "no such table"):
		add("raw retention", true, "off")
	case rerr != nil && stored != "":
		add("raw retention", false, fmt.Sprintf("stored value %q is invalid (%v); ingest keeps raw_json — fix with `clio config raw-retention off` or a window such as 14d", stored, rerr))
	case rerr != nil:
		add("raw retention", false, rerr.Error())
	case stored == "":
		add("raw retention", true, "off")
	default:
		add("raw retention", true, stored)
	}

	if opts.Quick {
		skip("fts bloat")
	} else {
		ftsOK, ftsDetail := ftsBloat(database)
		add("fts bloat", ftsOK, ftsDetail)
	}

	// File permissions: the DB and its WAL/SHM sidecars hold indexed content and must
	// be private (0600). Absent sidecars (no writes yet) are skipped.
	var badPerms []string
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		fi, e := os.Stat(p)
		if errors.Is(e, fs.ErrNotExist) {
			continue // sidecar not created yet
		}
		if e != nil {
			badPerms = append(badPerms, filepath.Base(p)+"=unverifiable("+e.Error()+")")
			continue
		}
		if mode := fi.Mode().Perm(); mode != 0o600 {
			badPerms = append(badPerms, fmt.Sprintf("%s=%04o", filepath.Base(p), mode))
		}
	}
	if len(badPerms) == 0 {
		add("file permissions", true, "0600")
	} else {
		add("file permissions", false, "not 0600: "+strings.Join(badPerms, ", "))
	}

	// Ingest coverage: files on disk vs files in ingest_state, partitioned per source
	// root so a well-covered source (e.g. Codex, with many tracked rows) cannot mask a
	// coverage gap in another (e.g. Claude Code files never ingested).
	if len(availRoots) > 0 {
		if ok, detail, cerr := coverageBySource(database, availRoots); cerr != nil {
			add("ingest coverage", false, cerr.Error())
		} else {
			add("ingest coverage", ok, detail)
		}
	}

	// DB size warning vs source size.
	if fi, err := os.Stat(dbPath); err == nil {
		srcBytes, serr := sourceBytes(database)
		if serr != nil {
			add("db size", false, serr.Error())
		} else {
			ratio := 0.0
			if srcBytes > 0 {
				ratio = float64(fi.Size()) / float64(srcBytes)
			}
			ok := ratio < 3.0 || srcBytes == 0
			add("db size", ok, fmt.Sprintf("db %.1f MB, ~%.1fx source", float64(fi.Size())/1e6, ratio))
		}
	}

	if opts.Integration {
		// debt: no check that the running MCP server's version matches this binary;
		// it needs the lease file to carry a version. Add once a stale-binary MCP
		// (reinstall without restarting Claude Code) shows up as a real complaint.
		// Each check needs its own path; one that could not be resolved reports that
		// itself and leaves the other three running.
		unresolved := func(name, what string) Result {
			return Result{Name: name, OK: false, Detail: "cannot resolve " + what + " (no home directory?)"}
		}
		pick := func(path, name, what string, check func(string) Result) Result {
			if path == "" {
				return unresolved(name, what)
			}
			return check(path)
		}
		for _, r := range []Result{
			pick(opts.SettingsPath, "hook binary", "~/.claude/settings.json", checkHookBinary),
			pick(opts.ClaudeConfigPath, "mcp registration", "~/.claude.json", checkMCPRegistration),
			pick(opts.LockPath, "mcp lease", "the mcp lock path", checkLease),
			checkIndexFreshness(rec, rerr),
		} {
			r.Integration = true
			out = append(out, r)
		}
	}

	return out
}

// ftsBloatRatio is the fts-to-messages size ratio above which the index is reported as
// bloated. A healthy trigram index tracks the text it indexes (one observed DB came out at
// well under 1x after an optimize), while the unmerged-tombstone pile-up from repeated full
// reindexes was 3.8x; 2.0 sits clear of both, so only real accumulation trips it.
const ftsBloatRatio = 2.0

// ftsBloatMinBytes keeps small databases from tripping the ratio on page-granularity noise.
const ftsBloatMinBytes = 16 << 20

// ftsBloat compares the on-disk size of the FTS5 data table with the messages table via the
// dbstat virtual table. A failed measurement is never red: the tool being absent says nothing
// about the index.
func ftsBloat(d *db.DB) (bool, string) {
	var fts, msg int64
	if err := d.QueryRow(`SELECT COALESCE(SUM(pgsize),0) FROM dbstat WHERE name = 'messages_fts_data'`).Scan(&fts); err != nil {
		return true, "unavailable (" + err.Error() + ")"
	}
	if err := d.QueryRow(`SELECT COALESCE(SUM(pgsize),0) FROM dbstat WHERE name = 'messages'`).Scan(&msg); err != nil {
		return true, "unavailable (" + err.Error() + ")"
	}
	return ftsBloatVerdict(fts, msg)
}

func ftsBloatVerdict(fts, msg int64) (bool, string) {
	const mb = float64(1 << 20)
	ratio := 0.0
	if msg > 0 {
		ratio = float64(fts) / float64(msg)
	}
	detail := fmt.Sprintf("fts %.1f MB vs messages %.1f MB (ratio %.1f)", float64(fts)/mb, float64(msg)/mb, ratio)
	if fts >= ftsBloatMinBytes && ratio > ftsBloatRatio {
		return false, detail + "; run clio index --full to optimize"
	}
	return true, detail
}

// ftsContentIntegrityOK runs SQLite FTS5's external-content integrity check
// (`INSERT INTO messages_fts(messages_fts, rank) VALUES('integrity-check', 1)`)
// against the index at dbPath. Unlike a row-count comparison, this walks the
// trigram postings and verifies them against messages.content, so it catches
// index/content divergence that leaves row counts untouched (verified against
// a real sqlite3 CLI repro in scratchpad: deleting a row's fts entry keyed on
// the wrong old content, rather than through the AFTER UPDATE/DELETE
// triggers, leaves messages_fts's row count unchanged but its postings
// inconsistent — plain `integrity-check` with no rank argument does NOT catch
// this, only the rank=1 form does).
//
// This requires a writable connection: SQLite implements FTS5 maintenance
// commands as an INSERT against the virtual table, which a mode=ro connection
// refuses outright ("attempt to write a readonly database"), confirmed
// against the same repro. doctor's CLI caller opens the DB read-only (see
// internal/cli/doctor.go) so callers aren't forced to hold the whole
// diagnostic run on a writable handle just for this one check; instead this
// opens its own short-lived writable connection to dbPath and closes it
// immediately after. The command does not persist any change to the database
// file (verified: no WAL/SHM sidecar appears and the file's size is
// unchanged after running it), so this is safe to run against a live index.
//
// This does not run schema migrations (unlike db.Open): it is a single
// INSERT statement against an already-migrated messages_fts table. On a
// pre-migration DB missing that table, or when the DB can't be opened
// writable at all (e.g. permission denied, or contention that outlasts the
// busy_timeout), the query error is returned via err for the caller to
// report like any other check failure — it is not conflated with a genuine
// integrity failure.
func ftsContentIntegrityOK(dbPath string) (ok bool, detail string, err error) {
	dsn := "file:" + dbPath + "?_pragma=busy_timeout(3000)&mode=rw"
	conn, oerr := sql.Open(sqliteDriverName, dsn)
	if oerr != nil {
		return false, "", fmt.Errorf("open writable connection for fts integrity-check: %w", oerr)
	}
	defer conn.Close()

	_, cerr := conn.Exec(`INSERT INTO messages_fts(messages_fts, rank) VALUES('integrity-check', 1)`)
	if cerr == nil {
		return true, "", nil
	}
	var se *sqlitelib.Error
	if errors.As(cerr, &se) && se.Code()&0xff == 11 {
		// 11 = SQLITE_CORRUPT primary result code, masking off any extended-code
		// bits (e.g. SQLITE_CORRUPT_VTAB reports as 267 = 11 | (1<<8)) — mirrors
		// the SQLITE_BUSY/SQLITE_LOCKED check in internal/db/db.go's isBusyErr.
		return false, "trigram index content mismatch (fts5 integrity-check failed): " + cerr.Error(), nil
	}
	return false, "", fmt.Errorf("fts5 integrity-check: %w", cerr)
}

const retainedSuffix = " session(s) kept after their transcript was deleted (clio index --purge-missing to drop)"

// ingestStateHasColumn reports whether ingest_state has the named column.
func ingestStateHasColumn(database *db.DB, name string) bool {
	var n int
	if err := database.QueryRow(`SELECT count(*) FROM pragma_table_info('ingest_state') WHERE name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// missingMarkExpr selects source_missing_at, or a constant NULL on a pre-0013 DB.
func missingMarkExpr(database *db.DB) string {
	if ingestStateHasColumn(database, "source_missing_at") {
		return "source_missing_at"
	}
	return "NULL"
}

// reconcileStats is what reconcile found. Every count is a number of tracked files.
type reconcileStats struct {
	tracked                                            int // rows in ingest_state
	missing, preserved, retained, truncated, rewritten int
	lag                                                int // files with a complete unindexed line
	// partial counts the files whose only new bytes are a last line without its
	// newline: a session that stopped mid-write. Ingest absorbs only complete lines,
	// so no re-index clears it; it is reported, never a warning.
	partial int
	// oldestChange is the age (by mtime) of the least recently written file holding
	// a truncation, a rewrite or at least one unindexed complete line; 0 when none.
	oldestChange time.Duration
}

func reconcile(database *db.DB, availRoots []string, now time.Time) (st reconcileStats, err error) {
	rows, qerr := database.Query(`SELECT source_file, last_size, last_mtime, last_byte_offset, ` + missingMarkExpr(database) + ` FROM ingest_state`)
	if qerr != nil {
		return st, qerr
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var lastSize, lastMtime, offset int64
		var missingAt sql.NullInt64
		if serr := rows.Scan(&path, &lastSize, &lastMtime, &offset, &missingAt); serr != nil {
			return reconcileStats{}, serr
		}
		st.tracked++
		fi, statErr := os.Stat(path)
		if statErr != nil {
			// A file marked missing was deleted at the source and its index kept on
			// purpose (PurgeMissing marks, never deletes). A file whose source root is
			// currently unavailable is preserved by design, not a deletion. Otherwise it
			// is genuinely missing/unverifiable (not yet reconciled); flag it rather than
			// silently skipping, so the check does not false-green.
			switch {
			case missingAt.Valid:
				st.retained++
			case !underAnyDir(path, availRoots):
				st.preserved++
			default:
				st.missing++
			}
			continue
		}
		changed := true
		switch {
		case fi.Size() < lastSize:
			st.truncated++
		case fi.Size() == lastSize && fi.ModTime().UnixNano() != lastMtime:
			// Same size, different mtime: ingest's own classifyChange
			// (internal/ingest/incremental.go) treats this as a full rewrite, never
			// an append — a same-size content swap that a size-only check can't see.
			st.rewritten++
		case fi.Size() > offset && !hasNewlineAfter(path, offset):
			st.partial++
			changed = false
		case fi.Size() > offset:
			st.lag++
		default:
			changed = false
		}
		if age := now.Sub(fi.ModTime()); changed && age > st.oldestChange {
			st.oldestChange = age
		}
	}
	if rerr := rows.Err(); rerr != nil {
		return reconcileStats{}, rerr
	}
	return st, nil
}

// hasNewlineAfter reports whether the file holds a '\n' at or after offset, i.e.
// whether its unindexed bytes include a complete line. It stops at the first one,
// so a large backlog costs one read. An unreadable file counts as having one, so
// the change is not hidden.
func hasNewlineAfter(path string, offset int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	for {
		n, rerr := f.ReadAt(buf, offset)
		if bytes.IndexByte(buf[:n], '\n') >= 0 {
			return true
		}
		if rerr != nil {
			return !errors.Is(rerr, io.EOF)
		}
		offset += int64(n)
	}
}

// coverageBySource compares on-disk session files to tracked ingest_state rows,
// partitioned per source root, so a source with heavy coverage (e.g. many tracked
// Codex rows) cannot mask a coverage gap in a different source (e.g. Claude Code files
// never ingested). ingest_state has no source column, so membership is decided by path
// prefix against each root, mirroring reconcile's underAnyDir.
func coverageBySource(database *db.DB, roots []string) (ok bool, detail string, err error) {
	// Retained rows (source_missing_at set) have no file on disk; counting them would
	// keep tracked above on-disk forever and mask a real gap of the same size.
	rows, qerr := database.Query(`SELECT source_file FROM ingest_state WHERE ` + missingMarkExpr(database) + ` IS NULL`)
	if qerr != nil {
		return false, "", qerr
	}
	defer rows.Close()
	var tracked []string
	for rows.Next() {
		var path string
		if serr := rows.Scan(&path); serr != nil {
			return false, "", serr
		}
		tracked = append(tracked, path)
	}
	if rerr := rows.Err(); rerr != nil {
		return false, "", rerr
	}

	ok = true
	var parts []string
	walker := ingest.NewWithBuiltinSources(database, nil) // counts only files a source would ingest
	for _, root := range roots {
		files, werr := walker.WalkFiles(root)
		if werr != nil {
			ok = false
			parts = append(parts, fmt.Sprintf("%s: walk error: %s", filepath.Base(root), werr.Error()))
			continue
		}
		var n int
		for _, p := range tracked {
			if underAnyDir(p, []string{root}) {
				n++
			}
		}
		if len(files) > n {
			ok = false
		}
		parts = append(parts, fmt.Sprintf("%s: %d on disk, %d tracked", filepath.Base(root), len(files), n))
	}
	return ok, strings.Join(parts, "; "), nil
}

// claudeDirStatus judges the ~/.claude/projects presence check. Its absence is only a
// genuine problem when no other registered source is available: an install with only
// a non-default source present (e.g. Codex-only, or a third registered source) is a
// supported configuration and must not warn. otherPresentNames lists the names of
// every non-default registered source whose root is currently present (design.md D7);
// note names them (generated, not a hardcoded "codex" literal — codex review P2
// finding #3) for the caller's detail text, and is empty when present or when the
// absence is a real failure.
func claudeDirStatus(present bool, otherPresentNames []string) (ok bool, note string) {
	if present {
		return true, ""
	}
	if len(otherPresentNames) > 0 {
		return true, fmt.Sprintf("%s-only install, supported", strings.Join(otherPresentNames, "+"))
	}
	return false, ""
}

// underAnyDir reports whether path lies within any of roots.
func underAnyDir(path string, roots []string) bool {
	for _, r := range roots {
		if rel, err := filepath.Rel(r, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func sourceBytes(database *db.DB) (int64, error) {
	var total int64
	err := database.QueryRow(`SELECT COALESCE(SUM(last_size),0) FROM ingest_state`).Scan(&total)
	return total, err
}
