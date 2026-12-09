package watcher

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/fsnotify/fsnotify"
)

// Options configures folder watching, NFS/SMB polling fallback, and stability window.
type Options struct {
	StabilityWindow time.Duration
	PollInterval    time.Duration
}

type trackedCandidate struct {
	LibraryID int64
	SizeBytes int64
	MtimeNS   int64
	StableAt  time.Time
}

type fileSig struct {
	SizeBytes int64
	MtimeNS   int64
}

// Watcher monitors enabled libraries via fsnotify + periodic polling fallback,
// invoking OnStableFile only after a file's size and mtime remain unchanged for StabilityWindow.
type Watcher struct {
	opts          Options
	onStableFile  func(ctx context.Context, libraryID int64, path string)
	onRemovedFile func(ctx context.Context, libraryID int64, path string)
	onPollPrune   func(ctx context.Context, libraryID int64, seen map[string]struct{})

	mu         sync.Mutex
	candidates map[string]trackedCandidate
	observed   map[string]fileSig
	libraries  []db.Library
	fsWatcher  *fsnotify.Watcher
	walkCancel context.CancelFunc
	closed     bool
}

// New creates a Watcher with sensible defaults (30s stability window, 60s polling fallback).
func New(opts Options, onStableFile func(ctx context.Context, libraryID int64, path string)) (*Watcher, error) {
	if opts.StabilityWindow <= 0 {
		opts.StabilityWindow = 30 * time.Second
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 60 * time.Second
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &Watcher{
		opts:         opts,
		onStableFile: onStableFile,
		candidates:   make(map[string]trackedCandidate),
		observed:     make(map[string]fileSig),
		fsWatcher:    fsw,
	}, nil
}

// SetLibraries updates the watched library roots and registers directory watches asynchronously.
func (w *Watcher) SetLibraries(libs []db.Library) {
	snapshot := make([]db.Library, len(libs))
	copy(snapshot, libs)

	w.mu.Lock()
	w.libraries = snapshot
	if w.walkCancel != nil {
		w.walkCancel()
	}
	if w.closed {
		w.mu.Unlock()
		return
	}
	walkCtx, cancel := context.WithCancel(context.Background())
	w.walkCancel = cancel
	w.mu.Unlock()

	go w.registerWatches(walkCtx, snapshot)
}

func (w *Watcher) registerWatches(ctx context.Context, libs []db.Library) {
	added := 0
	for _, lib := range libs {
		if !lib.Enabled || ctx.Err() != nil {
			continue
		}
		for _, root := range lib.Paths {
			if ctx.Err() != nil {
				return
			}
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					return nil
				}
				if d.IsDir() {
					w.mu.Lock()
					closed := w.closed
					w.mu.Unlock()
					if closed {
						return fs.SkipAll
					}
					if addErr := w.fsWatcher.Add(p); addErr == nil {
						added++
					}
				}
				return nil
			})
			if err != nil && ctx.Err() == nil {
				log.Printf("folder watcher walk warning for %s: %v", root, err)
			}
		}
	}
	if ctx.Err() == nil && added > 0 {
		log.Printf("Folder watcher registered %d directory watch(es)", added)
	}
}

// Run starts the fsnotify event loop, polling fallback, and stability checker until ctx is canceled.
func (w *Watcher) Run(ctx context.Context) error {
	defer func() {
		w.mu.Lock()
		w.closed = true
		if w.walkCancel != nil {
			w.walkCancel()
		}
		w.mu.Unlock()
		_ = w.fsWatcher.Close()
	}()

	pollTicker := time.NewTicker(w.opts.PollInterval)
	defer pollTicker.Stop()

	checkInterval := w.opts.StabilityWindow / 3
	if checkInterval < 50*time.Millisecond {
		checkInterval = 50 * time.Millisecond
	}
	if checkInterval > 5*time.Second {
		checkInterval = 5 * time.Second
	}
	stabilityTicker := time.NewTicker(checkInterval)
	defer stabilityTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.fsWatcher.Events:
			if !ok {
				return nil
			}
			if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				if _, err := os.Stat(ev.Name); os.IsNotExist(err) {
					w.dropCandidateAndChildren(ev.Name)
					if libID, found := w.findLibraryForPath(ev.Name); found {
						w.mu.Lock()
						cb := w.onRemovedFile
						w.mu.Unlock()
						if cb != nil {
							cb(ctx, libID, ev.Name)
						}
					}
				}
			}
			if ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write) || ev.Has(fsnotify.Rename) {
				if info, err := os.Stat(ev.Name); err == nil {
					if info.IsDir() && ev.Has(fsnotify.Create) {
						_ = w.fsWatcher.Add(ev.Name)
					} else if !info.IsDir() && scanner.IsMediaFile(ev.Name) {
						if libID, found := w.findLibraryForPath(ev.Name); found {
							w.RecordObservation(libID, ev.Name, info.Size(), info.ModTime().UnixNano(), time.Now())
						}
					}
				}
			}
		case <-w.fsWatcher.Errors:
			// Continue running; polling fallback covers missed events.
		case <-pollTicker.C:
			w.pollAndPrune(ctx, time.Now())
		case <-stabilityTicker.C:
			w.FlushStable(ctx, time.Now())
		}
	}
}

// RecordObservation records or updates a file's observed size and mtime.
// If size or mtime changed since the last observation, the stability timer resets.
func (w *Watcher) RecordObservation(libraryID int64, path string, sizeBytes, mtimeNS int64, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if prevObs, ok := w.observed[path]; ok && prevObs.SizeBytes == sizeBytes && prevObs.MtimeNS == mtimeNS {
		return
	}
	prev, exists := w.candidates[path]
	if exists && prev.SizeBytes == sizeBytes && prev.MtimeNS == mtimeNS {
		return
	}
	w.candidates[path] = trackedCandidate{
		LibraryID: libraryID,
		SizeBytes: sizeBytes,
		MtimeNS:   mtimeNS,
		StableAt:  now,
	}
}

// FlushStable checks all tracked candidates and emits those unchanged for at least StabilityWindow.
func (w *Watcher) FlushStable(ctx context.Context, now time.Time) {
	w.mu.Lock()
	var ready []struct {
		libID int64
		path  string
	}
	for path, cand := range w.candidates {
		if now.Sub(cand.StableAt) >= w.opts.StabilityWindow {
			// Re-stat to ensure it didn't just change right before flushing.
			info, err := os.Stat(path)
			if err != nil {
				delete(w.candidates, path)
				delete(w.observed, path)
				continue
			}
			if info.Size() != cand.SizeBytes || info.ModTime().UnixNano() != cand.MtimeNS {
				w.candidates[path] = trackedCandidate{
					LibraryID: cand.LibraryID,
					SizeBytes: info.Size(),
					MtimeNS:   info.ModTime().UnixNano(),
					StableAt:  now,
				}
				continue
			}
			delete(w.candidates, path)
			w.observed[path] = fileSig{SizeBytes: cand.SizeBytes, MtimeNS: cand.MtimeNS}
			ready = append(ready, struct {
				libID int64
				path  string
			}{libID: cand.LibraryID, path: path})
		}
	}
	w.mu.Unlock()

	for _, item := range ready {
		if w.onStableFile != nil {
			w.onStableFile(ctx, item.libID, item.path)
		}
	}
}

// SetOnRemoved registers a callback invoked when a watched file or directory is deleted or moved away.
func (w *Watcher) SetOnRemoved(fn func(ctx context.Context, libraryID int64, path string)) {
	w.mu.Lock()
	w.onRemovedFile = fn
	w.mu.Unlock()
}

// SetOnPollPrune registers a callback invoked after a full library poll walk with all seen media paths.
func (w *Watcher) SetOnPollPrune(fn func(ctx context.Context, libraryID int64, seen map[string]struct{})) {
	w.mu.Lock()
	w.onPollPrune = fn
	w.mu.Unlock()
}

func (w *Watcher) dropCandidateAndChildren(targetPath string) {
	cleanTarget := filepath.Clean(targetPath)
	prefix := cleanTarget + string(filepath.Separator)
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.candidates, targetPath)
	delete(w.candidates, cleanTarget)
	delete(w.observed, targetPath)
	delete(w.observed, cleanTarget)
	for k := range w.candidates {
		if strings.HasPrefix(filepath.Clean(k), prefix) {
			delete(w.candidates, k)
		}
	}
	for k := range w.observed {
		if strings.HasPrefix(filepath.Clean(k), prefix) {
			delete(w.observed, k)
		}
	}
}

func (w *Watcher) pollAndPrune(ctx context.Context, now time.Time) {
	w.mu.Lock()
	libs := make([]db.Library, len(w.libraries))
	copy(libs, w.libraries)
	pruneCb := w.onPollPrune
	w.mu.Unlock()

	for _, lib := range libs {
		if !lib.Enabled || ctx.Err() != nil {
			continue
		}
		seen := make(map[string]struct{})
		allRootsReachable := len(lib.Paths) > 0
		for _, root := range lib.Paths {
			if ctx.Err() != nil {
				return
			}
			if _, err := os.Stat(root); err != nil {
				allRootsReachable = false
				continue
			}
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					// A transient or permission error on a single subdirectory/entry
					// should not prevent pruning missing files when the library root
					// itself is reachable.
					return nil
				}
				if d.IsDir() || !scanner.IsMediaFile(p) {
					return nil
				}
				seen[p] = struct{}{}
				seen[filepath.Clean(p)] = struct{}{}
				if info, err := d.Info(); err == nil {
					w.RecordObservation(lib.ID, p, info.Size(), info.ModTime().UnixNano(), now)
				}
				return nil
			})
			if err != nil {
				allRootsReachable = false
			}
		}
		if pruneCb != nil && allRootsReachable && ctx.Err() == nil {
			pruneCb(ctx, lib.ID, seen)
		}
	}
}

// PollOnce walks all enabled libraries (supporting NFS/SMB mounts where inotify doesn't fire).
func (w *Watcher) PollOnce(now time.Time) {
	w.mu.Lock()
	libs := make([]db.Library, len(w.libraries))
	copy(libs, w.libraries)
	w.mu.Unlock()

	for _, lib := range libs {
		if !lib.Enabled {
			continue
		}
		for _, root := range lib.Paths {
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || !scanner.IsMediaFile(p) {
					return nil
				}
				if info, err := d.Info(); err == nil {
					w.RecordObservation(lib.ID, p, info.Size(), info.ModTime().UnixNano(), now)
				}
				return nil
			})
		}
	}
}

func (w *Watcher) findLibraryForPath(path string) (int64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cleanPath := filepath.Clean(path)
	for _, lib := range w.libraries {
		if !lib.Enabled {
			continue
		}
		for _, root := range lib.Paths {
			rel, err := filepath.Rel(filepath.Clean(root), cleanPath)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return lib.ID, true
			}
		}
	}
	return 0, false
}
