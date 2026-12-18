package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/testmode"
	"github.com/crocokyle/Squisharr/internal/version"
	"github.com/crocokyle/Squisharr/internal/web"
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

	utilMu     sync.RWMutex
	utilRaw    []utilSample
	utilMinute []utilMinuteAgg
	cpuSampler metrics.CPUSampler

	sampleLibMu   sync.RWMutex
	sampleLibProg testmode.SampleLibraryProgress

	onLibsMu           sync.RWMutex
	onLibrariesChanged func()

	scanRunMu    sync.Mutex
	scanMu       sync.RWMutex
	scanState    ScanState
	updateState  updateCheckState
	devSigMu           sync.Mutex
	devSigStatus       DevSignatureStatus
	previewStreamLocks sync.Map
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

func (s *Server) SetServerLogBuffer(buf *logs.RingBuffer) {
	s.serverLogBuf = buf
}

// SetOnLibrariesChanged registers a callback invoked whenever libraries are created, updated, or deleted.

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
			if h != nil {
				h.SetSmartQueuingFn(sched.GetIntelligentQueuing)
				sched.SetHasOnlineVSRNode(h.HasOnlineVSRNode)
				sched.SetVSRStreamURLResolver(func(jobID, filePath string) string {
					baseURL, _ := store.GetAppSetting("server_public_url")
					baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
					if baseURL == "" {
						return ""
					}
					tok, err := h.IssueStreamToken(jobID, filePath, 6*time.Hour)
					if err != nil || tok == "" {
						return ""
					}
					return fmt.Sprintf("%s/api/node-stream/%s?token=%s", baseURL, jobID, tok)
				})
			}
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
	api.HandleFunc("GET /api/libraries/files", s.handleSearchLibraryFiles)
	api.HandleFunc("GET /api/tools/vsr/health", s.handleVSRHealth)
	api.HandleFunc("POST /api/tools/vsr/enqueue", s.handleVSREnqueue)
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
	api.HandleFunc("GET /api/jobs/{id}/preview/{kind}", s.handleGetJobPreview)
	api.HandleFunc("GET /api/files/{id}/history", s.handleFileHistory)
	api.HandleFunc("GET /api/files/{id}/stream", s.handleStreamFile)
	api.HandleFunc("GET /api/trivia/status", s.handleGetTriviaStatus)
	api.HandleFunc("GET /api/trivia/round", s.handleGetTriviaRound)
	api.HandleFunc("POST /api/trivia/high-score", s.handleSubmitTriviaHighScore)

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
	api.HandleFunc("PUT /api/nodes/{id}/max-workers", s.handleSetNodeMaxWorkers)
	api.HandleFunc("POST /api/nodes/{id}/paused", s.handleSetNodePaused)
	api.HandleFunc("PUT /api/nodes/{id}/cache-dir", s.handleSetNodeCacheDir)
	api.HandleFunc("PUT /api/nodes/{id}/cache-input", s.handleSetNodeCacheInput)
	api.HandleFunc("PUT /api/nodes/{id}/name", s.handleRenameNode)
	api.HandleFunc("DELETE /api/nodes/{id}", s.handleDeleteNode)
	api.HandleFunc("PUT /api/nodes/{id}/auto-update", s.handleSetNodeAutoUpdate)
	api.HandleFunc("PUT /api/nodes/{id}/auto-workers", s.handleSetNodeAutoWorkers)
	api.HandleFunc("PUT /api/nodes/{id}/launch-settings", s.handleSetNodeLaunchSettings)
	api.HandleFunc("PUT /api/nodes/{id}/vsr", s.handleSetNodeVSR)
	api.HandleFunc("PUT /api/nodes/{id}/overflow", s.handleSetNodeOverflow)
	api.HandleFunc("PUT /api/nodes/{id}/schedule", s.handleSetNodeSchedule)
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

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	s.authMu.RLock()
	authEnabled := s.authEnabled
	authUser := s.authUsername
	s.authMu.RUnlock()

	granularity := "minute"
	if saved, err := s.store.GetAppSetting("job_history_granularity"); err == nil && saved != "" {
		granularity = saved
	}
	vsrURL, _ := s.store.GetAppSetting("vsr_sidecar_url")
	uiTheme, _ := s.store.GetAppSetting("ui_theme")
	if uiTheme == "" {
		uiTheme = "lofi"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"auth_enabled":            authEnabled,
		"auth_username":           authUser,
		"log_retention_max_bytes": s.cfg.LogRetentionMaxBytes,
		"log_retention_max_jobs":  s.cfg.LogRetentionMaxJobs,
		"log_retention_max_days":  s.cfg.LogRetentionMaxDays,
		"job_history_granularity": granularity,
		"vsr_sidecar_url":         vsrURL,
		"ui_theme":                uiTheme,
	})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AuthEnabled           *bool   `json:"auth_enabled"`
		AuthUsername          string  `json:"auth_username"`
		AuthPassword          string  `json:"auth_password"`
		JobHistoryGranularity string  `json:"job_history_granularity"`
		VSRSidecarURL         *string `json:"vsr_sidecar_url"`
		UITheme               string  `json:"ui_theme"`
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
	if req.VSRSidecarURL != nil {
		_ = s.store.SetAppSetting("vsr_sidecar_url", strings.TrimRight(strings.TrimSpace(*req.VSRSidecarURL), "/"))
	}
	switch req.UITheme {
	case "oled", "midnight", "nord", "cinema", "forest", "ember", "lofi", "paper", "daylight":
		_ = s.store.SetAppSetting("ui_theme", req.UITheme)
	}

	s.handleGetSettings(w, r)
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

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
