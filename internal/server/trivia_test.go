package server

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/preview"
	"github.com/crocokyle/Squisharr/internal/scheduler"
)

func writeDummyJPEG(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 80, G: 120, B: 160, A: 255})
		}
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTriviaUnlockRequiresTenScreenshots(t *testing.T) {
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

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "", "")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	prof, _ := store.CreateProfile("P", "{}")
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, true, false)

	addCompletedWithShot := func(idx int) {
		mf := &db.MediaFile{
			LibraryID: lib.ID,
			Path:      fmt.Sprintf("/movies/Sample Film %d (2020)/Sample Film %d (2020).mkv", idx, idx),
			SizeBytes: 1024,
			Status:    db.FileStatus("done"),
		}
		if err := store.UpsertMediaFile(mf); err != nil {
			t.Fatal(err)
		}
		jobID := fmt.Sprintf("job-%02d", idx)
		if err := store.CreateJob(&db.Job{
			ID:             jobID,
			FileID:         mf.ID,
			LibraryID:      lib.ID,
			WorkerType:     db.WorkerCPU,
			ProfileVersion: 1,
			Status:         db.JobStatusSuccess,
			QueuedAt:       time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		_, afterPath := preview.PreviewPaths(cfg.ConfigDir, jobID)
		writeDummyJPEG(t, afterPath)
	}

	for i := 1; i <= 3; i++ {
		addCompletedWithShot(i)
	}

	recStatus := httptest.NewRecorder()
	handler.ServeHTTP(recStatus, httptest.NewRequest(http.MethodGet, "/api/trivia/status", nil))
	if recStatus.Code != http.StatusOK {
		t.Fatalf("status HTTP %d", recStatus.Code)
	}
	var st struct {
		Unlocked      bool `json:"unlocked"`
		ReadyCount    int  `json:"ready_count"`
		RequiredCount int  `json:"required_count"`
	}
	_ = json.Unmarshal(recStatus.Body.Bytes(), &st)
	if st.Unlocked || st.ReadyCount != 3 || st.RequiredCount != 10 {
		t.Fatalf("unexpected locked status: %+v", st)
	}

	recRound := httptest.NewRecorder()
	handler.ServeHTTP(recRound, httptest.NewRequest(http.MethodGet, "/api/trivia/round?difficulty=medium", nil))
	var roundLocked struct {
		Unlocked  bool            `json:"unlocked"`
		Questions []triviaQuestion `json:"questions"`
	}
	_ = json.Unmarshal(recRound.Body.Bytes(), &roundLocked)
	if roundLocked.Unlocked || len(roundLocked.Questions) != 0 {
		t.Fatalf("expected locked round with 0 questions, got %+v", roundLocked)
	}

	for i := 4; i <= 10; i++ {
		addCompletedWithShot(i)
	}

	recStatus2 := httptest.NewRecorder()
	handler.ServeHTTP(recStatus2, httptest.NewRequest(http.MethodGet, "/api/trivia/status", nil))
	_ = json.Unmarshal(recStatus2.Body.Bytes(), &st)
	if !st.Unlocked || st.ReadyCount != 10 {
		t.Fatalf("expected unlocked with 10, got %+v", st)
	}

	recRound2 := httptest.NewRecorder()
	handler.ServeHTTP(recRound2, httptest.NewRequest(http.MethodGet, "/api/trivia/round?difficulty=medium", nil))
	_ = json.Unmarshal(recRound2.Body.Bytes(), &roundLocked)
	if !roundLocked.Unlocked || len(roundLocked.Questions) != 10 {
		t.Fatalf("expected unlocked round with 10 questions, got unlocked=%v len=%d", roundLocked.Unlocked, len(roundLocked.Questions))
	}
}
