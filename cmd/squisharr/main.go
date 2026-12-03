package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/web"
)

func main() {
	cfg := config.Load()

	for _, dir := range []string{cfg.ConfigDir, cfg.CacheDir, cfg.LogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("failed to create directory %s: %v", dir, err)
		}
	}

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("failed to open database %s: %v", cfg.DBPath, err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("database close error: %v", err)
		}
	}()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		log.Fatalf("failed to initialize log store: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Detect NVENC hardware encoder; fall back to CPU if unavailable.
	var enc compiler.EncoderProvider = compiler.CPUProvider{}
	if caps, err := (compiler.NVENCProvider{}).Detect(ctx, "ffmpeg"); err == nil && caps.Available {
		enc = compiler.NVENCProvider{}
		log.Printf("Detected NVIDIA NVENC encoder: %v", caps.Codecs)
	} else {
		log.Printf("NVENC unavailable, using CPU encoder provider")
	}

	sched := scheduler.New(store, logStore, cfg, enc, "ffmpeg", "ffprobe")
	if recovered, err := sched.RecoverOnStartup(); err != nil {
		log.Printf("startup recovery warning: %v", err)
	} else if recovered > 0 {
		log.Printf("Recovered %d interrupted running jobs on startup", recovered)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		mode, _ := store.JournalMode()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "ok",
			"port":         cfg.Port,
			"journal_mode": mode,
			"encoder":      enc.Name(),
		})
	})

	mux.HandleFunc("GET /api/libraries", func(w http.ResponseWriter, r *http.Request) {
		libs, err := store.ListLibraries()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, libs)
	})

	mux.HandleFunc("GET /api/profiles", func(w http.ResponseWriter, r *http.Request) {
		profs, err := store.ListProfiles()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, profs)
	})

	for statusPath, jobStatus := range map[string]db.JobStatus{
		"queue":    db.JobStatusQueued,
		"active":   db.JobStatusRunning,
		"success":  db.JobStatusSuccess,
		"failures": db.JobStatusFailed,
	} {
		st := jobStatus
		mux.HandleFunc("GET /api/jobs/"+statusPath, func(w http.ResponseWriter, r *http.Request) {
			jobs, err := store.ListJobsByStatus(st, 200)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, jobs)
		})
	}

	mux.HandleFunc("GET /api/files/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		fileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file id"})
			return
		}
		jobs, err := store.ListJobsForFile(fileID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, jobs)
	})

	mux.Handle("/", web.Handler())

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("Squisharr listening on :%d (config=%s, cache=%s)", cfg.Port, cfg.ConfigDir, cfg.CacheDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down Squisharr...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
