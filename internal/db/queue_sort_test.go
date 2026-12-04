package db

import (
	"path/filepath"
	"testing"
	"time"
)

func TestListEnabledQueuedJobsSorted(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("HEVC", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{"/media"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	now := time.Now().UTC()
	t1 := now.Add(-2 * time.Hour)
	t2 := now.Add(-1 * time.Hour)

	mfA := &MediaFile{
		LibraryID:     lib.ID,
		Path:          "/media/zeta.mkv",
		SizeBytes:     5000,
		MtimeNS:       200,
		LastCheckedAt: &t2,
		FFprobeJSON:   `{"format":{"bit_rate":"8000000","duration":"120.0"},"streams":[{"codec_type":"video","codec_name":"h264","width":3840,"height":2160},{"codec_type":"audio","codec_name":"dts"}]}`,
		Status:        FileStatusQueued,
	}
	mfB := &MediaFile{
		LibraryID:     lib.ID,
		Path:          "/media/alpha.mp4",
		SizeBytes:     1000,
		MtimeNS:       100,
		LastCheckedAt: &t1,
		FFprobeJSON:   `{"format":{"bit_rate":"2000000","duration":"60.0"},"streams":[{"codec_type":"video","codec_name":"av1","width":1280,"height":720},{"codec_type":"audio","codec_name":"aac"}]}`,
		Status:        FileStatusQueued,
	}
	if err := store.UpsertMediaFile(mfA); err != nil {
		t.Fatalf("UpsertMediaFile A: %v", err)
	}
	if err := store.UpsertMediaFile(mfB); err != nil {
		t.Fatalf("UpsertMediaFile B: %v", err)
	}

	if err := store.CreateJob(&Job{ID: "job-a", FileID: mfA.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, Status: JobStatusQueued, OriginalSizeBytes: 5000, QueuedAt: now}); err != nil {
		t.Fatalf("CreateJob A: %v", err)
	}
	if err := store.CreateJob(&Job{ID: "job-b", FileID: mfB.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, Status: JobStatusQueued, OriginalSizeBytes: 1000, QueuedAt: now}); err != nil {
		t.Fatalf("CreateJob B: %v", err)
	}

	cases := []struct {
		sortKey string
		firstID string
	}{
		{QueueSortSizeAsc, "job-b"},
		{QueueSortSizeDesc, "job-a"},
		{QueueSortFilenameAsc, "job-b"},
		{QueueSortFilenameDesc, "job-a"},
		{QueueSortContainerAsc, "job-a"},
		{QueueSortContainerDesc, "job-b"},
		{QueueSortVideoCodecAsc, "job-b"},
		{QueueSortAudioCodecAsc, "job-b"},
		{QueueSortBitrateDesc, "job-a"},
		{QueueSortResolutionAsc, "job-b"},
		{QueueSortDurationDesc, "job-a"},
		{QueueSortModifiedAsc, "job-b"},
		{QueueSortScannedDesc, "job-a"},
	}
	for _, tc := range cases {
		jobs, err := store.ListEnabledQueuedJobsSorted(10, tc.sortKey)
		if err != nil {
			t.Fatalf("ListEnabledQueuedJobsSorted(%s): %v", tc.sortKey, err)
		}
		if len(jobs) != 2 || jobs[0].ID != tc.firstID {
			t.Fatalf("sort %s: expected first=%s, got %+v", tc.sortKey, tc.firstID, jobs)
		}
	}
}
