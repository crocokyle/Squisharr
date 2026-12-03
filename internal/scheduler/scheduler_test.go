package scheduler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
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
