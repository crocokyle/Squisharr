package db

import (
	"path/filepath"
	"testing"
	"time"
)

func TestOpenWALAndJobHistory(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	mode, err := store.JournalMode()
	if err != nil {
		t.Fatalf("JournalMode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("expected WAL journal mode, got %q", mode)
	}

	prof, err := store.CreateProfile("Movies HEVC", `{"container":"mkv"}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{`/media/movies`}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	mf := &MediaFile{
		LibraryID: lib.ID,
		Path:      `/media/movies/example.mkv`,
		SizeBytes: 2_000_000_000,
		MtimeNS:   123456789,
		Status:    FileStatusPending,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	t1 := time.Now().UTC().Add(-2 * time.Minute)
	t2 := time.Now().UTC().Add(-1 * time.Minute)

	j1 := &Job{
		ID:                "job-1",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		WorkerType:        WorkerGPU,
		ProfileVersion:    1,
		FFmpegCommand:     "ffmpeg -i example.mkv out.mkv",
		Status:            JobStatusFailed,
		ErrorSummary:      "nvenc error",
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          t1,
	}
	if err := store.CreateJob(j1); err != nil {
		t.Fatalf("CreateJob 1: %v", err)
	}

	outSize := int64(900_000_000)
	exitZero := 0
	j2 := &Job{
		ID:                "job-2",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		WorkerType:        WorkerGPU,
		ProfileVersion:    1,
		FFmpegCommand:     "ffmpeg -i example.mkv -c:v hevc_nvenc out.mkv",
		Status:            JobStatusSuccess,
		ExitCode:          &exitZero,
		OriginalSizeBytes: mf.SizeBytes,
		OutputSizeBytes:   &outSize,
		LogPath:           "job-2.log.gz",
		LogSizeBytes:      4096,
		QueuedAt:          t2,
		DurationMS:        45000,
	}
	if err := store.CreateJob(j2); err != nil {
		t.Fatalf("CreateJob 2: %v", err)
	}

	history, err := store.ListJobsForFile(mf.ID)
	if err != nil {
		t.Fatalf("ListJobsForFile: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("expected 2 jobs in history, got %d", len(history))
	}
	if history[0].ID != "job-2" || history[1].ID != "job-1" {
		t.Fatalf("expected newest-first order [job-2, job-1], got [%s, %s]", history[0].ID, history[1].ID)
	}

	failed, err := store.ListJobsByStatus(JobStatusFailed, 10)
	if err != nil {
		t.Fatalf("ListJobsByStatus: %v", err)
	}
	if len(failed) != 1 || failed[0].ID != "job-1" {
		t.Fatalf("unexpected failed jobs: %+v", failed)
	}
}
