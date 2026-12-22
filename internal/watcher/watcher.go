// Package watcher live-ingests Claude Code session files while the MCP server
// runs. fsnotify is not recursive, so subdirectories are watched explicitly and
// new project directories are picked up via Create events; a periodic full walk
// backstops any dropped events.
package watcher

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/linhn0617/clio/internal/ingest"
)

// debounceWindow is really a batch window: ingest fires 500ms after the
// FIRST dirty event, not 500ms after the last one (no trailing-edge reset).
// A sustained burst is handled as successive 500ms batches, with the 60s
// backstop sweep as the safety net.
const debounceWindow = 500 * time.Millisecond

// backstopPeriod is a var so tests can shorten the reconcile/purge interval.
var backstopPeriod = 60 * time.Second

// Watcher watches projectsDir and incrementally ingests changes.
type Watcher struct {
	ing         *ingest.Ingester
	projectsDir string
	log         *slog.Logger
	// BackstopGuard, if set, is consulted before each backstop walk. It returns a
	// release func to run when the walk is done, or nil to skip this round (another
	// full walk is in flight). Lets the caller keep the walk off an Ingester that a
	// startup or read catch-up is already using.
	BackstopGuard func() (release func())
}

// New creates a Watcher.
func New(ing *ingest.Ingester, projectsDir string, log *slog.Logger) *Watcher {
	return &Watcher{ing: ing, projectsDir: projectsDir, log: log}
}

// Run watches until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) error {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer fsw.Close()

	w.watchAllRoots(fsw)

	dirty := map[string]struct{}{}
	var debounce <-chan time.Time
	backstop := time.NewTicker(backstopPeriod)
	defer backstop.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil

		case ev, ok := <-fsw.Events:
			if !ok {
				return nil
			}
			w.handleEvent(fsw, ev, dirty)
			if len(dirty) > 0 && debounce == nil {
				debounce = time.After(debounceWindow)
			}

		case <-debounce:
			debounce = nil
			for path := range dirty {
				if ctx.Err() != nil {
					return nil
				}
				if _, _, err := w.ing.IngestFile(ctx, path, false); err != nil {
					w.log.Warn("watch ingest failed", "file", path, "err", err)
				}
				delete(dirty, path)
			}

		case err, ok := <-fsw.Errors:
			if !ok {
				return nil
			}
			w.log.Warn("watcher error", "err", err)

		case <-backstop.C:
			// Recover any events fsnotify dropped, and pick up new dirs.
			w.watchAllRoots(fsw)
			w.backstop(ctx)
		}
	}
}

func (w *Watcher) backstop(ctx context.Context) {
	if w.BackstopGuard != nil {
		release := w.BackstopGuard()
		if release == nil {
			return // another walk is running; the next tick retries
		}
		defer release()
	}
	if _, err := w.ing.IngestAll(ctx, w.projectsDir, false); err != nil && ctx.Err() == nil {
		w.log.Warn("backstop ingest failed", "err", err)
	}
	if err := w.ing.PurgeMissing(ctx, w.projectsDir); err != nil && ctx.Err() == nil {
		w.log.Warn("backstop purge failed", "err", err)
	}
}

func (w *Watcher) handleEvent(fsw *fsnotify.Watcher, ev fsnotify.Event, dirty map[string]struct{}) {
	if ev.Op&(fsnotify.Create|fsnotify.Write) != 0 {
		fi, err := os.Stat(ev.Name)
		if err == nil && fi.IsDir() {
			// New project directory: watch it and ingest anything already inside.
			w.addDirsRecursive(fsw, ev.Name)
			if files, err := w.ing.WalkFiles(ev.Name); err == nil {
				for _, f := range files {
					dirty[f] = struct{}{}
				}
			}
			return
		}
		if strings.HasSuffix(ev.Name, ".jsonl") {
			dirty[ev.Name] = struct{}{}
		}
	}
}

// watchAllRoots watches the Claude Code projects dir plus every registered source's
// extra root (e.g. ~/.codex/sessions), so new sessions in any source are live-ingested.
func (w *Watcher) watchAllRoots(fsw *fsnotify.Watcher) {
	w.addDirsRecursive(fsw, w.projectsDir)
	for _, r := range w.ing.ExtraRoots() {
		w.addDirsRecursive(fsw, r)
	}
}

func (w *Watcher) addDirsRecursive(fsw *fsnotify.Watcher, root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// fsnotify dedupes repeated Add calls, so re-adding is safe.
			if addErr := fsw.Add(path); addErr != nil {
				w.log.Warn("watch add failed", "dir", path, "err", addErr)
			}
		}
		return nil
	})
}
