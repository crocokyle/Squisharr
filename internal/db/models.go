package db

import "time"

// FileStatus represents the lifecycle state of a tracked media file.
type FileStatus string

const (
	FileStatusPending   FileStatus = "pending"
	FileStatusQueued    FileStatus = "queued"
	FileStatusRunning   FileStatus = "running"
	FileStatusCompliant FileStatus = "compliant"
	FileStatusSuccess   FileStatus = "success"
	FileStatusFailed    FileStatus = "failed"
	FileStatusIgnored   FileStatus = "ignored"
)

// JobStatus represents the outcome/state of a single job execution attempt.
type JobStatus string

const (
	JobStatusQueued  JobStatus = "queued"
	JobStatusRunning JobStatus = "running"
	JobStatusSuccess JobStatus = "success"
	JobStatusFailed  JobStatus = "failed"
	JobStatusSkipped JobStatus = "skipped"
)

// WorkerType classifies the primary resource a job requires.
type WorkerType string

const (
	WorkerGPU WorkerType = "gpu"
	WorkerCPU WorkerType = "cpu"
	WorkerIO  WorkerType = "io"
)

// TargetProfile stores a declarative target state for a library.
type TargetProfile struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Version    int       `json:"version"`
	ConfigJSON string    `json:"config_json"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Library represents a configured media library with one or more root paths.
type Library struct {
	ID                  int64     `json:"id"`
	Name                string    `json:"name"`
	Paths               []string  `json:"paths"`
	Enabled             bool      `json:"enabled"`
	ProfileID           int64     `json:"profile_id"`
	AutoDeleteFailures  bool      `json:"auto_delete_failures"`
	ThoroughHealthCheck bool      `json:"thorough_health_check"`
	OutputDir           string    `json:"output_dir"`
	CacheDir            string    `json:"cache_dir"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// MediaFile represents a single media file tracked by Squisharr.
type MediaFile struct {
	ID                    int64      `json:"id"`
	LibraryID             int64      `json:"library_id"`
	Path                  string     `json:"path"`
	SizeBytes             int64      `json:"size_bytes"`
	MtimeNS               int64      `json:"mtime_ns"`
	ContentHash           string     `json:"content_hash,omitempty"`
	FFprobeJSON           string     `json:"ffprobe_json,omitempty"`
	Status                FileStatus `json:"status"`
	IgnoredProfileVersion int        `json:"ignored_profile_version"`
	IgnoredSizeBytes      int64      `json:"ignored_size_bytes"`
	IgnoredMtimeNS        int64      `json:"ignored_mtime_ns"`
	LastCheckedAt         *time.Time `json:"last_checked_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// Job represents one entry in a file's chronological Job History list.
type Job struct {
	ID                string     `json:"id"`
	FileID            int64      `json:"file_id"`
	LibraryID         int64      `json:"library_id"`
	IsTest            bool       `json:"is_test"`
	NodeID            string     `json:"node_id"`
	WorkerType        WorkerType `json:"worker_type"`
	ProfileVersion    int        `json:"profile_version"`
	TaskDiffJSON      string     `json:"task_diff_json"`
	FFmpegCommand     string     `json:"ffmpeg_command"`
	Status            JobStatus  `json:"status"`
	ExitCode          *int       `json:"exit_code,omitempty"`
	ErrorSummary      string     `json:"error_summary,omitempty"`
	OriginalSizeBytes int64      `json:"original_size_bytes"`
	OutputSizeBytes   *int64     `json:"output_size_bytes,omitempty"`
	VerificationJSON  string     `json:"verification_json,omitempty"`
	LogPath           string     `json:"log_path,omitempty"`
	LogSizeBytes      int64      `json:"log_size_bytes"`
	HasPreview        bool       `json:"has_preview,omitempty"`
	PreviewTSSec      float64    `json:"preview_ts_sec,omitempty"`
	QueuedAt          time.Time  `json:"queued_at"`
	StartedAt         *time.Time `json:"started_at,omitempty"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
	DurationMS        int64      `json:"duration_ms"`
	Priority          int64      `json:"priority"`
}
