package scanner

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

	total := 0
	if onProgress != nil {
		for _, root := range lib.Paths {
			if ctx.Err() != nil {
				return stats, ctx.Err()
			}
			_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
				if walkErr == nil && !d.IsDir() && IsMediaFile(path) {
					total++
				}
				return nil
			})
		}
		onProgress(ScanProgress{Total: total})
	}

	for _, root := range lib.Paths {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				stats.Errors++
				return nil
			}
			if d.IsDir() || !IsMediaFile(path) {
				return nil
			}

			stats.Scanned++
			info, err := d.Info()
			if err != nil {
				stats.Errors++
				return nil
			}
			size := info.Size()
			mtimeNS := info.ModTime().UnixNano()

			existing, err := store.GetMediaFileByPath(path)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				stats.Errors++
				return nil
			}
			if existing != nil && existing.SizeBytes == size && existing.MtimeNS == mtimeNS && existing.FFprobeJSON != "" {
				if existing.ContentHash == "" {
					if fp, ferr := FastFingerprint(path); ferr == nil && fp != "" {
						existing.ContentHash = fp
						_ = store.UpsertMediaFile(existing)
					}
				}
				stats.Cached++
				if onProgress != nil {
					onProgress(ScanProgress{Scanned: stats.Scanned, Total: total, Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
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
				if onProgress != nil {
					onProgress(ScanProgress{Scanned: stats.Scanned, Total: total, Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
				}
				return nil
			}
			stats.Probed++
			if onProgress != nil {
				onProgress(ScanProgress{Scanned: stats.Scanned, Total: total, Probed: stats.Probed, Cached: stats.Cached, Errors: stats.Errors, CurrentFile: filepath.Base(path)})
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return stats, err
		}
	}

	return stats, nil
}
