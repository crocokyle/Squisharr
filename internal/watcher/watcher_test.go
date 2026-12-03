package watcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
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
