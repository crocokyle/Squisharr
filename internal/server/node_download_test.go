package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/nodedefaults"
	"github.com/crocokyle/Squisharr/internal/scheduler"
)

func TestDownloadBinaryEmbedsRequestHost(t *testing.T) {
	downloadsDir := t.TempDir()
	binBytes := []byte("fake-linux-node-binary-content")
	if err := os.WriteFile(filepath.Join(downloadsDir, "squisharr-node-linux-amd64"), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Port:         8484,
		GRPCPort:     9494,
		ConfigDir:    t.TempDir(),
		CacheDir:     t.TempDir(),
		LogsDir:      t.TempDir(),
		DownloadsDir: downloadsDir,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "", "")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/api/downloads/squisharr-node-linux-amd64", nil)
	req.Host = "mint-docker-01:8484"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()
	if !bytes.HasPrefix(body, binBytes) {
		t.Fatalf("downloaded binary did not preserve original prefix bytes")
	}
	embedded, ok := nodedefaults.DecodeFromReaderAt(bytes.NewReader(body), int64(len(body)))
	if !ok {
		t.Fatalf("expected embedded defaults trailer in downloaded binary")
	}
	if embedded.ServerURL != "mint-docker-01:9494" {
		t.Fatalf("got embedded ServerURL %q, want %q", embedded.ServerURL, "mint-docker-01:9494")
	}
}
