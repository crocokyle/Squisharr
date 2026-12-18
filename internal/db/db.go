package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// DB wraps a SQLite database connection configured in WAL mode.
type DB struct {
	sql             *sql.DB
	readSQL         *sql.DB
	probeDimsCache  sync.Map // fileID (int64) -> cachedProbeDims
	throughputCache sync.Map // cacheKey (string) -> cachedThroughputResult
}

// Open opens (or creates) the SQLite database at path, configures WAL mode, and runs migrations.
func Open(path string) (*DB, error) {
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single writer connection prevents SQLITE_BUSY under concurrent Go goroutines while WAL allows concurrent reads.
	conn.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=10000;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA cache_size=-16000;",
		"PRAGMA temp_store=MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	d := &DB{sql: conn, readSQL: conn}
	if err := d.migrate(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// Open a separate read-only WAL connection pool for file-backed DBs so dashboard/heartbeat reads
	// never stall behind a slow write or WAL checkpoint.
	if path != ":memory:" && !strings.Contains(path, ":memory:") {
		if readConn, rerr := sql.Open("sqlite", path); rerr == nil {
			readConn.SetMaxOpenConns(4)
			readPragmas := []string{
				"PRAGMA query_only=ON;",
				"PRAGMA busy_timeout=10000;",
				"PRAGMA cache_size=-16000;",
				"PRAGMA temp_store=MEMORY;",
			}
			ok := true
			for _, p := range readPragmas {
				if _, perr := readConn.Exec(p); perr != nil {
					ok = false
					break
				}
			}
			if ok {
				d.readSQL = readConn
			} else {
				_ = readConn.Close()
			}
		}
	}
	return d, nil
}

func (d *DB) reader() *sql.DB {
	if d.readSQL != nil {
		return d.readSQL
	}
	return d.sql
}

// Close closes the underlying database connection.
func (d *DB) Close() error {
	if d.readSQL != nil && d.readSQL != d.sql {
		_ = d.readSQL.Close()
	}
	return d.sql.Close()
}

// JournalMode returns the active SQLite journal_mode (e.g., "wal").
func (d *DB) JournalMode() (string, error) {
	var mode string
	err := d.sql.QueryRow("PRAGMA journal_mode;").Scan(&mode)
	return mode, err
}

func (d *DB) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS target_profiles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	config_json TEXT NOT NULL,
	created_at DATETIME NOT NULL,
	updated_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS libraries (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	paths_json TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	profile_id INTEGER NOT NULL REFERENCES target_profiles(id),
	auto_delete_failures INTEGER NOT NULL DEFAULT 0,
	created_at DATETIME NOT NULL,
	updated_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS media_files (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
	path TEXT NOT NULL UNIQUE,
	size_bytes INTEGER NOT NULL,
	mtime_ns INTEGER NOT NULL,
	content_hash TEXT NOT NULL DEFAULT '',
	ffprobe_json TEXT NOT NULL DEFAULT '',
	duration_sec REAL NOT NULL DEFAULT 0,
	video_codec TEXT NOT NULL DEFAULT '',
	video_width INTEGER NOT NULL DEFAULT 0,
	video_height INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	ignored_profile_version INTEGER NOT NULL DEFAULT 0,
	ignored_size_bytes INTEGER NOT NULL DEFAULT 0,
	ignored_mtime_ns INTEGER NOT NULL DEFAULT 0,
	last_checked_at DATETIME,
	created_at DATETIME NOT NULL,
	updated_at DATETIME NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_media_files_lib_status ON media_files(library_id, status);

CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY,
	file_id INTEGER NOT NULL REFERENCES media_files(id) ON DELETE CASCADE,
	library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
	node_id TEXT NOT NULL DEFAULT 'local',
	is_test INTEGER NOT NULL DEFAULT 0,
	worker_type TEXT NOT NULL,
	profile_version INTEGER NOT NULL,
	task_diff_json TEXT NOT NULL DEFAULT '[]',
	ffmpeg_command TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	exit_code INTEGER,
	error_summary TEXT NOT NULL DEFAULT '',
	original_size_bytes INTEGER NOT NULL,
	output_size_bytes INTEGER,
	verification_json TEXT NOT NULL DEFAULT '',
	log_path TEXT NOT NULL DEFAULT '',
	log_size_bytes INTEGER NOT NULL DEFAULT 0,
	queued_at DATETIME NOT NULL,
	started_at DATETIME,
	finished_at DATETIME,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	priority INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_jobs_file_queued ON jobs(file_id, queued_at DESC);
CREATE INDEX IF NOT EXISTS idx_jobs_status_queued ON jobs(status, queued_at DESC);

CREATE TABLE IF NOT EXISTS app_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS node_tokens (
	token TEXT PRIMARY KEY,
	expires_at DATETIME NOT NULL,
	created_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS remote_nodes (
	node_id TEXT PRIMARY KEY,
	hostname TEXT NOT NULL DEFAULT '',
	cpu_cores INTEGER NOT NULL DEFAULT 0,
	has_nvenc INTEGER NOT NULL DEFAULT 0,
	nvenc_codecs_json TEXT NOT NULL DEFAULT '[]',
	cache_dir TEXT NOT NULL DEFAULT '',
	paused INTEGER NOT NULL DEFAULT 1,
	gpu_workers INTEGER NOT NULL DEFAULT 1,
	cpu_workers INTEGER NOT NULL DEFAULT 1,
	io_workers INTEGER NOT NULL DEFAULT 1,
	max_gpu_workers INTEGER NOT NULL DEFAULT -1,
	max_cpu_workers INTEGER NOT NULL DEFAULT -1,
	max_io_workers INTEGER NOT NULL DEFAULT -1,
	auto_update INTEGER NOT NULL DEFAULT 1,
	run_on_startup INTEGER NOT NULL DEFAULT 0,
	run_as_service INTEGER NOT NULL DEFAULT 0,
	vsr_enabled INTEGER NOT NULL DEFAULT 0,
	run_mode TEXT NOT NULL DEFAULT 'windowed',
	allow_cpu_for_gpu INTEGER NOT NULL DEFAULT 0,
	allow_gpu_for_cpu INTEGER NOT NULL DEFAULT 0,
	auto_workers INTEGER NOT NULL DEFAULT 1,
	last_heartbeat DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS scheduler_telemetry (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts DATETIME NOT NULL,
	node_id TEXT NOT NULL,
	active_gpu INTEGER NOT NULL DEFAULT 0,
	active_cpu INTEGER NOT NULL DEFAULT 0,
	active_io INTEGER NOT NULL DEFAULT 0,
	agg_work_s REAL NOT NULL DEFAULT 0,
	cpu_pct REAL NOT NULL DEFAULT 0,
	gpu_pct REAL NOT NULL DEFAULT 0,
	enc_pct REAL NOT NULL DEFAULT 0,
	io_wait_pct REAL NOT NULL DEFAULT 0,
	delivery_pending INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_scheduler_telemetry_ts ON scheduler_telemetry(ts);
`
	if _, err := d.sql.Exec(schema); err != nil {
		return err
	}
	// Idempotent column migration for existing databases.
	_, _ = d.sql.Exec(`ALTER TABLE jobs ADD COLUMN is_test INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE jobs ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN output_dir TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN cache_dir TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN auto_update INTEGER NOT NULL DEFAULT 1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN run_on_startup INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN run_as_service INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN vsr_enabled INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN max_gpu_workers INTEGER NOT NULL DEFAULT -1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN max_cpu_workers INTEGER NOT NULL DEFAULT -1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN max_io_workers INTEGER NOT NULL DEFAULT -1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN run_mode TEXT NOT NULL DEFAULT 'windowed';`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN allow_cpu_for_gpu INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN allow_gpu_for_cpu INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN auto_workers INTEGER NOT NULL DEFAULT 1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN schedule_json TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE jobs ADD COLUMN preview_ts_sec REAL NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN thorough_health_check INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN duration_sec REAL NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN video_codec TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN video_width INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN video_height INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_media_files_content_hash ON media_files(library_id, content_hash);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_media_files_lib_status ON media_files(library_id, status);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_media_files_status ON media_files(status);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_jobs_is_test_status ON jobs(is_test, status);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_jobs_file_status_test ON jobs(file_id, status, is_test);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_jobs_status_test_finished ON jobs(status, is_test, finished_at DESC);`)
	_, _ = d.sql.Exec(`DELETE FROM jobs WHERE status = 'queued' AND is_test = 0 AND rowid NOT IN (SELECT MIN(rowid) FROM jobs WHERE status = 'queued' AND is_test = 0 GROUP BY file_id);`)
	_, _ = d.sql.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_unique_active_file ON jobs(file_id) WHERE is_test = 0 AND status IN ('queued', 'running');`)
	_ = d.backfillMediaFileMeta()
	_ = d.PruneAllOutOfScopeFiles()
	return nil
}

// CreateProfile inserts a new TargetProfile.
func (d *DB) CreateProfile(name, configJSON string) (*TargetProfile, error) {
	now := time.Now().UTC()
	res, err := d.sql.Exec(
		`INSERT INTO target_profiles (name, version, config_json, created_at, updated_at) VALUES (?, 1, ?, ?, ?)`,
		name, configJSON, now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &TargetProfile{
		ID:         id,
		Name:       name,
		Version:    1,
		ConfigJSON: configJSON,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

// GetProfile returns a TargetProfile by ID.
func (d *DB) GetProfile(id int64) (*TargetProfile, error) {
	var p TargetProfile
	err := d.sql.QueryRow(
		`SELECT id, name, version, config_json, created_at, updated_at FROM target_profiles WHERE id = ?`,
		id,
	).Scan(&p.ID, &p.Name, &p.Version, &p.ConfigJSON, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ListProfiles returns all TargetProfiles.
func (d *DB) ListProfiles() ([]TargetProfile, error) {
	rows, err := d.sql.Query(`SELECT id, name, version, config_json, created_at, updated_at FROM target_profiles ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TargetProfile
	for rows.Next() {
		var p TargetProfile
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.ConfigJSON, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateLibrary inserts a new Library.
func (d *DB) CreateLibrary(name string, paths []string, profileID int64, enabled, autoDeleteFailures bool) (*Library, error) {
	return d.CreateLibraryWithDirs(name, paths, profileID, enabled, autoDeleteFailures, "", "")
}

// CreateLibraryWithDirs inserts a new Library with optional output_dir and cache_dir settings.
func (d *DB) CreateLibraryWithDirs(name string, paths []string, profileID int64, enabled, autoDeleteFailures bool, outputDir, cacheDir string) (*Library, error) {
	pathsBytes, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	res, err := d.sql.Exec(
		`INSERT INTO libraries (name, paths_json, enabled, profile_id, auto_delete_failures, output_dir, cache_dir, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		name, string(pathsBytes), boolToInt(enabled), profileID, boolToInt(autoDeleteFailures), outputDir, cacheDir, now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &Library{
		ID:                 id,
		Name:               name,
		Paths:              paths,
		Enabled:            enabled,
		ProfileID:          profileID,
		AutoDeleteFailures: autoDeleteFailures,
		OutputDir:          outputDir,
		CacheDir:           cacheDir,
		CreatedAt:          now,
		UpdatedAt:          now,
	}, nil
}

// ListLibraries returns all configured libraries.
func (d *DB) ListLibraries() ([]Library, error) {
	rows, err := d.sql.Query(
		`SELECT id, name, paths_json, enabled, profile_id, auto_delete_failures, thorough_health_check, output_dir, cache_dir, created_at, updated_at
		 FROM libraries ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Library
	for rows.Next() {
		lib, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, lib)
	}
	return out, rows.Err()
}

// GetLibrary returns a single Library by ID.
func (d *DB) GetLibrary(id int64) (*Library, error) {
	row := d.sql.QueryRow(
		`SELECT id, name, paths_json, enabled, profile_id, auto_delete_failures, thorough_health_check, output_dir, cache_dir, created_at, updated_at
		 FROM libraries WHERE id = ?`, id,
	)
	var lib Library
	var pathsJSON string
	var enabledInt, autoDelInt, healthInt int
	if err := row.Scan(&lib.ID, &lib.Name, &pathsJSON, &enabledInt, &lib.ProfileID, &autoDelInt, &healthInt, &lib.OutputDir, &lib.CacheDir, &lib.CreatedAt, &lib.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(pathsJSON), &lib.Paths); err != nil {
		return nil, err
	}
	lib.Enabled = enabledInt != 0
	lib.AutoDeleteFailures = autoDelInt != 0
	lib.ThoroughHealthCheck = healthInt != 0
	return &lib, nil
}

// UpdateLibrary updates a library's paths, enabled flag, profile, auto-delete, thorough_health_check, output_dir, and cache_dir settings.
func (d *DB) UpdateLibrary(lib *Library) error {
	pathsBytes, err := json.Marshal(lib.Paths)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err = d.sql.Exec(
		`UPDATE libraries SET name = ?, paths_json = ?, enabled = ?, profile_id = ?, auto_delete_failures = ?, thorough_health_check = ?, output_dir = ?, cache_dir = ?, updated_at = ? WHERE id = ?`,
		lib.Name, string(pathsBytes), boolToInt(lib.Enabled), lib.ProfileID, boolToInt(lib.AutoDeleteFailures), boolToInt(lib.ThoroughHealthCheck), lib.OutputDir, lib.CacheDir, now, lib.ID,
	)
	if err == nil {
		lib.UpdatedAt = now
	}
	return err
}

// DeleteLibrary deletes a library by ID.
func (d *DB) DeleteLibrary(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM libraries WHERE id = ?`, id)
	return err
}

// PruneAllOutOfScopeFiles removes queued jobs and media_files that fall outside each library's configured root paths.
func (d *DB) PruneAllOutOfScopeFiles() error {
	libs, err := d.ListLibraries()
	if err != nil {
		return err
	}
	for _, lib := range libs {
		if err := d.PruneOutOfScopeFilesForLibrary(lib.ID, lib.Paths); err != nil {
			return err
		}
	}
	return nil
}

// pruneMediaFileIDs removes queued live jobs for the given media_file IDs and deletes
// each media_files row unless a live running, success, or failed job references it.
func (d *DB) pruneMediaFileIDs(ids []int64) (int64, error) {
	var removed int64
	for _, id := range ids {
		if res, err := d.sql.Exec(`DELETE FROM jobs WHERE file_id = ? AND status = 'queued' AND is_test = 0`, id); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				removed += n
			}
		}
		_, _ = d.sql.Exec(
			`DELETE FROM media_files WHERE id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE file_id = ? AND status IN ('running', 'success', 'failed') AND is_test = 0)`,
			id, id,
		)
	}
	return removed, nil
}

// PruneOutOfScopeFilesForLibrary removes queued live jobs and media_files for libraryID that are not under roots.
func (d *DB) PruneOutOfScopeFilesForLibrary(libraryID int64, roots []string) error {
	rows, err := d.sql.Query(`SELECT id, path FROM media_files WHERE library_id = ?`, libraryID)
	if err != nil {
		return err
	}
	defer rows.Close()

	var toDelete []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return err
		}
		if !pathUnderAnyRoot(p, roots) {
			toDelete = append(toDelete, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = d.pruneMediaFileIDs(toDelete)
	return err
}

// ReconcileOrphanedQueuedFiles finds media_files in libraryID stuck in 'queued' status
// with no live queued/running job: files missing on disk are pruned (or marked 'ignored'
// if a historical job references them), and files still on disk are reset to 'pending'.
func (d *DB) ReconcileOrphanedQueuedFiles(libraryID int64) (pruned int64, reset int64, err error) {
	rows, err := d.sql.Query(
		`SELECT id, path FROM media_files
		 WHERE library_id = ? AND status = ?
		   AND id NOT IN (SELECT file_id FROM jobs WHERE status IN (?, ?) AND is_test = 0)`,
		libraryID, string(FileStatusQueued), string(JobStatusQueued), string(JobStatusRunning),
	)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()

	var toPrune []int64
	var toReset []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return 0, 0, err
		}
		if info, serr := os.Stat(p); serr != nil || info.IsDir() {
			toPrune = append(toPrune, id)
		} else {
			toReset = append(toReset, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	now := time.Now().UTC()
	for _, id := range toPrune {
		res, delErr := d.sql.Exec(
			`DELETE FROM media_files WHERE id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE file_id = ? AND status IN ('running', 'success', 'failed') AND is_test = 0)`,
			id, id,
		)
		if delErr == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned += n
				continue
			}
		}
		if _, upErr := d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ?`, string(FileStatusIgnored), now, id); upErr == nil {
			pruned++
		}
	}

	for _, id := range toReset {
		if res, upErr := d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ?`, string(FileStatusPending), now, id); upErr == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				reset += n
			}
		}
	}
	return pruned, reset, nil
}

// DeleteMediaFileByPathOrDir removes queued live jobs and media_files matching targetPath
// (either an exact file or a directory prefix) for libraryID (or all libraries when libraryID == 0).
func (d *DB) DeleteMediaFileByPathOrDir(libraryID int64, targetPath string) (int64, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if libraryID > 0 {
		rows, err = d.sql.Query(`SELECT id, path FROM media_files WHERE library_id = ?`, libraryID)
	} else {
		rows, err = d.sql.Query(`SELECT id, path FROM media_files`)
	}
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	cleanTarget := filepath.Clean(targetPath)
	var toDelete []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return 0, err
		}
		if filepath.Clean(p) == cleanTarget || pathUnderAnyRoot(p, []string{cleanTarget}) {
			toDelete = append(toDelete, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return d.pruneMediaFileIDs(toDelete)
}

// PruneMissingFilesForLibrary removes queued live jobs and media_files for libraryID whose paths
// are absent from the seen set (unless a live job is currently running or recorded in history).
func (d *DB) PruneMissingFilesForLibrary(libraryID int64, seen map[string]struct{}) (int64, error) {
	rows, err := d.sql.Query(`SELECT id, path FROM media_files WHERE library_id = ?`, libraryID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var toDelete []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return 0, err
		}
		if _, ok := seen[p]; ok {
			continue
		}
		if _, ok := seen[filepath.Clean(p)]; ok {
			continue
		}
		toDelete = append(toDelete, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return d.pruneMediaFileIDs(toDelete)
}

// ClearLibraryQueueOnPathChange removes queued live jobs for libraryID, resets queued media files
// to pending, and deletes media_files no longer covered by newPaths (unless a job is running).
func (d *DB) ClearLibraryQueueOnPathChange(libraryID int64, newPaths []string) error {
	now := time.Now().UTC()
	if _, err := d.sql.Exec(`DELETE FROM jobs WHERE library_id = ? AND status = 'queued' AND is_test = 0`, libraryID); err != nil {
		return err
	}
	if _, err := d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE library_id = ? AND status = ?`,
		string(FileStatusPending), now, libraryID, string(FileStatusQueued)); err != nil {
		return err
	}
	rows, err := d.sql.Query(`SELECT id, path FROM media_files WHERE library_id = ?`, libraryID)
	if err != nil {
		return err
	}
	defer rows.Close()

	var toDelete []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return err
		}
		if !pathUnderAnyRoot(p, newPaths) {
			toDelete = append(toDelete, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range toDelete {
		_, _ = d.sql.Exec(
			`DELETE FROM media_files WHERE id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE file_id = ? AND status = 'running' AND is_test = 0)`,
			id, id,
		)
	}
	return nil
}

func pathUnderAnyRoot(filePath string, roots []string) bool {
	cleanFile := filepath.Clean(filePath)
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		if rel, err := filepath.Rel(cleanRoot, cleanFile); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// GetMediaFileByPath returns a MediaFile by its path, or sql.ErrNoRows if not found.
func (d *DB) GetMediaFileByPath(path string) (*MediaFile, error) {
	row := d.reader().QueryRow(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE path = ?`, path,
	)
	return scanMediaFileRow(row)
}

// GetMediaFileScanInfoByPath returns lightweight file metadata for directory scanning without loading ffprobe_json.
func (d *DB) GetMediaFileScanInfoByPath(path string) (*MediaFile, bool, error) {
	row := d.reader().QueryRow(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, (ffprobe_json != ''), status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE path = ?`, path,
	)
	var mf MediaFile
	var hasFFprobe bool
	var status string
	var lastChecked sql.NullTime
	if err := row.Scan(
		&mf.ID, &mf.LibraryID, &mf.Path, &mf.SizeBytes, &mf.MtimeNS, &mf.ContentHash, &hasFFprobe, &status,
		&mf.IgnoredProfileVersion, &mf.IgnoredSizeBytes, &mf.IgnoredMtimeNS,
		&lastChecked, &mf.CreatedAt, &mf.UpdatedAt,
	); err != nil {
		return nil, false, err
	}
	mf.Status = FileStatus(status)
	if lastChecked.Valid {
		t := lastChecked.Time
		mf.LastCheckedAt = &t
	}
	return &mf, hasFFprobe, nil
}

// FindMediaFileByContentHash returns the most recently updated MediaFile matching libraryID and contentHash.
func (d *DB) FindMediaFileByContentHash(libraryID int64, contentHash string) (*MediaFile, error) {
	if contentHash == "" {
		return nil, sql.ErrNoRows
	}
	row := d.sql.QueryRow(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE library_id = ? AND content_hash = ? ORDER BY updated_at DESC LIMIT 1`,
		libraryID, contentHash,
	)
	return scanMediaFileRow(row)
}

// GetMediaFile returns a single MediaFile by primary-key ID.
func (d *DB) GetMediaFile(id int64) (*MediaFile, error) {
	row := d.sql.QueryRow(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE id = ?`, id,
	)
	return scanMediaFileRow(row)
}

// ListMediaFilesByLibrary returns all MediaFiles belonging to a library.
func (d *DB) ListMediaFilesByLibrary(libraryID int64) ([]MediaFile, error) {
	return d.listMediaFilesQuery(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE library_id = ? ORDER BY path ASC`,
		libraryID,
	)
}

// MediaFileWithLibrary holds a probed MediaFile paired with its library display name.
type MediaFileWithLibrary struct {
	LibraryID   int64
	LibraryName string
	Path        string
	SizeBytes   int64
	FFprobeJSON string
}

// ListAllMediaFilesWithLibrary returns all media files that have ffprobe metadata across all libraries.
func (d *DB) ListAllMediaFilesWithLibrary() ([]MediaFileWithLibrary, error) {
	rows, err := d.sql.Query(
		`SELECT m.library_id, COALESCE(l.name, ''), m.path, m.size_bytes, m.ffprobe_json
		 FROM media_files m
		 LEFT JOIN libraries l ON l.id = m.library_id
		 WHERE m.ffprobe_json != ''
		 ORDER BY m.id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaFileWithLibrary
	for rows.Next() {
		var r MediaFileWithLibrary
		if err := rows.Scan(&r.LibraryID, &r.LibraryName, &r.Path, &r.SizeBytes, &r.FFprobeJSON); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TreemapFileEntry holds lightweight per-file size and codec metadata for the library WinDirStat treemap.
type TreemapFileEntry struct {
	ID        int64  `json:"id"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Status    string `json:"status"`
	Codec     string `json:"codec"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}

// ListLibraryTreemapFiles returns all media files for libraryID sorted largest-first with lightweight video metadata.
func (d *DB) ListLibraryTreemapFiles(libraryID int64) ([]TreemapFileEntry, error) {
	rows, err := d.sql.Query(
		`SELECT id, path, size_bytes, status, ffprobe_json
		 FROM media_files
		 WHERE library_id = ?
		 ORDER BY size_bytes DESC, id ASC`,
		libraryID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TreemapFileEntry
	for rows.Next() {
		var entry TreemapFileEntry
		var probeRaw string
		if err := rows.Scan(&entry.ID, &entry.Path, &entry.SizeBytes, &entry.Status, &probeRaw); err != nil {
			return nil, err
		}
		if probeRaw != "" {
			var parsed struct {
				Streams []struct {
					CodecType string `json:"codec_type"`
					CodecName string `json:"codec_name"`
					Width     int    `json:"width"`
					Height    int    `json:"height"`
				} `json:"streams"`
			}
			if json.Unmarshal([]byte(probeRaw), &parsed) == nil {
				for _, st := range parsed.Streams {
					if strings.EqualFold(st.CodecType, "video") {
						entry.Codec = strings.ToLower(strings.TrimSpace(st.CodecName))
						entry.Width = st.Width
						entry.Height = st.Height
						break
					}
				}
			}
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

// ListPendingMediaFilesByLibrary returns only pending MediaFiles belonging to a library.
func (d *DB) ListPendingMediaFilesByLibrary(libraryID int64) ([]MediaFile, error) {
	return d.listMediaFilesQuery(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE library_id = ? AND status = ? ORDER BY id ASC`,
		libraryID, string(FileStatusPending),
	)
}

// SearchMediaFiles returns MediaFiles whose path matches query (case-insensitive), ordered by most recently updated.
func (d *DB) SearchMediaFiles(query string, limit int) ([]MediaFile, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := "%" + strings.TrimSpace(query) + "%"
	return d.listMediaFilesQuery(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files
		WHERE LOWER(path) LIKE LOWER(?)
		ORDER BY updated_at DESC, id DESC
		LIMIT ?`,
		q, limit,
	)
}

func (d *DB) listMediaFilesQuery(query string, args ...any) ([]MediaFile, error) {
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaFile
	for rows.Next() {
		mf, err := scanMediaFileRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *mf)
	}
	return out, rows.Err()
}

func scanLibrary(rows *sql.Rows) (Library, error) {
	var lib Library
	var pathsJSON string
	var enabledInt, autoDelInt, healthInt int
	if err := rows.Scan(&lib.ID, &lib.Name, &pathsJSON, &enabledInt, &lib.ProfileID, &autoDelInt, &healthInt, &lib.OutputDir, &lib.CacheDir, &lib.CreatedAt, &lib.UpdatedAt); err != nil {
		return lib, err
	}
	if err := json.Unmarshal([]byte(pathsJSON), &lib.Paths); err != nil {
		return lib, err
	}
	lib.Enabled = enabledInt != 0
	lib.AutoDeleteFailures = autoDelInt != 0
	lib.ThoroughHealthCheck = healthInt != 0
	return lib, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMediaFileRow(row rowScanner) (*MediaFile, error) {
	var mf MediaFile
	var status string
	var lastChecked sql.NullTime
	if err := row.Scan(
		&mf.ID, &mf.LibraryID, &mf.Path, &mf.SizeBytes, &mf.MtimeNS, &mf.ContentHash, &mf.FFprobeJSON, &status,
		&mf.IgnoredProfileVersion, &mf.IgnoredSizeBytes, &mf.IgnoredMtimeNS,
		&lastChecked, &mf.CreatedAt, &mf.UpdatedAt,
	); err != nil {
		return nil, err
	}
	mf.Status = FileStatus(status)
	if lastChecked.Valid {
		t := lastChecked.Time
		mf.LastCheckedAt = &t
	}
	return &mf, nil
}

// UpsertMediaFile inserts or updates a MediaFile by its unique path.
func (d *DB) UpsertMediaFile(f *MediaFile) error {
	defer func() {
		if f != nil && f.ID > 0 {
			d.probeDimsCache.Delete(f.ID)
		}
	}()
	now := time.Now().UTC()
	if f.Status == "" {
		f.Status = FileStatusPending
	}
	durSec, vCodec, vW, vH := extractFFprobeSummary(f.FFprobeJSON)
	res, err := d.sql.Exec(
		`INSERT INTO media_files (library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, duration_sec, video_codec, video_width, video_height, status, ignored_profile_version, ignored_size_bytes, ignored_mtime_ns, last_checked_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(path) DO UPDATE SET
		   library_id=excluded.library_id,
		   size_bytes=excluded.size_bytes,
		   mtime_ns=excluded.mtime_ns,
		   content_hash=CASE WHEN excluded.content_hash != '' THEN excluded.content_hash ELSE media_files.content_hash END,
		   ffprobe_json=CASE WHEN excluded.ffprobe_json != '' THEN excluded.ffprobe_json ELSE media_files.ffprobe_json END,
		   duration_sec=CASE WHEN excluded.ffprobe_json != '' THEN excluded.duration_sec ELSE media_files.duration_sec END,
		   video_codec=CASE WHEN excluded.ffprobe_json != '' THEN excluded.video_codec ELSE media_files.video_codec END,
		   video_width=CASE WHEN excluded.ffprobe_json != '' THEN excluded.video_width ELSE media_files.video_width END,
		   video_height=CASE WHEN excluded.ffprobe_json != '' THEN excluded.video_height ELSE media_files.video_height END,
		   status=excluded.status,
		   ignored_profile_version=CASE WHEN excluded.ignored_profile_version > 0 THEN excluded.ignored_profile_version ELSE media_files.ignored_profile_version END,
		   ignored_size_bytes=CASE WHEN excluded.ignored_size_bytes > 0 THEN excluded.ignored_size_bytes ELSE media_files.ignored_size_bytes END,
		   ignored_mtime_ns=CASE WHEN excluded.ignored_mtime_ns > 0 THEN excluded.ignored_mtime_ns ELSE media_files.ignored_mtime_ns END,
		   last_checked_at=excluded.last_checked_at,
		   updated_at=excluded.updated_at`,
		f.LibraryID, f.Path, f.SizeBytes, f.MtimeNS, f.ContentHash, f.FFprobeJSON, durSec, vCodec, vW, vH, string(f.Status), f.IgnoredProfileVersion, f.IgnoredSizeBytes, f.IgnoredMtimeNS, f.LastCheckedAt, now, now,
	)
	if err != nil {
		return err
	}
	if f.ID == 0 {
		id, err := res.LastInsertId()
		if err == nil && id > 0 {
			f.ID = id
		} else {
			_ = d.sql.QueryRow(`SELECT id FROM media_files WHERE path = ?`, f.Path).Scan(&f.ID)
		}
	}
	f.UpdatedAt = now
	if f.CreatedAt.IsZero() {
		f.CreatedAt = now
	}
	return nil
}

// CreateJob inserts a new Job into a file's Job History.
func (d *DB) CreateJob(j *Job) error {
	if j != nil && (j.Status == JobStatusSuccess || j.Status == JobStatusFailed || j.Status == JobStatusSkipped) {
		d.throughputCache.Clear()
	}
	if j.QueuedAt.IsZero() {
		j.QueuedAt = time.Now().UTC()
	}
	if j.NodeID == "" {
		j.NodeID = "local"
	}
	_, err := d.sql.Exec(
		`INSERT INTO jobs (
			id, file_id, library_id, is_test, node_id, worker_type, profile_version,
			task_diff_json, ffmpeg_command, status, exit_code, error_summary,
			original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
			queued_at, started_at, finished_at, duration_ms, priority
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.FileID, j.LibraryID, boolToInt(j.IsTest), j.NodeID, string(j.WorkerType), j.ProfileVersion,
		j.TaskDiffJSON, j.FFmpegCommand, string(j.Status), j.ExitCode, j.ErrorSummary,
		j.OriginalSizeBytes, j.OutputSizeBytes, j.VerificationJSON, j.LogPath, j.LogSizeBytes,
		j.QueuedAt, j.StartedAt, j.FinishedAt, j.DurationMS, j.Priority,
	)
	return err
}

// ReassignMediaFileLibrary moves a tracked media file (and any queued jobs for it) to libraryID.
func (d *DB) ReassignMediaFileLibrary(fileID, libraryID int64) error {
	now := time.Now().UTC()
	if _, err := d.sql.Exec(`UPDATE media_files SET library_id = ?, updated_at = ? WHERE id = ?`, libraryID, now, fileID); err != nil {
		return err
	}
	_, err := d.sql.Exec(`UPDATE jobs SET library_id = ? WHERE file_id = ? AND status = 'queued' AND is_test = 0`, libraryID, fileID)
	return err
}

// HasActiveJobForFile reports whether a live queued or running job already exists for fileID.
func (d *DB) HasActiveJobForFile(fileID int64) (bool, error) {
	var count int
	err := d.sql.QueryRow(
		`SELECT COUNT(*) FROM jobs WHERE file_id = ? AND is_test = 0 AND status IN ('queued', 'running')`,
		fileID,
	).Scan(&count)
	return count > 0, err
}

// MarkJobStarted marks a job as 'running' on the local node in SQLite so /api/jobs/active displays it immediately.
func (d *DB) MarkJobStarted(jobID string, startedAt time.Time) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, started_at = ?, node_id = 'local' WHERE id = ?`,
		string(JobStatusRunning), startedAt, jobID,
	)
	return err
}

// MarkJobStartedWithWorker marks a job as 'running' on the local node and updates its active worker_type (e.g. on overflow backfill).
func (d *DB) MarkJobStartedWithWorker(jobID string, startedAt time.Time, workerType WorkerType) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, started_at = ?, node_id = 'local', worker_type = ? WHERE id = ?`,
		string(JobStatusRunning), startedAt, string(workerType), jobID,
	)
	return err
}

// MarkJobStartedForNode marks a job as 'running' on a specific remote node_id.
func (d *DB) MarkJobStartedForNode(jobID, nodeID string, startedAt time.Time, workerType WorkerType) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, started_at = ?, node_id = ?, worker_type = ? WHERE id = ?`,
		string(JobStatusRunning), startedAt, nodeID, string(workerType), jobID,
	)
	return err
}

// RequeueStuckNodeJob resets a running job stuck in "Starting on node" back to queued.
func (d *DB) RequeueStuckNodeJob(jobID string) error {
	var fileID int64
	if err := d.sql.QueryRow(`SELECT file_id FROM jobs WHERE id = ? AND status = ?`, jobID, string(JobStatusRunning)).Scan(&fileID); err != nil {
		return err
	}
	now := time.Now().UTC()
	res, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, node_id = '', started_at = NULL WHERE id = ? AND status = ?`,
		string(JobStatusQueued), jobID, string(JobStatusRunning),
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_, _ = d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ? AND status = ?`, string(FileStatusQueued), now, fileID, string(FileStatusRunning))
	}
	return nil
}

// UpdateJobWorkerType updates a queued job's worker_type when re-evaluated against a modified profile.
func (d *DB) UpdateJobWorkerType(jobID string, workerType WorkerType) error {
	_, err := d.sql.Exec(`UPDATE jobs SET worker_type = ? WHERE id = ?`, string(workerType), jobID)
	return err
}

// UpdateJobExecutionDetails updates a running job's live original size, task diff, and compiled FFmpeg command
// so the UI and history always reflect what actually ran (even after profile edits or file replacements).
func (d *DB) UpdateJobExecutionDetails(jobID string, originalSizeBytes int64, taskDiffJSON, ffmpegCommand string) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET original_size_bytes = ?, task_diff_json = ?, ffmpeg_command = ? WHERE id = ?`,
		originalSizeBytes, taskDiffJSON, ffmpegCommand, jobID,
	)
	return err
}

// UpdateJobCompletion updates a job's execution outcome, verification, and log metadata.
func (d *DB) UpdateJobCompletion(j *Job) error {
	d.throughputCache.Clear()
	_, err := d.sql.Exec(
		`UPDATE jobs SET
			status = ?, exit_code = ?, error_summary = ?, original_size_bytes = CASE WHEN ? > 0 THEN ? ELSE original_size_bytes END, output_size_bytes = ?,
			verification_json = ?, log_path = ?, log_size_bytes = ?,
			started_at = ?, finished_at = ?, duration_ms = ?
		WHERE id = ?`,
		string(j.Status), j.ExitCode, j.ErrorSummary, j.OriginalSizeBytes, j.OriginalSizeBytes, j.OutputSizeBytes,
		j.VerificationJSON, j.LogPath, j.LogSizeBytes,
		j.StartedAt, j.FinishedAt, j.DurationMS, j.ID,
	)
	return err
}

// ListJobsForFile returns the chronological Job History (newest first) for a given file.
func (d *DB) ListJobsForFile(fileID int64) ([]Job, error) {
	rows, err := d.sql.Query(
		`SELECT id, file_id, library_id, is_test, node_id, worker_type, profile_version,
			task_diff_json, ffmpeg_command, status, exit_code, error_summary,
			original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
			queued_at, started_at, finished_at, duration_ms, priority
		FROM jobs WHERE file_id = ? ORDER BY queued_at DESC, rowid DESC`,
		fileID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

// ListJobsForFileByMode returns chronological Job History (newest first) isolated by is_test.
func (d *DB) ListJobsForFileByMode(fileID int64, isTest bool) ([]Job, error) {
	rows, err := d.sql.Query(
		`SELECT id, file_id, library_id, is_test, node_id, worker_type, profile_version,
			task_diff_json, ffmpeg_command, status, exit_code, error_summary,
			original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
			queued_at, started_at, finished_at, duration_ms, priority
		FROM jobs WHERE file_id = ? AND is_test = ? ORDER BY queued_at DESC, rowid DESC`,
		fileID, boolToInt(isTest),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

// ListJobsByStatus returns non-test jobs matching status.
func (d *DB) ListJobsByStatus(status JobStatus, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(
		`SELECT id, file_id, library_id, is_test, node_id, worker_type, profile_version,
			task_diff_json, ffmpeg_command, status, exit_code, error_summary,
			original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
			queued_at, started_at, finished_at, duration_ms, priority
		FROM jobs WHERE status = ? AND is_test = 0 ORDER BY queued_at DESC, rowid DESC LIMIT ?`,
		string(status), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

// ListEnabledQueuedJobs returns non-test queued jobs belonging to enabled libraries.
func (d *DB) ListEnabledQueuedJobs(limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(
		`SELECT j.id, j.file_id, j.library_id, j.is_test, j.node_id, j.worker_type, j.profile_version,
			j.task_diff_json, j.ffmpeg_command, j.status, j.exit_code, j.error_summary,
			j.original_size_bytes, j.output_size_bytes, j.verification_json, j.log_path, j.log_size_bytes,
			j.queued_at, j.started_at, j.finished_at, j.duration_ms, j.priority
		FROM jobs j
		JOIN libraries l ON l.id = j.library_id
		WHERE j.status = ? AND j.is_test = 0 AND l.enabled = 1
		ORDER BY j.priority DESC, j.queued_at DESC, j.rowid DESC LIMIT ?`,
		string(JobStatusQueued), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

// ClearPrunedLogPath clears log_path/log_size_bytes in SQLite when a log file is pruned from disk,
// preserving the rest of the job's metadata.
func (d *DB) ClearPrunedLogPath(relPath string) error {
	_, err := d.sql.Exec(`UPDATE jobs SET log_path = '', log_size_bytes = 0 WHERE log_path = ?`, relPath)
	return err
}

// SetJobPreviewTimestamp records the captured comparison frame timestamp for a job.
func (d *DB) SetJobPreviewTimestamp(jobID string, tsSec float64) error {
	_, err := d.sql.Exec(`UPDATE jobs SET preview_ts_sec = ? WHERE id = ?`, tsSec, jobID)
	return err
}

// TriviaCandidate represents a completed job that may have a preview screenshot for trivia.
type TriviaCandidate struct {
	JobID       string
	FilePath    string
	FFprobeJSON string
}

// ListTriviaData returns recent completed non-test jobs and media file paths for trivia generation.
func (d *DB) ListTriviaData() ([]TriviaCandidate, []string, error) {
	rows, err := d.reader().Query(
		`SELECT j.id, m.path, COALESCE(m.ffprobe_json, '')
		 FROM jobs j
		 JOIN media_files m ON m.id = j.file_id
		 WHERE j.status = 'success' AND j.is_test = 0
		 ORDER BY j.finished_at DESC
		 LIMIT 2000`,
	)
	if err != nil {
		return nil, nil, err
	}
	var candidates []TriviaCandidate
	for rows.Next() {
		var c TriviaCandidate
		if err := rows.Scan(&c.JobID, &c.FilePath, &c.FFprobeJSON); err == nil && c.JobID != "" && c.FilePath != "" {
			candidates = append(candidates, c)
		}
	}
	rows.Close()

	pRows, err := d.reader().Query(`SELECT path FROM media_files ORDER BY id DESC LIMIT 3000`)
	if err != nil {
		return candidates, nil, err
	}
	defer pRows.Close()
	var paths []string
	for pRows.Next() {
		var p string
		if err := pRows.Scan(&p); err == nil && p != "" {
			paths = append(paths, p)
		}
	}
	return candidates, paths, pRows.Err()
}

// GetJobPreviewTimestamp returns the captured comparison frame timestamp for a job.
func (d *DB) GetJobPreviewTimestamp(jobID string) (float64, error) {
	var ts float64
	err := d.reader().QueryRow(`SELECT preview_ts_sec FROM jobs WHERE id = ?`, jobID).Scan(&ts)
	return ts, err
}

// ListPrunableLogPathsForFile returns log_paths for fileID beyond the keepPerFile most recent logged jobs.
func (d *DB) ListPrunableLogPathsForFile(fileID int64, keepPerFile int) ([]string, error) {
	if keepPerFile <= 0 {
		return nil, nil
	}
	rows, err := d.sql.Query(
		`SELECT log_path FROM jobs
		 WHERE file_id = ? AND log_path != ''
		 ORDER BY COALESCE(finished_at, queued_at) DESC, rowid DESC
		 LIMIT -1 OFFSET ?`,
		fileID, keepPerFile,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// PrunableJobArtifact identifies a pruned job's ID and stored log path.
type PrunableJobArtifact struct {
	JobID   string
	LogPath string
}

// ListPrunableJobArtifactsForFile returns finished jobs for fileID beyond the keepPerFile most recent jobs.
func (d *DB) ListPrunableJobArtifactsForFile(fileID int64, keepPerFile int) ([]PrunableJobArtifact, error) {
	if keepPerFile <= 0 {
		return nil, nil
	}
	rows, err := d.sql.Query(
		`SELECT id, log_path FROM jobs
		 WHERE file_id = ? AND status IN ('success', 'failed', 'cancelled', 'skipped')
		 ORDER BY COALESCE(finished_at, queued_at) DESC, rowid DESC
		 LIMIT -1 OFFSET ?`,
		fileID, keepPerFile,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PrunableJobArtifact
	for rows.Next() {
		var a PrunableJobArtifact
		if err := rows.Scan(&a.JobID, &a.LogPath); err != nil {
			return nil, err
		}
		if a.JobID != "" {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// ListAllPrunableJobArtifacts returns finished jobs across every media_file beyond the keepPerFile most recent jobs per file.
func (d *DB) ListAllPrunableJobArtifacts(keepPerFile int) ([]PrunableJobArtifact, error) {
	if keepPerFile <= 0 {
		return nil, nil
	}
	rows, err := d.sql.Query(
		`SELECT id, log_path FROM (
			SELECT id, log_path,
				ROW_NUMBER() OVER (PARTITION BY file_id ORDER BY COALESCE(finished_at, queued_at) DESC, rowid DESC) AS rn
			FROM jobs
			WHERE status IN ('success', 'failed', 'cancelled', 'skipped')
		) WHERE rn > ?`,
		keepPerFile,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PrunableJobArtifact
	for rows.Next() {
		var a PrunableJobArtifact
		if err := rows.Scan(&a.JobID, &a.LogPath); err != nil {
			return nil, err
		}
		if a.JobID != "" {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// ListAllPrunableLogPaths returns all log_paths across every media_file beyond the keepPerFile most recent logged jobs per file.
func (d *DB) ListAllPrunableLogPaths(keepPerFile int) ([]string, error) {
	if keepPerFile <= 0 {
		return nil, nil
	}
	rows, err := d.sql.Query(
		`SELECT log_path FROM (
			SELECT log_path,
				ROW_NUMBER() OVER (PARTITION BY file_id ORDER BY COALESCE(finished_at, queued_at) DESC, rowid DESC) AS rn
			FROM jobs
			WHERE log_path != ''
		) WHERE rn > ?`,
		keepPerFile,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// GetLogStorageStats returns the count of jobs with stored logs and their combined compressed byte size.
func (d *DB) GetLogStorageStats() (count int, totalBytes int64, err error) {
	err = d.sql.QueryRow(`SELECT COUNT(*), COALESCE(SUM(log_size_bytes), 0) FROM jobs WHERE log_path != ''`).Scan(&count, &totalBytes)
	return count, totalBytes, err
}

// UpdateMediaFileStatus updates a MediaFile's status and optional path (e.g., after container extension change).
func (d *DB) UpdateMediaFileStatus(fileID int64, status FileStatus, newPath string) error {
	now := time.Now().UTC()
	if newPath != "" {
		_, err := d.sql.Exec(`UPDATE media_files SET status = ?, path = ?, updated_at = ? WHERE id = ?`, string(status), newPath, now, fileID)
		return err
	}
	_, err := d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ?`, string(status), now, fileID)
	return err
}

// ResetProfileFilesForReevaluation resets previously compliant/succeeded/queued files in libraries
// using profileID back to 'pending' and clears stale queued transcode jobs so profile edits are re-evaluated.
func (d *DB) ResetProfileFilesForReevaluation(profileID int64) error {
	now := time.Now().UTC()
	if _, err := d.sql.Exec(
		`DELETE FROM jobs
		 WHERE status = ?
		   AND library_id IN (SELECT id FROM libraries WHERE profile_id = ?)
		   AND task_diff_json NOT LIKE '%subtitle_removal%'`,
		string(JobStatusQueued), profileID,
	); err != nil {
		return err
	}
	_, err := d.sql.Exec(
		`UPDATE media_files SET status = ?, updated_at = ?
		 WHERE library_id IN (SELECT id FROM libraries WHERE profile_id = ?)
		   AND status IN (?, ?, ?)
		   AND id NOT IN (SELECT file_id FROM jobs WHERE status IN (?, ?))`,
		string(FileStatusPending), now, profileID,
		string(FileStatusCompliant), string(FileStatusSuccess), string(FileStatusQueued),
		string(JobStatusQueued), string(JobStatusRunning),
	)
	return err
}

// ResetLibraryFilesForReevaluation resets previously compliant/succeeded files in a library
// back to 'pending' so a forced rescan re-evaluates them against current profile rules.
func (d *DB) ResetLibraryFilesForReevaluation(libraryID int64) error {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`UPDATE media_files SET status = ?, updated_at = ?
		 WHERE library_id = ?
		   AND status IN (?, ?)`,
		string(FileStatusPending), now, libraryID, string(FileStatusCompliant), string(FileStatusSuccess),
	)
	return err
}

// MarkRunningJobsInterrupted marks any jobs left in 'running' state (from a crash/restart) as 'failed'.
func (d *DB) MarkRunningJobsInterrupted() (int64, error) {
	now := time.Now().UTC()
	res, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, error_summary = ?, finished_at = ? WHERE status = ?`,
		string(JobStatusFailed), "interrupted by server restart", now, string(JobStatusRunning),
	)
	if err != nil {
		return 0, err
	}
	_, _ = d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE status = ?`, string(FileStatusFailed), now, string(FileStatusRunning))
	return res.RowsAffected()
}

// MarkLocalRunningJobsInterrupted marks only local/host jobs left in 'running' state on startup as 'failed',
// preserving remote-node running jobs so nodes can hold and complete them across temporary server restarts.
func (d *DB) MarkLocalRunningJobsInterrupted() (int64, error) {
	now := time.Now().UTC()
	rows, err := d.sql.Query(`SELECT file_id FROM jobs WHERE status = ? AND (node_id = '' OR node_id = 'local')`, string(JobStatusRunning))
	if err != nil {
		return 0, err
	}
	var fileIDs []int64
	for rows.Next() {
		var fid int64
		if err := rows.Scan(&fid); err == nil {
			fileIDs = append(fileIDs, fid)
		}
	}
	rows.Close()

	res, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, error_summary = ?, finished_at = ? WHERE status = ? AND (node_id = '' OR node_id = 'local')`,
		string(JobStatusFailed), "interrupted by server restart", now, string(JobStatusRunning),
	)
	if err != nil {
		return 0, err
	}
	for _, fid := range fileIDs {
		_, _ = d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ? AND status = ?`, string(FileStatusFailed), now, fid, string(FileStatusRunning))
	}
	return res.RowsAffected()
}

// MarkNodeRunningJobsInterrupted marks only running jobs assigned to nodeID as failed
// after a remote heartbeat timeout, returning the affected job IDs.
func (d *DB) MarkNodeRunningJobsInterrupted(nodeID string) ([]string, error) {
	if nodeID == "" {
		return nil, nil
	}
	rows, err := d.sql.Query(`SELECT id, file_id FROM jobs WHERE status = ? AND node_id = ?`, string(JobStatusRunning), nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobIDs []string
	var fileIDs []int64
	for rows.Next() {
		var jid string
		var fid int64
		if err := rows.Scan(&jid, &fid); err != nil {
			return nil, err
		}
		jobIDs = append(jobIDs, jid)
		fileIDs = append(fileIDs, fid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(jobIDs) == 0 {
		return nil, nil
	}

	now := time.Now().UTC()
	msg := fmt.Sprintf("remote node %s disconnected", nodeID)
	if _, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, error_summary = ?, finished_at = ? WHERE status = ? AND node_id = ?`,
		string(JobStatusFailed), msg, now, string(JobStatusRunning), nodeID,
	); err != nil {
		return nil, err
	}
	for _, fid := range fileIDs {
		_, _ = d.sql.Exec(`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ? AND status = ?`, string(FileStatusFailed), now, fid, string(FileStatusRunning))
	}
	return jobIDs, nil
}

// UpdateProfile updates a TargetProfile and increments its version.
func (d *DB) UpdateProfile(id int64, name, configJSON string) (*TargetProfile, error) {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`UPDATE target_profiles SET name = ?, config_json = ?, version = version + 1, updated_at = ? WHERE id = ?`,
		name, configJSON, now, id,
	)
	if err != nil {
		return nil, err
	}
	return d.GetProfile(id)
}

// DeleteProfile deletes a TargetProfile by ID.
func (d *DB) DeleteProfile(id int64) error {
	_, err := d.sql.Exec(`DELETE FROM target_profiles WHERE id = ?`, id)
	return err
}

// EnrichedJob extends Job with the media file's path, user-friendly failure status, and live progress.
type EnrichedJob struct {
	Job
	FilePath        string  `json:"file_path"`
	FailureStatus   string  `json:"failure_status,omitempty"`
	ProgressPercent float64 `json:"progress_percent"`
	FPS             float64 `json:"fps"`
	Speed           string  `json:"speed,omitempty"`
	ETASec             float64 `json:"eta_sec"`
	CurrentSizeBytes   int64   `json:"current_size_bytes,omitempty"`
	ProjectedSizeBytes int64   `json:"projected_size_bytes,omitempty"`
	CompressionRatio   float64 `json:"compression_ratio,omitempty"`
	Stage              string  `json:"stage,omitempty"`
	Bottleneck      string  `json:"bottleneck,omitempty"`
	VideoCodec      string  `json:"video_codec,omitempty"`
	Resolution      string  `json:"resolution,omitempty"`
	LibraryName     string  `json:"library_name,omitempty"`
}

// ListEnrichedJobsByStatus returns jobs with file paths for Queue, Active, Success, and Failures UI lists,
// isolated by isTest so Test Mode jobs never mix with production jobs.
func (d *DB) ListEnrichedJobsByStatus(status JobStatus, isTest bool, limit int) ([]EnrichedJob, error) {
	return d.ListEnrichedJobsByStatusFiltered(status, isTest, limit, "")
}

// ListEnrichedJobsByStatusFiltered returns jobs filtered by optional case-insensitive file path substring.
func (d *DB) ListEnrichedJobsByStatusFiltered(status JobStatus, isTest bool, limit int, search string) ([]EnrichedJob, error) {
	if limit <= 0 {
		limit = 10000
	}
	filterClause := `WHERE j.status = ? AND j.is_test = ?`
	args := []any{string(status), boolToInt(isTest)}
	if !isTest && status == JobStatusQueued {
		filterClause += ` AND l.enabled = 1`
	}
	if q := strings.TrimSpace(search); q != "" {
		filterClause += ` AND LOWER(m.path) LIKE LOWER(?)`
		args = append(args, "%"+q+"%")
	}
	orderClause := `ORDER BY COALESCE(j.finished_at, j.queued_at) DESC, j.rowid DESC`
	if status == JobStatusQueued {
		orderClause = `ORDER BY j.priority DESC, COALESCE(j.finished_at, j.queued_at) DESC, j.rowid DESC`
	}
	args = append(args, limit)
	selectCols := `j.id, j.file_id, j.library_id, j.is_test, j.node_id, j.worker_type, j.profile_version,
			j.task_diff_json, j.ffmpeg_command, j.status, j.exit_code, j.error_summary,
			j.original_size_bytes, j.output_size_bytes, j.verification_json, j.log_path, j.log_size_bytes,
			j.queued_at, j.started_at, j.finished_at, j.duration_ms, j.priority, m.path,
			COALESCE(m.video_codec, '') AS video_codec, COALESCE(m.video_width, 0) AS video_width,
			COALESCE(m.video_height, 0) AS video_height, COALESCE(l.name, '') AS library_name`
	var query string
	if status == JobStatusSuccess {
		// Show at most one entry per file (the latest successful run) in Success and Complete tables.
		query = `SELECT id, file_id, library_id, is_test, node_id, worker_type, profile_version,
				task_diff_json, ffmpeg_command, status, exit_code, error_summary,
				original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
				queued_at, started_at, finished_at, duration_ms, priority, path,
				video_codec, video_width, video_height, library_name
			FROM (
				SELECT ` + selectCols + `,
					COALESCE(j.finished_at, j.queued_at) AS sort_ts,
					j.rowid AS sort_rowid,
					ROW_NUMBER() OVER (PARTITION BY j.file_id ORDER BY COALESCE(j.finished_at, j.queued_at) DESC, j.rowid DESC) AS rn
				FROM jobs j
				JOIN media_files m ON m.id = j.file_id
				LEFT JOIN libraries l ON l.id = j.library_id
				` + filterClause + `
			)
			WHERE rn = 1
			ORDER BY sort_ts DESC, sort_rowid DESC
			LIMIT ?`
	} else {
		query = `SELECT ` + selectCols + `
			FROM jobs j
			JOIN media_files m ON m.id = j.file_id
			LEFT JOIN libraries l ON l.id = j.library_id
			` + filterClause + `
			` + orderClause + `
			LIMIT ?`
	}
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []EnrichedJob
	for rows.Next() {
		var ej EnrichedJob
		var isTestInt int
		var workerType, st string
		var exitCode, outSize sql.NullInt64
		var startedAt, finishedAt sql.NullTime
		var vCodec string
		var vW, vH int
		if err := rows.Scan(
			&ej.ID, &ej.FileID, &ej.LibraryID, &isTestInt, &ej.NodeID, &workerType, &ej.ProfileVersion,
			&ej.TaskDiffJSON, &ej.FFmpegCommand, &st, &exitCode, &ej.ErrorSummary,
			&ej.OriginalSizeBytes, &outSize, &ej.VerificationJSON, &ej.LogPath, &ej.LogSizeBytes,
			&ej.QueuedAt, &startedAt, &finishedAt, &ej.DurationMS, &ej.Priority, &ej.FilePath,
			&vCodec, &vW, &vH, &ej.LibraryName,
		); err != nil {
			return nil, err
		}
		ej.IsTest = isTestInt != 0
		ej.WorkerType = WorkerType(workerType)
		ej.Status = JobStatus(st)
		if exitCode.Valid {
			v := int(exitCode.Int64)
			ej.ExitCode = &v
		}
		if outSize.Valid {
			v := outSize.Int64
			ej.OutputSizeBytes = &v
		}
		if startedAt.Valid {
			t := startedAt.Time
			ej.StartedAt = &t
		}
		if finishedAt.Valid {
			t := finishedAt.Time
			ej.FinishedAt = &t
		}
		if ej.Status == JobStatusFailed {
			ej.FailureStatus = FriendlyFailureStatus(ej.ErrorSummary, ej.ExitCode)
		}
		ej.VideoCodec = vCodec
		if vW > 0 && vH > 0 {
			ej.Resolution = fmt.Sprintf("%dx%d", vW, vH)
		}
		out = append(out, ej)
	}
	return out, rows.Err()
}

// ListCompleteEntries returns successful jobs plus already-compliant library files (for live mode),
// filtered by optional case-insensitive file path substring.
func (d *DB) ListCompleteEntries(isTest bool, limit int, search string) ([]EnrichedJob, error) {
	if limit <= 0 {
		limit = 200
	}
	out, err := d.ListEnrichedJobsByStatusFiltered(JobStatusSuccess, isTest, limit, search)
	if err != nil || isTest {
		return out, err
	}

	where := `WHERE m.status IN (?, ?) AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.file_id = m.id AND j.status = ? AND j.is_test = 0)`
	args := []any{string(FileStatusCompliant), string(FileStatusSuccess), string(JobStatusSuccess)}
	if q := strings.TrimSpace(search); q != "" {
		where += ` AND LOWER(m.path) LIKE LOWER(?)`
		args = append(args, "%"+q+"%")
	}
	args = append(args, limit)

	rows, err := d.sql.Query(
		`SELECT m.id, m.library_id, m.path, m.size_bytes, COALESCE(m.video_codec, ''), COALESCE(m.video_width, 0), COALESCE(m.video_height, 0),
			m.ignored_profile_version, m.last_checked_at, m.updated_at, COALESCE(l.name, '')
		FROM media_files m
		LEFT JOIN libraries l ON l.id = m.library_id
		`+where+`
		ORDER BY COALESCE(m.last_checked_at, m.updated_at) DESC, m.id DESC
		LIMIT ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var fileID, libID, sizeBytes int64
		var profVer, vW, vH int
		var path, vCodec, libName string
		var lastChecked sql.NullTime
		var updatedAt time.Time
		if err := rows.Scan(&fileID, &libID, &path, &sizeBytes, &vCodec, &vW, &vH, &profVer, &lastChecked, &updatedAt, &libName); err != nil {
			return nil, err
		}
		ts := updatedAt
		if lastChecked.Valid {
			ts = lastChecked.Time
		}
		outSize := sizeBytes
		ej := EnrichedJob{
			Job: Job{
				ID:                fmt.Sprintf("file-%d", fileID),
				FileID:            fileID,
				LibraryID:         libID,
				NodeID:            "local",
				WorkerType:        WorkerIO,
				ProfileVersion:    profVer,
				TaskDiffJSON:      "[]",
				Status:            JobStatusSuccess,
				OriginalSizeBytes: sizeBytes,
				OutputSizeBytes:   &outSize,
				QueuedAt:          ts,
				FinishedAt:        &ts,
			},
			FilePath:    path,
			LibraryName: libName,
			VideoCodec:  vCodec,
		}
		if vW > 0 && vH > 0 {
			ej.Resolution = fmt.Sprintf("%dx%d", vW, vH)
		}
		out = append(out, ej)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti := out[i].QueuedAt
		if out[i].FinishedAt != nil {
			ti = *out[i].FinishedAt
		}
		tj := out[j].QueuedAt
		if out[j].FinishedAt != nil {
			tj = *out[j].FinishedAt
		}
		return ti.After(tj)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func extractFFprobeSummary(ffprobeJSON string) (durationSec float64, videoCodec string, width, height int) {
	if ffprobeJSON == "" {
		return 0, "", 0, 0
	}
	var probe struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
	}
	if json.Unmarshal([]byte(ffprobeJSON), &probe) != nil {
		return 0, "", 0, 0
	}
	if probe.Format.Duration != "" {
		if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil && d > 0 {
			durationSec = d
		}
	}
	for _, s := range probe.Streams {
		if s.CodecType == "video" {
			videoCodec = s.CodecName
			width = s.Width
			height = s.Height
			break
		}
	}
	return durationSec, videoCodec, width, height
}

func (d *DB) backfillMediaFileMeta() error {
	rows, err := d.sql.Query(
		`SELECT id, ffprobe_json FROM media_files
		 WHERE ffprobe_json != '' AND duration_sec = 0 AND video_codec = '' AND video_width = 0`,
	)
	if err != nil {
		return err
	}
	type metaRow struct {
		id     int64
		dur    float64
		codec  string
		width  int
		height int
	}
	var updates []metaRow
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			continue
		}
		dur, codec, w, h := extractFFprobeSummary(raw)
		if dur > 0 || codec != "" || w > 0 || h > 0 {
			updates = append(updates, metaRow{id: id, dur: dur, codec: codec, width: w, height: h})
		}
	}
	_ = rows.Close()
	if len(updates) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE media_files SET duration_sec = ?, video_codec = ?, video_width = ?, video_height = ? WHERE id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, u := range updates {
		_, _ = stmt.Exec(u.dur, u.codec, u.width, u.height, u.id)
	}
	_ = stmt.Close()
	return tx.Commit()
}

// BumpJobsPriority raises the priority of the given queued jobs above all existing queued jobs,
// preserving the caller's selection order (first ID gets highest priority).
func (d *DB) BumpJobsPriority(jobIDs []string) error {
	if len(jobIDs) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var maxP int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(priority), 0) FROM jobs WHERE status = ?`, string(JobStatusQueued)).Scan(&maxP); err != nil {
		return err
	}
	for i, id := range jobIDs {
		p := maxP + int64(len(jobIDs)-i)
		if _, err := tx.Exec(`UPDATE jobs SET priority = ? WHERE id = ? AND status = ?`, p, id, string(JobStatusQueued)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetJobsPriority clears the priority of the given queued jobs back to 0.
func (d *DB) ResetJobsPriority(jobIDs []string) error {
	if len(jobIDs) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range jobIDs {
		if _, err := tx.Exec(`UPDATE jobs SET priority = 0 WHERE id = ? AND status = ?`, id, string(JobStatusQueued)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FriendlyFailureStatus maps raw error summaries/exit codes to a concise user-friendly Status column value.
func FriendlyFailureStatus(errSummary string, exitCode *int) string {
	switch {
	case errSummary == "":
		if exitCode != nil && *exitCode != 0 {
			return fmt.Sprintf("FFmpeg exited with code %d", *exitCode)
		}
		return "Transcode failed"
	case len(errSummary) > 0 && containsAny(errSummary, "size guardrail"):
		if idx := strings.Index(errSummary, "rejected by size guardrail:"); idx >= 0 {
			if detail := strings.TrimSpace(errSummary[idx+len("rejected by size guardrail:"):]); detail != "" {
				return "Rejected: exceeded max size ratio — " + detail
			}
		}
		return "Rejected: exceeded max size ratio"
	case containsAny(errSummary, "duration mismatch"):
		return "Verification failed: duration mismatch (> 1%)"
	case containsAny(errSummary, "zero streams", "output file is empty"):
		return "Verification failed: invalid or empty output"
	case containsAny(errSummary, "interrupted by server restart"):
		return "Interrupted by server restart"
	default:
		return errSummary
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && len(s) >= len(sub) {
			for i := 0; i <= len(s)-len(sub); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
		}
	}
	return false
}

// DeleteMediaFile deletes a MediaFile (and cascades to its jobs).
func (d *DB) DeleteMediaFile(fileID int64) error {
	_, err := d.sql.Exec(`DELETE FROM media_files WHERE id = ?`, fileID)
	return err
}

// GetJobSourceFile returns the media_file id, path, and is_test flag for a job.
func (d *DB) GetJobSourceFile(jobID string) (fileID int64, filePath string, isTest bool, err error) {
	var isTestInt int
	err = d.sql.QueryRow(
		`SELECT j.file_id, m.path, j.is_test
		 FROM jobs j
		 JOIN media_files m ON m.id = j.file_id
		 WHERE j.id = ?`, jobID,
	).Scan(&fileID, &filePath, &isTestInt)
	return fileID, filePath, isTestInt != 0, err
}

// RequeueJob creates a new queued job for the failed job's file (preserving is_test)
// and marks the old failed job as 'skipped' so it leaves the Failures list while staying in Job History.
func (d *DB) RequeueJob(jobID string, newJobID string) (isTest bool, err error) {
	var fileID, libID, origSize int64
	var isTestInt int
	var nodeID, workerType, taskDiff, cmd string
	var profVer int
	err = d.sql.QueryRow(
		`SELECT file_id, library_id, is_test, node_id, worker_type, profile_version, task_diff_json, ffmpeg_command, original_size_bytes
		 FROM jobs WHERE id = ?`, jobID,
	).Scan(&fileID, &libID, &isTestInt, &nodeID, &workerType, &profVer, &taskDiff, &cmd, &origSize)
	if err != nil {
		return false, err
	}
	if isTestInt == 0 {
		var activeCount int
		if err := d.sql.QueryRow(
			`SELECT COUNT(*) FROM jobs WHERE file_id = ? AND is_test = 0 AND status IN ('queued', 'running')`,
			fileID,
		).Scan(&activeCount); err == nil && activeCount > 0 {
			_, _ = d.sql.Exec(`UPDATE jobs SET status = ? WHERE id = ?`, string(JobStatusSkipped), jobID)
			return false, nil
		}
	}
	now := time.Now().UTC()
	nativeWT := WorkerType(workerType)
	if strings.Contains(taskDiff, `"video_transcode"`) {
		nativeWT = WorkerGPU
	}
	if err := d.CreateJob(&Job{
		ID:                newJobID,
		FileID:            fileID,
		LibraryID:         libID,
		IsTest:            isTestInt != 0,
		NodeID:            "local",
		WorkerType:        nativeWT,
		ProfileVersion:    profVer,
		TaskDiffJSON:      taskDiff,
		FFmpegCommand:     cmd,
		Status:            JobStatusQueued,
		OriginalSizeBytes: origSize,
		QueuedAt:          now,
	}); err != nil {
		return false, err
	}
	_, _ = d.sql.Exec(`UPDATE jobs SET status = ? WHERE id = ?`, string(JobStatusSkipped), jobID)
	if isTestInt == 0 {
		if err := d.UpdateMediaFileStatus(fileID, FileStatusQueued, ""); err != nil {
			return false, err
		}
	}
	return isTestInt != 0, nil
}

// RequeueAllFailed requeues all failed jobs for the given mode (isTest) in a single transaction
// and returns the new job IDs.
func (d *DB) RequeueAllFailed(isTest bool, newID func() string) ([]string, error) {
	rows, err := d.sql.Query(
		`SELECT id, file_id, library_id, is_test, node_id, worker_type, profile_version, task_diff_json, ffmpeg_command, original_size_bytes
		 FROM jobs WHERE status = ? AND is_test = ?`,
		string(JobStatusFailed), boolToInt(isTest),
	)
	if err != nil {
		return nil, err
	}
	type failedRow struct {
		id, nodeID, workerType, taskDiff, cmd string
		fileID, libID, origSize               int64
		isTestInt, profVer                    int
	}
	var failed []failedRow
	for rows.Next() {
		var r failedRow
		if err := rows.Scan(&r.id, &r.fileID, &r.libID, &r.isTestInt, &r.nodeID, &r.workerType, &r.profVer, &r.taskDiff, &r.cmd, &r.origSize); err != nil {
			_ = rows.Close()
			return nil, err
		}
		failed = append(failed, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(failed) == 0 {
		return nil, nil
	}

	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	created := make([]string, 0, len(failed))
	for _, f := range failed {
		if f.isTestInt == 0 {
			var activeCount int
			if err := tx.QueryRow(
				`SELECT COUNT(*) FROM jobs WHERE file_id = ? AND is_test = 0 AND status IN ('queued', 'running')`,
				f.fileID,
			).Scan(&activeCount); err != nil {
				return nil, err
			} else if activeCount > 0 {
				continue
			}
		}
		nid := newID()
		nativeWT := WorkerType(f.workerType)
		if strings.Contains(f.taskDiff, `"video_transcode"`) {
			nativeWT = WorkerGPU
		}
		if _, err := tx.Exec(
			`INSERT INTO jobs (
				id, file_id, library_id, is_test, node_id, worker_type, profile_version,
				task_diff_json, ffmpeg_command, status, exit_code, error_summary,
				original_size_bytes, output_size_bytes, verification_json, log_path, log_size_bytes,
				queued_at, started_at, finished_at, duration_ms, priority
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			nid, f.fileID, f.libID, f.isTestInt, "local", string(nativeWT), f.profVer,
			f.taskDiff, f.cmd, string(JobStatusQueued), nil, "",
			f.origSize, nil, "", "", 0,
			now, nil, nil, 0, 0,
		); err != nil {
			return nil, err
		}
		if f.isTestInt == 0 {
			if _, err := tx.Exec(
				`UPDATE media_files SET status = ?, updated_at = ? WHERE id = ?`,
				string(FileStatusQueued), now, f.fileID,
			); err != nil {
				return nil, err
			}
		}
		created = append(created, nid)
	}
	if _, err := tx.Exec(
		`UPDATE jobs SET status = ? WHERE status = ? AND is_test = ?`,
		string(JobStatusSkipped), string(JobStatusFailed), boolToInt(isTest),
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

// MarkJobCancelled marks an active job as failed ("cancelled by user") if it hasn't finished yet.
func (d *DB) MarkJobCancelled(jobID string) error {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, error_summary = ?, finished_at = ? WHERE id = ? AND status IN (?, ?)`,
		string(JobStatusFailed), "cancelled by user", now, jobID, string(JobStatusRunning), string(JobStatusQueued),
	)
	return err
}

// IgnoreJobFile marks the file associated with jobID as ignored for its current size/mtime/profile version
// and marks the failed job as 'skipped' so it leaves the Failures list while staying in Job History.
func (d *DB) IgnoreJobFile(jobID string) error {
	now := time.Now().UTC()
	if _, err := d.sql.Exec(
		`UPDATE media_files SET
			status = ?,
			ignored_profile_version = COALESCE((SELECT profile_version FROM jobs WHERE id = ?), 0),
			ignored_size_bytes = size_bytes,
			ignored_mtime_ns = mtime_ns,
			updated_at = ?
		 WHERE id = (SELECT file_id FROM jobs WHERE id = ?)`,
		string(FileStatusIgnored), jobID, now, jobID,
	); err != nil {
		return err
	}
	_, err := d.sql.Exec(`UPDATE jobs SET status = ? WHERE id = ? AND status = ?`, string(JobStatusSkipped), jobID, string(JobStatusFailed))
	return err
}

// IgnoreAllFailed marks all files with failed jobs in the given mode as ignored and marks those failed jobs as skipped.
func (d *DB) IgnoreAllFailed(isTest bool) (int64, error) {
	now := time.Now().UTC()
	if _, err := d.sql.Exec(
		`UPDATE media_files SET
			status = ?,
			ignored_profile_version = COALESCE((
				SELECT j.profile_version FROM jobs j
				WHERE j.file_id = media_files.id AND j.status = ? AND j.is_test = ?
				ORDER BY j.queued_at DESC, j.rowid DESC LIMIT 1
			), 0),
			ignored_size_bytes = size_bytes,
			ignored_mtime_ns = mtime_ns,
			updated_at = ?
		 WHERE id IN (SELECT file_id FROM jobs WHERE status = ? AND is_test = ?)`,
		string(FileStatusIgnored), string(JobStatusFailed), boolToInt(isTest), now, string(JobStatusFailed), boolToInt(isTest),
	); err != nil {
		return 0, err
	}
	res, err := d.sql.Exec(
		`UPDATE jobs SET status = ? WHERE status = ? AND is_test = ?`,
		string(JobStatusSkipped), string(JobStatusFailed), boolToInt(isTest),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClearTestJobs removes all test-mode job records from SQLite (never touching production jobs).
func (d *DB) ClearTestJobs() error {
	_, err := d.sql.Exec(`DELETE FROM jobs WHERE is_test = 1`)
	return err
}

// StopTestJobs marks any queued or running test-mode jobs as failed ("stopped by user").
func (d *DB) StopTestJobs() (int64, error) {
	now := time.Now().UTC()
	res, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, error_summary = ?, finished_at = ? WHERE is_test = 1 AND status IN (?, ?)`,
		string(JobStatusFailed), "stopped by user", now, string(JobStatusQueued), string(JobStatusRunning),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetWorkerSettings loads persisted worker concurrency counts for live or test mode,
// defaulting to 1, 1, 1 when not yet saved.
func (d *DB) GetWorkerSettings(isTest bool) (gpu, cpu, io int, err error) {
	gpu, cpu, io = 1, 1, 1
	key := "workers_live"
	if isTest {
		key = "workers_test"
	}
	var raw string
	qErr := d.sql.QueryRow(`SELECT value FROM app_settings WHERE key = ?`, key).Scan(&raw)
	if qErr == sql.ErrNoRows {
		return gpu, cpu, io, nil
	}
	if qErr != nil {
		return gpu, cpu, io, qErr
	}
	var parsed struct {
		GPU int `json:"gpu"`
		CPU int `json:"cpu"`
		IO  int `json:"io"`
	}
	if uErr := json.Unmarshal([]byte(raw), &parsed); uErr != nil {
		return gpu, cpu, io, uErr
	}
	return max(0, parsed.GPU), max(0, parsed.CPU), max(0, parsed.IO), nil
}

// SaveWorkerSettings persists worker concurrency counts for live or test mode in SQLite.
func (d *DB) SaveWorkerSettings(isTest bool, gpu, cpu, io int) error {
	key := "workers_live"
	if isTest {
		key = "workers_test"
	}
	payload, err := json.Marshal(struct {
		GPU int `json:"gpu"`
		CPU int `json:"cpu"`
		IO  int `json:"io"`
	}{
		GPU: max(0, gpu),
		CPU: max(0, cpu),
		IO:  max(0, io),
	})
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(
		`INSERT INTO app_settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, string(payload),
	)
	return err
}

// GetMaxWorkerSettings loads persisted intelligent-queuing max worker caps for live mode,
// falling back to GetWorkerSettings(false) if not yet saved separately.
func (d *DB) GetMaxWorkerSettings() (gpu, cpu, io int, err error) {
	var raw string
	qErr := d.sql.QueryRow(`SELECT value FROM app_settings WHERE key = 'max_workers_live'`).Scan(&raw)
	if qErr == sql.ErrNoRows {
		return d.GetWorkerSettings(false)
	}
	if qErr != nil {
		return 1, 1, 1, qErr
	}
	var parsed struct {
		GPU int `json:"gpu"`
		CPU int `json:"cpu"`
		IO  int `json:"io"`
	}
	if uErr := json.Unmarshal([]byte(raw), &parsed); uErr != nil {
		return 1, 1, 1, uErr
	}
	return max(0, parsed.GPU), max(0, parsed.CPU), max(0, parsed.IO), nil
}

// SaveMaxWorkerSettings persists intelligent-queuing max worker caps for live mode in SQLite.
func (d *DB) SaveMaxWorkerSettings(gpu, cpu, io int) error {
	payload, err := json.Marshal(struct {
		GPU int `json:"gpu"`
		CPU int `json:"cpu"`
		IO  int `json:"io"`
	}{
		GPU: max(0, gpu),
		CPU: max(0, cpu),
		IO:  max(0, io),
	})
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(
		`INSERT INTO app_settings (key, value) VALUES ('max_workers_live', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		string(payload),
	)
	return err
}

// GetJobStatus returns the status of a job by ID, and whether it exists.
func (d *DB) GetJobStatus(jobID string) (JobStatus, bool, error) {
	var st string
	err := d.reader().QueryRow(`SELECT status FROM jobs WHERE id = ?`, jobID).Scan(&st)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return JobStatus(st), true, nil
}

// GetJobStatusCounts returns total counts per UI tab (queue, active, success, failures) for live or test mode.
func scanJobs(rows *sql.Rows) ([]Job, error) {
	var out []Job
	for rows.Next() {
		var j Job
		var isTestInt int
		var workerType, status string
		var exitCode sql.NullInt64
		var outSize sql.NullInt64
		var startedAt, finishedAt sql.NullTime

		if err := rows.Scan(
			&j.ID, &j.FileID, &j.LibraryID, &isTestInt, &j.NodeID, &workerType, &j.ProfileVersion,
			&j.TaskDiffJSON, &j.FFmpegCommand, &status, &exitCode, &j.ErrorSummary,
			&j.OriginalSizeBytes, &outSize, &j.VerificationJSON, &j.LogPath, &j.LogSizeBytes,
			&j.QueuedAt, &startedAt, &finishedAt, &j.DurationMS, &j.Priority,
		); err != nil {
			return nil, err
		}
		j.IsTest = isTestInt != 0
		j.WorkerType = WorkerType(workerType)
		j.Status = JobStatus(status)
		if exitCode.Valid {
			v := int(exitCode.Int64)
			j.ExitCode = &v
		}
		if outSize.Valid {
			v := outSize.Int64
			j.OutputSizeBytes = &v
		}
		if startedAt.Valid {
			t := startedAt.Time
			j.StartedAt = &t
		}
		if finishedAt.Valid {
			t := finishedAt.Time
			j.FinishedAt = &t
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SchedulerTelemetryRow represents one 30-second node telemetry snapshot for offline model training.
type SchedulerTelemetryRow struct {
	TS              time.Time
	NodeID          string
	ActiveGPU       int
	ActiveCPU       int
	ActiveIO        int
	AggWorkS        float64
	CPUPct          float64
	GPUPct          float64
	EncPct          float64
	IOWaitPct       float64
	DeliveryPending int
}

// InsertSchedulerTelemetry records a 30-second node telemetry snapshot.
func (d *DB) InsertSchedulerTelemetry(row SchedulerTelemetryRow) error {
	if d == nil || d.sql == nil {
		return nil
	}
	_, err := d.sql.Exec(
		`INSERT INTO scheduler_telemetry (ts, node_id, active_gpu, active_cpu, active_io, agg_work_s, cpu_pct, gpu_pct, enc_pct, io_wait_pct, delivery_pending)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.TS.UTC(), row.NodeID, row.ActiveGPU, row.ActiveCPU, row.ActiveIO, row.AggWorkS,
		row.CPUPct, row.GPUPct, row.EncPct, row.IOWaitPct, row.DeliveryPending,
	)
	return err
}

// PruneSchedulerTelemetry deletes telemetry snapshots older than cutoff.
func (d *DB) PruneSchedulerTelemetry(cutoff time.Time) error {
	if d == nil || d.sql == nil {
		return nil
	}
	_, err := d.sql.Exec(`DELETE FROM scheduler_telemetry WHERE ts < ?`, cutoff.UTC())
	return err
}
