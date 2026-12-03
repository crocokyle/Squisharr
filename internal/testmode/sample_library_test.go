package testmode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildSampleTemplates(t *testing.T) {
	tplCPU := buildSampleTemplates("/media", 1800, false)
	if len(tplCPU) != 14 {
		t.Fatalf("expected 14 templates, got %d", len(tplCPU))
	}
	if !strings.Contains(strings.Join(tplCPU[0].Args, " "), "libx264") {
		t.Fatalf("expected libx264 when useNVENC=false, got %v", tplCPU[0].Args)
	}

	tplGPU := buildSampleTemplates("/media", 1800, true)
	if len(tplGPU) != 14 {
		t.Fatalf("expected 14 templates, got %d", len(tplGPU))
	}
	if !strings.Contains(strings.Join(tplGPU[0].Args, " "), "h264_nvenc") {
		t.Fatalf("expected h264_nvenc when useNVENC=true, got %v", tplGPU[0].Args)
	}
}

func TestGenerateSampleLibraryValidation(t *testing.T) {
	if _, err := GenerateSampleLibrary(context.Background(), SampleLibraryOptions{OutDir: ""}, nil); err == nil {
		t.Fatal("expected error for empty OutDir")
	}
	if _, err := GenerateSampleLibrary(context.Background(), SampleLibraryOptions{OutDir: "/"}, nil); err == nil {
		t.Fatal("expected error for root OutDir")
	}
}

func TestGenerateSampleLibraryWithFFmpeg(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH; skipping live sample library generation test")
	}

	dir := t.TempDir()
	staleFile := filepath.Join(dir, "stale.txt")
	if err := os.WriteFile(staleFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	count, err := GenerateSampleLibrary(context.Background(), SampleLibraryOptions{
		OutDir:      dir,
		DurationSec: 1,
		TotalCount:  6,
		MaxParallel: 2,
		FFmpegPath:  ffmpegPath,
	}, nil)
	if err != nil {
		t.Fatalf("GenerateSampleLibrary: %v", err)
	}
	if count != 6 {
		t.Fatalf("expected 6 files generated, got %d", count)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale.txt to be cleaned, got err=%v", err)
	}
	for _, sub := range []string{"Movies", "TV", "Anime"} {
		if st, err := os.Stat(filepath.Join(dir, sub)); err != nil || !st.IsDir() {
			t.Fatalf("expected subdirectory %s to exist", sub)
		}
	}
}
