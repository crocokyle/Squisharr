package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/profiler"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/testmode"
	"github.com/crocokyle/Squisharr/internal/version"
	"github.com/crocokyle/Squisharr/internal/web"
	"github.com/google/uuid"
)

const sessionCookieName = "squisharr_session"

// Server exposes the HTTP API, SSE stream, optional auth, and embedded React UI.
type Server struct {
	cfg      config.Config
	store    *db.DB
	logStore *logs.Store
	sched    *scheduler.Scheduler
	encoder  compiler.EncoderProvider
	hub      *nodegrpc.Hub

	authMu       sync.RWMutex
	authEnabled  bool
	authUsername string
	authPassword string
	sessionKey   []byte

	testMu         sync.RWMutex
	testWorkers    scheduler.WorkerCounts
	testPaused     bool
	testRunning    bool
	testCancel     context.CancelFunc
	testJobCancels map[string]context.CancelFunc

	utilMu      sync.RWMutex
	utilHistory []map[string]any
	cpuSampler  metrics.CPUSampler

	sampleLibMu   sync.RWMutex
	sampleLibProg testmode.SampleLibraryProgress

	onLibsMu           sync.RWMutex
	onLibrariesChanged func()

	scanRunMu    sync.Mutex
	scanMu       sync.RWMutex
	scanState    ScanState
	updateState  updateCheckState
	devSigMu     sync.Mutex
	devSigStatus DevSignatureStatus
	serverLogBuf *logs.RingBuffer

	diskCacheMu sync.Mutex
	diskCache   map[string]*cachedDiskInfo
}

type cachedDiskInfo struct {
	total      uint64
	free       uint64
	driveID    string
	err        error
	fetchedAt  time.Time
	refreshing bool
}

const diskInfoCacheTTL = 30 * time.Second

func (s *Server) getDiskInfoCached(rootPath string) (uint64, uint64, string, error) {
	now := time.Now()
	s.diskCacheMu.Lock()
	if s.diskCache == nil {
		s.diskCache = make(map[string]*cachedDiskInfo)
	}
	entry, ok := s.diskCache[rootPath]
	if ok && now.Sub(entry.fetchedAt) < diskInfoCacheTTL {
		total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
		s.diskCacheMu.Unlock()
		return total, free, driveID, err
	}
	if ok {
		// Serve stale cached disk info immediately while refreshing asynchronously
		// so slow Statfs/Stat syscalls on saturated media mounts never stall HTTP polls.
		total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
		if !entry.refreshing {
			entry.refreshing = true
			go s.refreshDiskInfo(rootPath)
		}
		s.diskCacheMu.Unlock()
		return total, free, driveID, err
	}
	// Cold cache: create placeholder entry and fetch asynchronously, waiting briefly so
	// fast local disks populate on the first request without blocking slow NAS mounts.
	entry = &cachedDiskInfo{refreshing: true}
	s.diskCache[rootPath] = entry
	s.diskCacheMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.refreshDiskInfo(rootPath)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1200 * time.Millisecond):
		return 0, 0, "", fmt.Errorf("disk info pending")
	}

	s.diskCacheMu.Lock()
	entry = s.diskCache[rootPath]
	total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
	s.diskCacheMu.Unlock()
	return total, free, driveID, err
}

func (s *Server) refreshDiskInfo(rootPath string) {
	total, free, driveID, err := fsbrowse.DiskInfo(rootPath)
	s.diskCacheMu.Lock()
	if s.diskCache == nil {
		s.diskCache = make(map[string]*cachedDiskInfo)
	}
	entry, ok := s.diskCache[rootPath]
	if !ok {
		entry = &cachedDiskInfo{}
		s.diskCache[rootPath] = entry
	}
	entry.total = total
	entry.free = free
	entry.driveID = driveID
	entry.err = err
	entry.fetchedAt = time.Now()
	entry.refreshing = false
	s.diskCacheMu.Unlock()
}

// ScanState describes the current or recently completed background library scan.
type ScanState struct {
	Active      bool      `json:"active"`
	LibraryID   int64     `json:"library_id"`
	LibraryName string    `json:"library_name"`
	Scanned     int       `json:"scanned"`
	Total       int       `json:"total"`
	Probed      int       `json:"probed"`
	Cached      int       `json:"cached"`
	Errors      int       `json:"errors"`
	Queued      int       `json:"queued"`
	CurrentFile string    `json:"current_file,omitempty"`
	Done        bool      `json:"done,omitempty"`
	Error       string    `json:"error,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SetServerLogBuffer wires the in-memory ring buffer capturing server log output.
func (s *Server) SetServerLogBuffer(buf *logs.RingBuffer) {
	s.serverLogBuf = buf
}

// SetOnLibrariesChanged registers a callback invoked whenever libraries are created, updated, or deleted.
func (s *Server) SetOnLibrariesChanged(fn func()) {
	s.onLibsMu.Lock()
	s.onLibrariesChanged = fn
	s.onLibsMu.Unlock()
}

func (s *Server) notifyLibrariesChanged(scanLib *db.Library) {
	s.onLibsMu.RLock()
	fn := s.onLibrariesChanged
	s.onLibsMu.RUnlock()
	if fn != nil {
		fn()
	}
	if scanLib != nil && scanLib.Enabled && s.store != nil && s.sched != nil {
		s.startLibraryScan(*scanLib)
	}
}

func (s *Server) startLibraryScan(lib db.Library) {
	if s.store == nil || s.sched == nil || !lib.Enabled {
		return
	}
	go s.runLibraryScanSync(context.Background(), lib)
}

// StartStartupScans resumes scanning and enqueuing for all enabled libraries in the background.
func (s *Server) StartStartupScans(ctx context.Context) {
	if s.store == nil || s.sched == nil {
		return
	}
	go func() {
		libs, err := s.store.ListLibraries()
		if err != nil {
			log.Printf("Startup library scan skipped: list libraries failed: %v", err)
			return
		}
		for _, lib := range libs {
			if !lib.Enabled || ctx.Err() != nil {
				continue
			}
			s.runLibraryScanSync(ctx, lib)
		}
	}()
}

func (s *Server) runLibraryScanSync(ctx context.Context, lib db.Library) {
	if s.store == nil || s.sched == nil || !lib.Enabled {
		return
	}
	s.scanRunMu.Lock()
	defer s.scanRunMu.Unlock()
	log.Printf("Library scan starting for %q (id=%d)", lib.Name, lib.ID)
	if pErr := s.store.PruneOutOfScopeFilesForLibrary(lib.ID, lib.Paths); pErr != nil {
		log.Printf("Prune out-of-scope files warning for %q (id=%d): %v", lib.Name, lib.ID, pErr)
	}
	s.scanMu.Lock()
	s.scanState = ScanState{
		Active:      true,
		LibraryID:   lib.ID,
		LibraryName: lib.Name,
		UpdatedAt:   time.Now().UTC(),
	}
	s.scanMu.Unlock()

	queuedTotal := 0
	// Enqueue any pending files already probed before a prior interruption right away.
	if q, qErr := s.sched.EnqueueLibrary(lib); qErr == nil && q > 0 {
		queuedTotal += q
		s.scanMu.Lock()
		s.scanState.Queued = queuedTotal
		s.scanState.UpdatedAt = time.Now().UTC()
		s.scanMu.Unlock()
	}

	lastProbed := 0
	lastEnqueueAt := time.Now()
	stats, err := scanner.ScanLibraryWithProgress(ctx, s.store, lib, "ffprobe", func(p scanner.ScanProgress) {
		if p.Probed > lastProbed && (p.Probed-lastProbed >= 10 || time.Since(lastEnqueueAt) >= 2*time.Second) {
			lastProbed = p.Probed
			lastEnqueueAt = time.Now()
			if q, qErr := s.sched.EnqueueLibrary(lib); qErr == nil && q > 0 {
				queuedTotal += q
			}
		}
		s.scanMu.Lock()
		s.scanState.Scanned = p.Scanned
		s.scanState.Total = p.Total
		s.scanState.Probed = p.Probed
		s.scanState.Cached = p.Cached
		s.scanState.Errors = p.Errors
		s.scanState.Queued = queuedTotal
		s.scanState.CurrentFile = p.CurrentFile
		s.scanState.UpdatedAt = time.Now().UTC()
		s.scanMu.Unlock()
	})
	var errMsg string
	if err != nil {
		errMsg = err.Error()
		log.Printf("Library scan failed for %q (id=%d): %v", lib.Name, lib.ID, err)
	} else if q, qErr := s.sched.EnqueueLibrary(lib); qErr != nil {
		errMsg = qErr.Error()
		log.Printf("Library enqueue failed for %q (id=%d): %v", lib.Name, lib.ID, qErr)
	} else {
		queuedTotal += q
		log.Printf("Library scan complete for %q (id=%d): scanned=%d, probed=%d, cached=%d, errors=%d, queued=%d",
			lib.Name, lib.ID, stats.Scanned, stats.Probed, stats.Cached, stats.Errors, queuedTotal)
	}
	s.scanMu.Lock()
	s.scanState = ScanState{
		Active:      false,
		Done:        true,
		LibraryID:   lib.ID,
		LibraryName: lib.Name,
		Scanned:     stats.Scanned,
		Total:       s.scanState.Total,
		Probed:      stats.Probed,
		Cached:      stats.Cached,
		Errors:      stats.Errors,
		Queued:      queuedTotal,
		Error:       errMsg,
		UpdatedAt:   time.Now().UTC(),
	}
	s.scanMu.Unlock()
}

// New constructs a Server with all API routes and embedded SPA handler.
func New(cfg config.Config, store *db.DB, logStore *logs.Store, sched *scheduler.Scheduler, encoder compiler.EncoderProvider, hub ...*nodegrpc.Hub) *Server {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	var h *nodegrpc.Hub
	if len(hub) > 0 {
		h = hub[0]
	}
	testWorkers := scheduler.WorkerCounts{GPU: 1, CPU: 1, IO: 1}
	if store != nil {
		if g, c, i, err := store.GetWorkerSettings(true); err == nil {
			testWorkers = scheduler.WorkerCounts{GPU: g, CPU: c, IO: i}
		}
		if sched != nil {
			if ci, err := store.GetAppSetting("local_cache_input"); err == nil && ci == "true" {
				sched.SetCacheInput(true)
			}
			if iq, err := store.GetAppSetting("intelligent_queuing"); err == nil && iq == "false" {
				sched.SetIntelligentQueuing(false)
			}
			if qs, err := store.GetAppSetting("queue_sort"); err == nil && db.IsValidQueueSort(qs) {
				sched.SetQueueSort(qs)
			}
			allowCPU, _ := store.GetAppSetting("local_allow_cpu_for_gpu")
			allowGPU, _ := store.GetAppSetting("local_allow_gpu_for_cpu")
			sched.SetLocalOverflow(allowCPU == "true", allowGPU == "true")
		}
	}
	if h != nil && cfg.DownloadsDir != "" {
		h.SetDownloadsDir(cfg.DownloadsDir)
	}
	srv := &Server{
		cfg:            cfg,
		store:          store,
		logStore:       logStore,
		sched:          sched,
		encoder:        encoder,
		hub:            h,
		authEnabled:    cfg.AuthEnabled,
		authUsername:   cfg.AuthUsername,
		authPassword:   cfg.AuthPassword,
		sessionKey:     key,
		testWorkers:    testWorkers,
		testJobCancels: make(map[string]context.CancelFunc),
	}
	srv.cpuSampler.Sample()
	go srv.sampleUtilizationLoop()
	go srv.startUpdateChecker()
	return srv
}

// Handler returns the root http.Handler with auth middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("GET /api/node-stream/{jobID}", s.handleNodeStream)
	mux.HandleFunc("POST /api/node-upload/{jobID}", s.handleNodeUpload)
	mux.HandleFunc("GET /api/node-update/{filename}", s.handleNodeUpdateDownload)

	// Protected API routes
	api := http.NewServeMux()
	api.HandleFunc("GET /api/profiles", s.handleListProfiles)
	api.HandleFunc("POST /api/profiles", s.handleCreateProfile)
	api.HandleFunc("PUT /api/profiles/{id}", s.handleUpdateProfile)
	api.HandleFunc("DELETE /api/profiles/{id}", s.handleDeleteProfile)

	api.HandleFunc("GET /api/libraries", s.handleListLibraries)
	api.HandleFunc("POST /api/libraries", s.handleCreateLibrary)
	api.HandleFunc("PUT /api/libraries/{id}", s.handleUpdateLibrary)
	api.HandleFunc("DELETE /api/libraries/{id}", s.handleDeleteLibrary)
	api.HandleFunc("POST /api/libraries/{id}/scan", s.handleScanLibrary)
	api.HandleFunc("GET /api/libraries/{id}/treemap", s.handleGetLibraryTreemap)
	api.HandleFunc("GET /api/libraries/scan-status", s.handleGetScanStatus)
	api.HandleFunc("GET /api/fs/browse", s.handleBrowseFS)

	api.HandleFunc("GET /api/workers", s.handleGetWorkers)
	api.HandleFunc("PUT /api/workers", s.handleSetWorkers)
	api.HandleFunc("POST /api/workers/paused", s.handleSetWorkersPaused)
	api.HandleFunc("POST /api/workers/intelligent-queuing", s.handleSetIntelligentQueuing)
	api.HandleFunc("POST /api/workers/queue-sort", s.handleSetQueueSort)
	api.HandleFunc("GET /api/dashboard/stats", s.handleDashboardStatsForMode(false))

	api.HandleFunc("GET /api/jobs/queue", s.handleJobsByStatus(db.JobStatusQueued, false))
	api.HandleFunc("GET /api/jobs/active", s.handleJobsByStatus(db.JobStatusRunning, false))
	api.HandleFunc("GET /api/jobs/success", s.handleJobsByStatus(db.JobStatusSuccess, false))
	api.HandleFunc("GET /api/jobs/failures", s.handleJobsByStatus(db.JobStatusFailed, false))
	api.HandleFunc("GET /api/jobs/complete", s.handleCompleteEntries(false))
	api.HandleFunc("POST /api/jobs/prioritize", s.handlePrioritizeJobs)
	api.HandleFunc("POST /api/jobs/{id}/retry", s.handleRequeueJob)
	api.HandleFunc("POST /api/jobs/{id}/requeue", s.handleRequeueJob)
	api.HandleFunc("POST /api/jobs/requeue-all", s.handleRequeueAll)
	api.HandleFunc("POST /api/jobs/ignore-all", s.handleIgnoreAll)
	api.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancelJob)
	api.HandleFunc("POST /api/jobs/{id}/ignore", s.handleIgnoreJob)
	api.HandleFunc("DELETE /api/jobs/{id}/source", s.handleDeleteJobSource)
	api.HandleFunc("GET /api/jobs/{id}/log", s.handleGetJobLog)
	api.HandleFunc("GET /api/files/{id}/history", s.handleFileHistory)

	api.HandleFunc("GET /api/settings", s.handleGetSettings)
	api.HandleFunc("PUT /api/settings", s.handleUpdateSettings)
	api.HandleFunc("GET /api/dev/library-signatures", s.handleExportLibrarySignatures)
	api.HandleFunc("GET /api/dev/library-signatures/status", s.handleLibrarySignaturesStatus)
	api.HandleFunc("POST /api/dev/library-signatures/generate", s.handleGenerateLibrarySignatures)
	api.HandleFunc("GET /api/dev/failure-logs", s.handleExportFailureLogs)
	api.HandleFunc("GET /api/dev/pprof/profile", s.handleDevPprofProfile)
	api.HandleFunc("GET /api/dev/pprof/heap", s.handleDevPprofHeap)
	api.HandleFunc("GET /api/dev/pprof/goroutine", s.handleDevPprofGoroutine)
	api.HandleFunc("GET /api/dev/pprof/bundle", s.handleDevPprofBundle)
	api.HandleFunc("GET /api/dev/autoscale", s.handleDevAutoScale)
	api.HandleFunc("POST /api/dev/autoscale/reset", s.handleDevAutoScaleReset)
	api.HandleFunc("GET /api/settings/logging", s.handleGetLoggingSettings)
	api.HandleFunc("PUT /api/settings/logging", s.handleUpdateLoggingSettings)
	api.HandleFunc("GET /api/logs/server/export", s.handleExportServerLogs)
	api.HandleFunc("GET /api/logs/node/export", s.handleExportNodeLogs)
	api.HandleFunc("GET /api/test-mode/signatures", s.handleTestModeSignatures)
	api.HandleFunc("POST /api/test-mode/run", s.handleTestModeRun)
	api.HandleFunc("POST /api/test-mode/stop", s.handleTestModeStop)
	api.HandleFunc("POST /api/test-mode/clear", s.handleTestModeClear)
	api.HandleFunc("GET /api/test-mode/sample-library", s.handleSampleLibraryStatus)
	api.HandleFunc("POST /api/test-mode/sample-library", s.handleGenerateSampleLibrary)
	api.HandleFunc("GET /api/test-mode/stats", s.handleDashboardStatsForMode(true))
	api.HandleFunc("GET /api/test-mode/workers", s.handleGetTestWorkers)
	api.HandleFunc("PUT /api/test-mode/workers", s.handleSetTestWorkers)
	api.HandleFunc("POST /api/test-mode/workers/paused", s.handleSetTestWorkersPaused)
	api.HandleFunc("GET /api/test-mode/jobs/queue", s.handleJobsByStatus(db.JobStatusQueued, true))
	api.HandleFunc("GET /api/test-mode/jobs/active", s.handleJobsByStatus(db.JobStatusRunning, true))
	api.HandleFunc("GET /api/test-mode/jobs/success", s.handleJobsByStatus(db.JobStatusSuccess, true))
	api.HandleFunc("GET /api/test-mode/jobs/failures", s.handleJobsByStatus(db.JobStatusFailed, true))
	api.HandleFunc("GET /api/test-mode/jobs/complete", s.handleCompleteEntries(true))
	api.HandleFunc("GET /api/nodes", s.handleListNodes)
	api.HandleFunc("GET /api/nodes/utilization", s.handleNodesUtilization)
	api.HandleFunc("PUT /api/nodes/{id}/workers", s.handleSetNodeWorkers)
	api.HandleFunc("POST /api/nodes/{id}/paused", s.handleSetNodePaused)
	api.HandleFunc("PUT /api/nodes/{id}/cache-dir", s.handleSetNodeCacheDir)
	api.HandleFunc("PUT /api/nodes/{id}/cache-input", s.handleSetNodeCacheInput)
	api.HandleFunc("PUT /api/nodes/{id}/name", s.handleRenameNode)
	api.HandleFunc("DELETE /api/nodes/{id}", s.handleDeleteNode)
	api.HandleFunc("PUT /api/nodes/{id}/auto-update", s.handleSetNodeAutoUpdate)
	api.HandleFunc("PUT /api/nodes/{id}/auto-workers", s.handleSetNodeAutoWorkers)
	api.HandleFunc("PUT /api/nodes/{id}/launch-settings", s.handleSetNodeLaunchSettings)
	api.HandleFunc("PUT /api/nodes/{id}/overflow", s.handleSetNodeOverflow)
	api.HandleFunc("POST /api/nodes/{id}/update", s.handlePushNodeUpdate)
	api.HandleFunc("GET /api/downloads", s.handleListDownloads)
	api.HandleFunc("GET /api/downloads/{filename}", s.handleDownloadBinary)
	api.HandleFunc("POST /api/profiler/run", s.handleRunProfiler)
	api.HandleFunc("GET /api/events", s.handleSSE)

	mux.Handle("/api/", s.requireAuth(api))
	mux.Handle("/", web.Handler())
	return logRequests(mux)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.Method != http.MethodGet || rec.status >= 400 {
			log.Printf("HTTP %s %s -> %d (%s)", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.authMu.RLock()
		enabled := s.authEnabled
		s.authMu.RUnlock()

		if !enabled || s.isAuthenticated(r) {
			next.ServeHTTP(w, r)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
	})
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	expected := s.signToken(s.authUsername)
	return hmac.Equal([]byte(c.Value), []byte(expected))
}

func (s *Server) signToken(username string) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(username))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	mode, _ := s.store.JournalMode()
	encName := "cpu"
	if s.encoder != nil {
		encName = s.encoder.Name()
	}
	latestVer, updateAvail := s.getUpdateInfo()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"version":          version.Version,
		"latest_version":   latestVer,
		"update_available": updateAvail,
		"port":             s.cfg.Port,
		"journal_mode":     mode,
		"encoder":          encName,
	})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	s.authMu.RLock()
	enabled := s.authEnabled
	user := s.authUsername
	s.authMu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       enabled,
		"authenticated": !enabled || s.isAuthenticated(r),
		"username":      user,
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}

	s.authMu.RLock()
	wantUser := s.authUsername
	wantPass := s.authPassword
	s.authMu.RUnlock()

	userOK := subtle.ConstantTimeCompare([]byte(req.Username), []byte(wantUser)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(req.Password), []byte(wantPass)) == 1
	if !userOK || !passOK {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.signToken(wantUser),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   86400 * 7,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "username": wantUser})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	profs, err := s.store.ListProfiles()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if profs == nil {
		profs = []db.TargetProfile{}
	}
	writeJSON(w, http.StatusOK, profs)
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		ConfigJSON string `json:"config_json"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name and config_json required"})
		return
	}
	if req.ConfigJSON == "" {
		req.ConfigJSON = "{}"
	}
	prof, err := s.store.CreateProfile(req.Name, req.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, prof)
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	existing, err := s.store.GetProfile(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "profile not found"})
		return
	}
	var req struct {
		Name       string `json:"name"`
		ConfigJSON string `json:"config_json"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Name == "" {
		req.Name = existing.Name
	}
	if req.ConfigJSON == "" {
		req.ConfigJSON = existing.ConfigJSON
	}
	prof, err := s.store.UpdateProfile(id, req.Name, req.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_ = s.store.ResetProfileFilesForReevaluation(id)
	if s.sched != nil {
		if libs, err := s.store.ListLibraries(); err == nil {
			for _, lib := range libs {
				if lib.ProfileID == id && lib.Enabled {
					_, _ = s.sched.EnqueueLibrary(lib)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, prof)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	if err := s.store.DeleteProfile(id); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot delete profile while it is assigned to a library"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleListLibraries(w http.ResponseWriter, r *http.Request) {
	libs, err := s.store.ListLibraries()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if libs == nil {
		libs = []db.Library{}
	}
	writeJSON(w, http.StatusOK, libs)
}

func normalizeSingleLibraryPath(paths []string) ([]string, bool) {
	var clean []string
	for _, p := range paths {
		if t := strings.TrimSpace(p); t != "" {
			clean = append(clean, t)
		}
	}
	return clean, len(clean) == 1
}

func (s *Server) handleCreateLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name                string   `json:"name"`
		Paths               []string `json:"paths"`
		Enabled             bool     `json:"enabled"`
		ProfileID           int64    `json:"profile_id"`
		AutoDeleteFailures  bool     `json:"auto_delete_failures"`
		ThoroughHealthCheck bool     `json:"thorough_health_check"`
		OutputDir           string   `json:"output_dir"`
		CacheDir            string   `json:"cache_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name, paths, and profile_id required"})
		return
	}
	paths, ok := normalizeSingleLibraryPath(req.Paths)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "exactly one library path is required"})
		return
	}
	lib, err := s.store.CreateLibraryWithDirs(req.Name, paths, req.ProfileID, req.Enabled, req.AutoDeleteFailures, req.OutputDir, req.CacheDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.ThoroughHealthCheck {
		lib.ThoroughHealthCheck = true
		_ = s.store.UpdateLibrary(lib)
	}
	s.notifyLibrariesChanged(lib)
	writeJSON(w, http.StatusCreated, lib)
}

func (s *Server) handleUpdateLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	var req db.Library
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	paths, ok := normalizeSingleLibraryPath(req.Paths)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "exactly one library path is required"})
		return
	}
	req.Paths = paths
	req.ID = id
	prevLib, prevErr := s.store.GetLibrary(id)
	pathsChanged := prevErr == nil && !equalStringSlices(prevLib.Paths, req.Paths)
	if pathsChanged {
		if cerr := s.store.ClearLibraryQueueOnPathChange(id, req.Paths); cerr != nil {
			log.Printf("clear library queue warning for id=%d: %v", id, cerr)
		}
	}
	if err := s.store.UpdateLibrary(&req); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.notifyLibrariesChanged(&req)
	writeJSON(w, http.StatusOK, req)
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i]) != strings.TrimSpace(b[i]) {
			return false
		}
	}
	return true
}

func (s *Server) handleDeleteLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	if err := s.store.DeleteLibrary(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.notifyLibrariesChanged(nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleScanLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	lib, err := s.store.GetLibrary(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	s.startLibraryScan(*lib)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "scanning",
		"library_id": lib.ID,
	})
}

func (s *Server) handleGetScanStatus(w http.ResponseWriter, r *http.Request) {
	s.scanMu.RLock()
	st := s.scanState
	s.scanMu.RUnlock()
	if !st.Active && st.Done && !st.UpdatedAt.IsZero() && time.Since(st.UpdatedAt) > 6*time.Second {
		st = ScanState{}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleGetLibraryTreemap(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	lib, err := s.store.GetLibrary(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	files, err := s.store.ListLibraryTreemapFiles(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var totalBytes int64
	codecBytes := make(map[string]int64)
	normRoots := make([]string, 0, len(lib.Paths))
	for _, rp := range lib.Paths {
		nr := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(rp), "\\", "/"), "/")
		if nr != "" {
			normRoots = append(normRoots, nr)
		}
	}
	for i := range files {
		totalBytes += files[i].SizeBytes
		c := files[i].Codec
		if c == "" {
			c = "unknown"
		}
		codecBytes[c] += files[i].SizeBytes
		np := strings.ReplaceAll(files[i].Path, "\\", "/")
		for _, nr := range normRoots {
			if strings.HasPrefix(np, nr+"/") {
				np = strings.TrimPrefix(np, nr+"/")
				break
			}
		}
		files[i].Path = np
	}
	if files == nil {
		files = []db.TreemapFileEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"library_id":  lib.ID,
		"name":        lib.Name,
		"total_bytes": totalBytes,
		"file_count":  len(files),
		"codec_bytes": codecBytes,
		"files":       files,
	})
}

func (s *Server) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	path := r.URL.Query().Get("path")
	if nodeID == "" || nodeID == "local" {
		res, err := fsbrowse.Browse(path)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	res, err := s.hub.BrowseRemoteNode(r.Context(), nodeID, path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetWorkers(w http.ResponseWriter, r *http.Request) {
	c := s.sched.GetWorkerCounts()
	paused := s.sched.IsPaused()
	if paused && s.hub != nil && s.hub.AnyNodeRunning() {
		paused = false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"gpu":                 c.GPU,
		"cpu":                 c.CPU,
		"io":                  c.IO,
		"paused":              paused,
		"intelligent_queuing": s.sched.GetIntelligentQueuing(),
		"queue_sort":          s.sched.GetQueueSort(),
	})
}

func (s *Server) handleSetWorkers(w http.ResponseWriter, r *http.Request) {
	var counts scheduler.WorkerCounts
	if err := json.NewDecoder(r.Body).Decode(&counts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetWorkerCounts(counts)
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetWorkersPaused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetPaused(req.Paused)
	if s.hub != nil {
		s.hub.SetAllNodesPaused(req.Paused)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetIntelligentQueuing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetIntelligentQueuing(req.Enabled)
	if s.store != nil {
		val := "false"
		if req.Enabled {
			val = "true"
		}
		_ = s.store.SetAppSetting("intelligent_queuing", val)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetQueueSort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sort string `json:"sort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !db.IsValidQueueSort(req.Sort) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid queue sort"})
		return
	}
	s.sched.SetQueueSort(req.Sort)
	if s.store != nil {
		_ = s.store.SetAppSetting("queue_sort", req.Sort)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleGetTestWorkers(w http.ResponseWriter, r *http.Request) {
	s.testMu.RLock()
	c := s.testWorkers
	paused := s.testPaused
	s.testMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"gpu":    c.GPU,
		"cpu":    c.CPU,
		"io":     c.IO,
		"paused": paused,
	})
}

func (s *Server) handleSetTestWorkers(w http.ResponseWriter, r *http.Request) {
	var counts scheduler.WorkerCounts
	if err := json.NewDecoder(r.Body).Decode(&counts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if counts.GPU < 0 {
		counts.GPU = 0
	}
	if counts.CPU < 0 {
		counts.CPU = 0
	}
	if counts.IO < 0 {
		counts.IO = 0
	}
	s.testMu.Lock()
	s.testWorkers = counts
	s.testMu.Unlock()
	if s.store != nil {
		_ = s.store.SaveWorkerSettings(true, counts.GPU, counts.CPU, counts.IO)
	}
	s.handleGetTestWorkers(w, r)
}

func (s *Server) handleSetTestWorkersPaused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.testMu.Lock()
	s.testPaused = req.Paused
	s.testMu.Unlock()
	s.handleGetTestWorkers(w, r)
}

func (s *Server) handleDashboardStatsForMode(isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		granularity := r.URL.Query().Get("granularity")
		if granularity == "" {
			if saved, gErr := s.store.GetAppSetting("job_history_granularity"); gErr == nil && saved != "" {
				granularity = saved
			} else {
				granularity = "minute"
			}
		}
		tzOffset, _ := strconv.Atoi(r.URL.Query().Get("tz_offset"))
		series, err := s.store.GetThroughputStats(granularity, isTest, tzOffset)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if series == nil {
			series = []db.ThroughputPoint{}
		}
		var nodeCaps []db.NodeWorkerCapacity
		var runningETAs map[string]float64
		if s.sched != nil {
			smart := s.sched.GetIntelligentQueuing()
			counts := s.sched.GetWorkerCounts()
			allowCPU, allowGPU := s.sched.GetLocalOverflow()
			hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
			effectiveAuto := smart || s.sched.GetLocalAutoWorkers()
			if effectiveAuto {
				allowCPU = true
				if hasNVENC {
					allowGPU = true
				}
			}
			gpuW := counts.GPU
			if !hasNVENC {
				gpuW = 0
				allowGPU = false
			}
			if s.sched.Tracker != nil {
				snap := s.sched.Tracker.Snapshot()
				runningETAs = make(map[string]float64, len(snap))
				for id, info := range snap {
					if info.ETASec > 0 {
						runningETAs[id] = info.ETASec
					}
				}
			}
			cpuW, ioW := counts.CPU, counts.IO
			if effectiveAuto && len(runningETAs) > 0 {
				eff := s.sched.GetEffectiveNodeWorkers("local", counts, s.sched.GetLocalAutoWorkers(), hasNVENC)
				gpuW, cpuW, ioW = eff.GPU, eff.CPU, eff.IO
			}
			nodeCaps = append(nodeCaps, db.NodeWorkerCapacity{
				NodeID:         "local",
				GPU:            gpuW,
				CPU:            cpuW,
				IO:             ioW,
				Paused:         s.sched.IsPaused(),
				AllowCPUForGPU: allowCPU,
				AllowGPUForCPU: allowGPU,
			})
		}
		if s.hub != nil {
			smart := s.sched != nil && s.sched.GetIntelligentQueuing()
			for _, n := range s.hub.ListNodes() {
				if !n.Online {
					continue
				}
				effectiveAuto := smart || n.AutoWorkers
				gpuW := n.Workers.GPU
				cpuW, ioW := n.Workers.CPU, n.Workers.IO
				allowCPU := n.AllowCPUForGPU || effectiveAuto
				allowGPU := n.AllowGPUForCPU || effectiveAuto
				if !n.HasNVENC {
					gpuW = 0
					allowGPU = false
				}
				if effectiveAuto && len(runningETAs) > 0 && s.sched != nil {
					eff := s.sched.GetEffectiveNodeWorkers(n.NodeID, scheduler.WorkerCounts{
						GPU: n.Workers.GPU,
						CPU: n.Workers.CPU,
						IO:  n.Workers.IO,
					}, n.AutoWorkers, n.HasNVENC)
					gpuW, cpuW, ioW = eff.GPU, eff.CPU, eff.IO
				}
				nodeCaps = append(nodeCaps, db.NodeWorkerCapacity{
					NodeID:         n.NodeID,
					GPU:            gpuW,
					CPU:            cpuW,
					IO:             ioW,
					Paused:         n.Paused,
					AllowCPUForGPU: allowCPU,
					AllowGPUForCPU: allowGPU,
				})
			}
		}
		buckets, etaSec, err := s.store.GetQueueETAWithNodesAndRunning(isTest, nodeCaps, runningETAs)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		savedBytes, completedCount, err := s.store.GetTotalSpaceSaved(isTest)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		libCompleted, libTotal, _ := s.store.GetLibraryProgress(isTest)
		var libProgress []db.LibraryProgressItem
		if !isTest {
			libProgress, _ = s.store.GetPerLibraryProgress()
		}
		if libProgress == nil {
			libProgress = []db.LibraryProgressItem{}
		}
		type libraryDiskSpace struct {
			LibraryID  int64  `json:"library_id"`
			Name       string `json:"name"`
			Path       string `json:"path"`
			TotalBytes uint64 `json:"total_bytes"`
			FreeBytes  uint64 `json:"free_bytes"`
			UsedBytes  uint64 `json:"used_bytes"`
			Error      string `json:"error,omitempty"`
		}
		libDiskSpace := []libraryDiskSpace{}
		if !isTest {
			if libs, err := s.store.ListLibraries(); err == nil {
				driveIndex := make(map[string]int)
				for _, lib := range libs {
					rootPath := ""
					if len(lib.Paths) > 0 {
						rootPath = lib.Paths[0]
					}
					if rootPath == "" {
						libDiskSpace = append(libDiskSpace, libraryDiskSpace{
							LibraryID: lib.ID,
							Name:      lib.Name,
							Error:     "No root path configured",
						})
						continue
					}
					total, free, driveID, err := s.getDiskInfoCached(rootPath)
					if err != nil {
						libDiskSpace = append(libDiskSpace, libraryDiskSpace{
							LibraryID: lib.ID,
							Name:      lib.Name,
							Path:      rootPath,
							Error:     err.Error(),
						})
						continue
					}
					if idx, ok := driveIndex[driveID]; ok {
						libDiskSpace[idx].Name += ", " + lib.Name
						libDiskSpace[idx].Path += ", " + rootPath
						continue
					}
					var used uint64
					if total >= free {
						used = total - free
					}
					driveIndex[driveID] = len(libDiskSpace)
					libDiskSpace = append(libDiskSpace, libraryDiskSpace{
						LibraryID:  lib.ID,
						Name:       lib.Name,
						Path:       rootPath,
						TotalBytes: total,
						FreeBytes:  free,
						UsedBytes:  used,
					})
				}
			}
		}
		jobCounts, _ := s.store.GetJobStatusCounts(isTest)
		var workers any
		testRunning := false
		if isTest {
			s.testMu.RLock()
			workers = map[string]any{
				"gpu":    s.testWorkers.GPU,
				"cpu":    s.testWorkers.CPU,
				"io":     s.testWorkers.IO,
				"paused": s.testPaused,
			}
			testRunning = s.testRunning
			s.testMu.RUnlock()
		} else {
			c := s.sched.GetWorkerCounts()
			workers = map[string]any{
				"gpu":    c.GPU,
				"cpu":    c.CPU,
				"io":     c.IO,
				"paused": s.sched.IsPaused(),
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"throughput":            series,
			"queue_buckets":         buckets,
			"estimated_eta_sec":     etaSec,
			"total_saved_bytes":       savedBytes,
			"total_completed_count":   completedCount,
			"library_completed_count": libCompleted,
			"library_total_count":     libTotal,
			"library_progress":        libProgress,
			"library_disk_space":      libDiskSpace,
			"workers":                 workers,
			"test_running":          testRunning,
			"job_counts":            jobCounts,
		})
	}
}

func (s *Server) handleJobsByStatus(status db.JobStatus, isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		var jobs []db.EnrichedJob
		var err error
		if status == db.JobStatusQueued && s.sched != nil && !s.sched.GetIntelligentQueuing() {
			jobs, err = s.store.ListEnrichedQueuedJobsSortedFiltered(isTest, 10000, s.sched.GetQueueSort(), q)
		} else {
			jobs, err = s.store.ListEnrichedJobsByStatusFiltered(status, isTest, 10000, q)
			if err == nil && status == db.JobStatusQueued && s.sched != nil && s.sched.GetIntelligentQueuing() {
				jobs = s.sched.PrioritizeEnrichedJobs(jobs)
			}
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if jobs == nil {
			jobs = []db.EnrichedJob{}
		}
		if status == db.JobStatusRunning {
			s.applyLiveProgress(jobs)
		}
		writeJSON(w, http.StatusOK, jobs)
	}
}

func isServerDeliveryStage(stage string) bool {
	st := strings.ToLower(strings.TrimSpace(stage))
	return st == "queued for server" || strings.HasPrefix(st, "verifying output") || st == "move to library"
}

func (s *Server) applyLiveProgress(jobs []db.EnrichedJob) {
	if s.sched == nil || s.sched.Tracker == nil {
		return
	}
	for i := range jobs {
		if info, ok := s.sched.Tracker.Get(jobs[i].ID); ok {
			jobs[i].ProgressPercent = info.Percent
			jobs[i].FPS = info.FPS
			jobs[i].Speed = info.Speed
			jobs[i].ETASec = info.ETASec
			jobs[i].CurrentSizeBytes = info.CurrentSizeBytes
			jobs[i].ProjectedSizeBytes = info.ProjectedSizeBytes
			if jobs[i].OriginalSizeBytes > 0 && info.ProjectedSizeBytes > 0 {
				jobs[i].CompressionRatio = float64(info.ProjectedSizeBytes) / float64(jobs[i].OriginalSizeBytes)
			}
			jobs[i].Stage = info.Stage
			jobs[i].Bottleneck = info.Bottleneck
			if isServerDeliveryStage(info.Stage) {
				jobs[i].NodeID = "local"
			}
		}
	}
}

func (s *Server) handleCompleteEntries(isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		jobs, err := s.store.ListCompleteEntries(isTest, 10000, q)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if jobs == nil {
			jobs = []db.EnrichedJob{}
		}
		writeJSON(w, http.StatusOK, jobs)
	}
}

func (s *Server) handlePrioritizeJobs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JobIDs []string `json:"job_ids"`
		Reset  bool     `json:"reset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(req.JobIDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": 0})
		return
	}
	var err error
	if req.Reset {
		err = s.store.ResetJobsPriority(req.JobIDs)
	} else {
		err = s.store.BumpJobsPriority(req.JobIDs)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": len(req.JobIDs)})
}

func (s *Server) handleRequeueJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	newID := uuid.NewString()
	isTest, err := s.store.RequeueJob(id, newID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if isTest {
		go s.runQueuedTestJobs([]string{newID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "requeued", "job_id": newID})
}

func (s *Server) handleRequeueAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsTest bool `json:"is_test"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	created, err := s.store.RequeueAllFailed(req.IsTest, uuid.NewString)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.IsTest && len(created) > 0 {
		go s.runQueuedTestJobs(created)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "requeued", "count": len(created)})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cancelled := s.sched.CancelJob(id)
	if !cancelled {
		s.testMu.Lock()
		if cancel, ok := s.testJobCancels[id]; ok && cancel != nil {
			cancel()
			cancelled = true
		}
		s.testMu.Unlock()
	}
	if s.hub != nil {
		s.hub.RequestCancelJob(id)
	}
	if err := s.store.MarkJobCancelled(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "job_id": id})
}

func (s *Server) handleIgnoreJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.IgnoreJobFile(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
}

func (s *Server) handleDeleteJobSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	fileID, filePath, isTest, err := s.store.GetJobSourceFile(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	if isTest {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete source files from Test Mode"})
		return
	}
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.DeleteMediaFile(fileID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "path": filePath})
}

func (s *Server) handleIgnoreAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsTest bool `json:"is_test"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	count, err := s.store.IgnoreAllFailed(req.IsTest)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "count": count})
}

func (s *Server) handleGetJobLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.sched != nil {
		if live, ok := s.sched.GetLiveLog(id); ok {
			writeJSON(w, http.StatusOK, map[string]string{"job_id": id, "log": live})
			return
		}
	}
	if s.logStore == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "log store unavailable"})
		return
	}
	content, err := s.logStore.ReadJobLog(fmt.Sprintf("%s.log.gz", id))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "log not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"job_id": id, "log": content})
}

func (s *Server) handleFileHistory(w http.ResponseWriter, r *http.Request) {
	fileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file id"})
		return
	}
	isTest := r.URL.Query().Get("is_test") == "true"
	jobs, err := s.store.ListJobsForFileByMode(fileID, isTest)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if jobs == nil {
		jobs = []db.Job{}
	}
	writeJSON(w, http.StatusOK, jobs)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	s.authMu.RLock()
	authEnabled := s.authEnabled
	authUser := s.authUsername
	s.authMu.RUnlock()

	granularity := "minute"
	if saved, err := s.store.GetAppSetting("job_history_granularity"); err == nil && saved != "" {
		granularity = saved
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"auth_enabled":            authEnabled,
		"auth_username":           authUser,
		"log_retention_max_bytes": s.cfg.LogRetentionMaxBytes,
		"log_retention_max_jobs":  s.cfg.LogRetentionMaxJobs,
		"log_retention_max_days":  s.cfg.LogRetentionMaxDays,
		"job_history_granularity": granularity,
	})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AuthEnabled           *bool  `json:"auth_enabled"`
		AuthUsername          string `json:"auth_username"`
		AuthPassword          string `json:"auth_password"`
		JobHistoryGranularity string `json:"job_history_granularity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.authMu.Lock()
	if req.AuthEnabled != nil {
		s.authEnabled = *req.AuthEnabled
	}
	if req.AuthUsername != "" {
		s.authUsername = req.AuthUsername
	}
	if req.AuthPassword != "" {
		s.authPassword = req.AuthPassword
	}
	s.authMu.Unlock()

	switch req.JobHistoryGranularity {
	case "minute", "10m", "hourly", "daily", "weekly":
		_ = s.store.SetAppSetting("job_history_granularity", req.JobHistoryGranularity)
	}

	s.handleGetSettings(w, r)
}

func (s *Server) handleTestModeSignatures(w http.ResponseWriter, r *http.Request) {
	libID, err := strconv.ParseInt(r.URL.Query().Get("library_id"), 10, 64)
	if err != nil || libID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid library_id required"})
		return
	}
	files, err := s.store.ListMediaFilesByLibrary(libID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	uniqueCount, probedCount := testmode.CountUniqueSignatures(files)
	writeJSON(w, http.StatusOK, map[string]any{
		"library_id":        libID,
		"unique_signatures": uniqueCount,
		"probed_files":      probedCount,
	})
}

func (s *Server) handleTestModeRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID      int64   `json:"library_id"`
		ProfileID      int64   `json:"profile_id"`
		OutputDir      string  `json:"output_dir"`
		ExcludeFileIDs []int64 `json:"exclude_file_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.LibraryID == 0 || req.OutputDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "library_id and output_dir required"})
		return
	}
	lib, err := s.store.GetLibrary(req.LibraryID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	profID := req.ProfileID
	if profID == 0 {
		profID = lib.ProfileID
	}
	prof, err := s.store.GetProfile(profID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "profile not found"})
		return
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	files, err := s.store.ListMediaFilesByLibrary(lib.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	uniqueCount, _ := testmode.CountUniqueSignatures(files)
	candidates := testmode.SelectOnePerSignature(files, req.ExcludeFileIDs)
	if len(candidates) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"queued": 0, "selected_file_ids": []int64{}, "unique_signatures": uniqueCount})
		return
	}
	if err := os.MkdirAll(req.OutputDir, 0o755); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	type queuedSample struct {
		cand     testmode.Candidate
		job      *db.Job
		diff     profile.DiffResult
		outPath  string
		compiled compiler.CompiledCommand
		skip     bool
	}
	var batch []queuedSample
	selectedIDs := make([]int64, 0, len(candidates))

	for _, c := range candidates {
		selectedIDs = append(selectedIDs, c.File.ID)
		diff := profile.Evaluate(spec, &c.Probe, c.File.Path)
		base := strings.TrimSuffix(filepath.Base(c.File.Path), filepath.Ext(c.File.Path))
		ext := diff.TargetContainer
		if ext == "" {
			ext = strings.TrimPrefix(filepath.Ext(c.File.Path), ".")
		}
		outPath := filepath.Join(req.OutputDir, fmt.Sprintf("%s.test.%s", base, ext))
		diffBytes, _ := json.Marshal(diff.Tasks)

		if diff.Compliant {
			now := time.Now().UTC()
			outSize := c.File.SizeBytes
			j := &db.Job{
				ID:                uuid.NewString(),
				FileID:            c.File.ID,
				LibraryID:         lib.ID,
				IsTest:            true,
				NodeID:            "test-mode",
				WorkerType:        db.WorkerIO,
				ProfileVersion:    prof.Version,
				TaskDiffJSON:      string(diffBytes),
				FFmpegCommand:     "(Already compliant — no transcode needed)",
				Status:            db.JobStatusSuccess,
				OriginalSizeBytes: c.File.SizeBytes,
				OutputSizeBytes:   &outSize,
				QueuedAt:          now,
				StartedAt:         &now,
				FinishedAt:        &now,
			}
			_ = s.store.CreateJob(j)
			batch = append(batch, queuedSample{cand: c, job: j, skip: true})
			continue
		}

		compiled := compiler.Compile(diff, spec, &c.Probe, s.encoder, c.File.Path, outPath)
		j := &db.Job{
			ID:                uuid.NewString(),
			FileID:            c.File.ID,
			LibraryID:         lib.ID,
			IsTest:            true,
			NodeID:            "test-mode",
			WorkerType:        compiled.WorkerType,
			ProfileVersion:    prof.Version,
			TaskDiffJSON:      string(diffBytes),
			FFmpegCommand:     "ffmpeg " + strings.Join(compiled.Args, " "),
			Status:            db.JobStatusQueued,
			OriginalSizeBytes: c.File.SizeBytes,
			QueuedAt:          time.Now().UTC(),
		}
		if err := s.store.CreateJob(j); err == nil {
			batch = append(batch, queuedSample{cand: c, job: j, diff: diff, outPath: outPath, compiled: compiled})
		}
	}

	testCtx, testCancel := context.WithCancel(context.Background())
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
	}
	s.testCancel = testCancel
	s.testRunning = true
	s.testMu.Unlock()

	// Execute test jobs concurrently respecting siloed Test Mode worker counts & pause state.
	go func() {
		defer func() {
			s.testMu.Lock()
			s.testRunning = false
			s.testCancel = nil
			s.testMu.Unlock()
			testCancel()
		}()

		var wg sync.WaitGroup
		var activeMu sync.Mutex
		activeCounts := map[db.WorkerType]int{}
		pending := make([]queuedSample, 0, len(batch))
		for _, item := range batch {
			if !item.skip {
				pending = append(pending, item)
			}
		}

		for len(pending) > 0 {
			if testCtx.Err() != nil {
				break
			}
			s.testMu.RLock()
			paused := s.testPaused
			limits := s.testWorkers
			s.testMu.RUnlock()

			if paused {
				time.Sleep(500 * time.Millisecond)
				continue
			}

			limitFor := func(wt db.WorkerType) int {
				switch wt {
				case db.WorkerGPU:
					return limits.GPU
				case db.WorkerCPU:
					return limits.CPU
				default:
					return limits.IO
				}
			}

			launchItem := func(it queuedSample, slot db.WorkerType, forceCPU bool) {
				wg.Add(1)
				go func(it queuedSample, slot db.WorkerType, forceCPU bool) {
					defer wg.Done()
					defer func() {
						activeMu.Lock()
						activeCounts[slot]--
						activeMu.Unlock()
					}()

					if forceCPU {
						it.compiled = compiler.Compile(it.diff, spec, &it.cand.Probe, compiler.CPUProvider{}, it.cand.File.Path, it.outPath)
						it.job.FFmpegCommand = "ffmpeg " + strings.Join(it.compiled.Args, " ")
					}
					it.job.WorkerType = slot

					start := time.Now().UTC()
					it.job.Status = db.JobStatusRunning
					it.job.StartedAt = &start
					_ = s.store.MarkJobStartedWithWorker(it.job.ID, start, slot)

					var logBuf strings.Builder
					fmt.Fprintf(&logBuf, "[test-mode] job_id=%s signature=%s worker=%s pipeline=%s\n", it.job.ID, it.cand.Signature.Key(), slot, it.compiled.PipelineMode)
					fmt.Fprintf(&logBuf, "[test-mode] command=%s\n", it.job.FFmpegCommand)

					jobCtx, jobCancel := context.WithCancel(testCtx)
					s.testMu.Lock()
					s.testJobCancels[it.job.ID] = jobCancel
					s.testMu.Unlock()
					defer func() {
						jobCancel()
						s.testMu.Lock()
						delete(s.testJobCancels, it.job.ID)
						s.testMu.Unlock()
					}()

					cmd := exec.CommandContext(jobCtx, "ffmpeg", it.compiled.Args...)
					var stdoutBuf, stderrBuf bytes.Buffer
					cmd.Stdout = &stdoutBuf
					cmd.Stderr = progress.NewStderrWriter(s.sched.Tracker, it.job.ID, it.cand.Probe.DurationSeconds(), &stderrBuf)

					runErr := cmd.Run()
					if s.sched != nil && s.sched.Tracker != nil {
						s.sched.Tracker.Delete(it.job.ID)
					}
					exitCode := 0
					if cmd.ProcessState != nil {
						exitCode = cmd.ProcessState.ExitCode()
					}
					it.job.ExitCode = &exitCode

					logBuf.WriteString("--- FFMPEG STDOUT ---\n")
					logBuf.WriteString(stdoutBuf.String())
					logBuf.WriteString("\n--- FFMPEG STDERR ---\n")
					logBuf.WriteString(stderrBuf.String())

					finished := time.Now().UTC()
					it.job.FinishedAt = &finished
					it.job.DurationMS = finished.Sub(start).Milliseconds()

					if jobCtx.Err() != nil && testCtx.Err() == nil {
						_ = os.Remove(it.outPath)
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = "cancelled by user"
					} else if runErr != nil {
						_ = os.Remove(it.outPath)
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = fmt.Sprintf("ffmpeg exited with code %d: %v", exitCode, runErr)
					} else if info, err := os.Stat(it.outPath); err != nil {
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = fmt.Sprintf("output missing: %v", err)
					} else {
						outSize := info.Size()
						it.job.OutputSizeBytes = &outSize
						it.job.Status = db.JobStatusSuccess
						fmt.Fprintf(&logBuf, "\n[test-mode] output=%s original=%d output=%d\n", it.outPath, it.job.OriginalSizeBytes, outSize)
					}

					if s.logStore != nil {
						if relPath, logSize, err := s.logStore.WriteJobLog(it.job.ID, logBuf.String()); err == nil {
							it.job.LogPath = relPath
							it.job.LogSizeBytes = logSize
						}
					}
					_ = s.store.UpdateJobCompletion(it.job)
				}(it, slot, forceCPU)
			}

			tryClaim := func(slot db.WorkerType) bool {
				activeMu.Lock()
				defer activeMu.Unlock()
				if activeCounts[slot] >= limitFor(slot) {
					return false
				}
				activeCounts[slot]++
				return true
			}

			dispatched := false
			afterPass1 := make([]queuedSample, 0, len(pending))
			// Pass 1: Dispatch native jobs to their matching worker type.
			for _, item := range pending {
				if testCtx.Err() != nil {
					break
				}
				if tryClaim(item.job.WorkerType) {
					dispatched = true
					launchItem(item, item.job.WorkerType, false)
					continue
				}
				afterPass1 = append(afterPass1, item)
			}

			// Pass 2: Overflow fill-in only when a worker type has no native jobs remaining.
			hasNativeQueued := map[db.WorkerType]bool{}
			for _, item := range afterPass1 {
				hasNativeQueued[item.job.WorkerType] = true
			}
			remaining := make([]queuedSample, 0, len(afterPass1))
			for _, item := range afterPass1 {
				if testCtx.Err() != nil {
					break
				}
				allowCPU, allowGPU := s.sched.GetLocalOverflow()
				testSchedSpec := profile.SchedulingSpec{AllowCPUForGPU: allowCPU, AllowGPUForCPU: allowGPU}
				if slot, forceCPU, ok := scheduler.PickOverflowSlot(item.job.WorkerType, testSchedSpec, hasNativeQueued[db.WorkerCPU], hasNativeQueued[db.WorkerGPU]); ok {
					if tryClaim(slot) {
						dispatched = true
						launchItem(item, slot, forceCPU)
						continue
					}
				}
				remaining = append(remaining, item)
			}
			pending = remaining
			if !dispatched && len(pending) > 0 {
				time.Sleep(300 * time.Millisecond)
			}
		}
		wg.Wait()
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"queued":            len(batch),
		"selected_file_ids": selectedIDs,
		"unique_signatures": uniqueCount,
	})
}

func (s *Server) runQueuedTestJobs(jobIDs []string) {
	if len(jobIDs) == 0 {
		return
	}
	// Re-run queued test jobs by parsing their stored FFmpegCommand args.
	testCtx, testCancel := context.WithCancel(context.Background())
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
	}
	s.testCancel = testCancel
	s.testRunning = true
	s.testMu.Unlock()

	defer func() {
		s.testMu.Lock()
		s.testRunning = false
		s.testCancel = nil
		s.testMu.Unlock()
		testCancel()
	}()

	jobs, err := s.store.ListEnrichedJobsByStatus(db.JobStatusQueued, true, 200)
	if err != nil {
		return
	}
	wanted := make(map[string]bool, len(jobIDs))
	for _, id := range jobIDs {
		wanted[id] = true
	}

	for _, ej := range jobs {
		if !wanted[ej.ID] || testCtx.Err() != nil {
			continue
		}
		args := strings.Fields(strings.TrimPrefix(ej.FFmpegCommand, "ffmpeg "))
		if len(args) == 0 {
			continue
		}
		outPath := args[len(args)-1]
		start := time.Now().UTC()
		_ = s.store.MarkJobStarted(ej.ID, start)

		jobCtx, jobCancel := context.WithCancel(testCtx)
		s.testMu.Lock()
		s.testJobCancels[ej.ID] = jobCancel
		s.testMu.Unlock()

		cmd := exec.CommandContext(jobCtx, "ffmpeg", args...)
		var stdoutBuf, stderrBuf bytes.Buffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = progress.NewStderrWriter(s.sched.Tracker, ej.ID, 0, &stderrBuf)
		runErr := cmd.Run()

		jobCancel()
		s.testMu.Lock()
		delete(s.testJobCancels, ej.ID)
		s.testMu.Unlock()
		if s.sched != nil && s.sched.Tracker != nil {
			s.sched.Tracker.Delete(ej.ID)
		}

		exitCode := 0
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		ej.Job.ExitCode = &exitCode
		finished := time.Now().UTC()
		ej.Job.StartedAt = &start
		ej.Job.FinishedAt = &finished
		ej.Job.DurationMS = finished.Sub(start).Milliseconds()

		if jobCtx.Err() != nil && testCtx.Err() == nil {
			_ = os.Remove(outPath)
			ej.Job.Status = db.JobStatusFailed
			ej.Job.ErrorSummary = "cancelled by user"
		} else if runErr != nil {
			_ = os.Remove(outPath)
			ej.Job.Status = db.JobStatusFailed
			ej.Job.ErrorSummary = fmt.Sprintf("ffmpeg exited with code %d: %v", exitCode, runErr)
		} else if info, err := os.Stat(outPath); err == nil {
			sz := info.Size()
			ej.Job.OutputSizeBytes = &sz
			ej.Job.Status = db.JobStatusSuccess
		}
		_ = s.store.UpdateJobCompletion(&ej.Job)
	}
}

func (s *Server) handleTestModeStop(w http.ResponseWriter, r *http.Request) {
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
		s.testCancel = nil
	}
	s.testRunning = false
	s.testMu.Unlock()

	stoppedCount, err := s.store.StopTestJobs()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": true, "stopped_jobs": stoppedCount})
}

func (s *Server) handleTestModeClear(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearTestJobs(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) handleSampleLibraryStatus(w http.ResponseWriter, r *http.Request) {
	s.sampleLibMu.RLock()
	prog := s.sampleLibProg
	s.sampleLibMu.RUnlock()
	writeJSON(w, http.StatusOK, prog)
}

func (s *Server) handleGenerateSampleLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir         string `json:"dir"`
		DurationSec int    `json:"duration_sec"`
		TotalCount  int    `json:"total_count"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Dir) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "dir is required"})
		return
	}
	dir := strings.TrimSpace(req.Dir)
	durationSec := req.DurationSec
	if durationSec <= 0 {
		durationSec = 1800
	}
	totalCount := req.TotalCount
	if totalCount <= 0 {
		totalCount = 240
	}

	s.sampleLibMu.Lock()
	if s.sampleLibProg.Running {
		s.sampleLibMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sample library generation already running"})
		return
	}
	s.sampleLibProg = testmode.SampleLibraryProgress{
		Running: true,
		Dir:     dir,
		Total:   totalCount,
	}
	prog := s.sampleLibProg
	s.sampleLibMu.Unlock()

	go func() {
		created, err := testmode.GenerateSampleLibrary(context.Background(), testmode.SampleLibraryOptions{
			OutDir:      dir,
			DurationSec: durationSec,
			TotalCount:  totalCount,
			MaxParallel: 6,
		}, func(completed, total int) {
			s.sampleLibMu.Lock()
			s.sampleLibProg.Completed = completed
			s.sampleLibProg.Total = total
			s.sampleLibMu.Unlock()
		})
		s.sampleLibMu.Lock()
		s.sampleLibProg.Running = false
		s.sampleLibProg.Completed = created
		if err != nil {
			s.sampleLibProg.Error = err.Error()
		} else {
			s.sampleLibProg.Error = ""
		}
		s.sampleLibMu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, prog)
}

func (s *Server) localNodeDisplayName() string {
	if s.store != nil {
		if custom, err := s.store.GetAppSetting("local_node_name"); err == nil && strings.TrimSpace(custom) != "" {
			return strings.TrimSpace(custom)
		}
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "Host (Server)"
	} else {
		hostname = hostname + " (Server)"
	}
	return hostname
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	counts := s.sched.GetWorkerCounts()
	allowCPU, allowGPU := s.sched.GetLocalOverflow()
	hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
	smart := s.sched.GetIntelligentQueuing()
	localAuto := s.sched.GetLocalAutoWorkers()
	gpuWorkers := counts.GPU
	if !hasNVENC {
		gpuWorkers = 0
		allowGPU = false
	}
	effLocal := s.sched.GetEffectiveNodeWorkers("local", counts, localAuto, hasNVENC)
	localNode := nodegrpc.RemoteNode{
		NodeID:               "local",
		Hostname:             s.localNodeDisplayName(),
		Version:              version.Version,
		OS:                   runtime.GOOS,
		Arch:                 runtime.GOARCH,
		Incompatible:         false,
		AllowCPUForGPU:       allowCPU,
		AllowGPUForCPU:       allowGPU,
		AutoWorkers:          localAuto,
		EffectiveAutoWorkers: smart || localAuto,
		EffectiveWorkers: &nodegrpc.NodeWorkers{
			GPU: effLocal.GPU,
			CPU: effLocal.CPU,
			IO:  effLocal.IO,
		},
		IsLocal:              true,
		CPUCores:             runtime.NumCPU(),
		HasNVENC:             hasNVENC,
		Capabilities:         nodegrpc.NodeCapabilities(hasNVENC),
		CacheDir:             s.sched.GetCacheDir(),
		CacheInput:           s.sched.GetCacheInput(),
		Online:               true,
		Paused:               s.sched.IsPaused(),
		Workers: nodegrpc.NodeWorkers{
			GPU: gpuWorkers,
			CPU: counts.CPU,
			IO:  counts.IO,
		},
		LastHeartbeat: time.Now().UTC(),
	}
	nodes := []nodegrpc.RemoteNode{localNode}
	if s.hub != nil {
		for _, rn := range s.hub.ListNodes() {
			effRemote := s.sched.GetEffectiveNodeWorkers(rn.NodeID, scheduler.WorkerCounts{
				GPU: rn.Workers.GPU,
				CPU: rn.Workers.CPU,
				IO:  rn.Workers.IO,
			}, rn.AutoWorkers, rn.HasNVENC)
			rn.EffectiveAutoWorkers = smart || rn.AutoWorkers
			rn.EffectiveWorkers = &nodegrpc.NodeWorkers{
				GPU: effRemote.GPU,
				CPU: effRemote.CPU,
				IO:  effRemote.IO,
			}
			nodes = append(nodes, rn)
		}
	}
	writeJSON(w, http.StatusOK, nodes)
}

func (s *Server) sampleUtilizationLoop() {
	round1 := func(v float64) float64 { return math.Round(v*10) / 10 }
	record := func() {
		cpuPct, ioWaitPct := s.cpuSampler.SampleBreakdown()
		gpu := metrics.SampleGPU()
		point := map[string]any{
			"bucket":       time.Now().Format("15:04:05"),
			"local_cpu":    round1(cpuPct),
			"local_enc":    round1(gpu.Encoder),
			"local_gpu":    round1(gpu.GPU),
			"local_dec":    round1(gpu.Decoder),
			"local_iowait": round1(ioWaitPct),
		}
		if s.hub != nil {
			for _, n := range s.hub.ListNodes() {
				if n.Online {
					point[n.NodeID+"_cpu"] = round1(n.CPUPercent)
					point[n.NodeID+"_enc"] = round1(n.EncoderPercent)
					point[n.NodeID+"_gpu"] = round1(n.GPUPercent)
					point[n.NodeID+"_dec"] = round1(n.DecoderPercent)
					point[n.NodeID+"_iowait"] = round1(n.IOWaitPercent)
				}
			}
		}
		s.utilMu.Lock()
		s.utilHistory = append(s.utilHistory, point)
		if len(s.utilHistory) > 60 {
			s.utilHistory = s.utilHistory[len(s.utilHistory)-60:]
		}
		s.utilMu.Unlock()
	}

	record()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for range t.C {
		record()
	}
}

func (s *Server) handleNodesUtilization(w http.ResponseWriter, r *http.Request) {
	type nodeMeta struct {
		NodeID string `json:"node_id"`
		Label  string `json:"label"`
	}
	nodes := []nodeMeta{{NodeID: "local", Label: s.localNodeDisplayName()}}
	if s.hub != nil {
		for _, n := range s.hub.ListNodes() {
			label := n.Hostname
			if label == "" {
				label = n.NodeID
			}
			nodes = append(nodes, nodeMeta{NodeID: n.NodeID, Label: label})
		}
	}
	s.utilMu.RLock()
	series := make([]map[string]any, len(s.utilHistory))
	copy(series, s.utilHistory)
	s.utilMu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":  nodes,
		"series": series,
	})
}

func (s *Server) handleSetNodeWorkers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req nodegrpc.NodeWorkers
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if s.encoder == nil || s.encoder.Name() != "nvenc" {
			req.GPU = 0
		}
		s.sched.SetWorkerCounts(scheduler.WorkerCounts{GPU: req.GPU, CPU: req.CPU, IO: req.IO})
		writeJSON(w, http.StatusOK, s.sched.GetWorkerCounts())
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeWorkers(id, req); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) handleSetNodePaused(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		s.sched.SetPaused(req.Paused)
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "paused": s.sched.IsPaused()})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodePaused(id, req.Paused); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "paused": req.Paused})
}

func (s *Server) handleSetNodeCacheDir(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		CacheDir string `json:"cache_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	dir := strings.TrimSpace(req.CacheDir)
	if id == "local" {
		s.sched.SetCacheDir(dir)
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "cache_dir": s.sched.GetCacheDir()})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeCacheDir(id, dir); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "cache_dir": dir})
}

func (s *Server) handleSetNodeCacheInput(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id != "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cache_input toggle is only supported on local host node"})
		return
	}
	var req struct {
		CacheInput bool `json:"cache_input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetCacheInput(req.CacheInput)
	if s.store != nil {
		val := "false"
		if req.CacheInput {
			val = "true"
		}
		_ = s.store.SetAppSetting("local_cache_input", val)
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "cache_input": s.sched.GetCacheInput()})
}

func (s *Server) handleNodeStream(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "node hub unavailable", http.StatusServiceUnavailable)
		return
	}
	jobID := r.PathValue("jobID")
	token := r.URL.Query().Get("token")
	filePath, ok := s.hub.ValidateStreamToken(jobID, token)
	if !ok {
		http.Error(w, "invalid or expired stream token", http.StatusUnauthorized)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		http.Error(w, "source file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "stat failed", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, filepath.Base(filePath), st.ModTime(), f)
}

func (s *Server) handleNodeUpload(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "node hub unavailable", http.StatusServiceUnavailable)
		return
	}
	jobID := r.PathValue("jobID")
	token := r.URL.Query().Get("token")
	if _, ok := s.hub.ValidateStreamToken(jobID, token); !ok {
		http.Error(w, "invalid or expired upload token", http.StatusUnauthorized)
		return
	}
	cacheDir := s.hub.CacheDir()
	if cacheDir == "" {
		http.Error(w, "server cache directory unavailable", http.StatusInternalServerError)
		return
	}
	_ = os.MkdirAll(cacheDir, 0o755)
	dst := filepath.Join(cacheDir, fmt.Sprintf("%s.remote.out", jobID))
	outFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "failed to open output file", http.StatusInternalServerError)
		return
	}
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(outFile, r.Body, buf); err != nil {
		_ = outFile.Close()
		_ = os.Remove(dst)
		http.Error(w, "upload stream failed", http.StatusBadRequest)
		return
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(dst)
		http.Error(w, "failed to finalize output file", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleRenameNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if id == "local" {
		if s.store != nil {
			if err := s.store.SetAppSetting("local_node_name", name); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "name": name})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.RenameNode(id, name); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "name": name})
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete local host node"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.DeleteNode(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleSetNodeAutoUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot configure auto-update on local node"})
		return
	}
	var req struct {
		AutoUpdate bool `json:"auto_update"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeAutoUpdate(id, req.AutoUpdate); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "auto_update": req.AutoUpdate})
}

func (s *Server) handleSetNodeAutoWorkers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		AutoWorkers bool `json:"auto_workers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	smart := s.sched != nil && s.sched.GetIntelligentQueuing()
	if !req.AutoWorkers && smart {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Automatic worker scaling cannot be disabled while Intelligent Hardware Queuing is enabled"})
		return
	}
	if id == "local" {
		s.sched.SetLocalAutoWorkers(req.AutoWorkers)
		if s.store != nil {
			val := "false"
			if req.AutoWorkers {
				val = "true"
			}
			_ = s.store.SetAppSetting("local_auto_workers", val)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":                "local",
			"auto_workers":           req.AutoWorkers,
			"effective_auto_workers": smart || req.AutoWorkers,
		})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeAutoWorkers(id, req.AutoWorkers); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":                id,
		"auto_workers":           req.AutoWorkers,
		"effective_auto_workers": smart || req.AutoWorkers,
	})
}

func (s *Server) handleSetNodeLaunchSettings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot configure launch settings on local node"})
		return
	}
	var req struct {
		RunOnStartup bool   `json:"run_on_startup"`
		RunMode      string `json:"run_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.RunMode != "tray" {
		req.RunMode = "windowed"
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeLaunchSettings(id, req.RunOnStartup, req.RunMode); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":        id,
		"run_on_startup": req.RunOnStartup,
		"run_mode":       req.RunMode,
	})
}

func (s *Server) handleSetNodeOverflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		AllowCPUForGPU bool `json:"allow_cpu_for_gpu"`
		AllowGPUForCPU bool `json:"allow_gpu_for_cpu"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if s.encoder == nil || s.encoder.Name() != "nvenc" {
			req.AllowGPUForCPU = false
		}
		s.sched.SetLocalOverflow(req.AllowCPUForGPU, req.AllowGPUForCPU)
		if s.store != nil {
			bStr := func(b bool) string {
				if b {
					return "true"
				}
				return "false"
			}
			_ = s.store.SetAppSetting("local_allow_cpu_for_gpu", bStr(req.AllowCPUForGPU))
			_ = s.store.SetAppSetting("local_allow_gpu_for_cpu", bStr(req.AllowGPUForCPU))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":           "local",
			"allow_cpu_for_gpu": req.AllowCPUForGPU,
			"allow_gpu_for_cpu": req.AllowGPUForCPU,
		})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeOverflow(id, req.AllowCPUForGPU, req.AllowGPUForCPU); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":           id,
		"allow_cpu_for_gpu": req.AllowCPUForGPU,
		"allow_gpu_for_cpu": req.AllowGPUForCPU,
	})
}

func (s *Server) handlePushNodeUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot push update to local node"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	node, ok := s.hub.GetNode(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node not found"})
		return
	}
	if !node.Online {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "node is offline"})
		return
	}
	targetOS := node.OS
	if targetOS == "" {
		targetOS = "linux"
	}
	targetArch := node.Arch
	if targetArch == "" {
		targetArch = "amd64"
	}
	var filename string
	for _, b := range downloadableBinaries {
		if b.OS == targetOS && b.Arch == targetArch {
			filename = b.Filename
			break
		}
	}
	if filename == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("no prebuilt node binary for %s/%s", targetOS, targetArch)})
		return
	}
	if s.cfg.DownloadsDir == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "downloads directory not configured"})
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	if _, err := os.Stat(fullPath); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("binary %s is not available on server", filename)})
		return
	}
	if err := s.hub.RequestNodeUpdate(id, filename); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "update_queued",
		"node_id":        id,
		"target_version": version.Version,
		"filename":       filename,
	})
}

func (s *Server) handleNodeUpdateDownload(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	allowed := false
	for _, b := range downloadableBinaries {
		if b.Filename == filename {
			allowed = true
			break
		}
	}
	if !allowed || s.cfg.DownloadsDir == "" {
		http.Error(w, "binary not found", http.StatusNotFound)
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	if _, err := os.Stat(fullPath); err != nil {
		http.Error(w, "binary not built or unavailable", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, fullPath)
}

var downloadableBinaries = []struct {
	Filename string `json:"filename"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Label    string `json:"label"`
}{
	{Filename: "squisharr-node-windows-amd64.exe", OS: "windows", Arch: "amd64", Label: "Windows (64-bit)"},
	{Filename: "squisharr-node-linux-amd64", OS: "linux", Arch: "amd64", Label: "Linux (64-bit)"},
}

func (s *Server) handleListDownloads(w http.ResponseWriter, r *http.Request) {
	type item struct {
		Filename    string `json:"filename"`
		OS          string `json:"os"`
		Arch        string `json:"arch"`
		Label       string `json:"label"`
		Available   bool   `json:"available"`
		SizeBytes   int64  `json:"size_bytes"`
		DownloadURL string `json:"download_url"`
	}
	out := make([]item, 0, len(downloadableBinaries))
	for _, b := range downloadableBinaries {
		entry := item{
			Filename:    b.Filename,
			OS:          b.OS,
			Arch:        b.Arch,
			Label:       b.Label,
			DownloadURL: "/api/downloads/" + b.Filename,
		}
		if s.cfg.DownloadsDir != "" {
			if info, err := os.Stat(filepath.Join(s.cfg.DownloadsDir, b.Filename)); err == nil && !info.IsDir() {
				entry.Available = true
				entry.SizeBytes = info.Size()
			}
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"grpc_port":      s.cfg.GRPCPort,
		"server_version": version.Version,
		"binaries":       out,
	})
}

func (s *Server) handleDownloadBinary(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	allowed := false
	for _, b := range downloadableBinaries {
		if b.Filename == filename {
			allowed = true
			break
		}
	}
	if !allowed || s.cfg.DownloadsDir == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "binary not found"})
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	if _, err := os.Stat(fullPath); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "binary not built or unavailable"})
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	http.ServeFile(w, r, fullPath)
}

func (s *Server) handleRunProfiler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryDir   string `json:"library_dir"`
		PayloadBytes int64  `json:"payload_bytes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.LibraryDir == "" {
		req.LibraryDir = s.cfg.ConfigDir
	}
	if req.PayloadBytes <= 0 {
		req.PayloadBytes = 64 * 1024 * 1024
	}
	res, err := profiler.RunProfile(req.LibraryDir, s.cfg.CacheDir, req.PayloadBytes)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	counts := s.sched.GetWorkerCounts()
	counts.IO = res.RecommendedIOWorkers
	s.sched.SetWorkerCounts(counts)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sendSnapshot := func(ctx context.Context) {
		active, _ := s.store.ListEnrichedJobsByStatus(db.JobStatusRunning, false, 50)
		s.applyLiveProgress(active)
		payload, _ := json.Marshal(map[string]any{
			"workers": s.sched.GetWorkerCounts(),
			"active":  active,
		})
		_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", payload)
		flusher.Flush()
	}

	sendSnapshot(r.Context())
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			sendSnapshot(r.Context())
		}
	}
}

func (s *Server) handleGetLoggingSettings(w http.ResponseWriter, _ *http.Request) {
	maxPerFile := 3
	if s.sched != nil {
		maxPerFile = s.sched.GetMaxLogsPerFile()
	}
	count, totalBytes, _ := s.store.GetLogStorageStats()
	writeJSON(w, http.StatusOK, map[string]any{
		"max_logs_per_file": maxPerFile,
		"log_count":         count,
		"log_total_bytes":   totalBytes,
	})
}

func (s *Server) handleUpdateLoggingSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxLogsPerFile int `json:"max_logs_per_file"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.MaxLogsPerFile < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "max_logs_per_file must be 0 or greater"})
		return
	}
	pruned := 0
	if s.sched != nil {
		s.sched.SetMaxLogsPerFile(req.MaxLogsPerFile)
		var err error
		pruned, err = s.sched.PruneAllLogs()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	count, totalBytes, _ := s.store.GetLogStorageStats()
	writeJSON(w, http.StatusOK, map[string]any{
		"max_logs_per_file": req.MaxLogsPerFile,
		"pruned":            pruned,
		"log_count":         count,
		"log_total_bytes":   totalBytes,
	})
}

func (s *Server) handleExportServerLogs(w http.ResponseWriter, _ *http.Request) {
	text := ""
	if s.serverLogBuf != nil {
		text = s.serverLogBuf.String()
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="squisharr-server-logs.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}

func (s *Server) handleExportNodeLogs(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	if nodeID == "" || nodeID == "local" {
		s.handleExportServerLogs(w, r)
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "remote node hub unavailable"})
		return
	}
	text, err := s.hub.FetchRemoteNodeLogs(r.Context(), nodeID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	safeName := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, nodeID)
	if safeName == "" {
		safeName = "remote"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="squisharr-node-%s-logs.txt"`, safeName))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
