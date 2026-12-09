package watcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/scheduler"
)

func TestStabilityWindowDelaysChangingFile(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(filePath, []byte("part1"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	var triggered []string
	w, err := New(Options{
		StabilityWindow: 100 * time.Millisecond,
		PollInterval:    500 * time.Millisecond,
	}, func(_ context.Context, _ int64, p string) {
		triggered = append(triggered, p)
	})
	if err != nil {
		t.Fatalf("New watcher: %v", err)
	}
	defer w.fsWatcher.Close()

	t0 := time.Now()
	info1, _ := os.Stat(filePath)
	w.RecordObservation(1, filePath, info1.Size(), info1.ModTime().UnixNano(), t0)

	// Not stable yet at +50ms.
	w.FlushStable(context.Background(), t0.Add(50*time.Millisecond))
	if len(triggered) != 0 {
		t.Fatalf("expected 0 triggers before stability window, got %v", triggered)
	}

	// File grows -> resets stability timer.
	if err := os.WriteFile(filePath, []byte("part1-part2"), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	info2, _ := os.Stat(filePath)
	t1 := t0.Add(60 * time.Millisecond)
	w.RecordObservation(1, filePath, info2.Size(), info2.ModTime().UnixNano(), t1)

	// Still shouldn't trigger at t0 + 110ms because it changed at t1 (t0 + 60ms).
	w.FlushStable(context.Background(), t0.Add(110*time.Millisecond))
	if len(triggered) != 0 {
		t.Fatalf("expected stability reset after growth, got %v", triggered)
	}

	// At t1 + 110ms, it is stable and should trigger once.
	w.FlushStable(context.Background(), t1.Add(110*time.Millisecond))
	if len(triggered) != 1 || triggered[0] != filePath {
		t.Fatalf("expected 1 trigger for %q, got %v", filePath, triggered)
	}
}

func TestWatcherRealTimeDiscoveryUpdatesQueue(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH; skipping real-time watcher+queue integration test")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH; skipping real-time watcher+queue integration test")
	}

	mediaDir := t.TempDir()
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("HEVC", `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("LiveLib", []string{mediaDir}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	sched := scheduler.New(store, nil, cfg, compiler.CPUProvider{}, ffmpegPath, ffprobePath)

	w, err := New(Options{
		StabilityWindow: 60 * time.Millisecond,
		PollInterval:    100 * time.Millisecond,
	}, func(wctx context.Context, libraryID int64, _ string) {
		l, err := store.GetLibrary(libraryID)
		if err != nil || !l.Enabled {
			return
		}
		if _, err := scanner.ScanLibrary(wctx, store, *l, ffprobePath); err == nil {
			_, _ = sched.EnqueueLibrary(*l)
		}
	})
	if err != nil {
		t.Fatalf("watcher.New: %v", err)
	}
	w.SetLibraries([]db.Library{*lib})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	// Drop a non-compliant h264 file into the watched directory in real time.
	clipPath := filepath.Join(mediaDir, "realtime-drop.mkv")
	if out, err := exec.Command(
		ffmpegPath, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24",
		"-c:v", "libx264", clipPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg sample failed: %v\n%s", err, string(out))
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		queued, err := store.ListEnrichedJobsByStatus(db.JobStatusQueued, false, 10)
		if err == nil && len(queued) == 1 && queued[0].FilePath == clipPath {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	queued, _ := store.ListEnrichedJobsByStatus(db.JobStatusQueued, false, 10)
	t.Fatalf("expected real-time watcher to enqueue %q into queue, got %+v", clipPath, queued)
}

func TestFindLibraryForPathRejectsSiblingDirs(t *testing.T) {
	w := &Watcher{
		libraries: []db.Library{
			{ID: 1, Name: "TV", Enabled: true, Paths: []string{filepath.FromSlash("/media/Libraries/TV")}},
			{ID: 2, Name: "Movies", Enabled: true, Paths: []string{filepath.FromSlash("/media/Libraries/Movies")}},
		},
	}
	if _, ok := w.findLibraryForPath(filepath.FromSlash("/media/Downloads/radarr/movie.mkv")); ok {
		t.Fatal("expected sibling directory /media/Downloads/radarr/movie.mkv not to match any library")
	}
	if libID, ok := w.findLibraryForPath(filepath.FromSlash("/media/Libraries/Movies/Predator.mkv")); !ok || libID != 2 {
		t.Fatalf("expected Movies (id=2), got id=%d ok=%v", libID, ok)
	}
}

func TestWatcherOnRemovedAndPollPrune(t *testing.T) {
	root := t.TempDir()
	keepFile := filepath.Join(root, "keep.mkv")
	delFile := filepath.Join(root, "sub", "delete.mkv")
	_ = os.MkdirAll(filepath.Dir(delFile), 0o755)
	_ = os.WriteFile(keepFile, []byte("keep"), 0o644)
	_ = os.WriteFile(delFile, []byte("del"), 0o644)

	w, err := New(Options{
		StabilityWindow: 50 * time.Millisecond,
		PollInterval:    50 * time.Millisecond,
	}, nil)
	if err != nil {
		t.Fatalf("New watcher: %v", err)
	}

	var mu sync.Mutex
	var removedPaths []string
	var prunedLibID int64
	var lastSeen map[string]struct{}

	w.SetOnRemoved(func(_ context.Context, libraryID int64, path string) {
		mu.Lock()
		defer mu.Unlock()
		removedPaths = append(removedPaths, path)
	})
	w.SetOnPollPrune(func(_ context.Context, libraryID int64, seen map[string]struct{}) {
		mu.Lock()
		defer mu.Unlock()
		prunedLibID = libraryID
		lastSeen = seen
	})
	w.SetLibraries([]db.Library{{ID: 7, Name: "Movies", Enabled: true, Paths: []string{root}}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	// Seed a pending candidate and verify Remove deletes candidate & invokes SetOnRemoved.
	w.RecordObservation(7, delFile, 3, 1, time.Now())
	time.Sleep(150 * time.Millisecond)
	_ = os.Remove(delFile)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		gotRemoved := len(removedPaths) > 0
		gotPruned := prunedLibID == 7 && lastSeen != nil
		_, keepPresent := lastSeen[keepFile]
		_, delPresent := lastSeen[delFile]
		mu.Unlock()
		if gotRemoved && gotPruned && keepPresent && !delPresent {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected watcher remove + poll prune to run; removedPaths=%v prunedLibID=%d lastSeen=%v", removedPaths, prunedLibID, lastSeen)
}

func TestFlushStableDoesNotRetriggerUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "unchanged.mkv")
	if err := os.WriteFile(filePath, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, _ := os.Stat(filePath)

	calls := 0
	w, err := New(Options{
		StabilityWindow: 50 * time.Millisecond,
		PollInterval:    500 * time.Millisecond,
	}, func(_ context.Context, _ int64, _ string) {
		calls++
	})
	if err != nil {
		t.Fatalf("New watcher: %v", err)
	}
	defer w.fsWatcher.Close()

	t0 := time.Now()
	w.RecordObservation(1, filePath, info.Size(), info.ModTime().UnixNano(), t0)
	w.FlushStable(context.Background(), t0.Add(100*time.Millisecond))
	if calls != 1 {
		t.Fatalf("expected 1 trigger after initial stability, got %d", calls)
	}

	// Re-observing the same unchanged size+mtime on subsequent polls must not re-queue/re-scan.
	t1 := t0.Add(2 * time.Second)
	w.RecordObservation(1, filePath, info.Size(), info.ModTime().UnixNano(), t1)
	w.FlushStable(context.Background(), t1.Add(100*time.Millisecond))
	if calls != 1 {
		t.Fatalf("expected unchanged file not to re-trigger, got %d calls", calls)
	}
}
