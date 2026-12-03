package logs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollapseProgress(t *testing.T) {
	var progress strings.Builder
	for i := 1; i <= 45; i++ {
		progress.WriteString(fmt.Sprintf("frame=%d fps=120\r", i))
	}
	raw := "ffmpeg version 7.0\n" + progress.String() + "\nencoded 45 frames"

	collapsed := CollapseProgress(raw, 20)
	lines := strings.Split(collapsed, "\n")
	// Expected: header + frame=1, frame=21, frame=41, frame=45 + footer = 6 lines
	if len(lines) != 6 {
		t.Fatalf("expected 6 lines after collapsing, got %d:\n%s", len(lines), collapsed)
	}
	if lines[0] != "ffmpeg version 7.0" || lines[len(lines)-1] != "encoded 45 frames" {
		t.Fatalf("unexpected header/footer: %v", lines)
	}
}

func TestWriteReadAndPrune(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	now := time.Now()
	var total int64
	for i := 1; i <= 3; i++ {
		rel, size, err := store.WriteJobLog(fmt.Sprintf("job-%d", i), strings.Repeat(fmt.Sprintf("log-line-%d ", i), 50))
		if err != nil {
			t.Fatalf("WriteJobLog %d: %v", i, err)
		}
		total += size
		// Stagger mtime so job-1 is oldest.
		ts := now.Add(time.Duration(i-4) * time.Hour)
		if err := os.Chtimes(filepath.Join(dir, rel), ts, ts); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
	}

	got, err := store.ReadJobLog("job-2.log.gz")
	if err != nil {
		t.Fatalf("ReadJobLog: %v", err)
	}
	if !strings.Contains(got, "log-line-2") {
		t.Fatalf("unexpected log content: %s", got)
	}

	// Prune to keep at most half of total bytes -> should delete oldest logs.
	deleted, err := store.Prune(RetentionPolicy{MaxTotalBytes: total / 2}, now)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if len(deleted) == 0 {
		t.Fatal("expected at least one pruned log file")
	}
	if deleted[0] != "job-1.log.gz" {
		t.Fatalf("expected oldest log job-1.log.gz to be pruned first, got %s", deleted[0])
	}
}
