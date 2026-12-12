package scheduler

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/profile"
)

func TestRecoverOnStartup(t *testing.T) {
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/a.mkv", SizeBytes: 100, MtimeNS: 1, Status: db.FileStatusRunning}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "running-1", FileID: mf.ID, LibraryID: lib.ID,
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusRunning, OriginalSizeBytes: 100,
	})

	orphan := filepath.Join(cfg.CacheDir, "abc.squisharr.tmp.mp4")
	_ = os.WriteFile(orphan, []byte("orphan"), 0o644)

	sched := New(store, nil, cfg, nil, "", "")
	affected, err := sched.RecoverOnStartup()
	if err != nil {
		t.Fatalf("RecoverOnStartup: %v", err)
	}
	if affected != 1 {
		t.Fatalf("expected 1 interrupted job recovered, got %d", affected)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("expected orphaned temp file to be removed")
	}
}

func TestVerifyAndReplaceWithExtensionChange(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH; skipping live VerifyAndReplace test")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH; skipping live VerifyAndReplace test")
	}

	mediaDir := t.TempDir()
	cacheDir := t.TempDir()
	origPath := filepath.Join(mediaDir, "clip.mkv")
	tempOut := filepath.Join(cacheDir, "clip.squisharr.tmp.mp4")

	for _, args := range [][]string{
		{"-y", "-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24", "-c:v", "libx264", origPath},
		{"-y", "-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24", "-c:v", "libx264", "-crf", "32", tempOut},
	} {
		if out, err := exec.Command(ffmpegPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg failed: %v\n%s", err, string(out))
		}
	}

	finalPath, ver, err := VerifyAndReplace(context.Background(), ffprobePath, origPath, tempOut, "mp4", false, 0.98)
	if err != nil {
		t.Fatalf("VerifyAndReplace: %v", err)
	}
	if !ver.Passed {
		t.Fatalf("expected verification to pass: %+v", ver)
	}
	wantFinal := filepath.Join(mediaDir, "clip.mp4")
	if finalPath != wantFinal {
		t.Fatalf("expected finalPath %q, got %q", wantFinal, finalPath)
	}
	if _, err := os.Stat(origPath); !os.IsNotExist(err) {
		t.Fatal("expected old .mkv path to be unlinked after extension change")
	}
	if _, err := os.Stat(finalPath); err != nil {
		t.Fatalf("expected new .mp4 file to exist: %v", err)
	}
}

func TestWorkerOverflowFillInOnlyWhenNativeIdle(t *testing.T) {
	sched := profile.SchedulingSpec{AllowCPUForGPU: true, AllowGPUForCPU: true}

	// While native CPU jobs exist, CPU workers must NOT steal GPU jobs.
	if _, _, ok := PickOverflowSlot(db.WorkerGPU, sched, true, true); ok {
		t.Fatal("expected no CPU overflow while native CPU jobs are queued")
	}
	// Once native CPU jobs are empty, CPU worker fills in for GPU job with forceCPU=true.
	slot, forceCPU, ok := PickOverflowSlot(db.WorkerGPU, sched, false, true)
	if !ok || slot != db.WorkerCPU || !forceCPU {
		t.Fatalf("expected CPU overflow with forceCPU=true, got slot=%s forceCPU=%v ok=%v", slot, forceCPU, ok)
	}
	// While native GPU jobs exist, GPU workers must NOT steal CPU jobs.
	if _, _, ok := PickOverflowSlot(db.WorkerCPU, sched, true, true); ok {
		t.Fatal("expected no GPU overflow while native GPU jobs are queued")
	}
	// Once native GPU jobs are empty, GPU worker fills in for CPU job.
	slot2, forceCPU2, ok2 := PickOverflowSlot(db.WorkerCPU, sched, true, false)
	if !ok2 || slot2 != db.WorkerGPU || forceCPU2 {
		t.Fatalf("expected GPU overflow with forceCPU=false, got slot=%s forceCPU=%v ok=%v", slot2, forceCPU2, ok2)
	}
}

func TestCopyFileToCacheAndDeliver(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "media", "Movies", "clip.mkv")
	staged := filepath.Join(tmp, "cache", "job1.src.mkv")
	_ = os.MkdirAll(filepath.Dir(src), 0o755)
	_ = os.WriteFile(src, []byte("hello-media"), 0o644)

	if err := CopyFile(src, staged); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	got, err := os.ReadFile(staged)
	if err != nil || string(got) != "hello-media" {
		t.Fatalf("unexpected staged contents: %q err=%v", string(got), err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("expected src to remain untouched: %v", err)
	}
}

func TestVerifyAndDeliverToOutputDirPreservesOriginal(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH; skipping live VerifyAndDeliver test")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH; skipping live VerifyAndDeliver test")
	}

	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "media")
	subDir := filepath.Join(libRoot, "Movies")
	outRoot := filepath.Join(tmp, "out")
	cacheDir := filepath.Join(tmp, "cache")
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.MkdirAll(cacheDir, 0o755)

	origPath := filepath.Join(subDir, "clip.mkv")
	tempOut := filepath.Join(cacheDir, "clip.tmp.mp4")
	for _, args := range [][]string{
		{"-y", "-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24", "-c:v", "libx264", origPath},
		{"-y", "-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24", "-c:v", "libx264", "-crf", "32", tempOut},
	} {
		if out, err := exec.Command(ffmpegPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg failed: %v\n%s", err, string(out))
		}
	}

	finalPath, ver, err := VerifyAndDeliver(context.Background(), ffprobePath, origPath, tempOut, "mp4", false, 0.98, outRoot, []string{libRoot})
	if err != nil {
		t.Fatalf("VerifyAndDeliver: %v", err)
	}
	if !ver.Passed {
		t.Fatalf("expected verification to pass: %+v", ver)
	}
	wantFinal := filepath.Join(outRoot, "Movies", "clip.mp4")
	if finalPath != wantFinal {
		t.Fatalf("expected finalPath %q, got %q", wantFinal, finalPath)
	}
	if _, err := os.Stat(origPath); err != nil {
		t.Fatalf("expected original file %q to remain untouched: %v", origPath, err)
	}
	if _, err := os.Stat(finalPath); err != nil {
		t.Fatalf("expected delivered file %q to exist: %v", finalPath, err)
	}
}

func TestSchedulerStartsPausedByDefault(t *testing.T) {
	sched := New(nil, nil, config.Config{}, nil, "", "")
	if !sched.IsPaused() {
		t.Fatalf("expected new scheduler to start paused by default")
	}
}

func TestCopyFileVerifiedChecksum(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "cache", "dst.bin")
	payload := []byte("verified-cache-copy-payload-0123456789")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	hash, _, err := copyFileVerified(src, dst, nil)
	if err != nil {
		t.Fatalf("copyFileVerified: %v", err)
	}
	if hash == "" {
		t.Fatalf("expected non-empty SHA-256 hash")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("copied payload mismatch: got=%q err=%v", string(got), err)
	}
}

func TestDisabledLibrarySkipsEnqueueDispatchAndRemoteClaim(t *testing.T) {
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`
	prof, err := store.CreateProfile("HEVC", profJSON)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("DisabledMovies", []string{t.TempDir()}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	probeJSON := `{"format":{"format_name":"matroska,webm","duration":"10.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/disabled/movie.mkv",
		SizeBytes:   1024,
		MtimeNS:     1,
		FFprobeJSON: probeJSON,
		Status:      db.FileStatusPending,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")

	// 1. EnqueueLibrary must do nothing when library is disabled.
	queued, err := sched.EnqueueLibrary(*lib)
	if err != nil {
		t.Fatalf("EnqueueLibrary disabled: %v", err)
	}
	if queued != 0 {
		t.Fatalf("expected 0 queued jobs for disabled library, got %d", queued)
	}

	// 2. Even if a queued job already exists, ClaimRemoteJob and dispatchJob must skip it while disabled.
	now := time.Now().UTC()
	job := &db.Job{
		ID:                "job-disabled-1",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		NodeID:            "local",
		WorkerType:        db.WorkerGPU,
		ProfileVersion:    prof.Version,
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          now,
	}
	if err := store.CreateJob(job); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	claimResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:   "remote-1",
		HasNVENC: true,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob disabled: %v", err)
	}
	if claimResp.HasJob {
		t.Fatalf("expected ClaimRemoteJob to return HasJob=false for disabled library, got %+v", claimResp)
	}

	sched.dispatchJob(context.Background(), job, false)
	queuedAfterDispatch, err := store.ListJobsByStatus(db.JobStatusQueued, 10)
	if err != nil {
		t.Fatalf("ListJobsByStatus: %v", err)
	}
	if len(queuedAfterDispatch) != 1 || queuedAfterDispatch[0].ID != job.ID {
		t.Fatalf("expected job %s to remain queued when library disabled, got %+v", job.ID, queuedAfterDispatch)
	}

	// 3. Once re-enabled, ClaimRemoteJob claims the job and EnqueueLibrary queues pending files.
	lib.Enabled = true
	if err := store.UpdateLibrary(lib); err != nil {
		t.Fatalf("UpdateLibrary enable: %v", err)
	}
	claimResp2, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:   "remote-1",
		HasNVENC: true,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob enabled: %v", err)
	}
	if !claimResp2.HasJob || claimResp2.JobID != job.ID {
		t.Fatalf("expected ClaimRemoteJob to claim %s once enabled, got %+v", job.ID, claimResp2)
	}

	// Pending file should now enqueue when library is enabled.
	mf2 := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/disabled/movie2.mkv",
		SizeBytes:   2048,
		MtimeNS:     2,
		FFprobeJSON: probeJSON,
		Status:      db.FileStatusPending,
	}
	if err := store.UpsertMediaFile(mf2); err != nil {
		t.Fatalf("UpsertMediaFile mf2: %v", err)
	}
	queuedEnabled, err := sched.EnqueueLibrary(*lib)
	if err != nil {
		t.Fatalf("EnqueueLibrary enabled: %v", err)
	}
	if queuedEnabled != 1 {
		t.Fatalf("expected 1 queued job after enabling library, got %d", queuedEnabled)
	}
}

func TestClaimRemoteJobLookaheadOverflowBackfill(t *testing.T) {
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`
	prof, _ := store.CreateProfile("HEVC", profJSON)
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, true, false)

	probeJSON := `{"format":{"format_name":"matroska,webm","duration":"10.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/movie.mkv",
		SizeBytes:   2048,
		MtimeNS:     1,
		FFprobeJSON: probeJSON,
		Status:      db.FileStatusQueued,
	}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID:                "gpu-job-1",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		NodeID:            "local",
		WorkerType:        db.WorkerGPU,
		ProfileVersion:    prof.Version,
		TaskDiffJSON:      `[{"type":"video_transcode","target_codec":"hevc"}]`,
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(false)

	// Without AllowCPUForGPU on the node and with intelligent queuing off, CPU slot does not steal GPU job.
	noResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "anuhea",
		HasNVENC:       true,
		AllowCPUForGPU: false,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 0},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
	})
	if err != nil || noResp.HasJob {
		t.Fatalf("expected no overflow when node AllowCPUForGPU=false, got %+v err=%v", noResp, err)
	}

	// With AllowCPUForGPU=true on the node, Pass 2 overflows GPU job to idle CPU slot!
	resp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "anuhea",
		HasNVENC:       true,
		AllowCPUForGPU: true,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 0},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob: %v", err)
	}
	if !resp.HasJob || resp.JobID != "gpu-job-1" || resp.WorkerType != string(db.WorkerCPU) {
		t.Fatalf("expected GPU job to backfill onto remote CPU slot, got %+v", resp)
	}
}

func TestSlotPoolHandoffPriorityAndBackpressure(t *testing.T) {
	pool := newSlotPool()
	limits := WorkerCounts{GPU: 1, CPU: 1, IO: 1}

	// Fill the configured I/O worker pool with a queued I/O remux job.
	if !pool.tryAcquire("io-remux-1", db.WorkerIO, limits) {
		t.Fatal("expected io-remux-1 to acquire configured I/O slot")
	}
	if !pool.tryAcquire("gpu-1", db.WorkerGPU, limits) {
		t.Fatal("expected gpu-1 to acquire GPU slot")
	}
	if pool.activeCounts[db.WorkerGPU] != 1 || pool.activeCounts[db.WorkerIO] != 1 {
		t.Fatalf("expected 1 active GPU and 1 active IO, got %+v", pool.activeCounts)
	}

	// Handoff releases GPU immediately and acquires the reserved delivery worker even though
	// configured IO workers are full (1/1) — and does not count against activeCounts[WorkerIO].
	held, delivery := pool.handoffToIO(context.Background(), "gpu-1", db.WorkerGPU, func() WorkerCounts { return WorkerCounts{GPU: 1, CPU: 1, IO: 0} })
	if held != "" || !delivery {
		t.Fatalf("expected handoff to reserved delivery worker (held=\"\", delivery=true), got held=%q delivery=%v", held, delivery)
	}
	if pool.activeCounts[db.WorkerGPU] != 0 || pool.activeCounts[db.WorkerIO] != 1 {
		t.Fatalf("unexpected activeCounts after handoff: %+v", pool.activeCounts)
	}

	// GPU slot is free immediately for gpu-2 while gpu-1 delivers on the reserved worker.
	if !pool.tryAcquire("gpu-2", db.WorkerGPU, limits) {
		t.Fatal("expected gpu-2 to acquire freed GPU slot while gpu-1 delivers on reserved worker")
	}

	// Second concurrent handoff waits for the 1 reserved delivery worker until gpu-1 releases it.
	done2 := make(chan bool, 1)
	go func() {
		h2, d2 := pool.handoffToIO(context.Background(), "gpu-2", db.WorkerGPU, func() WorkerCounts { return limits })
		pool.release("gpu-2", h2, d2)
		done2 <- d2
	}()

	select {
	case <-done2:
		t.Fatal("expected second delivery to wait while reserved delivery worker is held by gpu-1")
	case <-time.After(30 * time.Millisecond):
	}

	// Release gpu-1 delivery: gpu-2 should acquire the reserved delivery worker and finish immediately.
	pool.release("gpu-1", held, delivery)
	select {
	case d2 := <-done2:
		if !d2 {
			t.Fatal("expected gpu-2 to acquire reserved delivery worker")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for gpu-2 to acquire released reserved delivery worker")
	}

	pool.release("io-remux-1", db.WorkerIO, false)
	if pool.activeCounts[db.WorkerIO] != 0 || pool.pendingDeliveries != 0 {
		t.Fatalf("expected IO and pendingDeliveries to be 0 after release, got io=%d pending=%d", pool.activeCounts[db.WorkerIO], pool.pendingDeliveries)
	}
}

func TestPrioritizeQueuedJobsComplementBottlenecks(t *testing.T) {
	// 1. When library 1 is I/O-bound, jobs from library 2 should outrank library 1 and I/O jobs.
	ioCtx := BottleneckContext{
		HasIOBound:           true,
		IOContendedLibraries: map[int64]bool{1: true},
	}
	queuedIO := []db.Job{
		{ID: "nas-gpu", LibraryID: 1, WorkerType: db.WorkerGPU},
		{ID: "local-io", LibraryID: 2, WorkerType: db.WorkerIO},
		{ID: "local-gpu", LibraryID: 2, WorkerType: db.WorkerGPU},
	}
	gotIO := prioritizeQueuedJobs(queuedIO, ioCtx)
	if gotIO[0].ID != "local-gpu" {
		t.Fatalf("expected non-contended library GPU job first under I/O bottleneck, got %s", gotIO[0].ID)
	}

	// 2. When CPU-bound, pure GPU jobs outrank hybrid GPU+audio and CPU jobs, and CPU overflow is blocked.
	cpuCtx := BottleneckContext{HasCPUBound: true}
	queuedCPU := []db.Job{
		{ID: "cpu-only", WorkerType: db.WorkerCPU},
		{ID: "hybrid-gpu", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"},{"type":"audio_filter"}]`},
		{ID: "pure-gpu", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`},
	}
	gotCPU := prioritizeQueuedJobs(queuedCPU, cpuCtx)
	if gotCPU[0].ID != "pure-gpu" {
		t.Fatalf("expected pure-gpu first under CPU bottleneck, got %s", gotCPU[0].ID)
	}
	if allowOverflowForBottleneck(db.WorkerCPU, cpuCtx) {
		t.Fatal("expected CPU overflow blocked when node is CPU-bound")
	}

	// 3. When GPU-bound, CPU/I/O jobs are prioritized and GPU overflow is blocked.
	gpuCtx := BottleneckContext{HasGPUBound: true}
	queuedGPU := []db.Job{
		{ID: "gpu-next", WorkerType: db.WorkerGPU},
		{ID: "cpu-next", WorkerType: db.WorkerCPU},
	}
	gotGPU := prioritizeQueuedJobs(queuedGPU, gpuCtx)
	if gotGPU[0].ID != "cpu-next" {
		t.Fatalf("expected cpu-next first under GPU bottleneck, got %s", gotGPU[0].ID)
	}
	if allowOverflowForBottleneck(db.WorkerGPU, gpuCtx) {
		t.Fatal("expected GPU overflow blocked when node is GPU-bound")
	}
}

func TestBuildBottleneckContextFromTracker(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("NAS", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/nas/ep.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusRunning}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "run-1", FileID: mf.ID, LibraryID: lib.ID, NodeID: "local",
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusRunning, QueuedAt: time.Now().UTC(),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.Tracker.SetStage("run-1", "Transcoding")
	sched.Tracker.SetBottleneck("run-1", "io")

	localCtx := sched.buildBottleneckContext("local")
	if !localCtx.HasIOBound || !localCtx.IOContendedLibraries[lib.ID] {
		t.Fatalf("expected local BottleneckContext to flag library %d as I/O contended, got %+v", lib.ID, localCtx)
	}
	remoteCtx := sched.buildBottleneckContext("remote-2")
	if remoteCtx.HasIOBound || remoteCtx.HasCPUBound || remoteCtx.HasGPUBound {
		t.Fatalf("expected remote-2 BottleneckContext to be empty, got %+v", remoteCtx)
	}
}

func TestAssessHardwareLimits(t *testing.T) {
	base := WorkerCounts{GPU: 1, CPU: 1, IO: 1}

	// Headroom available across GPU/CPU/I/O: each scales up by 1 within caps.
	hrIdle := NodeHeadroom{
		CPUPercent:     25,
		GPUPercent:     30,
		EncoderPercent: 20,
		IOWaitPercent:  5,
		HasNVENC:       true,
	}
	scaled := AssessHardwareLimits(base, hrIdle, BottleneckContext{})
	if scaled.GPU != 2 || scaled.CPU != 2 || scaled.IO != 2 {
		t.Fatalf("expected scaled limits {2,2,2}, got %+v", scaled)
	}

	// When I/O-bound, neither GPU nor I/O should scale up, while idle CPU can still scale.
	scaledIO := AssessHardwareLimits(base, hrIdle, BottleneckContext{HasIOBound: true})
	if scaledIO.GPU != 1 || scaledIO.IO != 1 || scaledIO.CPU != 2 {
		t.Fatalf("expected IO-bound limits {1,2,1}, got %+v", scaledIO)
	}

	// High utilization blocks scaling.
	hrBusy := NodeHeadroom{
		CPUPercent:     85,
		GPUPercent:     90,
		EncoderPercent: 80,
		IOWaitPercent:  35,
		HasNVENC:       true,
	}
	unscaled := AssessHardwareLimits(base, hrBusy, BottleneckContext{})
	if unscaled != base {
		t.Fatalf("expected unscaled base %+v under high utilization, got %+v", base, unscaled)
	}
}

func TestIntelligentQueuingToggle(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	if !sched.GetIntelligentQueuing() {
		t.Fatal("expected intelligent queuing enabled by default")
	}
	sched.SetIntelligentQueuing(false)
	if sched.GetIntelligentQueuing() {
		t.Fatal("expected intelligent queuing disabled after SetIntelligentQueuing(false)")
	}
	sched.SetIntelligentQueuing(true)
	if !sched.GetIntelligentQueuing() {
		t.Fatal("expected intelligent queuing re-enabled after SetIntelligentQueuing(true)")
	}
}

func TestReportRemoteProgressCancelsOrphanedJob(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/ep.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusFailed}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "orphaned-1", FileID: mf.ID, LibraryID: lib.ID, NodeID: "cachyos",
		WorkerType: db.WorkerCPU, ProfileVersion: 1, Status: db.JobStatusFailed, QueuedAt: time.Now().UTC(),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	resp, err := sched.ReportRemoteProgress(context.Background(), &nodegrpc.JobProgressRequest{
		JobID:  "orphaned-1",
		NodeID: "cachyos",
		Stage:  "Transcoding",
	})
	if err != nil {
		t.Fatalf("ReportRemoteProgress: %v", err)
	}
	if !resp.Cancelled {
		t.Fatalf("expected Cancelled=true for non-running/interrupted job, got %+v", resp)
	}
}

func TestVerifyAndDeliverMaxSizeRatioOver100Percent(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "orig.mkv")
	outOK := filepath.Join(dir, "out-115pct.mkv")
	outTooBig := filepath.Join(dir, "out-135pct.mkv")

	_ = os.WriteFile(origPath, make([]byte, 1000), 0o644)
	_ = os.WriteFile(outOK, make([]byte, 1150), 0o644)
	_ = os.WriteFile(outTooBig, make([]byte, 1350), 0o644)

	// 135% exceeds 130% (1.30) guardrail and must be rejected before ffprobe runs.
	_, verBig, err := VerifyAndDeliver(context.Background(), "nonexistent-ffprobe", origPath, outTooBig, "mkv", true, 1.30, "", nil)
	if err == nil || !strings.Contains(err.Error(), "rejected by size guardrail") || !strings.Contains(err.Error(), "1000 B -> 1.32 KB (ratio 135.0%, max 130.0%)") {
		t.Fatalf("expected size guardrail rejection with before/after/ratio/max for 135%% vs 130%% max, got err=%v ver=%+v", err, verBig)
	}

	// 115% is under 130% (1.30), so it must NOT be rejected by the size guardrail (only fails later on nonexistent ffprobe).
	_, verOK, err := VerifyAndDeliver(context.Background(), "nonexistent-ffprobe", origPath, outOK, "mkv", true, 1.30, "", nil)
	if err != nil && strings.Contains(err.Error(), "rejected by size guardrail") {
		t.Fatalf("did not expect size guardrail rejection for 115%% vs 130%% max, got err=%v ver=%+v", err, verOK)
	}
}

func TestRecoverNodeJobsLeavesLocalRunningJobsUntouched(t *testing.T) {
	cfg := config.Config{CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{t.TempDir()}, prof.ID, true, false)

	localMF := &db.MediaFile{LibraryID: lib.ID, Path: "/media/local.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusRunning}
	remoteMF := &db.MediaFile{LibraryID: lib.ID, Path: "/media/remote.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusRunning}
	_ = store.UpsertMediaFile(localMF)
	_ = store.UpsertMediaFile(remoteMF)

	_ = store.CreateJob(&db.Job{
		ID: "local-running", FileID: localMF.ID, LibraryID: lib.ID, NodeID: "local",
		WorkerType: db.WorkerCPU, ProfileVersion: 1, Status: db.JobStatusRunning, OriginalSizeBytes: 1000, QueuedAt: time.Now().UTC(),
	})
	_ = store.CreateJob(&db.Job{
		ID: "remote-running", FileID: remoteMF.ID, LibraryID: lib.ID, NodeID: "win-node",
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusRunning, OriginalSizeBytes: 1000, QueuedAt: time.Now().UTC(),
	})

	localTmp := filepath.Join(cfg.CacheDir, "local-running.squisharr.tmp.mkv")
	remoteOut := filepath.Join(cfg.CacheDir, "remote-running.remote.out")
	_ = os.WriteFile(localTmp, []byte("local-data"), 0o644)
	_ = os.WriteFile(remoteOut, []byte("remote-data"), 0o644)

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	recovered, err := sched.RecoverNodeJobs("win-node")
	if err != nil {
		t.Fatalf("RecoverNodeJobs: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("expected 1 recovered remote job, got %d", recovered)
	}

	// Local running job and its cache temp file must remain untouched.
	stLocal, ok, err := store.GetJobStatus("local-running")
	if err != nil || !ok || stLocal != db.JobStatusRunning {
		t.Fatalf("expected local-running to stay running, got status=%s ok=%v err=%v", stLocal, ok, err)
	}
	if _, err := os.Stat(localTmp); err != nil {
		t.Fatalf("expected local temp file to remain intact: %v", err)
	}

	// Remote running job should be marked failed and its remote temp file removed.
	stRemote, ok, err := store.GetJobStatus("remote-running")
	if err != nil || !ok || stRemote != db.JobStatusFailed {
		t.Fatalf("expected remote-running to be failed, got status=%s ok=%v err=%v", stRemote, ok, err)
	}
	if _, err := os.Stat(remoteOut); !os.IsNotExist(err) {
		t.Fatalf("expected remote temp file to be removed, stat err=%v", err)
	}
}

func TestAssessAutoLimitsRampUpCapAndBackoff(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	caps := WorkerCounts{GPU: 3, CPU: 2, IO: 3}
	baseTime := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	// First assessment initializes to conservative ramp targets (1 GPU, 1 CPU, 2 IO).
	got := sched.AssessAutoLimits("local", caps, WorkerCounts{}, NodeHeadroom{CPUPercent: 10, EncoderPercent: 10, GPUPercent: 10, HasNVENC: true}, BottleneckContext{}, true, baseTime)
	if got != (WorkerCounts{GPU: 1, CPU: 1, IO: 2}) {
		t.Fatalf("expected initial ramp target {1,1,2}, got %+v", got)
	}

	// Within cooldown (< 12s), even with active workers saturated and low load, it must not scale up yet.
	got = sched.AssessAutoLimits("local", caps, WorkerCounts{GPU: 1, CPU: 1, IO: 2}, NodeHeadroom{CPUPercent: 20, EncoderPercent: 20, GPUPercent: 20, HasNVENC: true}, BottleneckContext{}, true, baseTime.Add(5*time.Second))
	if got != (WorkerCounts{GPU: 1, CPU: 1, IO: 2}) {
		t.Fatalf("expected cooldown to prevent early scale up, got %+v", got)
	}

	// After cooldown, saturated workers with ample headroom scale up +1 toward caps.
	got = sched.AssessAutoLimits("local", caps, WorkerCounts{GPU: 1, CPU: 1, IO: 2}, NodeHeadroom{CPUPercent: 20, EncoderPercent: 20, GPUPercent: 20, IOWaitPercent: 5, HasNVENC: true}, BottleneckContext{}, true, baseTime.Add(15*time.Second))
	if got != (WorkerCounts{GPU: 2, CPU: 2, IO: 3}) {
		t.Fatalf("expected scale up to {2,2,3}, got %+v", got)
	}

	// One more scale up reaches caps {3,2,3} and never exceeds configured caps.
	got = sched.AssessAutoLimits("local", caps, WorkerCounts{GPU: 2, CPU: 2, IO: 3}, NodeHeadroom{CPUPercent: 20, EncoderPercent: 20, GPUPercent: 20, IOWaitPercent: 5, HasNVENC: true}, BottleneckContext{}, true, baseTime.Add(30*time.Second))
	if got != (WorkerCounts{GPU: 3, CPU: 2, IO: 3}) {
		t.Fatalf("expected capped scale up to {3,2,3}, got %+v", got)
	}

	// GPU bottleneck + I/O wait stress backs off GPU and IO by 1 after backoff cooldown.
	got = sched.AssessAutoLimits("local", caps, WorkerCounts{GPU: 3, CPU: 2, IO: 3}, NodeHeadroom{CPUPercent: 40, EncoderPercent: 92, GPUPercent: 95, IOWaitPercent: 30, HasNVENC: true}, BottleneckContext{HasGPUBound: true, HasIOBound: true}, true, baseTime.Add(40*time.Second))
	if got.GPU != 2 || got.IO != 2 || got.CPU != 1 {
		t.Fatalf("expected backoff under GPU+IO stress to {GPU:2 CPU:1 IO:2}, got %+v", got)
	}

	// Cap == 0 stays 0, and !hasNVENC forces GPU to 0.
	gotZero := sched.AssessAutoLimits("cpu-only", WorkerCounts{GPU: 2, CPU: 1, IO: 0}, WorkerCounts{}, NodeHeadroom{}, BottleneckContext{}, false, baseTime)
	if gotZero.GPU != 0 || gotZero.IO != 0 || gotZero.CPU != 1 {
		t.Fatalf("expected GPU=0 without NVENC and IO=0 when cap=0, got %+v", gotZero)
	}

	// Per-job HasCPUBound badge must not pin CPU target at 1 when host CPU has ample headroom.
	gotCPU := sched.AssessAutoLimits("cpu-headroom", WorkerCounts{CPU: 8}, WorkerCounts{CPU: 1}, NodeHeadroom{CPUPercent: 15, IOWaitPercent: 2}, BottleneckContext{HasCPUBound: true}, false, baseTime)
	if gotCPU.CPU != 1 {
		t.Fatalf("expected initial CPU target=1, got %+v", gotCPU)
	}
	gotCPU = sched.AssessAutoLimits("cpu-headroom", WorkerCounts{CPU: 8}, WorkerCounts{CPU: 1}, NodeHeadroom{CPUPercent: 15, IOWaitPercent: 2}, BottleneckContext{HasCPUBound: true}, false, baseTime.Add(autoScaleUpCooldown+time.Second))
	if gotCPU.CPU != 2 {
		t.Fatalf("expected CPU target to scale up to 2 at 15%% host CPU despite HasCPUBound badge, got %+v", gotCPU)
	}
}

func TestClaimRemoteJobRespectsAutoLimitsAndStaticMode(t *testing.T) {
	cfg := config.Config{CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("HEVC", `{"video":{"mode":"any_of","codecs":["hevc"]}}`)
	lib, _ := store.CreateLibrary("TV", []string{t.TempDir()}, prof.ID, true, false)

	mf1 := &db.MediaFile{LibraryID: lib.ID, Path: "/media/ep1.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusQueued}
	mf2 := &db.MediaFile{LibraryID: lib.ID, Path: "/media/ep2.mkv", SizeBytes: 1000, MtimeNS: 2, Status: db.FileStatusQueued}
	_ = store.UpsertMediaFile(mf1)
	_ = store.UpsertMediaFile(mf2)

	now := time.Now().UTC()
	_ = store.CreateJob(&db.Job{
		ID: "j1", FileID: mf1.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusQueued, QueuedAt: now,
	})
	_ = store.CreateJob(&db.Job{
		ID: "j2", FileID: mf2.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusQueued, QueuedAt: now.Add(time.Second),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")

	// In Intelligent Hardware Queuing (Auto) mode with cap=3, initial ramp target for GPU is 1: with CPU busy (Active=1/1),
	// node already running 1 GPU job cannot claim a 2nd GPU job yet.
	sched.SetIntelligentQueuing(true)
	respAuto, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:        "win-node",
		HasNVENC:      true,
		ActiveWorkers: nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
		MaxWorkers:    &nodegrpc.NodeWorkers{GPU: 3, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob(auto): %v", err)
	}
	if respAuto.HasJob {
		t.Fatalf("expected auto ramp target=1 to block claiming 2nd GPU job initially when CPU is busy, got %+v", respAuto)
	}

	// In Static mode (smart=false), node with Active=1 and Max=3 claims immediately on GPU!
	sched.SetIntelligentQueuing(false)
	respStatic, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:        "win-node",
		HasNVENC:      true,
		ActiveWorkers: nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
		MaxWorkers:    &nodegrpc.NodeWorkers{GPU: 3, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob(static): %v", err)
	}
	if !respStatic.HasJob || respStatic.WorkerType != string(db.WorkerGPU) {
		t.Fatalf("expected static mode with Max=3 Active=1 to claim GPU job immediately, got %+v", respStatic)
	}

	// In Auto mode when AllowCPUForGPU is false, Pass 2 must NOT overflow GPU job onto idle CPU slot.
	sched.SetIntelligentQueuing(true)
	respNoOverflow, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "win-node",
		HasNVENC:       true,
		AutoWorkers:    true,
		AllowCPUForGPU: false,
		CPUPercent:     15,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 1},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 3, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob(auto no overflow): %v", err)
	}
	if respNoOverflow.HasJob {
		t.Fatalf("expected no overflow when AllowCPUForGPU=false, got %+v", respNoOverflow)
	}

	// When AllowCPUForGPU is true and headroom allows, Pass 2 overflows GPU job onto idle CPU slot.
	respOverflow, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "win-node",
		HasNVENC:       true,
		AutoWorkers:    true,
		AllowCPUForGPU: true,
		CPUPercent:     15,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 1},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 3, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob(auto overflow): %v", err)
	}
	if !respOverflow.HasJob || respOverflow.WorkerType != string(db.WorkerCPU) {
		t.Fatalf("expected auto overflow to idle CPU slot, got %+v", respOverflow)
	}
}

func TestAssessAutoLimitsBurnRateKneeAndCrossPoolInterference(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	caps := WorkerCounts{GPU: 3, CPU: 2, IO: 2}
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	// Initial sample at 1 GPU (10x burn rate) & 1 CPU (2x burn rate).
	_ = sched.AssessAutoLimits("anuhea", caps, WorkerCounts{GPU: 1, CPU: 1, IO: 1}, NodeHeadroom{
		CPUPercent: 20, EncoderPercent: 30, GPUPercent: 30, HasNVENC: true, GPUBurnRate: 10.0, CPUBurnRate: 2.0,
	}, BottleneckContext{}, true, t0)

	// After 15s, scale up to 2 GPU & 2 CPU.
	got := sched.AssessAutoLimits("anuhea", caps, WorkerCounts{GPU: 1, CPU: 1, IO: 1}, NodeHeadroom{
		CPUPercent: 20, EncoderPercent: 30, GPUPercent: 30, HasNVENC: true, GPUBurnRate: 10.0, CPUBurnRate: 2.0,
	}, BottleneckContext{}, true, t0.Add(15*time.Second))
	if got.GPU != 2 {
		t.Fatalf("expected scale up to GPU=2, got %+v", got)
	}

	// At GPU=2, total GPU burn rate is 10.2x (< 10.8x = 1.08 * 10.0x): diminishing returns knee!
	// Even with low sensor utilization, knee detection must lock learnedCap=1 and step GPU back to 1.
	gotKnee := sched.AssessAutoLimits("anuhea", caps, WorkerCounts{GPU: 2, CPU: 1, IO: 1}, NodeHeadroom{
		CPUPercent: 20, EncoderPercent: 40, GPUPercent: 40, HasNVENC: true, GPUBurnRate: 10.2, CPUBurnRate: 2.0,
	}, BottleneckContext{}, true, t0.Add(25*time.Second))
	if gotKnee.GPU != 1 {
		t.Fatalf("expected knee detection to step GPU back to 1 when 2nd worker adds <8%% burn rate, got %+v", gotKnee)
	}

	// Cross-pool interference: if active CPU drops GPU=1 burn rate below 85% of solo EMA (10.0 -> 7.5),
	// CPU must back off even if CPU% sensor looks low.
	_ = sched.AssessAutoLimits("anuhea", caps, WorkerCounts{GPU: 1, CPU: 2, IO: 1}, NodeHeadroom{
		CPUPercent: 45, EncoderPercent: 40, GPUPercent: 40, HasNVENC: true, GPUBurnRate: 7.5, CPUBurnRate: 2.5,
	}, BottleneckContext{}, true, t0.Add(35*time.Second))
	gotInterf := sched.AssessAutoLimits("anuhea", caps, WorkerCounts{GPU: 1, CPU: 2, IO: 1}, NodeHeadroom{
		CPUPercent: 45, EncoderPercent: 40, GPUPercent: 40, HasNVENC: true, GPUBurnRate: 7.5, CPUBurnRate: 2.5,
	}, BottleneckContext{}, true, t0.Add(42*time.Second))
	if gotInterf.CPU != 1 {
		t.Fatalf("expected CPU to back off to 1 when hurting GPU burn rate, got %+v", gotInterf)
	}
}

func TestClaimRemoteJobReconcilesStaleWorkerIOToGPU(t *testing.T) {
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	// Profile now requires HEVC + 1080p video transcoding (WorkerGPU),
	// even though the queued job still carries a stale WorkerIO worker_type.
	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"max_height":1080,"quality_preset":"balanced"}}`
	prof, _ := store.CreateProfile("HEVC 1080p", profJSON)
	lib, _ := store.CreateLibrary("TV", []string{t.TempDir()}, prof.ID, true, false)

	probeJSON := `{"format":{"format_name":"matroska,webm","duration":"60.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":3840,"height":2160}]}`
	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/show.mkv",
		SizeBytes:   4096,
		MtimeNS:     1,
		FFprobeJSON: probeJSON,
		Status:      db.FileStatusQueued,
	}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID:                "stale-io-job",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		NodeID:            "local",
		WorkerType:        db.WorkerIO,
		ProfileVersion:    prof.Version,
		TaskDiffJSON:      `[{"type":"subtitle_language"}]`,
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(false)

	// Node has an IO slot free, but GPU is full and CPU overflow is disabled:
	// ClaimRemoteJob must NOT claim a video_transcode job as IO or compile libx265 under an IO slot.
	noResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "KYLES-PC",
		HasNVENC:       true,
		AllowCPUForGPU: false,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 0},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (GPU full): %v", err)
	}
	if noResp.HasJob {
		t.Fatalf("expected stale WorkerIO job needing video_transcode NOT to be claimed as IO, got %+v", noResp)
	}
	queuedJobs, err := store.ListJobsByStatus(db.JobStatusQueued, 10)
	if err != nil || len(queuedJobs) != 1 {
		t.Fatalf("ListJobsByStatus: %v (len=%d)", err, len(queuedJobs))
	}
	if queuedJobs[0].WorkerType != db.WorkerGPU {
		t.Fatalf("expected DB worker_type to be reconciled to gpu, got %s", queuedJobs[0].WorkerType)
	}

	// Once a GPU slot is free, ClaimRemoteJob claims it as GPU with hevc_nvenc.
	gpuResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:         "KYLES-PC",
		HasNVENC:       true,
		AllowCPUForGPU: false,
		ActiveWorkers:  nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
		MaxWorkers:     &nodegrpc.NodeWorkers{GPU: 1, CPU: 1, IO: 1},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (GPU free): %v", err)
	}
	if !gpuResp.HasJob || gpuResp.WorkerType != string(db.WorkerGPU) {
		t.Fatalf("expected job to be claimed as gpu, got %+v", gpuResp)
	}
	if !strings.Contains(gpuResp.FFmpegCommand, "hevc_nvenc") {
		t.Fatalf("expected hevc_nvenc in compiled command, got %s", gpuResp.FFmpegCommand)
	}
}

func TestClaimRemoteJobDeliveryBackpressure(t *testing.T) {
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("HEVC", `{"video":{"mode":"any_of","codecs":["hevc"]}}`)
	lib, _ := store.CreateLibrary("TV", []string{t.TempDir()}, prof.ID, true, false)

	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/ep1.mkv",
		SizeBytes:   2048,
		MtimeNS:     1,
		FFprobeJSON: `{"format":{"format_name":"matroska,webm","duration":"60.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`,
		Status:      db.FileStatusQueued,
	}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID:                "bp-gpu-job",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		NodeID:            "local",
		WorkerType:        db.WorkerGPU,
		ProfileVersion:    prof.Version,
		TaskDiffJSON:      `[{"type":"video_transcode","target_codec":"hevc"}]`,
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	})

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(false)

	// When PendingDeliveries >= 2, GPU/CPU claims pause so Waiting for I/O does not pile up.
	blockedResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:            "KYLES-PC",
		HasNVENC:          true,
		ActiveWorkers:     nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
		MaxWorkers:        &nodegrpc.NodeWorkers{GPU: 1, CPU: 2, IO: 1},
		PendingDeliveries: 2,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (backpressure): %v", err)
	}
	if blockedResp.HasJob {
		t.Fatalf("expected GPU/CPU claims to pause when PendingDeliveries=2, got %+v", blockedResp)
	}

	// Server-side delivery backpressure: at 4+ pending, GPU/CPU claims pause completely.
	sched.remoteDeliveryPending.Store(4)
	srvBlocked, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:            "Anuhea",
		HasNVENC:          true,
		ActiveWorkers:     nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
		MaxWorkers:        &nodegrpc.NodeWorkers{GPU: 1, CPU: 2, IO: 1},
		PendingDeliveries: 0,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (server delivery backpressure): %v", err)
	}
	if srvBlocked.HasJob {
		t.Fatalf("expected GPU/CPU claims to pause when server remoteDeliveryPending=4, got %+v", srvBlocked)
	}

	// Soft ramp-up: when server queue drains to 2-3, an idle node can claim 1 job (and 2nd active waits).
	sched.remoteDeliveryPending.Store(2)
	secondBlocked, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:            "Anuhea",
		HasNVENC:          true,
		ActiveWorkers:     nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 0},
		MaxWorkers:        &nodegrpc.NodeWorkers{GPU: 2, CPU: 2, IO: 1},
		PendingDeliveries: 0,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (soft ramp cap): %v", err)
	}
	if secondBlocked.HasJob {
		t.Fatalf("expected 2nd active job to wait during remoteDeliveryPending=2 soft ramp, got %+v", secondBlocked)
	}

	// Once PendingDeliveries drops to 1 and server delivery queue drains to 2, claiming resumes.
	okResp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID:            "KYLES-PC",
		HasNVENC:          true,
		ActiveWorkers:     nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
		MaxWorkers:        &nodegrpc.NodeWorkers{GPU: 1, CPU: 2, IO: 1},
		PendingDeliveries: 1,
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob (drained): %v", err)
	}
	if !okResp.HasJob || okResp.JobID != "bp-gpu-job" {
		t.Fatalf("expected job to be claimed once PendingDeliveries=1 and remoteDeliveryPending=2, got %+v", okResp)
	}
}

func TestAutoScaleStatePersistsAcrossSchedulerRestarts(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()
	s1 := New(store, nil, config.Config{}, compiler.CPUProvider{}, "ffmpeg", "ffprobe")

	now := time.Now().UTC()
	cap := WorkerCounts{GPU: 3, CPU: 4, IO: 2}
	s1.AssessAutoLimits("KYLES-PC", cap, WorkerCounts{GPU: 1, CPU: 1, IO: 1}, NodeHeadroom{
		HasNVENC:    true,
		GPUBurnRate: 100,
		CPUBurnRate: 40,
		IOBurnRate:  200,
	}, BottleneckContext{}, true, now)
	// Scale GPU up to 2 after cooldown.
	t2 := now.Add(autoScaleUpCooldown + time.Second)
	s1.AssessAutoLimits("KYLES-PC", cap, WorkerCounts{GPU: 1, CPU: 1, IO: 1}, NodeHeadroom{
		HasNVENC:    true,
		GPUBurnRate: 105,
		CPUBurnRate: 42,
		IOBurnRate:  210,
	}, BottleneckContext{}, true, t2)

	// New Scheduler backed by the same SQLite store should restore KYLES-PC's learned target & EMA.
	s2 := New(store, nil, config.Config{}, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	eff := s2.GetEffectiveNodeWorkers("KYLES-PC", cap, true, true)
	if eff.GPU != 2 {
		t.Fatalf("expected persisted GPU target 2 after restart, got %+v", eff)
	}
	snaps := s2.GetAutoScaleSnapshot()
	if len(snaps) != 1 || snaps[0].NodeID != "KYLES-PC" || snaps[0].GPU.BurnEMA[1] <= 0 {
		t.Fatalf("expected restored auto-scale snapshot with GPU BurnEMA[1], got %+v", snaps)
	}
	if len(snaps[0].PairArms) != 1 || snaps[0].HypotheticalBest == nil || snaps[0].HypotheticalBest.ActiveGPU != 1 || snaps[0].HypotheticalBest.ActiveCPU != 1 {
		t.Fatalf("expected persisted PairArms and HypotheticalBest (1G+1C), got arms=%+v best=%+v", snaps[0].PairArms, snaps[0].HypotheticalBest)
	}
	if err := s2.ResetAutoScaleState(); err != nil {
		t.Fatalf("ResetAutoScaleState: %v", err)
	}
	if len(s2.GetAutoScaleSnapshot()) != 0 {
		t.Fatalf("expected empty auto-scale snapshot after reset")
	}
}

func TestPrioritizeQueuedJobsRespectsManualPriorityOverBottleneckScoring(t *testing.T) {
	bn := BottleneckContext{
		HasIOBound:           true,
		IOContendedLibraries: map[int64]bool{1: true},
	}
	jobs := []db.Job{
		{ID: "normal-uncontended", LibraryID: 2, WorkerType: db.WorkerGPU, Priority: 0},
		{ID: "bumped-contended", LibraryID: 1, WorkerType: db.WorkerIO, Priority: 5},
	}
	ordered := prioritizeQueuedJobsForNode(jobs, bn, "local", true, false)
	if ordered[0].ID != "bumped-contended" {
		t.Fatalf("expected manually prioritized job first even under bottleneck scoring, got %s", ordered[0].ID)
	}
}

func TestAssessAutoLimitsClearsStaleBurnEMAOnReprobeTTL(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	caps := WorkerCounts{GPU: 0, CPU: 8, IO: 2}
	t0 := time.Now().UTC()

	// Warm CPU=1 baseline at 2.5x.
	sched.AssessAutoLimits("cachyos", caps, WorkerCounts{CPU: 1}, NodeHeadroom{CPUPercent: 20, CPUBurnRate: 2.5}, BottleneckContext{}, false, t0)
	t1 := t0.Add(autoScaleUpCooldown + time.Second)
	got := sched.AssessAutoLimits("cachyos", caps, WorkerCounts{CPU: 1}, NodeHeadroom{CPUPercent: 20, CPUBurnRate: 2.5}, BottleneckContext{}, false, t1)
	if got.CPU != 2 {
		t.Fatalf("expected CPU to scale to 2, got %+v", got)
	}

	// Transient slow file at CPU=2 (1.8x) locks learnedCap=1.
	t2 := t1.Add(autoScaleDownCooldown + time.Second)
	got = sched.AssessAutoLimits("cachyos", caps, WorkerCounts{CPU: 2}, NodeHeadroom{CPUPercent: 35, CPUBurnRate: 1.8}, BottleneckContext{}, false, t2)
	if got.CPU != 1 {
		t.Fatalf("expected knee detection to step CPU back to 1, got %+v", got)
	}

	// After burnReprobeTTL expires, stale burnEMA[2] must be cleared so a fast CPU=2 sample scales cleanly.
	t3 := t2.Add(burnReprobeTTL + time.Second)
	got = sched.AssessAutoLimits("cachyos", caps, WorkerCounts{CPU: 1}, NodeHeadroom{CPUPercent: 20, CPUBurnRate: 2.5}, BottleneckContext{}, false, t3)
	if got.CPU != 2 {
		t.Fatalf("expected CPU to reprobe up to 2 after TTL, got %+v", got)
	}
	t4 := t3.Add(autoScaleUpCooldown + time.Second)
	got = sched.AssessAutoLimits("cachyos", caps, WorkerCounts{CPU: 2}, NodeHeadroom{CPUPercent: 40, CPUBurnRate: 5.0}, BottleneckContext{}, false, t4)
	if got.CPU != 3 {
		t.Fatalf("expected cleared stale EMA to allow CPU=2 -> 3, got %+v", got)
	}
}

func TestPurgeOrphanedCacheFilesAndRecoverOnStartup(t *testing.T) {
	cfg := config.Config{CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("HEVC", `{"video":{"mode":"any_of","codecs":["hevc"]}}`)
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/movie.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusQueued}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{ID: "active-job", FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusRunning, QueuedAt: time.Now().UTC()})

	activeTmp := filepath.Join(cfg.CacheDir, "active-job.squisharr.tmp.mkv")
	orphanTmp := filepath.Join(cfg.CacheDir, "dead-job.squisharr.tmp.mkv")
	orphanSrc := filepath.Join(cfg.CacheDir, "dead-job.squisharr.src.mkv")
	orphanRemote := filepath.Join(cfg.CacheDir, "dead-job.remote.out")
	freshOrphan := filepath.Join(cfg.CacheDir, "fresh-job.remote.out")
	for _, p := range []string{activeTmp, orphanTmp, orphanSrc, orphanRemote, freshOrphan} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	old := time.Now().Add(-10 * time.Minute)
	for _, p := range []string{activeTmp, orphanTmp, orphanSrc, orphanRemote} {
		_ = os.Chtimes(p, old, old)
	}

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	removed := sched.PurgeOrphanedCacheFiles(time.Now())
	if removed != 3 {
		t.Fatalf("expected 3 orphaned cache files purged, got %d", removed)
	}
	if _, err := os.Stat(activeTmp); err != nil {
		t.Fatalf("expected active-job cache file preserved, got %v", err)
	}
	if _, err := os.Stat(freshOrphan); err != nil {
		t.Fatalf("expected fresh (<5m) cache file preserved, got %v", err)
	}
	for _, p := range []string{orphanTmp, orphanSrc, orphanRemote} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be purged", p)
		}
	}

	// RecoverOnStartup must purge all cache artifacts including active-job and fresh-job.
	if _, err := sched.RecoverOnStartup(); err != nil {
		t.Fatalf("RecoverOnStartup: %v", err)
	}
	for _, p := range []string{activeTmp, freshOrphan} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected RecoverOnStartup to purge %s", p)
		}
	}
}

func TestClaimRemoteJobRespectsCancelledContextAndServerIOWait(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`
	prof, err := store.CreateProfile("Balanced", profJSON)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	lib.Enabled = true
	if err := store.UpdateLibrary(lib); err != nil {
		t.Fatalf("UpdateLibrary: %v", err)
	}
	mf := &db.MediaFile{
		LibraryID: lib.ID, Path: "/movies/test.mkv", SizeBytes: 1000, MtimeNS: 1,
		FFprobeJSON: `{"format":{"format_name":"matroska","duration":"100"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"eng"}}]}`,
		Status:      db.FileStatusQueued,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}
	if err := store.CreateJob(&db.Job{
		ID: "job-ctx-1", FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU,
		ProfileVersion: prof.Version, TaskDiffJSON: "[]", Status: db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes, QueuedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")

	// Cancelled context must abort immediately without marking the job running.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sched.ClaimRemoteJob(cancelledCtx, &nodegrpc.ClaimJobRequest{
		NodeID: "remote-1", HasNVENC: true,
		MaxWorkers: &nodegrpc.NodeWorkers{GPU: 4, CPU: 4, IO: 4},
	}); err == nil {
		t.Fatalf("expected error for cancelled context")
	}
	st, ok, err := store.GetJobStatus("job-ctx-1")
	if err != nil || !ok || st != db.JobStatusQueued {
		t.Fatalf("expected job-ctx-1 to remain queued, got status=%s ok=%v err=%v", st, ok, err)
	}

	// Server I/O wait >= 75% with 1+ active remote job must hold off claiming another GPU/CPU job.
	sched.serverIOWaitBits.Store(math.Float64bits(80.0))
	resp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID: "remote-1", HasNVENC: true,
		MaxWorkers:    &nodegrpc.NodeWorkers{GPU: 4, CPU: 4, IO: 4},
		ActiveWorkers: nodegrpc.NodeWorkers{GPU: 1, CPU: 0, IO: 0},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob high iowait: %v", err)
	}
	if resp.HasJob {
		t.Fatalf("expected no job claimed when server I/O wait >= 75%% and remoteActive >= 1")
	}
}

func TestReconcileRemoteNodeJobs(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`
	prof, _ := store.CreateProfile("Balanced", profJSON)
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, false, false)
	mf1 := &db.MediaFile{LibraryID: lib.ID, Path: "/movies/orphan.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusQueued}
	mf2 := &db.MediaFile{LibraryID: lib.ID, Path: "/movies/active.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusQueued}
	_ = store.UpsertMediaFile(mf1)
	_ = store.UpsertMediaFile(mf2)

	now := time.Now().UTC()
	_ = store.CreateJob(&db.Job{ID: "orphan-job", FileID: mf1.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: prof.Version, TaskDiffJSON: "[]", Status: db.JobStatusQueued, QueuedAt: now})
	_ = store.CreateJob(&db.Job{ID: "active-job", FileID: mf2.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: prof.Version, TaskDiffJSON: "[]", Status: db.JobStatusQueued, QueuedAt: now})

	oldStart := now.Add(-2 * time.Minute)
	_ = store.MarkJobStartedForNode("orphan-job", "node-1", oldStart, db.WorkerGPU)
	_ = store.MarkJobStartedForNode("active-job", "node-1", oldStart, db.WorkerGPU)

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.Tracker.SetStage("orphan-job", "Starting on node")
	sched.Tracker.SetStage("active-job", "Transcoding")

	sched.ReconcileRemoteNodeJobs("node-1", []string{"active-job"})

	st1, _, _ := store.GetJobStatus("orphan-job")
	if st1 != db.JobStatusQueued {
		t.Fatalf("expected orphan-job to be requeued, got %s", st1)
	}
	st2, _, _ := store.GetJobStatus("active-job")
	if st2 != db.JobStatusRunning {
		t.Fatalf("expected active-job to remain running, got %s", st2)
	}
}

func TestClaimRemoteJobEnforcesMaxWorkersServerSide(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	profJSON := `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`
	prof, err := store.CreateProfile("Balanced", profJSON)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	lib.Enabled = true
	if err := store.UpdateLibrary(lib); err != nil {
		t.Fatalf("UpdateLibrary: %v", err)
	}

	probeJSON := `{"format":{"format_name":"matroska","duration":"100"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"eng"}}]}`
	now := time.Now().UTC()
	for i := 1; i <= 4; i++ {
		mf := &db.MediaFile{
			LibraryID: lib.ID, Path: filepath.Join("/movies", "movie_"+string(rune('0'+i))+".mkv"),
			SizeBytes: 1000, MtimeNS: 1, FFprobeJSON: probeJSON, Status: db.FileStatusQueued,
		}
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatalf("UpsertMediaFile %d: %v", i, err)
		}
		if err := store.CreateJob(&db.Job{
			ID: "maxw-job-" + string(rune('0'+i)), FileID: mf.ID, LibraryID: lib.ID,
			WorkerType: db.WorkerGPU, ProfileVersion: prof.Version, TaskDiffJSON: "[]",
			Status: db.JobStatusQueued, OriginalSizeBytes: mf.SizeBytes, QueuedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("CreateJob %d: %v", i, err)
		}
	}

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(false)

	// Even if a remote node keeps reporting ActiveWorkers={0,0,0} (e.g. lagged/retried polls),
	// the server must enforce MaxWorkers.GPU = 2 using its own running job count for that node.
	for i := 1; i <= 2; i++ {
		resp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
			NodeID: "remote-1", HasNVENC: true, AutoWorkers: false,
			MaxWorkers:    &nodegrpc.NodeWorkers{GPU: 2, CPU: 2, IO: 2},
			ActiveWorkers: nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
		})
		if err != nil {
			t.Fatalf("ClaimRemoteJob %d: %v", i, err)
		}
		if !resp.HasJob {
			t.Fatalf("expected claim %d to succeed within MaxWorkers.GPU=2", i)
		}
	}

	// 3rd claim while 2 GPU jobs are already running for remote-1 must be rejected.
	resp3, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID: "remote-1", HasNVENC: true, AutoWorkers: false,
		MaxWorkers:    &nodegrpc.NodeWorkers{GPU: 2, CPU: 2, IO: 2},
		ActiveWorkers: nodegrpc.NodeWorkers{GPU: 0, CPU: 0, IO: 0},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob 3: %v", err)
	}
	if resp3.HasJob {
		t.Fatalf("expected 3rd claim to be blocked by server-side MaxWorkers.GPU=2 enforcement, got job %s", resp3.JobID)
	}
}

func TestLearnedIOCapPreventsOscillation(t *testing.T) {
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	sched := New(nil, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")

	cap := WorkerCounts{GPU: 4, CPU: 8, IO: 4}
	t0 := time.Now()
	// Initialize autoscale at t0
	_ = sched.AssessAutoLimits("remote-io", cap, WorkerCounts{GPU: 1, CPU: 1, IO: 0}, NodeHeadroom{
		CPUPercent: 20, GPUPercent: 30, EncoderPercent: 30, IOWaitPercent: 5, HasNVENC: true,
	}, BottleneckContext{}, true, t0)

	// Simulate hitting I/O stress at 3 active GPU workers -> should learn GPU cap = 2.
	t1 := t0.Add(60 * time.Second)
	limits := sched.AssessAutoLimits("remote-io", cap, WorkerCounts{GPU: 3, CPU: 1, IO: 0}, NodeHeadroom{
		CPUPercent: 30, GPUPercent: 40, EncoderPercent: 40, IOWaitPercent: 45, HasNVENC: true,
	}, BottleneckContext{}, true, t1)
	if limits.GPU > 2 {
		t.Fatalf("expected GPU target <= 2 after I/O stress at 3 active, got %d", limits.GPU)
	}

	// Even when I/O wait drops back to 5%, AssessAutoLimits must not scale GPU above learned cap 2.
	t2 := t1.Add(60 * time.Second)
	limitsAfter := sched.AssessAutoLimits("remote-io", cap, WorkerCounts{GPU: 2, CPU: 1, IO: 0}, NodeHeadroom{
		CPUPercent: 20, GPUPercent: 40, EncoderPercent: 40, IOWaitPercent: 5, HasNVENC: true,
	}, BottleneckContext{}, true, t2)
	if limitsAfter.GPU > 2 {
		t.Fatalf("expected GPU target to stay capped at 2 after I/O recovery, got %d", limitsAfter.GPU)
	}

	// Server-side remote I/O cap: learning safeCap=2 at 3 active with 50% server I/O wait
	// stays enforced even after server I/O wait drops to 10%, until TTL expires.
	if got := sched.effectiveServerIORemoteCap(50, 3, t1); got != 2 {
		t.Fatalf("expected learned server IO remote cap = 2, got %d", got)
	}
	if got := sched.effectiveServerIORemoteCap(10, 2, t2); got != 2 {
		t.Fatalf("expected learned server IO remote cap = 2 to persist after I/O drops, got %d", got)
	}
	if got := sched.effectiveServerIORemoteCap(10, 2, t1.Add(serverIOReprobeTTL+time.Second)); got != 0 {
		t.Fatalf("expected learned server IO remote cap to reset after TTL, got %d", got)
	}
}

func TestEvaluateNodeScheduleAndClaimRemoteJobRespectsSchedule(t *testing.T) {
	base := WorkerCounts{GPU: 4, CPU: 8, IO: 6}
	now := time.Now()
	day := int(now.Weekday())
	hour := now.Hour()

	// Disabled schedule -> full caps
	disabled := db.NormalizeNodeSchedule(db.NodeSchedule{Enabled: false})
	disabled.Days[day][hour] = db.NodeScheduleSlot{Mode: db.ScheduleOff}
	decDisabled := EvaluateNodeSchedule(disabled, base, now)
	if !decDisabled.Allowed || decDisabled.State != "active" || decDisabled.Caps != base {
		t.Fatalf("expected disabled schedule to allow full caps, got %+v", decDisabled)
	}

	// Off slot -> disallowed (graceful drain)
	offSched := db.NormalizeNodeSchedule(db.NodeSchedule{Enabled: true})
	offSched.Days[day][hour] = db.NodeScheduleSlot{Mode: db.ScheduleOff}
	decOff := EvaluateNodeSchedule(offSched, base, now)
	if decOff.Allowed || decOff.State != "scheduled_off" {
		t.Fatalf("expected off slot to disallow new claims, got %+v", decOff)
	}

	// Custom slot -> clamped to baseCaps and marked throttled
	customSched := db.NormalizeNodeSchedule(db.NodeSchedule{Enabled: true})
	customSched.Days[day][hour] = db.NodeScheduleSlot{Mode: db.ScheduleCustom, GPU: 1, CPU: 2, IO: 10}
	decCustom := EvaluateNodeSchedule(customSched, base, now)
	if !decCustom.Allowed || decCustom.State != "throttled" || decCustom.Caps != (WorkerCounts{GPU: 1, CPU: 2, IO: 6}) {
		t.Fatalf("expected throttled caps {1,2,6}, got %+v", decCustom)
	}

	// End-to-end ClaimRemoteJob check: scheduled_off blocks claiming new jobs.
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("Balanced", `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`)
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{
		LibraryID: lib.ID, Path: "/movies/sched.mkv", SizeBytes: 1000, MtimeNS: 1,
		FFprobeJSON: `{"format":{"format_name":"matroska","duration":"100"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`,
		Status:      db.FileStatusQueued,
	}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "sched-job-1", FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU,
		ProfileVersion: prof.Version, TaskDiffJSON: "[]", Status: db.JobStatusQueued,
		OriginalSizeBytes: 1000, QueuedAt: now.UTC(),
	})
	_ = store.UpsertRemoteNode(db.RemoteNodeRecord{NodeID: "sched-node", Hostname: "SCHED-NODE", CPUCores: 8})
	_ = store.SetNodeSchedule("sched-node", offSched)

	sched := New(store, nil, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	resp, err := sched.ClaimRemoteJob(context.Background(), &nodegrpc.ClaimJobRequest{
		NodeID: "sched-node", HasNVENC: true, AutoWorkers: false,
		MaxWorkers: &nodegrpc.NodeWorkers{GPU: 4, CPU: 8, IO: 6},
	})
	if err != nil {
		t.Fatalf("ClaimRemoteJob: %v", err)
	}
	if resp.HasJob {
		t.Fatalf("expected scheduled_off node not to claim job, got %+v", resp)
	}
}

func TestEvaluateNodeScheduleTimezoneOffset(t *testing.T) {
	// Container time is 17:14 UTC on Wednesday Dec 9, 2026 = 09:14 PST (tz_offset_min = +480).
	utcNow := time.Date(2026, 12, 9, 17, 14, 0, 0, time.UTC)
	pstOffset := 480
	sched := db.NormalizeNodeSchedule(db.NodeSchedule{
		Enabled:     true,
		TZOffsetMin: &pstOffset,
	})
	sched.Days[int(time.Wednesday)][9] = db.NodeScheduleSlot{Mode: db.ScheduleOff}

	dec := EvaluateNodeSchedule(sched, WorkerCounts{GPU: 4, CPU: 4, IO: 4}, utcNow)
	if dec.Allowed || dec.State != "scheduled_off" {
		t.Fatalf("expected 17:14 UTC with +480 offset (09:14 PST) to match Wed 09:00 off slot, got %+v", dec)
	}
}
