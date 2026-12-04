package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// DB wraps a SQLite database connection configured in WAL mode.
type DB struct {
	sql *sql.DB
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
		"PRAGMA busy_timeout=5000;",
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

	d := &DB{sql: conn}
	if err := d.migrate(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return d, nil
}

// Close closes the underlying database connection.
func (d *DB) Close() error {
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
	duration_ms INTEGER NOT NULL DEFAULT 0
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
	auto_update INTEGER NOT NULL DEFAULT 1,
	run_on_startup INTEGER NOT NULL DEFAULT 0,
	run_mode TEXT NOT NULL DEFAULT 'windowed',
	allow_cpu_for_gpu INTEGER NOT NULL DEFAULT 0,
	allow_gpu_for_cpu INTEGER NOT NULL DEFAULT 0,
	last_heartbeat DATETIME NOT NULL
);
`
	if _, err := d.sql.Exec(schema); err != nil {
		return err
	}
	// Idempotent column migration for existing databases.
	_, _ = d.sql.Exec(`ALTER TABLE jobs ADD COLUMN is_test INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN output_dir TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN cache_dir TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE media_files ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN auto_update INTEGER NOT NULL DEFAULT 1;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN run_on_startup INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN run_mode TEXT NOT NULL DEFAULT 'windowed';`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN allow_cpu_for_gpu INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE remote_nodes ADD COLUMN allow_gpu_for_cpu INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`ALTER TABLE libraries ADD COLUMN thorough_health_check INTEGER NOT NULL DEFAULT 0;`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_media_files_content_hash ON media_files(library_id, content_hash);`)
	_, _ = d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_media_files_lib_status ON media_files(library_id, status);`)
	_, _ = d.sql.Exec(`DELETE FROM jobs WHERE status = 'queued' AND is_test = 0 AND rowid NOT IN (SELECT MIN(rowid) FROM jobs WHERE status = 'queued' AND is_test = 0 GROUP BY file_id);`)
	_, _ = d.sql.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_unique_active_file ON jobs(file_id) WHERE is_test = 0 AND status IN ('queued', 'running');`)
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
	for _, id := range toDelete {
		_, _ = d.sql.Exec(`DELETE FROM jobs WHERE file_id = ? AND status = 'queued' AND is_test = 0`, id)
		_, _ = d.sql.Exec(
			`DELETE FROM media_files WHERE id = ? AND NOT EXISTS (SELECT 1 FROM jobs WHERE file_id = ? AND status = 'running' AND is_test = 0)`,
			id, id,
		)
	}
	return nil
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
	var removed int64
	for _, id := range toDelete {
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
	var removed int64
	for _, id := range toDelete {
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
	row := d.sql.QueryRow(
		`SELECT id, library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status,
			ignored_profile_version, ignored_size_bytes, ignored_mtime_ns,
			last_checked_at, created_at, updated_at
		FROM media_files WHERE path = ?`, path,
	)
	return scanMediaFileRow(row)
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
	now := time.Now().UTC()
	if f.Status == "" {
		f.Status = FileStatusPending
	}
	res, err := d.sql.Exec(
		`INSERT INTO media_files (library_id, path, size_bytes, mtime_ns, content_hash, ffprobe_json, status, ignored_profile_version, ignored_size_bytes, ignored_mtime_ns, last_checked_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(path) DO UPDATE SET
		   library_id=excluded.library_id,
		   size_bytes=excluded.size_bytes,
		   mtime_ns=excluded.mtime_ns,
		   content_hash=CASE WHEN excluded.content_hash != '' THEN excluded.content_hash ELSE media_files.content_hash END,
		   ffprobe_json=CASE WHEN excluded.ffprobe_json != '' THEN excluded.ffprobe_json ELSE media_files.ffprobe_json END,
		   status=excluded.status,
		   ignored_profile_version=CASE WHEN excluded.ignored_profile_version > 0 THEN excluded.ignored_profile_version ELSE media_files.ignored_profile_version END,
		   ignored_size_bytes=CASE WHEN excluded.ignored_size_bytes > 0 THEN excluded.ignored_size_bytes ELSE media_files.ignored_size_bytes END,
		   ignored_mtime_ns=CASE WHEN excluded.ignored_mtime_ns > 0 THEN excluded.ignored_mtime_ns ELSE media_files.ignored_mtime_ns END,
		   last_checked_at=excluded.last_checked_at,
		   updated_at=excluded.updated_at`,
		f.LibraryID, f.Path, f.SizeBytes, f.MtimeNS, f.ContentHash, f.FFprobeJSON, string(f.Status), f.IgnoredProfileVersion, f.IgnoredSizeBytes, f.IgnoredMtimeNS, f.LastCheckedAt, now, now,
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
			queued_at, started_at, finished_at, duration_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.FileID, j.LibraryID, boolToInt(j.IsTest), j.NodeID, string(j.WorkerType), j.ProfileVersion,
		j.TaskDiffJSON, j.FFmpegCommand, string(j.Status), j.ExitCode, j.ErrorSummary,
		j.OriginalSizeBytes, j.OutputSizeBytes, j.VerificationJSON, j.LogPath, j.LogSizeBytes,
		j.QueuedAt, j.StartedAt, j.FinishedAt, j.DurationMS,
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

// MarkJobStarted marks a job as 'running' in SQLite so /api/jobs/active displays it immediately.
func (d *DB) MarkJobStarted(jobID string, startedAt time.Time) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, started_at = ? WHERE id = ?`,
		string(JobStatusRunning), startedAt, jobID,
	)
	return err
}

// MarkJobStartedWithWorker marks a job as 'running' and updates its active worker_type (e.g. on overflow backfill).
func (d *DB) MarkJobStartedWithWorker(jobID string, startedAt time.Time, workerType WorkerType) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET status = ?, started_at = ?, worker_type = ? WHERE id = ?`,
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

// UpdateJobCompletion updates a job's execution outcome, verification, and log metadata.
func (d *DB) UpdateJobCompletion(j *Job) error {
	_, err := d.sql.Exec(
		`UPDATE jobs SET
			status = ?, exit_code = ?, error_summary = ?, output_size_bytes = ?,
			verification_json = ?, log_path = ?, log_size_bytes = ?,
			started_at = ?, finished_at = ?, duration_ms = ?
		WHERE id = ?`,
		string(j.Status), j.ExitCode, j.ErrorSummary, j.OutputSizeBytes,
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
			queued_at, started_at, finished_at, duration_ms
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
			queued_at, started_at, finished_at, duration_ms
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
			queued_at, started_at, finished_at, duration_ms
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
			j.queued_at, j.started_at, j.finished_at, j.duration_ms
		FROM jobs j
		JOIN libraries l ON l.id = j.library_id
		WHERE j.status = ? AND j.is_test = 0 AND l.enabled = 1
		ORDER BY j.queued_at DESC, j.rowid DESC LIMIT ?`,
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

// ResetProfileFilesForReevaluation resets previously compliant/succeeded files in libraries
// using profileID back to 'pending' so profile edits are re-evaluated.
func (d *DB) ResetProfileFilesForReevaluation(profileID int64) error {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`UPDATE media_files SET status = ?, updated_at = ?
		 WHERE library_id IN (SELECT id FROM libraries WHERE profile_id = ?)
		   AND status IN (?, ?)`,
		string(FileStatusPending), now, profileID, string(FileStatusCompliant), string(FileStatusSuccess),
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
	ETASec          float64 `json:"eta_sec"`
	Stage           string  `json:"stage,omitempty"`
	Bottleneck      string  `json:"bottleneck,omitempty"`
	VideoCodec      string  `json:"video_codec,omitempty"`
	Resolution      string  `json:"resolution,omitempty"`
	LibraryName     string  `json:"library_name,omitempty"`
}

// ListEnrichedJobsByStatus returns jobs with file paths for Queue, Active, Success, and Failures UI lists,
// isolated by isTest so Test Mode jobs never mix with production jobs.
func (d *DB) ListEnrichedJobsByStatus(status JobStatus, isTest bool, limit int) ([]EnrichedJob, error) {
	if limit <= 0 {
		limit = 200
	}
	filterClause := `WHERE j.status = ? AND j.is_test = ?`
	if !isTest && status == JobStatusQueued {
		filterClause += ` AND l.enabled = 1`
	}
	rows, err := d.sql.Query(
		`SELECT j.id, j.file_id, j.library_id, j.is_test, j.node_id, j.worker_type, j.profile_version,
			j.task_diff_json, j.ffmpeg_command, j.status, j.exit_code, j.error_summary,
			j.original_size_bytes, j.output_size_bytes, j.verification_json, j.log_path, j.log_size_bytes,
			j.queued_at, j.started_at, j.finished_at, j.duration_ms, m.path, m.ffprobe_json, COALESCE(l.name, '')
		FROM jobs j
		JOIN media_files m ON m.id = j.file_id
		LEFT JOIN libraries l ON l.id = j.library_id
		`+filterClause+`
		ORDER BY COALESCE(j.finished_at, j.queued_at) DESC, j.rowid DESC
		LIMIT ?`,
		string(status), boolToInt(isTest), limit,
	)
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
		var ffprobeJSON string
		if err := rows.Scan(
			&ej.ID, &ej.FileID, &ej.LibraryID, &isTestInt, &ej.NodeID, &workerType, &ej.ProfileVersion,
			&ej.TaskDiffJSON, &ej.FFmpegCommand, &st, &exitCode, &ej.ErrorSummary,
			&ej.OriginalSizeBytes, &outSize, &ej.VerificationJSON, &ej.LogPath, &ej.LogSizeBytes,
			&ej.QueuedAt, &startedAt, &finishedAt, &ej.DurationMS, &ej.FilePath, &ffprobeJSON, &ej.LibraryName,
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
		if ffprobeJSON != "" {
			var probe struct {
				Streams []struct {
					CodecType string `json:"codec_type"`
					CodecName string `json:"codec_name"`
					Width     int    `json:"width"`
					Height    int    `json:"height"`
				} `json:"streams"`
			}
			if json.Unmarshal([]byte(ffprobeJSON), &probe) == nil {
				for _, s := range probe.Streams {
					if s.CodecType == "video" {
						ej.VideoCodec = s.CodecName
						if s.Width > 0 && s.Height > 0 {
							ej.Resolution = fmt.Sprintf("%dx%d", s.Width, s.Height)
						}
						break
					}
				}
			}
		}
		out = append(out, ej)
	}
	return out, rows.Err()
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
		NodeID:            nodeID,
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

// RequeueAllFailed requeues all failed jobs for the given mode (isTest) and returns the new job IDs.
func (d *DB) RequeueAllFailed(isTest bool, newID func() string) ([]string, error) {
	rows, err := d.sql.Query(`SELECT id FROM jobs WHERE status = ? AND is_test = ?`, string(JobStatusFailed), boolToInt(isTest))
	if err != nil {
		return nil, err
	}
	var failedIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			failedIDs = append(failedIDs, id)
		}
	}
	_ = rows.Close()

	var created []string
	for _, fid := range failedIDs {
		nid := newID()
		if _, err := d.RequeueJob(fid, nid); err == nil {
			created = append(created, nid)
		}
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

// ThroughputPoint represents one time bucket on the Dashboard Throughput Graph.
type ThroughputPoint struct {
	Bucket      string  `json:"bucket"`
	Count       int     `json:"count"`
	FailedCount int     `json:"failed_count"`
	SavedBytes  int64   `json:"saved_bytes"`
	SavedGB     float64 `json:"saved_gb"`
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

// GetJobStatus returns the status of a job by ID, and whether it exists.
func (d *DB) GetJobStatus(jobID string) (JobStatus, bool, error) {
	var st string
	err := d.sql.QueryRow(`SELECT status FROM jobs WHERE id = ?`, jobID).Scan(&st)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return JobStatus(st), true, nil
}

// GetJobStatusCounts returns total counts per UI tab (queue, active, success, failures) for live or test mode.
func (d *DB) GetJobStatusCounts(isTest bool) (map[string]int, error) {
	counts := map[string]int{
		"queue":    0,
		"active":   0,
		"success":  0,
		"failures": 0,
	}
	rows, err := d.sql.Query(
		`SELECT j.status, COUNT(*)
		 FROM jobs j
		 LEFT JOIN libraries l ON l.id = j.library_id
		 WHERE j.is_test = ? AND (? = 1 OR j.status != 'queued' OR l.enabled = 1)
		 GROUP BY j.status`,
		boolToInt(isTest), boolToInt(isTest),
	)
	if err != nil {
		return counts, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var cnt int
		if err := rows.Scan(&st, &cnt); err != nil {
			return counts, err
		}
		switch JobStatus(st) {
		case JobStatusQueued:
			counts["queue"] = cnt
		case JobStatusRunning:
			counts["active"] = cnt
		case JobStatusSuccess:
			counts["success"] = cnt
		case JobStatusFailed:
			counts["failures"] = cnt
		}
	}
	return counts, rows.Err()
}

// GetTotalSpaceSaved returns the net total bytes saved across completed jobs for the given mode
// (files that grew after transcoding decrease this value) and the completed job count.
func (d *DB) GetTotalSpaceSaved(isTest bool) (savedBytes int64, completedCount int, err error) {
	err = d.sql.QueryRow(
		`SELECT COALESCE(SUM(original_size_bytes - COALESCE(output_size_bytes, original_size_bytes)), 0),
			COUNT(*)
		 FROM jobs WHERE status = 'success' AND is_test = ?`,
		boolToInt(isTest),
	).Scan(&savedBytes, &completedCount)
	return savedBytes, completedCount, err
}

// GetLibraryProgress returns the number of completed files (compliant, success, ignored)
// and total tracked files across enabled libraries (or completed vs total test jobs in test mode).
func (d *DB) GetLibraryProgress(isTest bool) (completed int64, total int64, err error) {
	if isTest {
		err = d.sql.QueryRow(
			`SELECT COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0),
				COUNT(*)
			 FROM jobs WHERE is_test = 1`,
		).Scan(&completed, &total)
		return completed, total, err
	}
	err = d.sql.QueryRow(
		`SELECT COALESCE(SUM(CASE WHEN m.status IN ('compliant', 'success', 'ignored') THEN 1 ELSE 0 END), 0),
			COUNT(*)
		 FROM media_files m
		 JOIN libraries l ON l.id = m.library_id
		 WHERE l.enabled = 1`,
	).Scan(&completed, &total)
	return completed, total, err
}

// LibraryProgressItem holds per-library completion counts for dashboard progress bars.
type LibraryProgressItem struct {
	LibraryID int64  `json:"library_id"`
	Name      string `json:"name"`
	Completed int64  `json:"completed"`
	Total     int64  `json:"total"`
}

// GetPerLibraryProgress returns completion counts for each enabled library.
func (d *DB) GetPerLibraryProgress() ([]LibraryProgressItem, error) {
	rows, err := d.sql.Query(
		`SELECT l.id, l.name,
			COALESCE(SUM(CASE WHEN m.status IN ('compliant', 'success', 'ignored') THEN 1 ELSE 0 END), 0),
			COUNT(m.id)
		 FROM libraries l
		 LEFT JOIN media_files m ON m.library_id = l.id
		 WHERE l.enabled = 1
		 GROUP BY l.id, l.name
		 ORDER BY l.id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryProgressItem
	for rows.Next() {
		var item LibraryProgressItem
		if err := rows.Scan(&item.LibraryID, &item.Name, &item.Completed, &item.Total); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetThroughputStats aggregates completed transcodes by minute, hour, day, or week for the given mode,
// shifting UTC finished_at timestamps by tzOffsetMinutes into the client's local timezone.
func (d *DB) GetThroughputStats(granularity string, isTest bool, tzOffsetMinutes ...int) ([]ThroughputPoint, error) {
	fmtStr := "%Y-%m-%d"
	switch granularity {
	case "minute":
		fmtStr = "%Y-%m-%d %H:%M"
	case "hourly":
		fmtStr = "%Y-%m-%d %H:00"
	case "weekly":
		fmtStr = "%Y-W%W"
	}
	offset := 0
	if len(tzOffsetMinutes) > 0 {
		offset = tzOffsetMinutes[0]
		if offset < -840 {
			offset = -840
		} else if offset > 840 {
			offset = 840
		}
	}
	offsetExpr := fmt.Sprintf("%+d minutes", offset)
	rows, err := d.sql.Query(
		`SELECT COALESCE(strftime(?, datetime(substr(finished_at, 1, 19), ?)), substr(finished_at, 1, 10)) AS bucket,
			COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS cnt,
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed_cnt,
			COALESCE(SUM(CASE WHEN status = 'success' THEN (original_size_bytes - COALESCE(output_size_bytes, original_size_bytes)) ELSE 0 END), 0) AS saved
		 FROM jobs
		 WHERE status IN ('success', 'failed') AND is_test = ? AND finished_at IS NOT NULL
		 GROUP BY bucket
		 ORDER BY bucket DESC
		 LIMIT 60`, fmtStr, offsetExpr, boolToInt(isTest),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ThroughputPoint
	for rows.Next() {
		var p ThroughputPoint
		if err := rows.Scan(&p.Bucket, &p.Count, &p.FailedCount, &p.SavedBytes); err != nil {
			return nil, err
		}
		p.SavedGB = float64(p.SavedBytes) / (1024 * 1024 * 1024)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse so the most recent 60 buckets are returned in chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// QueueBucketStats holds remaining bytes and rolling average throughput per worker type for ETA calculation.
type QueueBucketStats struct {
	WorkerType      WorkerType `json:"worker_type"`
	QueuedCount     int        `json:"queued_count"`
	QueuedBytes     int64      `json:"queued_bytes"`
	AvgBytesPerSec  float64    `json:"avg_bytes_per_sec"`
	EstimatedSecETA float64    `json:"estimated_sec_eta"`
}

// GetQueueETA computes dynamic per-worker-type backlog ETA from rolling average throughput.
func (d *DB) GetQueueETA(isTest bool) ([]QueueBucketStats, float64, error) {
	buckets := []WorkerType{WorkerGPU, WorkerCPU, WorkerIO}
	out := make([]QueueBucketStats, 0, len(buckets))
	var maxETA float64

	for _, wt := range buckets {
		var qCount int
		var qBytes int64
		_ = d.sql.QueryRow(
			`SELECT COUNT(*), COALESCE(SUM(j.original_size_bytes), 0)
			 FROM jobs j
			 LEFT JOIN libraries l ON l.id = j.library_id
			 WHERE j.status = 'queued' AND j.is_test = ? AND j.worker_type = ? AND (? = 1 OR l.enabled = 1)`,
			boolToInt(isTest), string(wt), boolToInt(isTest),
		).Scan(&qCount, &qBytes)

		var avgBps sql.NullFloat64
		_ = d.sql.QueryRow(
			`SELECT AVG(CAST(original_size_bytes AS REAL) / (CAST(duration_ms AS REAL) / 1000.0))
			 FROM (SELECT original_size_bytes, duration_ms FROM jobs WHERE status = 'success' AND is_test = ? AND worker_type = ? AND duration_ms > 0 ORDER BY finished_at DESC LIMIT 25)`,
			boolToInt(isTest), string(wt),
		).Scan(&avgBps)

		bps := avgBps.Float64
		if bps <= 0 {
			// Sensible fallback baseline before first completed job.
			switch wt {
			case WorkerGPU:
				bps = 25 * 1024 * 1024
			case WorkerCPU:
				bps = 5 * 1024 * 1024
			default:
				bps = 80 * 1024 * 1024
			}
		}

		var eta float64
		if qBytes > 0 {
			eta = float64(qBytes) / bps
		}
		if eta > maxETA {
			maxETA = eta
		}
		out = append(out, QueueBucketStats{
			WorkerType:      wt,
			QueuedCount:     qCount,
			QueuedBytes:     qBytes,
			AvgBytesPerSec:  bps,
			EstimatedSecETA: eta,
		})
	}
	return out, maxETA, nil
}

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
			&j.QueuedAt, &startedAt, &finishedAt, &j.DurationMS,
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

// RemoteNodeRecord represents a persisted remote node and its live worker/pause configuration.
type RemoteNodeRecord struct {
	NodeID        string
	Hostname      string
	CPUCores      int
	HasNVENC      bool
	NVENCCodecs   []string
	CacheDir      string
	Paused        bool
	GPUWorkers    int
	CPUWorkers    int
	IOWorkers     int
	AutoUpdate    bool
	RunOnStartup   bool
	RunMode        string
	AllowCPUForGPU bool
	AllowGPUForCPU bool
	LastHeartbeat  time.Time
}

// SaveNodeToken persists a remote node pairing token in SQLite.
func (d *DB) SaveNodeToken(token string, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`INSERT OR REPLACE INTO node_tokens (token, expires_at, created_at) VALUES (?, ?, ?)`,
		token, expiresAt.UTC(), now,
	)
	return err
}

// ValidateNodeToken returns true if token exists in SQLite and has not expired.
func (d *DB) ValidateNodeToken(token string) bool {
	if token == "" {
		return false
	}
	var expiresAt time.Time
	err := d.sql.QueryRow(`SELECT expires_at FROM node_tokens WHERE token = ?`, token).Scan(&expiresAt)
	if err != nil {
		return false
	}
	if time.Now().UTC().After(expiresAt) {
		_, _ = d.sql.Exec(`DELETE FROM node_tokens WHERE token = ?`, token)
		return false
	}
	return true
}

// UpsertRemoteNode inserts or updates a remote node's hardware metadata while preserving existing settings on reconnect.
func (d *DB) UpsertRemoteNode(n RemoteNodeRecord) error {
	codecsJSON, _ := json.Marshal(n.NVENCCodecs)
	runMode := n.RunMode
	if runMode != "tray" {
		runMode = "windowed"
	}
	_, err := d.sql.Exec(
		`INSERT INTO remote_nodes (node_id, hostname, cpu_cores, has_nvenc, nvenc_codecs_json, cache_dir, paused, gpu_workers, cpu_workers, io_workers, auto_update, run_on_startup, run_mode, allow_cpu_for_gpu, allow_gpu_for_cpu, last_heartbeat)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(node_id) DO UPDATE SET
		   hostname=CASE WHEN remote_nodes.hostname != '' THEN remote_nodes.hostname ELSE excluded.hostname END,
		   cpu_cores=excluded.cpu_cores,
		   has_nvenc=excluded.has_nvenc,
		   nvenc_codecs_json=excluded.nvenc_codecs_json,
		   cache_dir=CASE WHEN remote_nodes.cache_dir != '' THEN remote_nodes.cache_dir ELSE excluded.cache_dir END,
		   last_heartbeat=excluded.last_heartbeat`,
		n.NodeID, n.Hostname, n.CPUCores, boolToInt(n.HasNVENC), string(codecsJSON),
		n.CacheDir, boolToInt(n.Paused), n.GPUWorkers, n.CPUWorkers, n.IOWorkers, boolToInt(n.AutoUpdate), boolToInt(n.RunOnStartup), runMode, boolToInt(n.AllowCPUForGPU), boolToInt(n.AllowGPUForCPU), n.LastHeartbeat.UTC(),
	)
	return err
}

// UpdateRemoteNodeOverflow persists a remote node's CPU/GPU worker overflow preferences.
func (d *DB) UpdateRemoteNodeOverflow(nodeID string, allowCPUForGPU, allowGPUForCPU bool) error {
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET allow_cpu_for_gpu = ?, allow_gpu_for_cpu = ? WHERE node_id = ?`,
		boolToInt(allowCPUForGPU), boolToInt(allowGPUForCPU), nodeID,
	)
	return err
}

// UpdateRemoteNodeAutoUpdate persists a remote node's automatic update preference.
func (d *DB) UpdateRemoteNodeAutoUpdate(nodeID string, autoUpdate bool) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET auto_update = ? WHERE node_id = ?`, boolToInt(autoUpdate), nodeID)
	return err
}

// UpdateRemoteNodeLaunchSettings persists a remote node's startup and tray/windowed preferences.
func (d *DB) UpdateRemoteNodeLaunchSettings(nodeID string, runOnStartup bool, runMode string) error {
	if runMode != "tray" {
		runMode = "windowed"
	}
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET run_on_startup = ?, run_mode = ? WHERE node_id = ?`,
		boolToInt(runOnStartup), runMode, nodeID,
	)
	return err
}

// UpdateRemoteNodeSettings persists a remote node's paused state, worker counts, and cache directory.
func (d *DB) UpdateRemoteNodeSettings(nodeID string, paused bool, gpu, cpu, io int, cacheDir string) error {
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET paused = ?, gpu_workers = ?, cpu_workers = ?, io_workers = ?, cache_dir = ? WHERE node_id = ?`,
		boolToInt(paused), gpu, cpu, io, cacheDir, nodeID,
	)
	return err
}

// UpdateRemoteNodeHostname updates a remote node's display name (hostname).
func (d *DB) UpdateRemoteNodeHostname(nodeID, hostname string) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET hostname = ? WHERE node_id = ?`, hostname, nodeID)
	return err
}

// DeleteRemoteNode removes a persisted remote node record by ID.
func (d *DB) DeleteRemoteNode(nodeID string) error {
	_, err := d.sql.Exec(`DELETE FROM remote_nodes WHERE node_id = ?`, nodeID)
	return err
}

// GetAppSetting reads a string setting from app_settings, returning "" if unset.
func (d *DB) GetAppSetting(key string) (string, error) {
	var val string
	err := d.sql.QueryRow(`SELECT value FROM app_settings WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

// SetAppSetting stores a string setting in app_settings.
func (d *DB) SetAppSetting(key, value string) error {
	_, err := d.sql.Exec(
		`INSERT INTO app_settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

// ListRemoteNodes returns all persisted remote nodes.
func (d *DB) ListRemoteNodes() ([]RemoteNodeRecord, error) {
	rows, err := d.sql.Query(
		`SELECT node_id, hostname, cpu_cores, has_nvenc, nvenc_codecs_json, cache_dir, paused, gpu_workers, cpu_workers, io_workers, auto_update, run_on_startup, run_mode, allow_cpu_for_gpu, allow_gpu_for_cpu, last_heartbeat
		 FROM remote_nodes ORDER BY node_id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteNodeRecord
	for rows.Next() {
		var r RemoteNodeRecord
		var hasNV, paused, autoUpd, runStartup, allowCPU, allowGPU int
		var codecsJSON string
		if err := rows.Scan(
			&r.NodeID, &r.Hostname, &r.CPUCores, &hasNV, &codecsJSON, &r.CacheDir,
			&paused, &r.GPUWorkers, &r.CPUWorkers, &r.IOWorkers, &autoUpd, &runStartup, &r.RunMode, &allowCPU, &allowGPU, &r.LastHeartbeat,
		); err != nil {
			return nil, err
		}
		r.HasNVENC = hasNV != 0
		r.Paused = paused != 0
		r.AutoUpdate = autoUpd != 0
		r.RunOnStartup = runStartup != 0
		r.AllowCPUForGPU = allowCPU != 0
		r.AllowGPUForCPU = allowGPU != 0
		if r.RunMode != "tray" {
			r.RunMode = "windowed"
		}
		_ = json.Unmarshal([]byte(codecsJSON), &r.NVENCCodecs)
		out = append(out, r)
	}
	return out, rows.Err()
}
