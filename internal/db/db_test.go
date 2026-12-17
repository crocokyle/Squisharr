package db

import (
	"fmt"
	"os"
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

func TestThroughputStatsDecreasesWhenFileGrows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{"/media"}, prof.ID, true, false)
	mf1 := &MediaFile{LibraryID: lib.ID, Path: "/media/shrunk.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusSuccess}
	mf2 := &MediaFile{LibraryID: lib.ID, Path: "/media/grew.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusSuccess}
	_ = store.UpsertMediaFile(mf1)
	_ = store.UpsertMediaFile(mf2)

	now := time.Now().UTC()
	outShrunk := int64(700) // saved +300
	outGrew := int64(1500)  // grew by 500 -> -500

	_ = store.CreateJob(&Job{
		ID: "j-shrunk", FileID: mf1.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 1, Status: JobStatusSuccess, OriginalSizeBytes: 1000,
		OutputSizeBytes: &outShrunk, QueuedAt: now, FinishedAt: &now,
	})
	_ = store.CreateJob(&Job{
		ID: "j-grew", FileID: mf2.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 1, Status: JobStatusSuccess, OriginalSizeBytes: 1000,
		OutputSizeBytes: &outGrew, QueuedAt: now, FinishedAt: &now,
	})

	pts, err := store.GetThroughputStats("daily", false)
	if err != nil {
		t.Fatalf("GetThroughputStats: %v", err)
	}
	if len(pts) != 1 {
		t.Fatalf("expected 1 daily bucket, got %d", len(pts))
	}
	// Net saved = (1000 - 700) + (1000 - 1500) = -200 bytes.
	if pts[0].SavedBytes != -200 {
		t.Fatalf("expected net SavedBytes = -200 when a file grows, got %d", pts[0].SavedBytes)
	}
	if pts[0].SavedGB >= 0 {
		t.Fatalf("expected negative SavedGB, got %v", pts[0].SavedGB)
	}

	minPts, err := store.GetThroughputStats("minute", false)
	if err != nil {
		t.Fatalf("GetThroughputStats(minute): %v", err)
	}
	if len(minPts) != 1 || len(minPts[0].Bucket) != len("2006-01-02 15:04") {
		t.Fatalf("expected minute bucket format YYYY-MM-DD HH:MM, got %+v", minPts)
	}

	// Shifting by -480 minutes (UTC-8) should produce the timestamp shifted by 8 hours.
	shiftedPts, err := store.GetThroughputStats("minute", false, -480)
	if err != nil {
		t.Fatalf("GetThroughputStats(minute, -480): %v", err)
	}
	wantShifted := now.Add(-480 * time.Minute).Format("2006-01-02 15:04")
	if len(shiftedPts) != 1 || shiftedPts[0].Bucket != wantShifted {
		t.Fatalf("expected shifted bucket %q, got %+v", wantShifted, shiftedPts)
	}
}

func TestMarkJobStartedWithWorker(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{"/media"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/clip.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusPending}
	_ = store.UpsertMediaFile(mf)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{
		ID: "j-backfill", FileID: mf.ID, LibraryID: lib.ID, IsTest: true, WorkerType: WorkerGPU,
		ProfileVersion: 1, Status: JobStatusQueued, OriginalSizeBytes: 1000, QueuedAt: now,
	})
	if err := store.MarkJobStartedWithWorker("j-backfill", now, WorkerCPU); err != nil {
		t.Fatalf("MarkJobStartedWithWorker: %v", err)
	}
	running, err := store.ListEnrichedJobsByStatus(JobStatusRunning, true, 10)
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatus: %v", err)
	}
	if len(running) != 1 || running[0].WorkerType != WorkerCPU {
		t.Fatalf("expected running job with WorkerType=cpu, got %+v", running)
	}
}

func TestWorkerSettingsPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Defaults before saving should be 1, 1, 1.
	g, c, i, err := store.GetWorkerSettings(false)
	if err != nil || g != 1 || c != 1 || i != 1 {
		t.Fatalf("expected default (1,1,1), got (%d,%d,%d) err=%v", g, c, i, err)
	}

	if err := store.SaveWorkerSettings(false, 4, 6, 2); err != nil {
		t.Fatalf("SaveWorkerSettings(live): %v", err)
	}
	if err := store.SaveWorkerSettings(true, 3, 5, 4); err != nil {
		t.Fatalf("SaveWorkerSettings(test): %v", err)
	}

	g, c, i, _ = store.GetWorkerSettings(false)
	if g != 4 || c != 6 || i != 2 {
		t.Fatalf("expected live (4,6,2), got (%d,%d,%d)", g, c, i)
	}
	tg, tc, ti, _ := store.GetWorkerSettings(true)
	if tg != 3 || tc != 5 || ti != 4 {
		t.Fatalf("expected test (3,5,4), got (%d,%d,%d)", tg, tc, ti)
	}
}

func TestLibraryOutputAndCacheDirsPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, err := store.CreateLibraryWithDirs("Movies", []string{"/media"}, prof.ID, true, false, "/out", "/fast-cache")
	if err != nil {
		t.Fatalf("CreateLibraryWithDirs: %v", err)
	}
	got, err := store.GetLibrary(lib.ID)
	if err != nil {
		t.Fatalf("GetLibrary: %v", err)
	}
	if got.OutputDir != "/out" || got.CacheDir != "/fast-cache" {
		t.Fatalf("expected (/out, /fast-cache), got (%q, %q)", got.OutputDir, got.CacheDir)
	}

	got.OutputDir = ""
	got.CacheDir = "/cache2"
	if err := store.UpdateLibrary(got); err != nil {
		t.Fatalf("UpdateLibrary: %v", err)
	}
	got2, _ := store.GetLibrary(lib.ID)
	if got2.OutputDir != "" || got2.CacheDir != "/cache2" {
		t.Fatalf("expected ('', /cache2), got (%q, %q)", got2.OutputDir, got2.CacheDir)
	}
}

func TestIgnoreJobFileAndIgnoreAllFailed(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{"/media"}, prof.ID, true, false)

	mf1 := &MediaFile{LibraryID: lib.ID, Path: "/media/a.mkv", SizeBytes: 100, MtimeNS: 1, Status: FileStatusFailed}
	mf2 := &MediaFile{LibraryID: lib.ID, Path: "/media/b.mkv", SizeBytes: 200, MtimeNS: 2, Status: FileStatusFailed}
	mf3 := &MediaFile{LibraryID: lib.ID, Path: "/media/c.mkv", SizeBytes: 300, MtimeNS: 3, Status: FileStatusFailed}
	_ = store.UpsertMediaFile(mf1)
	_ = store.UpsertMediaFile(mf2)
	_ = store.UpsertMediaFile(mf3)

	now := time.Now().UTC()
	for _, tc := range []struct {
		id     string
		fileID int64
		isTest bool
	}{
		{"j1", mf1.ID, false},
		{"j2", mf2.ID, false},
		{"j3", mf3.ID, true},
	} {
		_ = store.CreateJob(&Job{
			ID: tc.id, FileID: tc.fileID, LibraryID: lib.ID, IsTest: tc.isTest,
			WorkerType: WorkerCPU, ProfileVersion: 2, Status: JobStatusFailed, QueuedAt: now,
		})
	}

	if err := store.IgnoreJobFile("j1"); err != nil {
		t.Fatalf("IgnoreJobFile: %v", err)
	}
	failedLive, _ := store.ListEnrichedJobsByStatus(JobStatusFailed, false, 10)
	if len(failedLive) != 1 || failedLive[0].ID != "j2" {
		t.Fatalf("expected only j2 remaining in live failures, got %+v", failedLive)
	}

	count, err := store.IgnoreAllFailed(false)
	if err != nil {
		t.Fatalf("IgnoreAllFailed: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 live failed job ignored, got %d", count)
	}
	failedLiveAfter, _ := store.ListEnrichedJobsByStatus(JobStatusFailed, false, 10)
	if len(failedLiveAfter) != 0 {
		t.Fatalf("expected 0 live failures after IgnoreAllFailed, got %+v", failedLiveAfter)
	}
	failedTest, _ := store.ListEnrichedJobsByStatus(JobStatusFailed, true, 10)
	if len(failedTest) != 1 || failedTest[0].ID != "j3" {
		t.Fatalf("expected test failure j3 untouched, got %+v", failedTest)
	}
}

func TestListEnabledQueuedJobsFiltersDisabledLibraries(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "squisharr.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("P", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	libEnabled, err := store.CreateLibrary("EnabledLib", []string{"/media/enabled"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary enabled: %v", err)
	}
	libDisabled, err := store.CreateLibrary("DisabledLib", []string{"/media/disabled"}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary disabled: %v", err)
	}

	mf1 := &MediaFile{LibraryID: libEnabled.ID, Path: "/media/enabled/a.mkv", SizeBytes: 100, MtimeNS: 1, Status: FileStatusQueued}
	mf2 := &MediaFile{LibraryID: libDisabled.ID, Path: "/media/disabled/b.mkv", SizeBytes: 200, MtimeNS: 2, Status: FileStatusQueued}
	mf3 := &MediaFile{LibraryID: libEnabled.ID, Path: "/media/enabled/c.mkv", SizeBytes: 300, MtimeNS: 3, Status: FileStatusQueued}
	_ = store.UpsertMediaFile(mf1)
	_ = store.UpsertMediaFile(mf2)
	_ = store.UpsertMediaFile(mf3)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{ID: "q-enabled", FileID: mf1.ID, LibraryID: libEnabled.ID, IsTest: false, WorkerType: WorkerCPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "q-disabled", FileID: mf2.ID, LibraryID: libDisabled.ID, IsTest: false, WorkerType: WorkerCPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "q-test", FileID: mf3.ID, LibraryID: libEnabled.ID, IsTest: true, WorkerType: WorkerCPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: now})

	got, err := store.ListEnabledQueuedJobs(50)
	if err != nil {
		t.Fatalf("ListEnabledQueuedJobs: %v", err)
	}
	if len(got) != 1 || got[0].ID != "q-enabled" {
		t.Fatalf("expected only q-enabled, got %+v", got)
	}

	// Disable the enabled library; queued job must no longer be returned.
	libEnabled.Enabled = false
	if err := store.UpdateLibrary(libEnabled); err != nil {
		t.Fatalf("UpdateLibrary disable: %v", err)
	}
	gotAfterDisable, err := store.ListEnabledQueuedJobs(50)
	if err != nil {
		t.Fatalf("ListEnabledQueuedJobs after disable: %v", err)
	}
	if len(gotAfterDisable) != 0 {
		t.Fatalf("expected 0 enabled queued jobs after disabling library, got %+v", gotAfterDisable)
	}

	// Re-enable the second library; its queued job becomes eligible.
	libDisabled.Enabled = true
	if err := store.UpdateLibrary(libDisabled); err != nil {
		t.Fatalf("UpdateLibrary enable: %v", err)
	}
	gotAfterEnable, err := store.ListEnabledQueuedJobs(50)
	if err != nil {
		t.Fatalf("ListEnabledQueuedJobs after enable: %v", err)
	}
	if len(gotAfterEnable) != 1 || gotAfterEnable[0].ID != "q-disabled" {
		t.Fatalf("expected only q-disabled after re-enabling, got %+v", gotAfterEnable)
	}

	// Verify UI queue listing, status counts, and queue ETA also exclude disabled libraries in live mode.
	enrichedQ, err := store.ListEnrichedJobsByStatus(JobStatusQueued, false, 50)
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatus: %v", err)
	}
	if len(enrichedQ) != 1 || enrichedQ[0].ID != "q-disabled" {
		t.Fatalf("expected only q-disabled in live queue UI, got %+v", enrichedQ)
	}
	counts, err := store.GetJobStatusCounts(false)
	if err != nil {
		t.Fatalf("GetJobStatusCounts: %v", err)
	}
	if counts["queue"] != 1 {
		t.Fatalf("expected live queue count 1, got %d", counts["queue"])
	}
	buckets, _, err := store.GetQueueETA(false)
	if err != nil {
		t.Fatalf("GetQueueETA: %v", err)
	}
	totalBucketQ := 0
	for _, b := range buckets {
		totalBucketQ += b.QueuedCount
	}
	if totalBucketQ != 1 {
		t.Fatalf("expected 1 queued job across ETA buckets, got %d", totalBucketQ)
	}
}

func TestDeleteMediaFileByPathOrDirAndPruneMissing(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	p, err := store.CreateProfile("HEVC", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{"/media/Movies"}, p.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	mf1 := &MediaFile{LibraryID: lib.ID, Path: "/media/Movies/A/a.mkv", SizeBytes: 100, MtimeNS: 1, Status: FileStatusQueued}
	mf2 := &MediaFile{LibraryID: lib.ID, Path: "/media/Movies/B/b.mkv", SizeBytes: 200, MtimeNS: 2, Status: FileStatusQueued}
	mf3 := &MediaFile{LibraryID: lib.ID, Path: "/media/Movies/C/c.mkv", SizeBytes: 300, MtimeNS: 3, Status: FileStatusQueued}
	for _, mf := range []*MediaFile{mf1, mf2, mf3} {
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatalf("UpsertMediaFile(%s): %v", mf.Path, err)
		}
		if err := store.CreateJob(&Job{ID: "job-" + filepath.Base(mf.Path), FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("CreateJob: %v", err)
		}
	}

	// Deleting directory /media/Movies/A removes mf1 and its queued job.
	removed, err := store.DeleteMediaFileByPathOrDir(lib.ID, "/media/Movies/A")
	if err != nil {
		t.Fatalf("DeleteMediaFileByPathOrDir: %v", err)
	}
	if removed != 1 {
		t.Fatalf("expected 1 queued job removed, got %d", removed)
	}

	// PruneMissingFilesForLibrary keeps only mf3 when mf2 is absent from seen.
	pruned, err := store.PruneMissingFilesForLibrary(lib.ID, map[string]struct{}{mf3.Path: {}})
	if err != nil {
		t.Fatalf("PruneMissingFilesForLibrary: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 queued job pruned, got %d", pruned)
	}

	queued, err := store.ListEnrichedJobsByStatus(JobStatusQueued, false, 10)
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatus: %v", err)
	}
	if len(queued) != 1 || queued[0].FilePath != mf3.Path {
		t.Fatalf("expected only %s remaining in queue, got %+v", mf3.Path, queued)
	}
}

func TestPruneOutOfScopeFilesRejectsSiblingPrefix(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	p, _ := store.CreateProfile("HEVC", `{}`)
	moviesDir := filepath.FromSlash("/media/Libraries/Movies")
	lib, _ := store.CreateLibrary("Movies", []string{moviesDir}, p.ID, true, false)

	inScope := &MediaFile{LibraryID: lib.ID, Path: filepath.Join(moviesDir, "Predator (1987).mkv"), SizeBytes: 100, MtimeNS: 1, Status: FileStatusQueued}
	siblingPrefix := &MediaFile{LibraryID: lib.ID, Path: filepath.FromSlash("/media/Libraries/Movies2/Extra.mkv"), SizeBytes: 200, MtimeNS: 1, Status: FileStatusQueued}
	downloadsDir := &MediaFile{LibraryID: lib.ID, Path: filepath.FromSlash("/media/Downloads/radarr/Movie.mkv"), SizeBytes: 300, MtimeNS: 1, Status: FileStatusQueued}
	for _, mf := range []*MediaFile{inScope, siblingPrefix, downloadsDir} {
		_ = store.UpsertMediaFile(mf)
		_ = store.CreateJob(&Job{ID: "job-" + filepath.Base(mf.Path), FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: time.Now().UTC()})
	}

	if err := store.PruneOutOfScopeFilesForLibrary(lib.ID, lib.Paths); err != nil {
		t.Fatalf("PruneOutOfScopeFilesForLibrary: %v", err)
	}

	queued, err := store.ListEnrichedJobsByStatus(JobStatusQueued, false, 10)
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatus: %v", err)
	}
	if len(queued) != 1 || queued[0].FilePath != inScope.Path {
		t.Fatalf("expected only %q in queue, got %+v", inScope.Path, queued)
	}
}

func TestThroughputStatsIncludesFailuresSeparately(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	p, _ := store.CreateProfile("HEVC", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{"/media/Movies"}, p.ID, true, false)

	mfOK := &MediaFile{LibraryID: lib.ID, Path: "/media/Movies/ok.mkv", SizeBytes: 2000, MtimeNS: 1, Status: FileStatusSuccess}
	mfFail := &MediaFile{LibraryID: lib.ID, Path: "/media/Movies/fail.mkv", SizeBytes: 5000, MtimeNS: 1, Status: FileStatusFailed}
	_ = store.UpsertMediaFile(mfOK)
	_ = store.UpsertMediaFile(mfFail)

	now := time.Now().UTC()
	outOK := int64(1000)
	outFail := int64(6000)
	_ = store.CreateJob(&Job{
		ID: "ok-1", FileID: mfOK.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1,
		Status: JobStatusSuccess, OriginalSizeBytes: 2000, OutputSizeBytes: &outOK,
		QueuedAt: now, FinishedAt: &now,
	})
	_ = store.CreateJob(&Job{
		ID: "fail-1", FileID: mfFail.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1,
		Status: JobStatusFailed, OriginalSizeBytes: 5000, OutputSizeBytes: &outFail,
		ErrorSummary: "rejected by size guardrail", QueuedAt: now, FinishedAt: &now,
	})

	pts, err := store.GetThroughputStats("daily", false)
	if err != nil {
		t.Fatalf("GetThroughputStats: %v", err)
	}
	if len(pts) != 1 {
		t.Fatalf("expected 1 bucket, got %d", len(pts))
	}
	if pts[0].Count != 1 || pts[0].FailedCount != 1 || pts[0].SavedBytes != 1000 {
		t.Fatalf("expected Count=1 FailedCount=1 SavedBytes=1000, got %+v", pts[0])
	}
}

func TestLibraryRoundTripRetention(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	p, _ := store.CreateProfile("HEVC", `{}`)
	created, err := store.CreateLibrary("TV", []string{"/media/libraries/tv"}, p.ID, true, true)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	created.OutputDir = "/media/out"
	created.CacheDir = "/cache/tv"
	created.ThoroughHealthCheck = true
	if err := store.UpdateLibrary(created); err != nil {
		t.Fatalf("UpdateLibrary(init): %v", err)
	}
	got, err := store.GetLibrary(created.ID)
	if err != nil {
		t.Fatalf("GetLibrary: %v", err)
	}
	if len(got.Paths) != 1 || got.Paths[0] != "/media/libraries/tv" || !got.AutoDeleteFailures || !got.ThoroughHealthCheck || got.OutputDir != "/media/out" || got.CacheDir != "/cache/tv" {
		t.Fatalf("unexpected library fields on GetLibrary: %+v", got)
	}
	got.Paths = []string{"/media/libraries/anime"}
	got.ThoroughHealthCheck = false
	if err := store.UpdateLibrary(got); err != nil {
		t.Fatalf("UpdateLibrary: %v", err)
	}
	reloaded, _ := store.GetLibrary(created.ID)
	if len(reloaded.Paths) != 1 || reloaded.Paths[0] != "/media/libraries/anime" || reloaded.ThoroughHealthCheck {
		t.Fatalf("expected updated library fields to persist, got %+v", reloaded)
	}
}

func TestRequeueWhenFileAlreadyActiveMarksFailedSkipped(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)

	mfActive := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep1.mkv", SizeBytes: 100, MtimeNS: 1, Status: FileStatusQueued}
	mfFailed := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep2.mkv", SizeBytes: 200, MtimeNS: 2, Status: FileStatusFailed}
	_ = store.UpsertMediaFile(mfActive)
	_ = store.UpsertMediaFile(mfFailed)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{ID: "ep1-queued", FileID: mfActive.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "ep1-failed", FileID: mfActive.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusFailed, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "ep2-failed-1", FileID: mfFailed.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusFailed, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "ep2-failed-2", FileID: mfFailed.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusFailed, QueuedAt: now})

	// Single RequeueJob on ep1-failed must not hit UNIQUE constraint; it should mark ep1-failed skipped.
	if _, err := store.RequeueJob("ep1-failed", "ep1-unused"); err != nil {
		t.Fatalf("RequeueJob on already-active file: %v", err)
	}
	st, ok, _ := store.GetJobStatus("ep1-failed")
	if !ok || st != JobStatusSkipped {
		t.Fatalf("expected ep1-failed to be skipped, got %s (ok=%v)", st, ok)
	}

	// RequeueAllFailed with two failed jobs for ep2 must create 1 queued job and skip both failed rows.
	seq := 0
	created, err := store.RequeueAllFailed(false, func() string {
		seq++
		return fmt.Sprintf("requeued-%d", seq)
	})
	if err != nil {
		t.Fatalf("RequeueAllFailed: %v", err)
	}
	if len(created) != 1 {
		t.Fatalf("expected 1 new queued job for ep2, got %d (%v)", len(created), created)
	}
	failedList, _ := store.ListJobsByStatus(JobStatusFailed, 10)
	if len(failedList) != 0 {
		t.Fatalf("expected 0 failed jobs remaining, got %d", len(failedList))
	}
}

func TestGetQueueETAWithNodesPerNodeThroughput(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)

	mfDoneLocal := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/done-local.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusSuccess}
	mfDoneRemote := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/done-remote.mkv", SizeBytes: 4000, MtimeNS: 2, Status: FileStatusSuccess}
	mfQueued := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/queued.mkv", SizeBytes: 10000, MtimeNS: 3, Status: FileStatusQueued}
	_ = store.UpsertMediaFile(mfDoneLocal)
	_ = store.UpsertMediaFile(mfDoneRemote)
	_ = store.UpsertMediaFile(mfQueued)

	now := time.Now().UTC()
	// local node GPU: 1000 bytes in 1000ms => 1000 B/s per worker
	_ = store.CreateJob(&Job{
		ID: "done-local", FileID: mfDoneLocal.ID, LibraryID: lib.ID, NodeID: "local",
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusSuccess,
		OriginalSizeBytes: 1000, DurationMS: 1000, QueuedAt: now, FinishedAt: &now,
	})
	// remote node GPU: 4000 bytes in 1000ms => 4000 B/s per worker
	_ = store.CreateJob(&Job{
		ID: "done-remote", FileID: mfDoneRemote.ID, LibraryID: lib.ID, NodeID: "anuhea",
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusSuccess,
		OriginalSizeBytes: 4000, DurationMS: 1000, QueuedAt: now, FinishedAt: &now,
	})
	// 10,000 bytes queued on GPU
	_ = store.CreateJob(&Job{
		ID: "queued-1", FileID: mfQueued.ID, LibraryID: lib.ID,
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued,
		OriginalSizeBytes: 10000, QueuedAt: now,
	})

	// Single 10,000-byte job cannot split across workers; it runs on the fastest slot (anuhea @ 4000 B/s) => 2.5s.
	buckets, etaSec, err := store.GetQueueETAWithNodes(false, []NodeWorkerCapacity{
		{NodeID: "local", GPU: 2, CPU: 1, IO: 1},
		{NodeID: "anuhea", GPU: 2, CPU: 0, IO: 1},
	})
	if err != nil {
		t.Fatalf("GetQueueETAWithNodes: %v", err)
	}
	if etaSec < 2.49 || etaSec > 2.51 {
		t.Fatalf("expected 2.5s ETA on fastest node slot (10000 / 4000), got %.4fs (buckets=%+v)", etaSec, buckets)
	}
}

func TestGetQueueETAWithNodesDurationAndRunning(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)

	// 120s video transcoded in 30s on anuhea => 4.0x realtime speed.
	mfDone := &MediaFile{
		LibraryID: lib.ID, Path: "/media/tv/done.mkv", SizeBytes: 5000, MtimeNS: 1, Status: FileStatusSuccess,
		FFprobeJSON: `{"format":{"duration":"120.0"}}`,
	}
	// Currently running job with 15s remaining.
	mfRun := &MediaFile{
		LibraryID: lib.ID, Path: "/media/tv/run.mkv", SizeBytes: 5000, MtimeNS: 2, Status: FileStatusRunning,
	}
	// Queued 240s video_transcode job => takes 240 / 4.0 = 60s on anuhea.
	mfQueued := &MediaFile{
		LibraryID: lib.ID, Path: "/media/tv/queued.mkv", SizeBytes: 1000, MtimeNS: 3, Status: FileStatusQueued,
		FFprobeJSON: `{"format":{"duration":"240.0"}}`,
	}
	_ = store.UpsertMediaFile(mfDone)
	_ = store.UpsertMediaFile(mfRun)
	_ = store.UpsertMediaFile(mfQueued)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{
		ID: "done-vid", FileID: mfDone.ID, LibraryID: lib.ID, NodeID: "anuhea",
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusSuccess,
		TaskDiffJSON: `{"tasks":[{"type":"video_transcode"}]}`,
		OriginalSizeBytes: 5000, DurationMS: 30000, QueuedAt: now, FinishedAt: &now,
	})
	_ = store.CreateJob(&Job{
		ID: "run-vid", FileID: mfRun.ID, LibraryID: lib.ID, NodeID: "anuhea",
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusRunning,
		TaskDiffJSON: `{"tasks":[{"type":"video_transcode"}]}`,
		OriginalSizeBytes: 5000, QueuedAt: now,
	})
	_ = store.CreateJob(&Job{
		ID: "q-vid", FileID: mfQueued.ID, LibraryID: lib.ID,
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued,
		TaskDiffJSON: `{"tasks":[{"type":"video_transcode"}]}`,
		OriginalSizeBytes: 1000, QueuedAt: now,
	})

	// local is paused so only anuhea (1 GPU worker, running job has 15s left) drains queue: 15s + 60s = 75s.
	_, etaSec, err := store.GetQueueETAWithNodesAndRunning(false, []NodeWorkerCapacity{
		{NodeID: "local", GPU: 1, Paused: true},
		{NodeID: "anuhea", GPU: 1, Paused: false},
	}, map[string]float64{"run-vid": 15.0})
	if err != nil {
		t.Fatalf("GetQueueETAWithNodesAndRunning: %v", err)
	}
	if etaSec < 74.9 || etaSec > 75.1 {
		t.Fatalf("expected 75.0s ETA (15s running + 240s/4x = 60s), got %.4fs", etaSec)
	}
}

func TestRemoteNodeAutoWorkersPersistence(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	if err := store.UpsertRemoteNode(RemoteNodeRecord{
		NodeID:        "win-1",
		Hostname:      "Anuhea",
		CPUCores:      16,
		HasNVENC:      true,
		Paused:        false,
		GPUWorkers:    3,
		CPUWorkers:    2,
		IOWorkers:     2,
		AutoUpdate:    true,
		AutoWorkers:   true,
		LastHeartbeat: now,
	}); err != nil {
		t.Fatalf("UpsertRemoteNode: %v", err)
	}

	nodes, err := store.ListRemoteNodes()
	if err != nil || len(nodes) != 1 || !nodes[0].AutoWorkers {
		t.Fatalf("expected AutoWorkers=true on initial upsert, got %+v err=%v", nodes, err)
	}

	if err := store.UpdateRemoteNodeAutoWorkers("win-1", false); err != nil {
		t.Fatalf("UpdateRemoteNodeAutoWorkers: %v", err)
	}

	// Re-upserting on reconnect must preserve auto_workers=false.
	if err := store.UpsertRemoteNode(RemoteNodeRecord{
		NodeID:        "win-1",
		Hostname:      "Anuhea",
		CPUCores:      16,
		HasNVENC:      true,
		AutoWorkers:   true,
		LastHeartbeat: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}

	nodes, err = store.ListRemoteNodes()
	if err != nil || len(nodes) != 1 || nodes[0].AutoWorkers {
		t.Fatalf("expected AutoWorkers=false to persist across reconnect, got %+v err=%v", nodes, err)
	}
}

func TestThroughputStatsRetainsRequeuedFailures(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep1.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusFailed}
	_ = store.UpsertMediaFile(mf)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{
		ID: "fail-1", FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 1, Status: JobStatusFailed, OriginalSizeBytes: 1000,
		QueuedAt: now, FinishedAt: &now,
	})

	if _, err := store.RequeueJob("fail-1", "requeued-1"); err != nil {
		t.Fatalf("RequeueJob: %v", err)
	}

	// Failure list should be empty, while throughput stats still count the historical failure.
	failed, _ := store.ListJobsByStatus(JobStatusFailed, 10)
	if len(failed) != 0 {
		t.Fatalf("expected 0 active failures after requeue, got %d", len(failed))
	}
	pts, err := store.GetThroughputStats("minute", false, 0)
	if err != nil {
		t.Fatalf("GetThroughputStats: %v", err)
	}
	if len(pts) != 1 || pts[0].FailedCount != 1 {
		t.Fatalf("expected historical failure to remain in throughput graph (FailedCount=1), got %+v", pts)
	}

	// Successful job in the same bucket should populate WorkUnits > 0.
	outSize := int64(500)
	_ = store.CreateJob(&Job{
		ID: "ok-1", FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 1, TaskDiffJSON: `[{"type":"video_transcode"}]`,
		Status: JobStatusSuccess, OriginalSizeBytes: 1000, OutputSizeBytes: &outSize,
		QueuedAt: now, FinishedAt: &now,
	})
	pts2, err := store.GetThroughputStats("minute", false, 0)
	if err != nil {
		t.Fatalf("GetThroughputStats(2): %v", err)
	}
	if len(pts2) != 1 || pts2[0].Count != 1 || pts2[0].WorkUnits <= 0 {
		t.Fatalf("expected Count=1 and WorkUnits>0 in throughput graph, got %+v", pts2)
	}
}

func TestRequeueAndLocalStartResetRemoteNodeID(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep1.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusFailed}
	_ = store.UpsertMediaFile(mf)

	now := time.Now().UTC()
	_ = store.CreateJob(&Job{
		ID: "remote-fail", FileID: mf.ID, LibraryID: lib.ID, NodeID: "Anuhea",
		WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusFailed, OriginalSizeBytes: 1000,
		QueuedAt: now, FinishedAt: &now,
	})

	if _, err := store.RequeueJob("remote-fail", "requeued-local"); err != nil {
		t.Fatalf("RequeueJob: %v", err)
	}
	if err := store.MarkJobStartedWithWorker("requeued-local", now, WorkerCPU); err != nil {
		t.Fatalf("MarkJobStartedWithWorker: %v", err)
	}
	running, err := store.ListEnrichedJobsByStatus(JobStatusRunning, false, 10)
	if err != nil || len(running) != 1 {
		t.Fatalf("expected 1 running job, got %+v err=%v", running, err)
	}
	if running[0].NodeID != "local" {
		t.Fatalf("expected local-started requeued job to have node_id='local', got %q", running[0].NodeID)
	}
}

func TestPerFileLogRetentionQueries(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media/tv"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep1.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusSuccess}
	_ = store.UpsertMediaFile(mf)

	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 5; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		_ = store.CreateJob(&Job{
			ID: fmt.Sprintf("j-%d", i), FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
			ProfileVersion: 1, Status: JobStatusSuccess, LogPath: fmt.Sprintf("j-%d.log.gz", i),
			LogSizeBytes: 100, QueuedAt: ts, FinishedAt: &ts,
		})
	}

	// Keep 3 most recent (j-5, j-4, j-3) => j-2 and j-1 should be prunable.
	prunable, err := store.ListPrunableLogPathsForFile(mf.ID, 3)
	if err != nil {
		t.Fatalf("ListPrunableLogPathsForFile: %v", err)
	}
	if len(prunable) != 2 || prunable[0] != "j-2.log.gz" || prunable[1] != "j-1.log.gz" {
		t.Fatalf("expected [j-2.log.gz j-1.log.gz], got %v", prunable)
	}

	allPrunable, err := store.ListAllPrunableLogPaths(3)
	if err != nil || len(allPrunable) != 2 {
		t.Fatalf("ListAllPrunableLogPaths expected 2, got %v err=%v", allPrunable, err)
	}

	cnt, bytes, err := store.GetLogStorageStats()
	if err != nil || cnt != 5 || bytes != 500 {
		t.Fatalf("expected 5 logs / 500 bytes, got cnt=%d bytes=%d err=%v", cnt, bytes, err)
	}
}

func TestBumpJobsPrioritySearchAndCompleteEntries(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{"/media/movies"}, prof.ID, true, false)

	now := time.Now().UTC()
	mf1 := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/Alpha.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusQueued}
	mf2 := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/Predator (1987).mkv", SizeBytes: 5000, MtimeNS: 2, Status: FileStatusQueued}
	mf3 := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/Alien.mkv", SizeBytes: 3000, MtimeNS: 3, Status: FileStatusQueued}
	mfDoneJob := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/DoneByJob.mkv", SizeBytes: 2000, MtimeNS: 4, Status: FileStatusSuccess}
	mfCompliant := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/AlreadyCompliant.mkv", SizeBytes: 2500, MtimeNS: 5, Status: FileStatusCompliant}
	for _, mf := range []*MediaFile{mf1, mf2, mf3, mfDoneJob, mfCompliant} {
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatalf("UpsertMediaFile: %v", err)
		}
	}

	_ = store.CreateJob(&Job{ID: "q1", FileID: mf1.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, OriginalSizeBytes: 1000, QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "q2", FileID: mf2.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, OriginalSizeBytes: 5000, QueuedAt: now.Add(time.Second)})
	_ = store.CreateJob(&Job{ID: "q3", FileID: mf3.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, OriginalSizeBytes: 3000, QueuedAt: now.Add(2 * time.Second)})
	doneTS := now.Add(3 * time.Second)
	_ = store.CreateJob(&Job{ID: "s1", FileID: mfDoneJob.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusSuccess, OriginalSizeBytes: 2000, QueuedAt: now, FinishedAt: &doneTS})

	// Bump q2 then q1 in order: q2 must be first, q1 second, q3 third.
	if err := store.BumpJobsPriority([]string{"q2", "q1"}); err != nil {
		t.Fatalf("BumpJobsPriority: %v", err)
	}
	queued, err := store.ListEnabledQueuedJobsSorted(10, QueueSortSizeAsc)
	if err != nil || len(queued) != 3 {
		t.Fatalf("ListEnabledQueuedJobsSorted: %v (len=%d)", err, len(queued))
	}
	if queued[0].ID != "q2" || queued[1].ID != "q1" || queued[2].ID != "q3" {
		t.Fatalf("expected [q2 q1 q3] after bump, got [%s %s %s]", queued[0].ID, queued[1].ID, queued[2].ID)
	}

	// Reset q2 priority -> q1 becomes first.
	if err := store.ResetJobsPriority([]string{"q2"}); err != nil {
		t.Fatalf("ResetJobsPriority: %v", err)
	}
	enrichedQ, err := store.ListEnrichedJobsByStatusFiltered(JobStatusQueued, false, 10, "predator")
	if err != nil || len(enrichedQ) != 1 || enrichedQ[0].ID != "q2" {
		t.Fatalf("expected search 'predator' to return q2, got %+v err=%v", enrichedQ, err)
	}

	// Complete entries include both s1 and AlreadyCompliant (without duplicating DoneByJob).
	completeAll, err := store.ListCompleteEntries(false, 20, "")
	if err != nil || len(completeAll) != 2 {
		t.Fatalf("expected 2 complete entries (s1 + AlreadyCompliant), got %d err=%v", len(completeAll), err)
	}
	completeFiltered, err := store.ListCompleteEntries(false, 20, "compliant")
	if err != nil || len(completeFiltered) != 1 || completeFiltered[0].FileID != mfCompliant.ID {
		t.Fatalf("expected search 'compliant' to return AlreadyCompliant, got %+v err=%v", completeFiltered, err)
	}

	counts, err := store.GetJobStatusCounts(false)
	if err != nil {
		t.Fatalf("GetJobStatusCounts: %v", err)
	}
	if counts["success"] != 1 || counts["complete"] != 2 {
		t.Fatalf("expected success=1 complete=2, got %+v", counts)
	}
}

func TestSuccessAndCompleteDeduplicateByFileLatestRun(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{"/media"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/Inception.mkv", SizeBytes: 1200, MtimeNS: 1, Status: FileStatusSuccess}
	_ = store.UpsertMediaFile(mf)

	tOld := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	outOld := int64(1500)
	outNew := int64(1200)

	_ = store.CreateJob(&Job{
		ID: "run-old", FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 1, Status: JobStatusSuccess, OriginalSizeBytes: 2000, OutputSizeBytes: &outOld,
		QueuedAt: tOld, FinishedAt: &tOld,
	})
	_ = store.CreateJob(&Job{
		ID: "run-new", FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
		ProfileVersion: 2, Status: JobStatusSuccess, OriginalSizeBytes: 1500, OutputSizeBytes: &outNew,
		QueuedAt: tNew, FinishedAt: &tNew,
	})

	successRows, err := store.ListEnrichedJobsByStatusFiltered(JobStatusSuccess, false, 50, "")
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatusFiltered: %v", err)
	}
	if len(successRows) != 1 || successRows[0].ID != "run-new" || successRows[0].ProfileVersion != 2 {
		t.Fatalf("expected 1 deduplicated success row for latest run-new, got %+v", successRows)
	}

	completeRows, err := store.ListCompleteEntries(false, 50, "")
	if err != nil {
		t.Fatalf("ListCompleteEntries: %v", err)
	}
	if len(completeRows) != 1 || completeRows[0].ID != "run-new" {
		t.Fatalf("expected 1 deduplicated complete row for latest run-new, got %+v", completeRows)
	}

	counts, err := store.GetJobStatusCounts(false)
	if err != nil {
		t.Fatalf("GetJobStatusCounts: %v", err)
	}
	if counts["success"] != 1 || counts["complete"] != 1 {
		t.Fatalf("expected deduplicated counts success=1 complete=1, got %+v", counts)
	}
}

func TestGetThroughputStats10MinuteBuckets(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{"/media"}, prof.ID, true, false)
	mf := &MediaFile{LibraryID: lib.ID, Path: "/media/a.mkv", SizeBytes: 1000, MtimeNS: 1, Status: FileStatusSuccess}
	_ = store.UpsertMediaFile(mf)

	t1 := time.Date(2026, 12, 4, 20, 12, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 4, 20, 19, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 4, 20, 21, 0, 0, time.UTC)
	for i, ts := range []time.Time{t1, t2, t3} {
		_ = store.CreateJob(&Job{
			ID: fmt.Sprintf("j10-%d", i), FileID: mf.ID, LibraryID: lib.ID, WorkerType: WorkerGPU,
			ProfileVersion: 1, Status: JobStatusSuccess, OriginalSizeBytes: 1000, QueuedAt: ts, FinishedAt: &ts,
		})
	}

	pts, err := store.GetThroughputStats("10m", false, 0)
	if err != nil {
		t.Fatalf("GetThroughputStats(10m): %v", err)
	}
	if len(pts) != 2 || pts[0].Bucket != "2026-12-04 20:10" || pts[0].Count != 2 || pts[1].Bucket != "2026-12-04 20:20" || pts[1].Count != 1 {
		t.Fatalf("unexpected 10m buckets: %+v", pts)
	}
}

func TestNodeSchedulePersistence(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Local node schedule round-trip
	sched := NormalizeNodeSchedule(NodeSchedule{Enabled: true})
	sched.Days[1][14] = NodeScheduleSlot{Mode: ScheduleOff}
	sched.Days[2][20] = NodeScheduleSlot{Mode: ScheduleCustom, GPU: 1, CPU: 2, IO: 3}
	if err := store.SetNodeSchedule("local", sched); err != nil {
		t.Fatalf("SetNodeSchedule(local): %v", err)
	}
	gotLocal, err := store.GetNodeSchedule("local")
	if err != nil {
		t.Fatalf("GetNodeSchedule(local): %v", err)
	}
	if !gotLocal.Enabled || gotLocal.Days[1][14].Mode != ScheduleOff || gotLocal.Days[2][20].Mode != ScheduleCustom || gotLocal.Days[2][20].GPU != 1 {
		t.Fatalf("unexpected local schedule: %+v", gotLocal)
	}

	// Remote node schedule round-trip
	if err := store.UpsertRemoteNode(RemoteNodeRecord{NodeID: "win-1", Hostname: "WIN-1", CPUCores: 8}); err != nil {
		t.Fatalf("UpsertRemoteNode: %v", err)
	}
	if err := store.SetNodeSchedule("win-1", sched); err != nil {
		t.Fatalf("SetNodeSchedule(win-1): %v", err)
	}
	gotRemote, err := store.GetNodeSchedule("win-1")
	if err != nil {
		t.Fatalf("GetNodeSchedule(win-1): %v", err)
	}
	if !gotRemote.Enabled || gotRemote.Days[1][14].Mode != ScheduleOff || gotRemote.Days[2][20].CPU != 2 {
		t.Fatalf("unexpected remote schedule: %+v", gotRemote)
	}
}

func TestMarkLocalRunningJobsInterruptedPreservesRemote(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	prof, err := store.CreateProfile("Movies HEVC", `{"container":"mkv"}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{"/media/movies"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	mfLocal := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/local.mkv", SizeBytes: 100, MtimeNS: 1, Status: FileStatusRunning}
	mfRemote := &MediaFile{LibraryID: lib.ID, Path: "/media/movies/remote.mkv", SizeBytes: 200, MtimeNS: 2, Status: FileStatusRunning}
	for _, mf := range []*MediaFile{mfLocal, mfRemote} {
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatalf("UpsertMediaFile: %v", err)
		}
	}
	now := time.Now().UTC()
	_ = store.CreateJob(&Job{ID: "j-local", FileID: mfLocal.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusRunning, NodeID: "local", QueuedAt: now})
	_ = store.CreateJob(&Job{ID: "j-remote", FileID: mfRemote.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusRunning, NodeID: "kyles-pc", QueuedAt: now})

	affected, err := store.MarkLocalRunningJobsInterrupted()
	if err != nil {
		t.Fatalf("MarkLocalRunningJobsInterrupted: %v", err)
	}
	if affected != 1 {
		t.Fatalf("expected 1 affected local job, got %d", affected)
	}
	stLocal, ok1, _ := store.GetJobStatus("j-local")
	stRemote, ok2, _ := store.GetJobStatus("j-remote")
	if !ok1 || stLocal != JobStatusFailed {
		t.Fatalf("expected j-local failed, got %q (ok=%v)", stLocal, ok1)
	}
	if !ok2 || stRemote != JobStatusRunning {
		t.Fatalf("expected j-remote still running, got %q (ok=%v)", stRemote, ok2)
	}
}

func TestReconcileOrphanedQueuedFiles(t *testing.T) {
	mediaDir := t.TempDir()
	store, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{mediaDir}, prof.ID, true, false)

	existingPath := filepath.Join(mediaDir, "exists.mkv")
	if err := os.WriteFile(existingPath, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	livePath := filepath.Join(mediaDir, "live.mkv")
	if err := os.WriteFile(livePath, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingPath := filepath.Join(mediaDir, "missing.m2ts")

	mfExist := &MediaFile{LibraryID: lib.ID, Path: existingPath, SizeBytes: 2, MtimeNS: 1, Status: FileStatusQueued}
	mfLive := &MediaFile{LibraryID: lib.ID, Path: livePath, SizeBytes: 2, MtimeNS: 1, Status: FileStatusQueued}
	mfMissing := &MediaFile{LibraryID: lib.ID, Path: missingPath, SizeBytes: 2, MtimeNS: 1, Status: FileStatusQueued}
	for _, mf := range []*MediaFile{mfExist, mfLive, mfMissing} {
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.CreateJob(&Job{ID: "j-live", FileID: mfLive.ID, LibraryID: lib.ID, WorkerType: WorkerGPU, ProfileVersion: 1, Status: JobStatusQueued, QueuedAt: time.Now().UTC()})

	pruned, reset, err := store.ReconcileOrphanedQueuedFiles(lib.ID)
	if err != nil {
		t.Fatalf("ReconcileOrphanedQueuedFiles: %v", err)
	}
	if pruned != 1 || reset != 1 {
		t.Fatalf("expected pruned=1 reset=1, got pruned=%d reset=%d", pruned, reset)
	}

	gotExist, err := store.GetMediaFile(mfExist.ID)
	if err != nil || gotExist.Status != FileStatusPending {
		t.Fatalf("expected existing orphan reset to pending, got %+v (err=%v)", gotExist, err)
	}
	gotLive, err := store.GetMediaFile(mfLive.ID)
	if err != nil || gotLive.Status != FileStatusQueued {
		t.Fatalf("expected live queued file untouched, got %+v (err=%v)", gotLive, err)
	}
	if _, err := store.GetMediaFile(mfMissing.ID); err == nil {
		t.Fatalf("expected missing orphan without jobs to be deleted")
	}
}
