package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/server"
	"github.com/crocokyle/Squisharr/internal/version"
	"github.com/crocokyle/Squisharr/internal/watcher"
	"google.golang.org/grpc"
)

func main() {
	serverLogBuf := logs.NewRingBuffer(2 << 20)
	log.SetOutput(io.MultiWriter(os.Stderr, serverLogBuf))

	cfg := config.Load()
	log.Printf("Starting Squisharr v%s (http=:%d, grpc=:%d, config=%s, db=%s, cache=%s, logs=%s)",
		version.Version, cfg.Port, cfg.GRPCPort, cfg.ConfigDir, cfg.DBPath, cfg.CacheDir, cfg.LogsDir)

	for _, dir := range []string{cfg.ConfigDir, cfg.CacheDir, cfg.LogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("failed to create directory %s: %v", dir, err)
		}
	}

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("failed to open database %s: %v", cfg.DBPath, err)
	}
	log.Printf("Opened database %s", cfg.DBPath)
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
		log.Printf("NVENC unavailable, using CPU encoder provider: %v", err)
	}

	sched := scheduler.New(store, logStore, cfg, enc, "ffmpeg", "ffprobe")
	if recovered, err := sched.RecoverOnStartup(); err != nil {
		log.Printf("startup recovery warning: %v", err)
	} else {
		log.Printf("Startup recovery complete (interrupted_jobs=%d)", recovered)
	}

	// Start scheduler worker dispatch loop.
	go sched.Start(ctx)

	// Start real-time folder watcher + NFS/SMB polling fallback with 30s stability check.
	fw, err := watcher.New(watcher.Options{
		StabilityWindow: 30 * time.Second,
		PollInterval:    60 * time.Second,
	}, func(wctx context.Context, libraryID int64, path string) {
		lib, err := store.GetLibrary(libraryID)
		if err != nil || !lib.Enabled {
			return
		}
		if _, err := scanner.ScanLibrary(wctx, store, *lib, "ffprobe"); err == nil {
			_, _ = sched.EnqueueLibrary(*lib)
		}
	})
	if err != nil {
		log.Printf("folder watcher init warning: %v", err)
	} else {
		fw.SetOnRemoved(func(_ context.Context, libraryID int64, path string) {
			if removed, err := store.DeleteMediaFileByPathOrDir(libraryID, path); err != nil {
				log.Printf("folder watcher delete cleanup warning for %s: %v", path, err)
			} else if removed > 0 {
				log.Printf("Folder watcher removed %d queued job(s) for deleted path %s", removed, path)
			}
		})
		fw.SetOnPollPrune(func(_ context.Context, libraryID int64, seen map[string]struct{}) {
			if pruned, err := store.PruneMissingFilesForLibrary(libraryID, seen); err != nil {
				log.Printf("folder watcher prune warning for library %d: %v", libraryID, err)
			} else if pruned > 0 {
				log.Printf("Folder watcher pruned %d queued job(s) for deleted files in library %d", pruned, libraryID)
			}
		})
		if libs, err := store.ListLibraries(); err != nil {
			log.Printf("folder watcher library load warning: %v", err)
		} else {
			log.Printf("Folder watcher initialized (%d libraries); registering watches in background", len(libs))
			fw.SetLibraries(libs)
		}
		go func() {
			if err := fw.Run(ctx); err != nil {
				log.Printf("folder watcher stopped: %v", err)
			}
		}()
	}

	// Start gRPC remote node hub & 20s heartbeat recovery monitor.
	hub := nodegrpc.NewHub(cfg.CacheDir, func(nodeID string) {
		log.Printf("Remote node %q missed heartbeat timeout; recovering node jobs", nodeID)
		if recovered, err := sched.RecoverNodeJobs(nodeID); err != nil {
			log.Printf("remote node %q recovery warning: %v", nodeID, err)
		} else if recovered > 0 {
			log.Printf("Recovered %d interrupted job(s) from remote node %q", recovered, nodeID)
		}
	})
	hub.SetHTTPPort(cfg.Port)
	hub.SetStore(store)
	hub.SetJobCallbacks(sched.ClaimRemoteJob, sched.CompleteRemoteJob)
	hub.SetProgressCallback(sched.ReportRemoteProgress)
	go hub.MonitorHeartbeats(ctx, 20*time.Second)

	grpcSrv := grpc.NewServer()
	nodegrpc.RegisterGRPC(grpcSrv, hub)
	if lis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GRPCPort)); err != nil {
		log.Printf("gRPC listener warning on :%d: %v", cfg.GRPCPort, err)
	} else {
		go func() {
			log.Printf("Squisharr gRPC node hub listening on :%d", cfg.GRPCPort)
			if err := grpcSrv.Serve(lis); err != nil {
				log.Printf("gRPC server stopped: %v", err)
			}
		}()
		defer grpcSrv.GracefulStop()
	}

	apiSrv := server.New(cfg, store, logStore, sched, enc, hub)
	apiSrv.SetServerLogBuffer(serverLogBuf)
	if fw != nil {
		apiSrv.SetOnLibrariesChanged(func() {
			if libs, err := store.ListLibraries(); err == nil {
				fw.SetLibraries(libs)
			}
		})
	}
	apiSrv.StartStartupScans(ctx)
	srvHandler := apiSrv.Handler()
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           srvHandler,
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
	sched.Wait(5 * time.Second)
}
