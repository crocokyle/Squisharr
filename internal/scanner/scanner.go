package scanner

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
)

var mediaExtensions = map[string]bool{
	".mkv":  true,
	".mp4":  true,
	".m4v":  true,
	".avi":  true,
	".mov":  true,
	".ts":   true,
	".m2ts": true,
	".webm": true,
	".wmv":  true,
	".flv":  true,
}

// IsMediaFile returns true if path has a supported video extension and is not a Squisharr temp file.
func IsMediaFile(path string) bool {
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".") || strings.Contains(base, ".squisharr.tmp") {
		return false
	}
	return mediaExtensions[strings.ToLower(filepath.Ext(base))]
}

func libraryCoversPath(lib *db.Library, filePath string) bool {
	if lib == nil || !lib.Enabled {
		return false
	}
	cleanFile := filepath.Clean(filePath)
	for _, root := range lib.Paths {
		cleanRoot := filepath.Clean(root)
		if rel, err := filepath.Rel(cleanRoot, cleanFile); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// ScanStats summarizes a library scan pass.
type ScanStats struct {
	Scanned    int
	Probed     int
	Cached     int
	Duplicates int
	Errors     int
}

// ScanProgress reports live progress during a library scan.
type ScanProgress struct {
	Scanned     int
	Total       int
	Probed      int
	Cached      int
	Errors      int
	CurrentFile string
}

// ScanLibrary walks all root paths of lib, probes new or modified media files, and caches metadata in SQLite.
func ScanLibrary(ctx context.Context, store *db.DB, lib db.Library, ffprobePath string) (ScanStats, error) {
	return ScanLibraryWithProgress(ctx, store, lib, ffprobePath, nil)
}

// ScanLibraryWithProgress walks all root paths of lib and invokes onProgress after each file.
func ScanLibraryWithProgress(ctx context.Context, store *db.DB, lib db.Library, ffprobePath string, onProgress func(ScanProgress)) (ScanStats, error) {
	var stats ScanStats
	if !lib.Enabled {
		return stats, nil
	}

	var total atomic.Int64
	if onProgress != nil {
		countCtx, cancelCount := context.WithCancel(ctx)
		defer cancelCount()
		go func() {
			var counted int64
			for _, root := range lib.Paths {
				if countCtx.Err() != nil {
					return
				}
				_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
					if countCtx.Err() != nil {
						return countCtx.Err()
					}
					if walkErr == nil && !d.IsDir() && IsMediaFile(path) {
						counted++
					}
					return nil
				})
			}
			total.Store(counted)
		}()
	}

	lastProgressLog := time.Now()
	lastCachedProgress := time.Now()
	seen := make(map[string]struct{})
	allRootsReachable := len(lib.Paths) > 0
	for _, root := range lib.Paths {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if _, statErr := os.Stat(root); statErr != nil {
			allRootsReachable = false
			if !os.IsNotExist(statErr) {
				return stats, statErr
			}
			continue
		}
		log.Printf("Scanning library %q (id=%d) root %s", lib.Name, lib.ID, root)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				stats.Errors++
				log.Printf("Library %q scan walk error at %q: %v", lib.Name, path, walkErr)
				return nil
			}
			if d.IsDir() || !IsMediaFile(path) {
				return nil
			}

			seen[path] = struct{}{}
			seen[filepath.Clean(path)] = struct{}{}
			stats.Scanned++
			info, err := d.Info()
			if err != nil {
				stats.Errors++
				log.Printf("Library %q stat error for %q: %v", lib.Name, path, err)
				return nil
			}
			size := info.Size()
			mtimeNS := info.ModTime().UnixNano()

			existing, hasFFprobe, err := store.GetMediaFileScanInfoByPath(path)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				stats.Errors++
				log.Printf("Library %q DB lookup error for %q: %v", lib.Name, path, err)
				return nil
			}
			if existing != nil && existing.SizeBytes == size && existing.MtimeNS == mtimeNS && hasFFprobe {
				if existing.LibraryID != lib.ID {
					prevLib, lerr := store.GetLibrary(existing.LibraryID)
					if lerr != nil || !libraryCoversPath(prevLib, existing.Path) {
						if rerr := store.ReassignMediaFileLibrary(existing.ID, lib.ID); rerr == nil {
							existing.LibraryID = lib.ID
						}
					}
				}
				if existing.ContentHash == "" {
					if fp, ferr := FastFingerprint(path); ferr == nil && fp != "" {
						existing.ContentHash = fp
						_ = store.UpsertMediaFile(existing)
					}
				}
				stats.Cached++
				if stats.Scanned%100 == 0 || time.Since(lastProgressLog) >= 15*time.Second {
					lastProgressLog = time.Now()
					log.Printf("Library %q scan progress: scanned=%d probed=%d cached=%d errors=%d current=%s",
						lib.Name, stats.Scanned, stats.Probed, stats.Cached, stats.Errors, filepath.Base(path))
				}
				if onProgress != nil && (stats.Cached%25 == 0 || time.Since(lastCachedProgress) >= 250*time.Millisecond) {
					lastCachedProgress = time.Now()
					onProgress(ScanProgress{Scanned: stats.Scanned, Total: int(total.Load()), Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
				}
				return nil
			}

			fp, _ := FastFingerprint(path)
			status := db.FileStatusPending
			var ignoredVer int
			var ignoredSize, ignoredMtime int64
			if existing == nil && fp != "" {
				if prev, ferr := store.FindMediaFileByContentHash(lib.ID, fp); ferr == nil && prev != nil {
					if _, serr := os.Stat(prev.Path); serr == nil {
						stats.Duplicates++
					} else if prev.Status == db.FileStatusIgnored || prev.Status == db.FileStatusCompliant || prev.Status == db.FileStatusSuccess {
						status = prev.Status
						ignoredVer = prev.IgnoredProfileVersion
						ignoredSize = prev.IgnoredSizeBytes
						ignoredMtime = prev.IgnoredMtimeNS
					}
				}
			}

			_, rawJSON, err := Probe(ctx, ffprobePath, path)
			if err != nil {
				stats.Errors++
				log.Printf("Library %q ffprobe error for %q: %v", lib.Name, path, err)
				if onProgress != nil && (stats.Cached%25 == 0 || time.Since(lastCachedProgress) >= 250*time.Millisecond) {
					lastCachedProgress = time.Now()
					onProgress(ScanProgress{Scanned: stats.Scanned, Total: int(total.Load()), Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
				}
				return nil
			}

			now := time.Now().UTC()
			mf := &db.MediaFile{
				LibraryID:             lib.ID,
				Path:                  path,
				SizeBytes:             size,
				MtimeNS:               mtimeNS,
				ContentHash:           fp,
				FFprobeJSON:           rawJSON,
				Status:                status,
				IgnoredProfileVersion: ignoredVer,
				IgnoredSizeBytes:      ignoredSize,
				IgnoredMtimeNS:        ignoredMtime,
				LastCheckedAt:         &now,
			}
			if err := store.UpsertMediaFile(mf); err != nil {
				stats.Errors++
				log.Printf("Library %q DB upsert error for %q: %v", lib.Name, path, err)
				if onProgress != nil && (stats.Cached%25 == 0 || time.Since(lastCachedProgress) >= 250*time.Millisecond) {
					lastCachedProgress = time.Now()
					onProgress(ScanProgress{Scanned: stats.Scanned, Total: int(total.Load()), Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
				}
				return nil
			}
			stats.Probed++
			if stats.Scanned%100 == 0 || time.Since(lastProgressLog) >= 15*time.Second {
				lastProgressLog = time.Now()
				log.Printf("Library %q scan progress: scanned=%d probed=%d cached=%d errors=%d current=%s",
					lib.Name, stats.Scanned, stats.Probed, stats.Cached, stats.Errors, filepath.Base(path))
			}
			if onProgress != nil {
				onProgress(ScanProgress{Scanned: stats.Scanned, Total: int(total.Load()), Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return stats, err
		}
	}

	if allRootsReachable && ctx.Err() == nil {
		if pruned, err := store.PruneMissingFilesForLibrary(lib.ID, seen); err != nil {
			log.Printf("Library %q prune missing files warning: %v", lib.Name, err)
		} else if pruned > 0 {
			log.Printf("Library %q pruned %d queued job(s) for deleted files", lib.Name, pruned)
		}
	}

	return stats, nil
}
