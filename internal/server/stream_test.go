package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/scheduler"
)

func TestStreamFileEndpoint(t *testing.T) {
	mediaDir := t.TempDir()
	videoPath := filepath.Join(mediaDir, "clip.mp4")
	content := []byte("0123456789abcdef-video-bytes")
	if err := os.WriteFile(videoPath, content, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Port:      8484,
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
		LogsDir:   t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", "{}")
	lib, _ := store.CreateLibrary("Movies", []string{mediaDir}, prof.ID, true, false)
	mf := &db.MediaFile{
		LibraryID: lib.ID,
		Path:      videoPath,
		SizeBytes: int64(len(content)),
		Status:    db.FileStatus("done"),
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatal(err)
	}

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "", "")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/api/files/"+strconv.FormatInt(mf.ID, 10)+"/stream", nil)
	req.Header.Set("Range", "bytes=0-9")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "0123456789" {
		t.Fatalf("got range body %q, want %q", rec.Body.String(), "0123456789")
	}
	if got := rec.Header().Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("got Content-Type %q, want video/mp4", got)
	}

	recMissing := httptest.NewRecorder()
	handler.ServeHTTP(recMissing, httptest.NewRequest(http.MethodGet, "/api/files/999999/stream", nil))
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing file, got %d", recMissing.Code)
	}
}
