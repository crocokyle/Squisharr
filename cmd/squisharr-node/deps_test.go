package main

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadAndInstallFFmpegFromZip(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("ffmpeg-master-latest-win64-gpl/bin/" + ffmpegBinaryName())
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := f.Write([]byte("dummy-ffmpeg-binary")); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBuf.Bytes())
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "bin", ffmpegBinaryName())
	if err := downloadAndInstallFFmpeg(context.Background(), srv.URL+"/ffmpeg.zip", dest); err != nil {
		t.Fatalf("downloadAndInstallFFmpeg: %v", err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(got) != "dummy-ffmpeg-binary" {
		t.Fatalf("unexpected binary content: %q", string(got))
	}
}

func TestEnsureFFmpegRespectsEnvOverride(t *testing.T) {
	t.Setenv("FFMPEG_PATH", "/custom/bin/ffmpeg")
	got, err := ensureFFmpeg(context.Background())
	if err != nil {
		t.Fatalf("ensureFFmpeg: %v", err)
	}
	if got != "/custom/bin/ffmpeg" {
		t.Fatalf("expected /custom/bin/ffmpeg, got %q", got)
	}
}
