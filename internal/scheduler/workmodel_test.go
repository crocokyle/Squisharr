package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

func TestExtractJobFeaturesAndSoloWork(t *testing.T) {
	wm := NewWorkModel()
	mf := &db.MediaFile{SizeBytes: 20 * 1024 * 1024 * 1024} // 20 GB
	probe := &scanner.ProbeResult{
		Format: scanner.ProbeFormat{Duration: "3600.0"},
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Width: 3840, Height: 2160, PixFmt: "yuv420p10le", ColorTransfer: "smpte2084"},
		},
	}

	tmFeat := ExtractJobFeatures(mf, probe, `[{"type":"video_transcode","tonemap_sdr":true,"target_height":1080},{"type":"audio_filter"}]`)
	if tmFeat.WorkloadClass != ClassTonemap || tmFeat.HasTonemap != 1 || tmFeat.HasDownscale != 1 || tmFeat.AudioEncodeCount != 1 {
		t.Fatalf("unexpected tonemap features: %+v", tmFeat)
	}
	ioFeat := ExtractJobFeatures(mf, probe, `[{"type":"container_remux"}]`)
	if ioFeat.WorkloadClass != ClassIOOnly || ioFeat.IsIOOnly != 1 {
		t.Fatalf("unexpected io-only features: %+v", ioFeat)
	}

	tmWork := wm.EstimateSoloWorkSec("node-1", tmFeat)
	ioWork := wm.EstimateSoloWorkSec("node-1", ioFeat)
	if tmWork <= ioWork*10 {
		t.Fatalf("expected 4K tonemap solo work (%v) to far exceed remux solo work (%v)", tmWork, ioWork)
	}
}

func TestBurnMeter10sEmpiricalProbeAndCooldown(t *testing.T) {
	wm := NewWorkModel()
	bm := NewBurnMeter(wm)
	tr := progress.NewTracker()

	t0 := time.Unix(1000, 0)
	f1 := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1000, WorkloadClass: ClassTonemap}
	f2 := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1000, WorkloadClass: ClassTonemap}

	bm.RegisterDispatch("j1", "node-1", f1, 1000, false, t0)
	tr.Set("j1", progress.Info{Percent: 0.2, Stage: "Transcoding"})
	bm.SampleAndEvaluateProbes(tr, t0.Add(2*time.Second))
	tr.Set("j1", progress.Info{Percent: 1.2, Stage: "Transcoding"})
	// 1% in 10s = 0.001/s * 1000s = 1.0 work-sec/sec
	burnBefore := bm.SampleAndEvaluateProbes(tr, t0.Add(12*time.Second))
	if burnBefore < 0.9 || burnBefore > 1.1 {
		t.Fatalf("expected ~1.0 baseline burn rate, got %v", burnBefore)
	}

	// Dispatch j2: CanAdmitAdditional must block while 10s probe is in flight.
	bm.RegisterDispatch("j2", "node-1", f2, 1000, false, t0.Add(12*time.Second))
	if bm.CanAdmitAdditional("node-1", t0.Add(15*time.Second)) {
		t.Fatalf("expected CanAdmitAdditional=false while 10s empirical probe is pending")
	}

	// Simulate severe contention: j1 drops from 1.0 to 0.25, j2 runs at 0.25 -> total ~0.50 (< baseline 1.0).
	tr.Set("j1", progress.Info{Percent: 1.45, Stage: "Transcoding"})
	tr.Set("j2", progress.Info{Percent: 0.25, Stage: "Transcoding"})
	bm.SampleAndEvaluateProbes(tr, t0.Add(22*time.Second))

	tr.Set("j1", progress.Info{Percent: 1.70, Stage: "Transcoding"})
	tr.Set("j2", progress.Info{Percent: 0.50, Stage: "Transcoding"})
	bm.SampleAndEvaluateProbes(tr, t0.Add(32*time.Second))

	tr.Set("j1", progress.Info{Percent: 1.95, Stage: "Transcoding"})
	tr.Set("j2", progress.Info{Percent: 0.75, Stage: "Transcoding"})
	bm.SampleAndEvaluateProbes(tr, t0.Add(42*time.Second))

	tr.Set("j1", progress.Info{Percent: 2.075, Stage: "Transcoding"})
	tr.Set("j2", progress.Info{Percent: 0.875, Stage: "Transcoding"})
	bm.SampleAndEvaluateProbes(tr, t0.Add(47*time.Second))

	tr.Set("j1", progress.Info{Percent: 2.20, Stage: "Transcoding"})
	tr.Set("j2", progress.Info{Percent: 1.00, Stage: "Transcoding"})
	burnAfter := bm.SampleAndEvaluateProbes(tr, t0.Add(52*time.Second))
	if burnAfter >= burnBefore {
		t.Fatalf("expected simulated contention burn rate (%v) < baseline (%v)", burnAfter, burnBefore)
	}
	// Negative gain must trigger cooldown blocking immediate 3rd job.
	if bm.CanAdmitAdditional("node-1", t0.Add(55*time.Second)) {
		t.Fatalf("expected saturation cooldown after negative delta B_node")
	}
	// After cooldown expires, CanAdmitAdditional becomes true again (unless scaling back).
	bm.UnregisterJob("j2", true, 100)
	if !bm.CanAdmitAdditional("node-1", t0.Add(65*time.Second)) {
		t.Fatalf("expected CanAdmitAdditional=true after cooldown elapsed and drained to target")
	}
}

func TestSelectBestQueuedJobMixesComplementaryWork(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	now := time.Now()

	// Node already running a heavy CPU tonemap job.
	activeTM := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1800, WorkloadClass: ClassTonemap}
	sched.burnMeter.RegisterDispatch("running-tm", "local", activeTM, 1800, false, now.Add(-30*time.Second))

	queued := []db.Job{
		{
			ID:           "q-tm-2",
			WorkerType:   db.WorkerGPU,
			TaskDiffJSON: `[{"type":"video_transcode","tonemap_sdr":true}]`,
			QueuedAt:     now.Add(-5 * time.Minute),
		},
		{
			ID:           "q-gpu-clean",
			WorkerType:   db.WorkerGPU,
			TaskDiffJSON: `[{"type":"video_transcode","tonemap_sdr":false}]`,
			QueuedAt:     now.Add(-5 * time.Minute),
		},
	}

	slotOK := func(st db.WorkerType) bool { return st == db.WorkerGPU || st == db.WorkerCPU }
	best, slot, _, _, ok := sched.SelectBestQueuedJob("local", queued, false, slotOK, false, false, true, true, now)
	if !ok {
		t.Fatalf("expected SelectBestQueuedJob to find a candidate")
	}
	if best.ID != "q-gpu-clean" || slot != db.WorkerGPU {
		t.Fatalf("expected clean GPU job to be preferred over stacking a 2nd CPU tonemap, got %s (%s)", best.ID, slot)
	}
}

func TestClusterAndNodeStatusReasons(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	now := time.Now()

	if got := sched.ClusterStatusReason(true); got != "Paused by user · No new jobs will start until resumed" {
		t.Fatalf("expected paused cluster reason, got %q", got)
	}
	if got := sched.NodeStatusReason("local", false, false, "scheduled_off", WorkerCounts{GPU: 2}, now); got != "Off schedule now · Finishing current jobs only" {
		t.Fatalf("expected scheduled off reason, got %q", got)
	}

	// Single heavy 4K tonemap running at optimalCap=1.
	tm := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1800, WorkloadClass: ClassTonemap}
	sched.burnMeter.RegisterDispatch("j-tm", "local", tm, 1800, false, now.Add(-45*time.Second))
	sched.burnMeter.mu.Lock()
	sched.burnMeter.optimalCap["local"] = 1
	sched.burnMeter.mu.Unlock()

	if got := sched.NodeStatusReason("local", false, false, "active", WorkerCounts{GPU: 4, CPU: 4, IO: 4}, now); got != "Holding at 1 workers (best speed) · Re-checking +1 soon" {
		t.Fatalf("expected optimal 1 worker reason, got %q", got)
	}

	// Pending probe on remote node.
	sched.burnMeter.RegisterDispatch("r-1", "remote-1", tm, 1800, true, now)
	sched.burnMeter.RegisterDispatch("r-2", "remote-1", tm, 1800, true, now)
	if got := sched.NodeStatusReason("remote-1", true, false, "active", WorkerCounts{GPU: 4, CPU: 4, IO: 4}, now); !strings.HasPrefix(got, "Testing +1 worker now") {
		t.Fatalf("expected probing reason, got %q", got)
	}
}

func TestCPUOverflowJobModelsCPUContentionAndSlowerSoloWork(t *testing.T) {
	wm := NewWorkModel()
	gpuFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	cpuOverflowFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, OnCPUOverflow: true, WorkloadClass: ClassVideoCPU}

	gpuWork := wm.EstimateSoloWorkSec("local", gpuFeat)
	cpuWork := wm.EstimateSoloWorkSec("local", cpuOverflowFeat)
	if cpuWork <= gpuWork*2 {
		t.Fatalf("expected CPU-overflowed video work (%v) to significantly exceed GPU work (%v)", cpuWork, gpuWork)
	}

	mix := ActiveMix{TotalJobs: 1, ActiveVideo: 1, ActiveCPUVideo: 1}
	fv := BuildFeatureVector(cpuOverflowFeat, mix, false, 0)
	if fv[9] != 0 {
		t.Fatalf("expected CPU-overflowed video job to have 0 GPU contention feature, got %v", fv[9])
	}
	if fv[10] <= 0 {
		t.Fatalf("expected CPU-overflowed video job to contribute to CPU contention feature, got %v", fv[10])
	}
}

func TestScheduleCPUZeroBlocksCPUJobsAndOverflow(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	slotOK := func(st db.WorkerType) bool { return st == db.WorkerGPU } // CPU=0

	cpuAndTonemapOnly := []db.Job{
		{ID: "q-audio", WorkerType: db.WorkerCPU, TaskDiffJSON: `[{"type":"audio_filter"}]`, QueuedAt: now},
		{ID: "q-tm", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode","tonemap_sdr":true}]`, QueuedAt: now},
		{ID: "q-gpu-audio", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"},{"type":"audio_filter"}]`, QueuedAt: now},
	}
	if best, _, _, _, ok := sched.SelectBestQueuedJob("local", cpuAndTonemapOnly, false, slotOK, true, true, false, true, now); ok {
		t.Fatalf("expected CPU=0 schedule to block CPU/tonemap/audio jobs when OpenCL unavailable, got %s", best.ID)
	}

	// OpenCL-capable node can run non-DV5 HDR tonemap on GPU even when CPU=0.
	sched.SetNodeOpenCLTonemap("gpu-node", true)
	if best, slot, _, _, ok := sched.SelectBestQueuedJob("gpu-node", cpuAndTonemapOnly, true, slotOK, true, true, false, true, now); !ok || best.ID != "q-tm" || slot != db.WorkerGPU {
		t.Fatalf("expected OpenCL-capable GPU node to allow non-DV5 tonemap when CPU=0, got ok=%v id=%s slot=%s", ok, best.ID, slot)
	}

	pureGPU := append(cpuAndTonemapOnly, db.Job{
		ID: "q-pure-gpu", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now,
	})
	best, slot, _, _, ok := sched.SelectBestQueuedJob("local", pureGPU, false, slotOK, true, true, false, true, now)
	if !ok || best.ID != "q-pure-gpu" || slot != db.WorkerGPU {
		t.Fatalf("expected pure GPU job to run when GPU>0 and CPU=0, got ok=%v id=%s slot=%s", ok, best.ID, slot)
	}
}

func TestOverflowPrefersLightestJobsOverHeavy4K(t *testing.T) {
	store, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("HEVC", "{}")
	lib, _ := store.CreateLibrary("Movies", []string{"/media"}, prof.ID, false, false)

	heavyMF := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/80gb_4k.mkv",
		SizeBytes:   80 * 1024 * 1024 * 1024,
		MtimeNS:     1,
		FFprobeJSON: `{"format":{"duration":"7200"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"color_transfer":"smpte2084"}]}`,
		Status:      db.FileStatusQueued,
	}
	lightMF := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/500mb_720p.mkv",
		SizeBytes:   500 * 1024 * 1024,
		MtimeNS:     2,
		FFprobeJSON: `{"format":{"duration":"1200"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1280,"height":720}]}`,
		Status:      db.FileStatusQueued,
	}
	_ = store.UpsertMediaFile(heavyMF)
	_ = store.UpsertMediaFile(lightMF)

	sched := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	now := time.Now()
	queued := []db.Job{
		{ID: "heavy-4k", FileID: heavyMF.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode","tonemap_sdr":true}]`, QueuedAt: now},
		{ID: "light-720p", FileID: lightMF.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now},
	}

	// Only CPU slot is free (GPU busy): CPU overflow must pick the 500MB 720p job, NOT the 80GB 4K tonemap.
	cpuOnlySlot := func(st db.WorkerType) bool { return st == db.WorkerCPU }
	bestOverflow, slotOverflow, _, _, ok := sched.SelectBestQueuedJob("local", queued, false, cpuOnlySlot, true, false, true, true, now)
	if !ok || bestOverflow.ID != "light-720p" || slotOverflow != db.WorkerCPU {
		t.Fatalf("expected CPU overflow to pick light-720p, got ok=%v id=%s slot=%s", ok, bestOverflow.ID, slotOverflow)
	}

	// When native GPU slot is free: GPU must pick the heavy 80GB 4K job first (LPT).
	gpuSlot := func(st db.WorkerType) bool { return st == db.WorkerGPU }
	bestNative, slotNative, _, _, ok := sched.SelectBestQueuedJob("local", queued, false, gpuSlot, true, false, true, true, now)
	if !ok || bestNative.ID != "heavy-4k" || slotNative != db.WorkerGPU {
		t.Fatalf("expected native GPU to pick heavy-4k, got ok=%v id=%s slot=%s", ok, bestNative.ID, slotNative)
	}
}

func TestWorkModelPersistsAcrossSchedulerRestarts(t *testing.T) {
	store, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	sched1 := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	tm := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1800, WorkloadClass: ClassTonemap}
	fv := BuildFeatureVector(tm, ActiveMix{TotalJobs: 1, ActiveVideo: 1, ActiveTonemap: 1}, false, 0)
	for i := 0; i < 4; i++ {
		sched1.workModel.ObserveGain("kyles-pc", fv, -0.8)
	}
	sched1.workModel.ObserveCompletion("kyles-pc", tm, 3600)
	predBefore := sched1.workModel.PredictGain("kyles-pc", fv)
	soloBefore := sched1.workModel.EstimateSoloWorkSec("kyles-pc", tm)
	sched1.Wait(time.Second)

	// New scheduler sharing same DB must restore learned weights and solo scale.
	sched2 := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	predAfter := sched2.workModel.PredictGain("kyles-pc", fv)
	soloAfter := sched2.workModel.EstimateSoloWorkSec("kyles-pc", tm)
	if predAfter != predBefore {
		t.Fatalf("expected persisted PredictGain %v, got %v", predBefore, predAfter)
	}
	if soloAfter != soloBefore {
		t.Fatalf("expected persisted EstimateSoloWorkSec %v, got %v", soloBefore, soloAfter)
	}

	// ResetAutoScaleState must also clear WorkModel weights in memory and DB.
	if err := sched2.ResetAutoScaleState(); err != nil {
		t.Fatalf("ResetAutoScaleState: %v", err)
	}
	sched3 := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "ffmpeg", "ffprobe")
	if got := sched3.workModel.EstimateSoloWorkSec("kyles-pc", tm); got == soloBefore {
		t.Fatalf("expected ResetAutoScaleState to reset soloScale, still got %v", got)
	}
}

func TestOpenCLTonemapModelAndStatusReasons(t *testing.T) {
	wm := NewWorkModel()
	cpuTM := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1800, WorkloadClass: ClassTonemap}
	gpuTM := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, Megapixels: 8.29, DurationSec: 1800, HasOpenCLTonemap: true, WorkloadClass: ClassTonemap}
	dv5TM := JobFeatures{HasVideoTranscode: 1, HasTonemap: 1, IsDV5: 1, Megapixels: 8.29, DurationSec: 1800, HasOpenCLTonemap: true, WorkloadClass: ClassTonemap}

	if gpuWork, cpuWork := wm.EstimateSoloWorkSec("n", gpuTM), wm.EstimateSoloWorkSec("n", cpuTM); gpuWork >= cpuWork*0.5 {
		t.Fatalf("expected OpenCL GPU tonemap solo work (%v) to be much faster than CPU tonemap (%v)", gpuWork, cpuWork)
	}
	if dv5Work, cpuWork := wm.EstimateSoloWorkSec("n", dv5TM), wm.EstimateSoloWorkSec("n", cpuTM); dv5Work != cpuWork {
		t.Fatalf("expected DV5 to fall back to CPU tonemap work (%v), got %v", cpuWork, dv5Work)
	}

	cpuMix := ActiveMix{TotalJobs: 1, ActiveVideo: 1, ActiveTonemap: 1, ActiveCPUTonemap: 1}
	gpuMix := ActiveMix{TotalJobs: 1, ActiveVideo: 1, ActiveTonemap: 1, ActiveCPUTonemap: 0}
	if fv := BuildFeatureVector(gpuTM, gpuMix, false, 0); fv[10] != 0 {
		t.Fatalf("expected OpenCL tonemap to have 0 CPU contention feature, got %v", fv[10])
	}
	if fv := BuildFeatureVector(cpuTM, cpuMix, false, 0); fv[10] <= 0 {
		t.Fatalf("expected CPU tonemap to contribute to CPU contention feature, got %v", fv[10])
	}

	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	sched.SetNodeOpenCLTonemap("gpu-node", true)
	// With 2 active OpenCL tonemaps and saturation on weight[8], worstIdx==8 must report GPU sweating, not CPU.
	sched.burnMeter.RegisterDispatch("j-gpu-tm1", "gpu-node", gpuTM, 400, true, now)
	sched.burnMeter.RegisterDispatch("j-gpu-tm2", "gpu-node", gpuTM, 400, true, now)
	delete(sched.burnMeter.probes, "j-gpu-tm2")
	sched.burnMeter.mu.Lock()
	sched.burnMeter.optimalCap["gpu-node"] = 2
	sched.burnMeter.mu.Unlock()
	if got := sched.NodeStatusReason("gpu-node", true, false, "active", WorkerCounts{GPU: 4, CPU: 4, IO: 2}, now); !strings.HasPrefix(got, "Holding at 2 workers (best speed)") {
		t.Fatalf("expected optimal cap status reason, got %q", got)
	}

	schedCPU := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	schedCPU.SetNodeOpenCLTonemap("cpu-node", false)
	schedCPU.burnMeter.RegisterDispatch("j-cpu-tm1", "cpu-node", cpuTM, 1800, true, now)
	schedCPU.burnMeter.RegisterDispatch("j-cpu-tm2", "cpu-node", cpuTM, 1800, true, now)
	delete(schedCPU.burnMeter.probes, "j-cpu-tm2")
	schedCPU.burnMeter.mu.Lock()
	schedCPU.burnMeter.optimalCap["cpu-node"] = 2
	schedCPU.burnMeter.mu.Unlock()
	if got := schedCPU.NodeStatusReason("cpu-node", true, false, "active", WorkerCounts{GPU: 4, CPU: 4, IO: 2}, now); !strings.HasPrefix(got, "Holding at 2 workers (best speed)") {
		t.Fatalf("expected optimal cap status reason, got %q", got)
	}

	// Single local OpenCL tonemap below cap reports running 1 job.
	sched2 := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	sched2.SetNodeOpenCLTonemap("gpu-node", true)
	sched2.burnMeter.RegisterDispatch("j-local-tm", "gpu-node", gpuTM, 400, false, now)
	if got := sched2.NodeStatusReason("gpu-node", false, false, "active", WorkerCounts{GPU: 4, CPU: 4, IO: 2}, now); got != "Running 1 job now · Ready to add +1 when queued" {
		t.Fatalf("expected running 1 job status reason, got %q", got)
	}
}

func TestCPUOnlyNodeBackfillsGPUJobsWhenAllowed(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.CPUProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	slotOK := func(st db.WorkerType) bool { return st == db.WorkerCPU } // GPU=0, CPU=1
	queued := []db.Job{
		{ID: "q-gpu-1", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now},
	}
	best, slot, feat, _, ok := sched.SelectBestQueuedJob("local", queued, false, slotOK, true, false, true, false, now)
	if !ok || best.ID != "q-gpu-1" || slot != db.WorkerCPU || !feat.OnCPUOverflow {
		t.Fatalf("expected CPU-only node with allowCPUForGPU to backfill q-gpu-1 on CPU slot, got ok=%v id=%s slot=%s overflow=%v", ok, best.ID, slot, feat.OnCPUOverflow)
	}
}

func TestBurnMeterExploresAfterExploreIntervalEvenWhenPredictedNegative(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	gpuFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	sched.burnMeter.RegisterDispatch("j1", "anuhea", gpuFeat, 300, true, now)
	// Node is held at optimalCap=1 after a failed +1 probe.
	sched.burnMeter.mu.Lock()
	sched.burnMeter.optimalCap["anuhea"] = 1
	sched.burnMeter.nextExploreAt["anuhea"] = now.Add(probeExploreInterval)
	sched.burnMeter.mu.Unlock()

	slotOK := func(st db.WorkerType) bool { return st == db.WorkerGPU }
	queued := []db.Job{{ID: "j2", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now}}

	// Immediately after dispatch: blocked because optimalCap=1 and backoff hasn't elapsed.
	if _, _, _, _, ok := sched.SelectBestQueuedJob("anuhea", queued, true, slotOK, false, false, true, true, now.Add(5*time.Second)); ok {
		t.Fatal("expected immediate admission to be blocked while held at optimalCap=1")
	}

	// After backoff elapses: admits best candidate to run AIMD +1 probe.
	best, slot, _, _, ok := sched.SelectBestQueuedJob("anuhea", queued, true, slotOK, false, false, true, true, now.Add(probeExploreInterval+time.Second))
	if !ok || best.ID != "j2" || slot != db.WorkerGPU {
		t.Fatalf("expected AIMD +1 probe after backoff, got ok=%v id=%s slot=%s", ok, best.ID, slot)
	}
}

func TestActiveBurnRateByNode(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	sched.burnMeter.RegisterDispatch("j1", "local", feat, 120.0, false, now)
	sched.burnMeter.RegisterDispatch("j2", "local", feat, 80.0, false, now)
	sched.burnMeter.RegisterDispatch("j3", "anuhea", feat, 300.0, true, now)

	sched.burnMeter.mu.Lock()
	sched.burnMeter.active["j1"].BurnEMA = 1.25
	sched.burnMeter.active["j2"].BurnEMA = 0.75
	sched.burnMeter.active["j3"].BurnEMA = 2.40
	sched.burnMeter.mu.Unlock()

	got := sched.ActiveBurnRateByNode()
	if got["local"] != 2.0 {
		t.Fatalf("expected local burn rate=2.0, got %v", got["local"])
	}
	if got["anuhea"] != 2.40 {
		t.Fatalf("expected anuhea burn rate=2.40, got %v", got["anuhea"])
	}

	sched.burnMeter.UnregisterJob("j1", true, 10)
	got = sched.ActiveBurnRateByNode()
	if got["local"] != 0.75 {
		t.Fatalf("expected local burn rate=0.75 after unregister, got %v", got["local"])
	}
}

func TestNodeStatusReasonScaleBack(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(true)
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	sched.burnMeter.RegisterDispatch("j1", "anuhea", feat, 200, true, now)
	sched.burnMeter.mu.Lock()
	sched.burnMeter.active["j1"].BurnEMA = 1.0
	sched.burnMeter.mu.Unlock()

	sched.burnMeter.RegisterDispatch("j2", "anuhea", feat, 200, true, now.Add(time.Second))

	// Simulate failed +1 probe on j2 (total burn stayed 1.0 -> delta=0.0) -> enters cooldown & sets scaleBackTarget = 1.
	sched.burnMeter.mu.Lock()
	sched.burnMeter.active["j1"].BurnEMA = 0.5
	sched.burnMeter.active["j2"].BurnEMA = 0.5
	sched.burnMeter.active["j2"].Samples = 5
	sched.burnMeter.mu.Unlock()
	sched.burnMeter.SampleAndEvaluateProbes(nil, now.Add(probeSettleDuration+2*time.Second))

	// ShouldExplore and CanAdmitAdditional must be blocked while scaling back (> target 1), even after cooldown.
	if sched.burnMeter.ShouldExplore("anuhea", now.Add(probeExploreInterval+time.Minute)) {
		t.Fatal("expected ShouldExplore=false while scaleBackTarget is active")
	}
	if sched.burnMeter.CanAdmitAdditional("anuhea", now.Add(probeSettleDuration+probeFailCooldown+5*time.Second)) {
		t.Fatal("expected CanAdmitAdditional=false while scaleBackTarget is active")
	}

	caps := WorkerCounts{GPU: 4, CPU: 2, IO: 1}
	msgCooldown := sched.NodeStatusReason("anuhea", true, false, "active", caps, now.Add(probeSettleDuration+3*time.Second))
	if !strings.HasPrefix(msgCooldown, "Scaling down now · +1 worker didn't improve speed") {
		t.Fatalf("expected cooldown scale-back message, got %q", msgCooldown)
	}

	// After cooldown expires, while 2 jobs are still running (> target 1), should still report scaling back.
	msgAfterCooldown := sched.NodeStatusReason("anuhea", true, false, "active", caps, now.Add(probeSettleDuration+probeFailCooldown+5*time.Second))
	if msgAfterCooldown != "Scaling down to 1 workers as current jobs finish" {
		t.Fatalf("expected post-cooldown scale-back message, got %q", msgAfterCooldown)
	}

	// Once j2 finishes and count drops to target (1), scale-back clears.
	sched.burnMeter.UnregisterJob("j2", true, 120)
	msgDrained := sched.NodeStatusReason("anuhea", true, false, "active", caps, now.Add(probeSettleDuration+probeFailCooldown+10*time.Second))
	if msgDrained == msgCooldown || msgDrained == msgAfterCooldown {
		t.Fatalf("expected scale-back message to clear after draining to target, got %q", msgDrained)
	}
}

func TestBurnMeterUsesPerNodeDeltaIgnoringOtherNodes(t *testing.T) {
	bm := NewBurnMeter(NewWorkModel())
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	bm.RegisterDispatch("a1", "anuhea", feat, 200, true, now)
	bm.RegisterDispatch("k1", "kyles-pc", feat, 200, true, now)
	bm.mu.Lock()
	bm.active["a1"].BurnEMA = 1.0
	bm.active["k1"].BurnEMA = 1.0
	bm.mu.Unlock()

	// Dispatch +1 on kyles-pc (BaselineBurn for kyles-pc = 1.0).
	bm.RegisterDispatch("k2", "kyles-pc", feat, 200, true, now.Add(time.Second))

	// Anuhea spikes from 1.0 to 3.0, while kyles-pc stays flat at 0.5 + 0.5 = 1.0.
	bm.mu.Lock()
	bm.active["a1"].BurnEMA = 3.0
	bm.active["k1"].BurnEMA = 0.5
	bm.active["k2"].BurnEMA = 0.5
	bm.active["k2"].Samples = 5
	bm.mu.Unlock()

	bm.SampleAndEvaluateProbes(nil, now.Add(probeSettleDuration+2*time.Second))
	if bm.CanAdmitAdditional("kyles-pc", now.Add(probeSettleDuration+3*time.Second)) {
		t.Fatal("expected kyles-pc to enter cooldown despite Anuhea spiking")
	}
}

func TestCancelAndPruneInactiveClearsGhostBurnMeterJobs(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(true)
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	// Register two remote jobs on anuhea and simulate scaleBackTarget=1.
	sched.burnMeter.RegisterDispatch("remote-1", "anuhea", feat, 200, true, now)
	sched.burnMeter.RegisterDispatch("remote-2", "anuhea", feat, 200, true, now)
	sched.burnMeter.mu.Lock()
	sched.burnMeter.scaleBackTarget["anuhea"] = 1
	sched.burnMeter.mu.Unlock()

	// CancelJob on a remote job (not in activeCancels) must immediately unregister it from BurnMeter.
	sched.CancelJob("remote-2")
	if got := sched.ClusterStatusReason(false); got == "Running steadily now at 0.00 work/s · 2 active jobs" {
		t.Fatalf("expected remote-2 to be unregistered on CancelJob, got %q", got)
	}
	if !sched.burnMeter.CanAdmitAdditional("anuhea", now.Add(time.Second)) {
		t.Fatal("expected CanAdmitAdditional=true after remote-2 cancelled down to target=1")
	}

	// PruneInactive must clear any remaining ghost job not in DB running set after 5s grace.
	sched.burnMeter.PruneInactive(map[string]struct{}{}, now.Add(6*time.Second))
	if got := sched.ClusterStatusReason(false); got != "Idle · Waiting for queued jobs" {
		t.Fatalf("expected quiet cluster status after PruneInactive, got %q", got)
	}
}

func TestNVENCSessionCapBlocksGPUAndReportsStatus(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	sched.SetIntelligentQueuing(true)
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	sched.burnMeter.RegisterDispatch("g1", "kyles-pc", feat, 200, true, now)
	sched.burnMeter.RegisterDispatch("g2", "kyles-pc", feat, 200, true, now)

	sched.burnMeter.RecordNVENCSessionLimit("kyles-pc", 2, now)
	if !sched.burnMeter.AtNVENCSessionCap("kyles-pc", now.Add(time.Second)) {
		t.Fatal("expected AtNVENCSessionCap=true when 2 GPU jobs are active and cap=2")
	}

	sched.burnMeter.UnregisterJob("g2", false, 1)
	if sched.burnMeter.AtNVENCSessionCap("kyles-pc", now.Add(2*time.Second)) {
		t.Fatal("expected AtNVENCSessionCap=false after dropping to 1 active GPU job (< cap 2)")
	}
	if sched.burnMeter.AtNVENCSessionCap("kyles-pc", now.Add(nvencCapTTL+time.Second)) {
		t.Fatal("expected AtNVENCSessionCap=false after nvencCapTTL expires")
	}
}

func TestVSRSubtitleRemovalFailsEarlyWhenNoSubsDetected(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "vsr.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("Default", "{}")
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{"/media"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	mf := &db.MediaFile{
		LibraryID: lib.ID,
		Path:      "/media/clean_movie.mkv",
		SizeBytes: 1024,
		Status:    db.FileStatusQueued,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/process" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"ok":false,"subtitles_detected":false,"detected_frames":0,"sampled_frames":20,"error":"no burned-in subtitles detected"}`))
	}))
	defer srv.Close()

	_ = store.SetAppSetting("vsr_sidecar_url", srv.URL)
	job := &db.Job{
		ID:                "vsr-job-1",
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		WorkerType:        db.WorkerGPU,
		ProfileVersion:    1,
		TaskDiffJSON:      `[{"type":"subtitle_removal","target_format":"sttn"}]`,
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	}
	if err := store.CreateJob(job); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	sched := New(store, nil, config.Config{CacheDir: t.TempDir()}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	sched.runSubtitleRemovalJob(context.Background(), *job)

	failed, err := store.ListJobsByStatus(db.JobStatusFailed, 10)
	if err != nil || len(failed) != 1 || failed[0].ID != "vsr-job-1" {
		t.Fatalf("expected vsr-job-1 to fail when no subs detected, got %+v (err=%v)", failed, err)
	}
	if failed[0].ErrorSummary != "no burned-in subtitles detected" {
		t.Fatalf("unexpected error summary: %q", failed[0].ErrorSummary)
	}
}

func TestSelectBestQueuedJobRespectsManualPriority(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "ffprobe")
	now := time.Now()
	slotOK := func(st db.WorkerType) bool { return st == db.WorkerGPU }

	queued := []db.Job{
		{ID: "normal-old", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now.Add(-4 * time.Hour), Priority: 0},
		{ID: "bumped-new", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now, Priority: 10},
		{ID: "bumped-top", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now, Priority: 20},
	}

	best, _, _, _, ok := sched.SelectBestQueuedJob("local", queued, false, slotOK, false, false, true, true, now)
	if !ok || best.ID != "bumped-top" {
		t.Fatalf("expected bumped-top (Priority=20) to win over normal-old, got ok=%v id=%s", ok, best.ID)
	}
}

func TestBurnMeterSymmetricExitProbeLearnsContention(t *testing.T) {
	bm := NewBurnMeter(nil)
	now := time.Now()
	feat := JobFeatures{HasVideoTranscode: 1, WorkloadClass: ClassVideoGPU}

	bm.RegisterDispatch("j1", "node-a", feat, 200, true, now)
	bm.RegisterDispatch("j2", "node-a", feat, 200, true, now.Add(time.Second))

	// Resolve admission probe positively first, then fast-forward past probeExploreInterval.
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 0.6
	bm.active["j2"].BurnEMA = 0.6
	bm.active["j2"].Samples = 5
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, now.Add(probeSettleDuration+2*time.Second))

	exitAt := now.Add(probeExploreInterval + 10*time.Second)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 0.45
	bm.active["j2"].BurnEMA = 0.45
	bm.active["j2"].LastSampleAt = exitAt
	bm.mu.Unlock()

	// j2 finishes naturally (N=2 -> N=1). Should trigger a 10s -1 exit probe.
	bm.UnregisterJob("j2", true, 120)
	if bm.CanAdmitAdditional("node-a", exitAt.Add(time.Second)) {
		t.Fatal("expected CanAdmitAdditional=false while -1 exit probe is settling")
	}

	// After j2 exits, j1 alone speeds up to 1.0 (faster than 0.45+0.45=0.90 combined!).
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 1.0
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, exitAt.Add(probeSettleDuration+time.Second))

	// Observed gain of having j2 was 0.90 - 1.00 = -0.10 <= minAdmissionGain -> cooldown engaged.
	if bm.CanAdmitAdditional("node-a", exitAt.Add(probeSettleDuration+2*time.Second)) {
		t.Fatal("expected cooldown after -1 exit probe showed N-1 burned faster than N")
	}
}

func TestRequeueAfterSubtitleRemovalQueuesRemainingProfileTasks(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	specJSON := `{"video":{"mode":"allow_list","codecs":["hevc"]},"container":{"target":"mkv"}}`
	prof, err := store.CreateProfile("HEVC", specJSON)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	libDir := t.TempDir()
	lib, err := store.CreateLibrary("Movies", []string{libDir}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	mediaPath := filepath.Join(libDir, "Digger (2026).mkv")
	if err := os.WriteFile(mediaPath, []byte("fake"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	ffprobeJSON := `{"format":{"format_name":"matroska,webm"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        mediaPath,
		SizeBytes:   4,
		FFprobeJSON: ffprobeJSON,
		Status:      db.FileStatusSuccess,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	sched := New(store, nil, config.Config{CacheDir: t.TempDir()}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	sched.requeueAfterSubtitleRemoval(context.Background(), *mf, *lib, mediaPath)

	queued, err := store.ListJobsByStatus(db.JobStatusQueued, 10)
	if err != nil {
		t.Fatalf("ListJobsByStatus: %v", err)
	}
	if len(queued) != 1 || queued[0].FileID != mf.ID {
		t.Fatalf("expected 1 requeued transcode job for file %d, got %+v", mf.ID, queued)
	}
	if profile.IsSubtitleRemovalTaskJSON(queued[0].TaskDiffJSON) {
		t.Fatalf("expected normal profile transcode task, got subtitle removal: %s", queued[0].TaskDiffJSON)
	}
}

func TestBurnMeterAIMDExponentialBackoffAndSteadyStepDown(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	bm := sched.burnMeter
	now := time.Unix(10000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	slotOK := func(st db.WorkerType) bool { return st == db.WorkerGPU }
	queued := []db.Job{{ID: "q1", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now}}

	// Start at N=2 with 30s rolling burn rate = 2.0 work/s.
	bm.RegisterDispatch("j1", "node-x", feat, 300, true, now)
	bm.RegisterDispatch("j2", "node-x", feat, 300, true, now.Add(time.Second))
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 1.0
	bm.active["j2"].BurnEMA = 1.0
	bm.active["j2"].Samples = 5
	bm.mu.Unlock()
	for i := 0; i <= 30; i += 5 {
		bm.SampleAndEvaluateProbes(nil, now.Add(time.Duration(2+i)*time.Second))
	}

	// Probe N=3: total burn rate drops to 1.2 (< 2.0, fast-abort at 18s) -> optimalCap=2, exponential backoff 15m.
	t3 := now.Add(40 * time.Second)
	bm.RegisterDispatch("j3", "node-x", feat, 300, true, t3)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 0.4
	bm.active["j2"].BurnEMA = 0.4
	bm.active["j3"].BurnEMA = 0.4
	bm.active["j3"].Samples = 5
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, t3.Add(probeFastAbortAfter))
	if got := bm.OptimalCap("node-x"); got != 2 {
		t.Fatalf("expected optimalCap=2 after N=3 fast-abort, got %d", got)
	}

	// j3 finishes -> N returns to 2. Holds at optimalCap=2 while same jobs are running (even at 4m),
	// then unlocks +1 re-check after a job completes, refills, and settles for 45s.
	bm.UnregisterJob("j3", false, 30)
	if _, _, _, _, ok := sched.SelectBestQueuedJob("node-x", queued, true, slotOK, false, false, true, true, t3.Add(4*time.Minute)); ok {
		t.Fatal("expected node-x to stay at optimalCap=2 until a job completes")
	}
	bm.mu.Lock()
	bm.active["j2"].LastSampleAt = t3.Add(4 * time.Minute)
	bm.mu.Unlock()
	bm.UnregisterJob("j2", true, 180)
	bm.RegisterDispatch("j2b", "node-x", feat, 300, true, t3.Add(4*time.Minute+time.Second))
	if _, _, _, _, ok := sched.SelectBestQueuedJob("node-x", queued, true, slotOK, false, false, true, true, t3.Add(4*time.Minute+35*time.Second)); ok {
		t.Fatal("expected node-x to hold at optimalCap=2 while replacement job settles")
	}
	if _, slot, _, _, ok := sched.SelectBestQueuedJob("node-x", queued, true, slotOK, false, false, true, true, t3.Add(4*time.Minute+50*time.Second)); !ok || slot != db.WorkerGPU {
		t.Fatal("expected +1 re-check to unlock after a job finished and settled")
	}
	bm.UnregisterJob("j2b", false, 0)
	bm.RegisterDispatch("j2", "node-x", feat, 300, true, t3.Add(3*time.Minute+3*time.Second))

	// Simulate steady-state throughput at N=2 dropping from 2.0 to 1.0 (>22% drop) -> AIMD steps optimalCap down to 1!
	tSteady := t3.Add(4 * time.Minute)
	bm.mu.Lock()
	bm.concurrencyEnteredAt["node-x"] = tSteady
	bm.bestSteadyBurn["node-x"] = 2.0
	bm.active["j1"].BurnEMA = 0.5
	bm.active["j2"].BurnEMA = 0.5
	bm.mu.Unlock()
	for i := 12; i <= 52; i += 4 {
		bm.SampleAndEvaluateProbes(nil, tSteady.Add(time.Duration(i)*time.Second))
	}
	if got := bm.OptimalCap("node-x"); got != 1 {
		t.Fatalf("expected AIMD steady-state step-down to optimalCap=1, got %d", got)
	}
}

func TestAdoptRunningJobTracksWorkRateWithoutFakeSpike(t *testing.T) {
	wm := NewWorkModel()
	bm := NewBurnMeter(wm)
	tr := progress.NewTracker()
	t0 := time.Unix(20000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1000, WorkloadClass: ClassVideoGPU}

	// Simulate an already-running remote job at 45% when the server restarts.
	tr.Set("r-survive", progress.Info{Percent: 45.0, Stage: "Transcoding"})
	bm.AdoptRunningJob("r-survive", "anuhea", feat, 1000, true, 45.0, t0)

	// Next tick 10s later at 46% (+1% in 10s on 1000s work = 1.0 work/s, not a 45%->46% jump from 0%).
	tr.Set("r-survive", progress.Info{Percent: 46.0, Stage: "Transcoding"})
	burn := bm.SampleAndEvaluateProbes(tr, t0.Add(10*time.Second))
	if burn < 0.9 || burn > 1.1 {
		t.Fatalf("expected adopted job burn rate ~1.0 work/s, got %v", burn)
	}
}

func TestBurnMeterFastAbortOnSevereThroughputDrop(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	bm := sched.burnMeter
	now := time.Unix(30000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	bm.RegisterDispatch("j1", "node-fast", feat, 300, true, now)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 10.0
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, now.Add(5*time.Second))

	// Add j2, causing severe thrashing (10.0 -> 4.0 work/s). Should fast-abort at 18s without waiting 35s.
	t2 := now.Add(10 * time.Second)
	bm.RegisterDispatch("j2", "node-fast", feat, 300, true, t2)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 2.0
	bm.active["j2"].BurnEMA = 2.0
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, t2.Add(probeFastAbortAfter))

	if got := bm.OptimalCap("node-fast"); got != 1 {
		t.Fatalf("expected fast-abort to lock optimalCap=1 at %v, got %d", probeFastAbortAfter, got)
	}
}

func TestBurnMeterThermalTaperBelowPrevBaselineStepsDown(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	bm := sched.burnMeter
	now := time.Unix(40000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	// N=1 steady at 10.0 work/s.
	bm.RegisterDispatch("j1", "node-th", feat, 300, true, now)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 10.0
	bm.mu.Unlock()
	for i := 5; i <= 25; i += 5 {
		bm.SampleAndEvaluateProbes(nil, now.Add(time.Duration(i)*time.Second))
	}

	// N=2 initially boosts to 11.0 work/s at 30s (+10% > +5%), so +1 probe passes.
	t2 := now.Add(30 * time.Second)
	bm.RegisterDispatch("j2", "node-th", feat, 300, true, t2)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 5.5
	bm.active["j2"].BurnEMA = 5.5
	bm.active["j2"].Samples = 5
	bm.optimalCap["node-th"] = 2
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, t2.Add(probeSettleDuration+time.Second))

	// After 65s at N=2, GPU thermally tapers from 11.0 down to 9.2 work/s (< 10.0 * 1.02).
	// Even though 9.2 is not >22% below 11.0, it is below N=1's 10.0 baseline -> steps down to optimalCap=1!
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 4.6
	bm.active["j2"].BurnEMA = 4.6
	bm.mu.Unlock()
	for i := 45; i <= 75; i += 5 {
		bm.SampleAndEvaluateProbes(nil, t2.Add(time.Duration(i)*time.Second))
	}
	if got := bm.OptimalCap("node-th"); got != 1 {
		t.Fatalf("expected thermal taper below N=1 baseline to step optimalCap down to 1, got %d", got)
	}
}

func TestBurnMeterPersistsCapsAcrossRestartsAndProgressiveGainBar(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	s1 := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	now := time.Unix(50000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	// N=2 steady at 10.0, N=3 only gains +6% (10.6 < 10.8 required 8% bar at 3 workers) -> optimalCap=2.
	s1.burnMeter.RegisterDispatch("j1", "anuhea", feat, 300, true, now)
	s1.burnMeter.RegisterDispatch("j2", "anuhea", feat, 300, true, now.Add(time.Second))
	s1.burnMeter.mu.Lock()
	s1.burnMeter.active["j1"].BurnEMA = 5.0
	s1.burnMeter.active["j2"].BurnEMA = 5.0
	s1.burnMeter.active["j2"].Samples = 5
	s1.burnMeter.mu.Unlock()
	for i := 0; i <= 30; i += 5 {
		s1.burnMeter.SampleAndEvaluateProbes(nil, now.Add(time.Duration(2+i)*time.Second))
	}
	t3 := now.Add(40 * time.Second)
	s1.burnMeter.RegisterDispatch("j3", "anuhea", feat, 300, true, t3)
	s1.burnMeter.mu.Lock()
	s1.burnMeter.active["j1"].BurnEMA = 3.53
	s1.burnMeter.active["j2"].BurnEMA = 3.53
	s1.burnMeter.active["j3"].BurnEMA = 3.54
	s1.burnMeter.active["j3"].Samples = 5
	s1.burnMeter.mu.Unlock()
	s1.burnMeter.SampleAndEvaluateProbes(nil, t3.Add(probeSettleDuration+2*time.Second))
	if got := s1.burnMeter.OptimalCap("anuhea"); got != 2 {
		t.Fatalf("expected +6%% gain at 3 workers to be rejected by +8%% bar (optimalCap=2), got %d", got)
	}

	s1.saveWorkModelState(true, t3.Add(40*time.Second))

	// New scheduler instance loads persisted optimalCap=2 immediately.
	s2 := New(store, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	if got := s2.burnMeter.OptimalCap("anuhea"); got != 2 {
		t.Fatalf("expected persisted optimalCap=2 after restart, got %d", got)
	}
}

func TestBurnMeterInstantRequeueOnFailedProbeAndEarlyStepDown(t *testing.T) {
	bm := NewBurnMeter(nil)
	var requeued []string
	bm.onScaleDownRequeue = func(jobID string) {
		requeued = append(requeued, jobID)
		bm.UnregisterJob(jobID, false, 0)
	}
	now := time.Unix(60000, 0)
	feat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}

	bm.RegisterDispatch("j1", "node-r", feat, 300, true, now)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 10.0
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, now.Add(5*time.Second))

	// j2 fails +1 probe -> j2 is immediately requeued without waiting for j2 to finish.
	t2 := now.Add(10 * time.Second)
	bm.RegisterDispatch("j2", "node-r", feat, 300, true, t2)
	bm.mu.Lock()
	bm.active["j1"].BurnEMA = 3.0
	bm.active["j2"].BurnEMA = 3.0
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, t2.Add(probeFastAbortAfter))

	if len(requeued) != 1 || requeued[0] != "j2" {
		t.Fatalf("expected immediate requeue of failed probe j2, got %v", requeued)
	}
	if bm.HasActiveJob("j2") {
		t.Fatalf("expected j2 to be unregistered after immediate requeue")
	}
}

func TestPerClassAndCPUOverflowProbing(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	bm := sched.burnMeter
	now := time.Unix(20000, 0)
	gpuFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	slotAll := func(st db.WorkerType) bool { return st == db.WorkerGPU || st == db.WorkerCPU }

	// Establish baseline at N=2 GPU video jobs with 2.0 work/s.
	bm.RegisterDispatch("g1", "node-mix", gpuFeat, 300, true, now)
	bm.RegisterDispatch("g2", "node-mix", gpuFeat, 300, true, now.Add(time.Second))
	bm.mu.Lock()
	bm.active["g1"].BurnEMA = 1.0
	bm.active["g2"].BurnEMA = 1.0
	bm.active["g2"].Samples = 5
	bm.mu.Unlock()
	for i := 0; i <= 30; i += 5 {
		bm.SampleAndEvaluateProbes(nil, now.Add(time.Duration(2+i)*time.Second))
	}

	// Probe N=3 with another GPU video job -> fast-abort at 18s -> optimalCap=2, ClassVideoGPU capped at 2.
	t3 := now.Add(40 * time.Second)
	bm.RegisterDispatch("g3", "node-mix", gpuFeat, 300, true, t3)
	bm.mu.Lock()
	bm.active["g1"].BurnEMA = 0.4
	bm.active["g2"].BurnEMA = 0.4
	bm.active["g3"].BurnEMA = 0.4
	bm.active["g3"].Samples = 5
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, t3.Add(probeFastAbortAfter))
	bm.UnregisterJob("g3", false, 18)

	if got := bm.ClassCap("node-mix", ClassVideoGPU); got != 2 {
		t.Fatalf("expected ClassVideoGPU cap=2 after +1 failure, got %d", got)
	}

	// After 45s settle, queued has only a GPU job, but allowCPUForGPU=true lets it probe on CPU overflow!
	tProbe := t3.Add(probeFastAbortAfter + refillSettleDuration + 2*time.Second)
	gpuQueued := []db.Job{{ID: "qg", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now}}

	// With allowCPUForGPU=false, GPU job stays blocked by ClassVideoGPU backoff.
	if _, _, _, _, ok := sched.SelectBestQueuedJob("node-mix", gpuQueued, true, slotAll, false, false, true, true, tProbe); ok {
		t.Fatal("expected ClassVideoGPU to remain blocked when allowCPUForGPU=false")
	}

	// With allowCPUForGPU=true, SelectBestQueuedJob picks the GPU job on WorkerCPU (OnCPUOverflow / ClassVideoCPU).
	best, slot, feat, _, ok := sched.SelectBestQueuedJob("node-mix", gpuQueued, true, slotAll, true, false, true, true, tProbe)
	if !ok || best.ID != "qg" || slot != db.WorkerCPU || !feat.OnCPUOverflow || feat.WorkloadClass != ClassVideoCPU {
		t.Fatalf("expected CPU overflow probe (ClassVideoCPU on WorkerCPU), got ok=%v id=%s slot=%s overflow=%v class=%s",
			ok, best.ID, slot, feat.OnCPUOverflow, feat.WorkloadClass)
	}

	// Simulate that CPU overflow probe improving total work/s (2.0 -> 2.6)!
	bm.RegisterDispatch("qg", "node-mix", feat, 600, true, tProbe)
	bm.mu.Lock()
	bm.active["g1"].BurnEMA = 1.0
	bm.active["g2"].BurnEMA = 1.0
	bm.active["qg"].BurnEMA = 0.6
	bm.active["qg"].Samples = 5
	bm.mu.Unlock()
	bm.SampleAndEvaluateProbes(nil, tProbe.Add(probeSettleDuration+2*time.Second))

	if got := bm.OptimalCap("node-mix"); got != 3 {
		t.Fatalf("expected optimalCap=3 after complementary CPU overflow succeeded, got %d", got)
	}
	if got := bm.ClassCap("node-mix", ClassVideoGPU); got != 2 {
		t.Fatalf("expected ClassVideoGPU to remain capped at 2, got %d", got)
	}

	// When qg finishes, slot #3 opens back up—make sure ClassVideoGPU cannot steal slot #3 during refill settle.
	bm.mu.Lock()
	bm.active["qg"].LastSampleAt = tProbe.Add(probeSettleDuration + 2*time.Second)
	bm.mu.Unlock()
	bm.UnregisterJob("qg", true, 300)
	tRefill := tProbe.Add(probeSettleDuration + 5*time.Second)
	if _, _, _, _, ok := sched.SelectBestQueuedJob("node-mix", gpuQueued, true, slotAll, false, false, true, true, tRefill); ok {
		t.Fatal("expected ClassVideoGPU to stay capped at 2 during refill so it doesn't steal the complementary slot")
	}
}

func TestBurnShiftAndSafetyReprobeAtOptCapOne(t *testing.T) {
	sched := New(nil, nil, config.Config{}, compiler.NVENCProvider{}, "nonexistent-ffmpeg", "nonexistent-ffprobe")
	bm := sched.burnMeter
	now := time.Unix(30000, 0)
	gpuFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07, DurationSec: 1800, WorkloadClass: ClassVideoGPU}
	slotGPU := func(st db.WorkerType) bool { return st == db.WorkerGPU }
	gpuQueued := []db.Job{{ID: "qg2", WorkerType: db.WorkerGPU, TaskDiffJSON: `[{"type":"video_transcode"}]`, QueuedAt: now}}

	// Node settles at N=1 with optimalCap=1 and ClassVideoGPU marked tried at burn=1.0.
	bm.RegisterDispatch("j1", "node-1", gpuFeat, 300, true, now)
	bm.mu.Lock()
	bm.optimalCap["node-1"] = 1
	bm.triedClassesAtCap["node-1"] = map[WorkloadClass]bool{ClassVideoGPU: true}
	bm.triedAtBurn["node-1"] = 1.0
	bm.triedExhaustedAt["node-1"] = now
	bm.active["j1"].BurnEMA = 0.5 // Work/s dropped 50% (>22% drop)!
	bm.mu.Unlock()

	// Before steady-state samples accumulate, ClassVideoGPU is blocked.
	if _, _, _, _, ok := sched.SelectBestQueuedJob("node-1", gpuQueued, true, slotGPU, false, false, true, true, now.Add(refillSettleDuration+2*time.Second)); ok {
		t.Fatal("expected ClassVideoGPU to stay blocked before steady-state shift is sampled")
	}

	// Sample steady state after 45s at 0.5 work/s -> workShifted triggers and resets triedClassesAtCap!
	tSample := now.Add(probeSettleDuration + 5*time.Second)
	for i := 0; i < 4; i++ {
		bm.SampleAndEvaluateProbes(nil, tSample.Add(time.Duration(i*5)*time.Second))
	}
	if _, slot, _, _, ok := sched.SelectBestQueuedJob("node-1", gpuQueued, true, slotGPU, false, false, true, true, tSample.Add(20*time.Second)); !ok || slot != db.WorkerGPU {
		t.Fatal("expected +1 probe to unlock at optimalCap=1 after work/s dropped >22%")
	}

	// Now test 10m safety reprobe when work/s stays flat (1.0 == 1.0).
	tFlat := tSample.Add(30 * time.Second)
	bm.mu.Lock()
	bm.triedClassesAtCap["node-1"] = map[WorkloadClass]bool{ClassVideoGPU: true}
	bm.triedAtBurn["node-1"] = 0.5
	bm.triedExhaustedAt["node-1"] = tFlat
	bm.mu.Unlock()
	tSafety := tFlat.Add(safetyReprobeInterval + time.Second)
	bm.SampleAndEvaluateProbes(nil, tSafety)
	if _, slot, _, _, ok := sched.SelectBestQueuedJob("node-1", gpuQueued, true, slotGPU, false, false, true, true, tSafety.Add(time.Second)); !ok || slot != db.WorkerGPU {
		t.Fatal("expected +1 probe to unlock after 10m safetyReprobeInterval")
	}
}
