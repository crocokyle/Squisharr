package scanner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
)

func TestIsMediaFile(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/media/movie.mkv", true},
		{"/media/show.MP4", true},
		{"/media/.hidden.mkv", false},
		{"/media/movie.squisharr.tmp.mkv", false},
		{"/media/poster.jpg", false},
	}
	for _, tc := range cases {
		if got := IsMediaFile(tc.path); got != tc.want {
			t.Errorf("IsMediaFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestProbeMetadataHelpers(t *testing.T) {
	raw := `{
		"format": {"format_name": "matroska,webm", "duration": "120.5"},
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "hevc", "width": 3840, "height": 2160, "color_transfer": "smpte2084", "side_data_list": [{"side_data_type": "DOVI configuration record", "dv_profile": 5}]},
			{"index": 1, "codec_type": "audio", "codec_name": "eac3", "channels": 6, "tags": {"language": "ENG"}}
		]
	}`
	var res ProbeResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res.DurationSeconds() != 120.5 {
		t.Fatalf("unexpected duration: %v", res.DurationSeconds())
	}
	vs := res.VideoStreams()
	if len(vs) != 1 || !vs[0].IsHDR() || vs[0].DolbyVisionProfile() != 5 {
		t.Fatalf("unexpected video stream HDR/DV detection: %+v", vs)
	}
	as := res.AudioStreams()
	if len(as) != 1 || as[0].Language() != "eng" {
		t.Fatalf("unexpected audio language: %+v", as)
	}
}

func TestScanLibraryWithFFprobe(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH; skipping live ffprobe integration test")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH; skipping live ffprobe integration test")
	}

	mediaDir := t.TempDir()
	samplePath := filepath.Join(mediaDir, "sample.mp4")
	cmd := exec.Command(
		ffmpegPath, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=1000:duration=1",
		"-c:v", "libx264", "-c:a", "aac",
		samplePath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate sample clip failed: %v\n%s", err, string(out))
	}

	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("Default", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("TestLib", []string{mediaDir}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	ctx := context.Background()
	stats1, err := ScanLibrary(ctx, store, *lib, ffprobePath)
	if err != nil {
		t.Fatalf("ScanLibrary 1: %v", err)
	}
	if stats1.Scanned != 1 || stats1.Probed != 1 || stats1.Cached != 0 {
		t.Fatalf("unexpected first scan stats: %+v", stats1)
	}

	// Second scan should hit SQLite cache and skip ffprobe.
	stats2, err := ScanLibrary(ctx, store, *lib, ffprobePath)
	if err != nil {
		t.Fatalf("ScanLibrary 2: %v", err)
	}
	if stats2.Scanned != 1 || stats2.Probed != 0 || stats2.Cached != 1 {
		t.Fatalf("unexpected second scan stats: %+v", stats2)
	}
}

func TestScanLibrarySkipsWhenDisabled(t *testing.T) {
	mediaDir := t.TempDir()
	dummyFile := filepath.Join(mediaDir, "ignored.mkv")
	if err := os.WriteFile(dummyFile, []byte("not-probed"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("Default", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("DisabledLib", []string{mediaDir}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	stats, err := ScanLibrary(context.Background(), store, *lib, "nonexistent-ffprobe")
	if err != nil {
		t.Fatalf("ScanLibrary on disabled library should not error, got: %v", err)
	}
	if stats.Scanned != 0 || stats.Probed != 0 || stats.Cached != 0 || stats.Errors != 0 {
		t.Fatalf("expected zero scan stats for disabled library, got %+v", stats)
	}
	files, err := store.ListMediaFilesByLibrary(lib.ID)
	if err != nil {
		t.Fatalf("ListMediaFilesByLibrary: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("expected 0 media files recorded for disabled library, got %d", len(files))
	}
}
