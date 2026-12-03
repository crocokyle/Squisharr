package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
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

// Watcher monitors enabled libraries via fsnotify + periodic polling fallback,
// invoking OnStableFile only after a file's size and mtime remain unchanged for StabilityWindow.
type Watcher struct {
	opts         Options
	onStableFile func(ctx context.Context, libraryID int64, path string)

	mu         sync.Mutex
	candidates map[string]trackedCandidate
	libraries  []db.Library
	fsWatcher  *fsnotify.Watcher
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
		fsWatcher:    fsw,
	}, nil
}

// SetLibraries updates the watched library roots (adding directories to fsnotify).
func (w *Watcher) SetLibraries(libs []db.Library) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.libraries = libs

	for _, lib := range libs {
		if !lib.Enabled {
			continue
		}
		for _, root := range lib.Paths {
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = w.fsWatcher.Add(p)
				}
				return nil
			})
		}
	}
}

// Run starts the fsnotify event loop, polling fallback, and stability checker until ctx is canceled.
func (w *Watcher) Run(ctx context.Context) error {
	defer w.fsWatcher.Close()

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
			w.PollOnce(time.Now())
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
			if err == nil && rel != ".." && !filepath.IsAbs(rel) {
				return lib.ID, true
			}
		}
	}
	return 0, false
}
