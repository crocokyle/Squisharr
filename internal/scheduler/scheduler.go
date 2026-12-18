package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/preview"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/vsr"
	"github.com/google/uuid"
)

// WorkerCounts configures concurrent worker limits per resource bucket.
type WorkerCounts struct {
	GPU int `json:"gpu"`
	CPU int `json:"cpu"`
	IO  int `json:"io"`
}

// Scheduler dispatches queued jobs across GPU, CPU, and I/O worker pools.
type Scheduler struct {
	store       *db.DB
	logStore    *logs.Store
	cfg         config.Config
	encoder     compiler.EncoderProvider
	Tracker     *progress.Tracker
	ffmpegPath  string
	ffprobePath string

	mu                    sync.RWMutex
	counts                WorkerCounts
	maxCounts             WorkerCounts
	paused                bool
	localAutoWorkers      bool
	localCacheDir         string
	cacheInput            bool
	localAllowCPUForGPU   bool
	localAllowGPUForCPU   bool
	intelligentQueuing    bool
	queueSort             string
	maxLogsPerFile        int
	cpuSampler            metrics.CPUSampler
	autoScaleMu           sync.Mutex
	autoScale             map[string]*nodeAutoScaleState
	lastAutoScaleSave     time.Time
	telemetryMu           sync.Mutex
	lastTelemetrySave     time.Time
	lastNodeHW            map[string]NodeHeadroom
	workModel             *WorkModel
	burnMeter             *BurnMeter
	cancelMu              sync.Mutex
	activeCancels         map[string]context.CancelFunc
	claimMu               sync.Mutex
	enqueueMu             sync.Mutex
	liveLogMu             sync.RWMutex
	liveLogs              map[string]string
	activeWG              sync.WaitGroup
	deliveryPool          *deliveryLimiter
	remoteDeliveryPending atomic.Int32
	serverIOWaitBits      atomic.Uint64
	hasOnlineVSRNodeFn    func() bool
	vsrActive             atomic.Bool
	vsrStreamURLFn        func(jobID, filePath string) string
	localVSR              *vsr.Manager
	serverIOCapMu         sync.Mutex
	serverIORemoteCap     int
	serverIORemoteCapAt   time.Time
	reconcileMu           sync.Mutex
	lastReconcile         map[string]time.Time
	openclOnce            sync.Once
	openclTonemap         bool
	remoteOpenCLMu        sync.RWMutex
	remoteOpenCL          map[string]bool
	remoteStatusCache     sync.Map
}

// SetNodeOpenCLTonemap records whether a remote node supports OpenCL HDR->SDR tone-mapping.
func (s *Scheduler) SetNodeOpenCLTonemap(nodeID string, has bool) {
	if nodeID == "" || nodeID == "local" {
		return
	}
	s.remoteOpenCLMu.Lock()
	if s.remoteOpenCL == nil {
		s.remoteOpenCL = make(map[string]bool)
	}
	s.remoteOpenCL[nodeID] = has
	s.remoteOpenCLMu.Unlock()
}

// HasOpenCLTonemap lazily probes whether the local ffmpeg supports OpenCL HDR->SDR tone-mapping.
func (s *Scheduler) HasOpenCLTonemap() bool {
	s.openclOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.openclTonemap = compiler.ProbeOpenCLTonemap(ctx, s.ffmpegPath)
	})
	return s.openclTonemap
}

// New creates a new Scheduler with default Easy Does It / Lookahead worker counts.
func New(store *db.DB, logStore *logs.Store, cfg config.Config, encoder compiler.EncoderProvider, ffmpegPath, ffprobePath string) *Scheduler {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	if encoder == nil {
		encoder = compiler.CPUProvider{}
	}
	counts := WorkerCounts{GPU: 1, CPU: 1, IO: 1}
	maxCounts := counts
	paused := true
	localAutoWorkers := true
	maxLogsPerFile := 3
	if store != nil {
		if g, c, i, err := store.GetWorkerSettings(false); err == nil {
			counts = WorkerCounts{GPU: g, CPU: c, IO: i}
			maxCounts = counts
		}
		if g, c, i, err := store.GetMaxWorkerSettings(); err == nil {
			maxCounts = WorkerCounts{GPU: g, CPU: c, IO: i}
		}
		if v, err := store.GetAppSetting("local_paused"); err == nil && v == "false" {
			paused = false
		}
		if v, err := store.GetAppSetting("local_auto_workers"); err == nil && v == "false" {
			localAutoWorkers = false
		}
		if v, err := store.GetAppSetting("log_max_per_file"); err == nil && v != "" {
			if parsed, pErr := strconv.Atoi(v); pErr == nil && parsed >= 0 {
				maxLogsPerFile = parsed
			}
		}
	}
	var localVSRMgr *vsr.Manager
	if strings.TrimSpace(cfg.ConfigDir) != "" {
		localVSRMgr = vsr.NewManager(cfg.ConfigDir)
	}
	s := &Scheduler{
		store:              store,
		logStore:           logStore,
		cfg:                cfg,
		encoder:            encoder,
		Tracker:            progress.NewTracker(),
		ffmpegPath:         ffmpegPath,
		ffprobePath:        ffprobePath,
		counts:             counts,
		maxCounts:          maxCounts,
		paused:             paused,
		localAutoWorkers:   localAutoWorkers,
		maxLogsPerFile:     maxLogsPerFile,
		localCacheDir:      cfg.CacheDir,
		intelligentQueuing: true,
		autoScale:          make(map[string]*nodeAutoScaleState),
		activeCancels:      make(map[string]context.CancelFunc),
		liveLogs:           make(map[string]string),
		deliveryPool:       newDeliveryLimiter(),
		localVSR:           localVSRMgr,
	}
	s.workModel = NewWorkModel()
	s.burnMeter = NewBurnMeter(s.workModel)
	if store != nil {
		s.burnMeter.onScaleDownRequeue = s.RequeueActiveJobSilently
	}
	s.loadAutoScaleState()
	s.loadWorkModelState()
	return s
}

// SetVSRStreamURLResolver registers a callback that returns an authenticated HTTP stream URL
// for a job's input file when the VSR sidecar runs on a remote host without /media mounted.
func (s *Scheduler) SetVSRStreamURLResolver(fn func(jobID, filePath string) string) {
	s.mu.Lock()
	s.vsrStreamURLFn = fn
	s.mu.Unlock()
}

// SetHasOnlineVSRNode registers a callback reporting whether any online remote node has VSR installed.
func (s *Scheduler) SetHasOnlineVSRNode(fn func() bool) {
	s.mu.Lock()
	s.hasOnlineVSRNodeFn = fn
	s.mu.Unlock()
}

// CancelJob cancels a currently running job by ID, returning true if it was active.
func (s *Scheduler) CancelJob(jobID string) bool {
	s.remoteStatusCache.Delete(jobID)
	if s.burnMeter != nil {
		s.burnMeter.UnregisterJob(jobID, false, 0)
	}
	s.cancelMu.Lock()
	cancel, ok := s.activeCancels[jobID]
	s.cancelMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

// RequeueActiveJobSilently returns an overshot running job back to the queue without counting it
// as a failure, cancelling any local ffmpeg process (and letting remote nodes cancel via heartbeat).
func (s *Scheduler) RequeueActiveJobSilently(jobID string) {
	if s == nil || jobID == "" {
		return
	}
	s.remoteStatusCache.Delete(jobID)
	if s.store != nil {
		if err := s.store.RequeueStuckNodeJob(jobID); err != nil {
			return
		}
	}
	if s.Tracker != nil {
		s.Tracker.Delete(jobID)
	}
	if s.burnMeter != nil {
		s.burnMeter.UnregisterJob(jobID, false, 0)
	}
	s.liveLogMu.Lock()
	delete(s.liveLogs, jobID)
	s.liveLogMu.Unlock()
	s.cancelMu.Lock()
	cancel, ok := s.activeCancels[jobID]
	s.cancelMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
	log.Printf("AIMD scale-down: silently requeued job %s back to queue", jobID)
}

// SetWorkerCounts updates live worker concurrency limits and persists them in SQLite.
func (s *Scheduler) SetWorkerCounts(c WorkerCounts) {
	s.mu.Lock()
	if c.GPU < 0 {
		c.GPU = 0
	}
	if c.CPU < 0 {
		c.CPU = 0
	}
	if c.IO < 0 {
		c.IO = 0
	}
	s.counts = c
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.SaveWorkerSettings(false, c.GPU, c.CPU, c.IO)
	}
}

// GetWorkerCounts returns current worker concurrency limits.
func (s *Scheduler) GetWorkerCounts() WorkerCounts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.counts
}

// SetMaxWorkerCounts updates intelligent-queuing max worker caps and persists them separately in SQLite.
func (s *Scheduler) SetMaxWorkerCounts(c WorkerCounts) {
	s.mu.Lock()
	if c.GPU < 0 {
		c.GPU = 0
	}
	if c.CPU < 0 {
		c.CPU = 0
	}
	if c.IO < 0 {
		c.IO = 0
	}
	s.maxCounts = c
	s.mu.Unlock()
	if s.store != nil {
		_ = s.store.SaveMaxWorkerSettings(c.GPU, c.CPU, c.IO)
	}
}

// GetMaxWorkerCounts returns current intelligent-queuing max worker caps.
func (s *Scheduler) GetMaxWorkerCounts() WorkerCounts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.maxCounts
}

// SetPaused pauses or resumes dispatching queued jobs and persists the state across restarts.
func (s *Scheduler) SetPaused(paused bool) {
	s.mu.Lock()
	s.paused = paused
	store := s.store
	s.mu.Unlock()
	if store != nil {
		val := "true"
		if !paused {
			val = "false"
		}
		_ = store.SetAppSetting("local_paused", val)
	}
}

// IsPaused returns true when worker dispatching is paused.
func (s *Scheduler) IsPaused() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.paused
}

// GetLiveLog returns the in-memory live log for an actively running job, if available.
func (s *Scheduler) GetLiveLog(jobID string) (string, bool) {
	s.liveLogMu.RLock()
	defer s.liveLogMu.RUnlock()
	txt, ok := s.liveLogs[jobID]
	return txt, ok
}

func (s *Scheduler) setLiveLog(jobID, txt string) {
	s.liveLogMu.Lock()
	s.liveLogs[jobID] = txt
	s.liveLogMu.Unlock()
}

func (s *Scheduler) deleteLiveLog(jobID string) {
	s.liveLogMu.Lock()
	delete(s.liveLogs, jobID)
	s.liveLogMu.Unlock()
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// ReportRemoteProgress updates live progress and log buffer for an active remote job.

func (s *Scheduler) GetLocalOverflow() (allowCPUForGPU, allowGPUForCPU bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.localAllowCPUForGPU, s.localAllowGPUForCPU
}

// GetLocalAutoWorkers returns whether the local host node has automatic worker scaling enabled.
func (s *Scheduler) GetLocalAutoWorkers() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.localAutoWorkers
}

// SetLocalAutoWorkers configures whether the local host node uses automatic worker scaling.
func (s *Scheduler) SetLocalAutoWorkers(enabled bool) {
	s.mu.Lock()
	s.localAutoWorkers = enabled
	s.mu.Unlock()
}

// GetMaxLogsPerFile returns the max number of recent job logs retained per media file (0 = unlimited).
func (s *Scheduler) GetMaxLogsPerFile() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.maxLogsPerFile
}

// SetMaxLogsPerFile updates and persists the per-file job log retention count (0 = unlimited).
func (s *Scheduler) SetMaxLogsPerFile(n int) {
	if n < 0 {
		n = 0
	}
	s.mu.Lock()
	s.maxLogsPerFile = n
	store := s.store
	s.mu.Unlock()
	if store != nil {
		_ = store.SetAppSetting("log_max_per_file", strconv.Itoa(n))
	}
}

// PruneFileLogs removes stored log files and preview screenshots for fileID exceeding MaxLogsPerFile.
func (s *Scheduler) PruneFileLogs(fileID int64) int {
	keep := s.GetMaxLogsPerFile()
	if keep <= 0 || s.store == nil {
		return 0
	}
	items, err := s.store.ListPrunableJobArtifactsForFile(fileID, keep)
	if err != nil || len(items) == 0 {
		return 0
	}
	pruned := 0
	for _, item := range items {
		preview.DeletePreviews(s.cfg.ConfigDir, item.JobID)
		if item.LogPath != "" {
			if s.logStore != nil {
				_ = s.logStore.DeleteLog(item.LogPath)
			}
			if err := s.store.ClearPrunedLogPath(item.LogPath); err == nil {
				pruned++
			}
		}
	}
	return pruned
}

// PruneAllLogs removes stored log files and preview screenshots across all media files exceeding MaxLogsPerFile.
func (s *Scheduler) PruneAllLogs() (int, error) {
	keep := s.GetMaxLogsPerFile()
	if keep <= 0 || s.store == nil {
		return 0, nil
	}
	items, err := s.store.ListAllPrunableJobArtifacts(keep)
	if err != nil {
		return 0, err
	}
	pruned := 0
	for _, item := range items {
		preview.DeletePreviews(s.cfg.ConfigDir, item.JobID)
		if item.LogPath != "" {
			if s.logStore != nil {
				_ = s.logStore.DeleteLog(item.LogPath)
			}
			if err := s.store.ClearPrunedLogPath(item.LogPath); err == nil {
				pruned++
			}
		}
	}
	return pruned, nil
}

// SetLocalOverflow configures whether the host node allows CPUâ†’GPU and GPUâ†’CPU overflow.
func (s *Scheduler) SetLocalOverflow(allowCPUForGPU, allowGPUForCPU bool) {
	s.mu.Lock()
	s.localAllowCPUForGPU = allowCPUForGPU
	s.localAllowGPUForCPU = allowGPUForCPU
	s.mu.Unlock()
}

// GetCacheDir returns the host node's configured cache directory.
func (s *Scheduler) GetCacheDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.localCacheDir
}

// SetCacheDir updates the host node's cache directory for subsequent jobs.
func (s *Scheduler) SetCacheDir(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.localCacheDir = strings.TrimSpace(dir)
}

// GetCacheInput returns whether the local host node copies source files to cache before transcoding.
func (s *Scheduler) GetCacheInput() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cacheInput
}

// SetCacheInput configures whether the local host node copies source files to cache before transcoding.
func (s *Scheduler) SetCacheInput(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheInput = enabled
}

// GetIntelligentQueuing returns whether intelligent hardware-aware queuing is enabled.
func (s *Scheduler) GetIntelligentQueuing() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.intelligentQueuing
}

// SetIntelligentQueuing enables or disables intelligent hardware-aware queuing.
func (s *Scheduler) SetIntelligentQueuing(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intelligentQueuing = enabled
}

// GetQueueSort returns the manual queue sorting strategy (used when intelligent queuing is disabled).
func (s *Scheduler) GetQueueSort() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.queueSort == "" {
		return db.QueueSortNone
	}
	return s.queueSort
}

// SetQueueSort sets the manual queue sorting strategy.
func (s *Scheduler) SetQueueSort(sortKey string) {
	if !db.IsValidQueueSort(sortKey) {
		sortKey = db.QueueSortNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queueSort = sortKey
}

// NodeHeadroom captures live hardware utilization percentages and empirical burn rates on a node.

func isSquisharrCacheArtifact(name string) (string, bool) {
	if idx := strings.Index(name, ".squisharr.tmp."); idx > 0 {
		return name[:idx], true
	}
	if idx := strings.Index(name, ".squisharr.src."); idx > 0 {
		return name[:idx], true
	}
	if strings.HasSuffix(name, ".remote.out") {
		id := strings.TrimSuffix(name, ".remote.out")
		if id != "" {
			return id, true
		}
	}
	return "", false
}

// RecoverOnStartup marks interrupted local running jobs as failed (remote-node running jobs are preserved
// across temporary server restarts) and purges orphaned cache temp files.
func (s *Scheduler) RecoverOnStartup() (int64, error) {
	affected, err := s.store.MarkLocalRunningJobsInterrupted()
	if err != nil {
		return 0, err
	}
	cacheDir := s.GetCacheDir()
	entries, err := os.ReadDir(cacheDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if _, ok := isSquisharrCacheArtifact(e.Name()); ok {
				_ = os.Remove(filepath.Join(cacheDir, e.Name()))
			}
		}
	}
	return affected, nil
}

// PurgeOrphanedCacheFiles removes cache temp files in CacheDir whose job is no longer running
// and whose mtime is at least 5 minutes old (to avoid racing active uploads/staging).
func (s *Scheduler) PurgeOrphanedCacheFiles(now time.Time) int {
	if s.store == nil {
		return 0
	}
	cacheDir := s.GetCacheDir()
	if cacheDir == "" {
		return 0
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return 0
	}
	runningJobs, err := s.store.ListJobsByStatus(db.JobStatusRunning, 2000)
	if err != nil {
		return 0
	}
	running := make(map[string]struct{}, len(runningJobs))
	for _, j := range runningJobs {
		running[j.ID] = struct{}{}
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		jobID, ok := isSquisharrCacheArtifact(e.Name())
		if !ok {
			continue
		}
		if _, isRunning := running[jobID]; isRunning {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < 5*time.Minute {
			continue
		}
		if err := os.Remove(filepath.Join(cacheDir, e.Name())); err == nil {
			removed++
		}
	}
	if removed > 0 {
		log.Printf("Purged %d orphaned cache file(s) from %s", removed, cacheDir)
	}
	return removed
}

// RecoverNodeJobs marks running jobs assigned to a disconnected remote node as failed
// and cleans up only that node's trackers/temp files, leaving local and other nodes' running jobs untouched.
func (s *Scheduler) RecoverNodeJobs(nodeID string) (int64, error) {
	jobIDs, err := s.store.MarkNodeRunningJobsInterrupted(nodeID)
	if err != nil {
		return 0, err
	}
	for _, id := range jobIDs {
		if s.Tracker != nil {
			s.Tracker.Delete(id)
		}
		s.liveLogMu.Lock()
		delete(s.liveLogs, id)
		s.liveLogMu.Unlock()
		if s.cfg.CacheDir != "" {
			_ = os.Remove(filepath.Join(s.cfg.CacheDir, fmt.Sprintf("%s.remote.out", id)))
		}
	}
	return int64(len(jobIDs)), nil
}

func (s *Scheduler) loadWorkModelState() {
	if s.store == nil || s.workModel == nil {
		return
	}
	if raw, err := s.store.GetAppSetting(workModelSettingKey); err == nil && raw != "" {
		_ = s.workModel.UnmarshalState(raw)
	}
	if s.burnMeter != nil {
		if raw, err := s.store.GetAppSetting(burnMeterSettingKey); err == nil && raw != "" {
			_ = s.burnMeter.UnmarshalState(raw)
		}
	}
}

func (s *Scheduler) saveWorkModelState(force bool, now time.Time) {
	if s.store == nil || s.workModel == nil {
		return
	}
	s.workModel.mu.RLock()
	dirty := s.workModel.dirty
	lastSaved := s.workModel.lastSaved
	s.workModel.mu.RUnlock()
	if s.burnMeter != nil {
		s.burnMeter.mu.Lock()
		bmDirty := s.burnMeter.dirty
		s.burnMeter.mu.Unlock()
		if bmDirty || force {
			if raw, err := s.burnMeter.MarshalState(); err == nil {
				if err := s.store.SetAppSetting(burnMeterSettingKey, raw); err == nil {
					s.burnMeter.mu.Lock()
					s.burnMeter.dirty = false
					s.burnMeter.mu.Unlock()
				}
			}
		}
	}
	if !dirty {
		return
	}
	if !force && !lastSaved.IsZero() && now.Sub(lastSaved) < 30*time.Second {
		return
	}
	raw, err := s.workModel.MarshalState()
	if err != nil {
		return
	}
	if err := s.store.SetAppSetting(workModelSettingKey, raw); err == nil {
		s.workModel.mu.Lock()
		s.workModel.dirty = false
		s.workModel.lastSaved = now
		s.workModel.mu.Unlock()
	}
}

// Wait blocks until all in-flight local worker goroutines exit (so child ffmpeg processes are
// killed and reaped on shutdown) or until timeout elapses.
func (s *Scheduler) Wait(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		s.activeWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
	s.saveWorkModelState(true, time.Now())
}

// EnqueueLibrary evaluates pending files in lib against its TargetProfile and queues non-compliant ones.
func (s *Scheduler) EnqueueLibrary(lib db.Library) (int, error) {
	s.enqueueMu.Lock()
	defer s.enqueueMu.Unlock()

	if !lib.Enabled {
		return 0, nil
	}
	prof, err := s.store.GetProfile(lib.ProfileID)
	if err != nil {
		return 0, fmt.Errorf("load profile %d: %w", lib.ProfileID, err)
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		return 0, fmt.Errorf("parse profile %d: %w", prof.ID, err)
	}

	files, err := s.store.ListPendingMediaFilesByLibrary(lib.ID)
	if err != nil {
		return 0, err
	}

	queued := 0
	for _, mf := range files {
		if mf.Status != db.FileStatusPending {
			continue
		}
		var probe scanner.ProbeResult
		if err := json.Unmarshal([]byte(mf.FFprobeJSON), &probe); err != nil {
			continue
		}
		diff := profile.Evaluate(spec, &probe, mf.Path)
		if diff.Compliant || len(diff.Tasks) == 0 {
			_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusCompliant, "")
			continue
		}

		diffBytes, _ := json.Marshal(diff.Tasks)
		jobID := uuid.NewString()
		tempOut := filepath.Join(s.cfg.CacheDir, fmt.Sprintf("%s.squisharr.tmp.%s", jobID, diff.TargetContainer))
		compiled := compiler.Compile(diff, spec, &probe, s.encoder, mf.Path, tempOut)

		job := &db.Job{
			ID:                jobID,
			FileID:            mf.ID,
			LibraryID:         lib.ID,
			NodeID:            "local",
			WorkerType:        compiled.WorkerType,
			ProfileVersion:    prof.Version,
			TaskDiffJSON:      string(diffBytes),
			FFmpegCommand:     s.ffmpegPath + " " + strings.Join(compiled.Args, " "),
			Status:            db.JobStatusQueued,
			OriginalSizeBytes: mf.SizeBytes,
			QueuedAt:          time.Now().UTC(),
		}
		if err := s.store.CreateJob(job); err != nil {
			if active, herr := s.store.HasActiveJobForFile(mf.ID); herr == nil && active {
				_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusQueued, "")
				continue
			}
			return queued, err
		}
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusQueued, "")
		queued++
	}
	if queued > 0 {
		log.Printf("Enqueued %d job(s) for library %q (id=%d)", queued, lib.Name, lib.ID)
	}
	return queued, nil
}

// ExecuteJob runs a single compiled job, captures full stdout/stderr + orchestration logs,
// verifies output, atomically replaces the original file, and records history.
func (s *Scheduler) ExecuteJob(ctx context.Context, job *db.Job, mf db.MediaFile, lib db.Library, spec profile.TargetProfileSpec, compiled compiler.CompiledCommand) error {
	return s.executeJob(ctx, job, mf, lib, spec, compiled, nil)
}

func (s *Scheduler) executeJob(ctx context.Context, job *db.Job, mf db.MediaFile, lib db.Library, spec profile.TargetProfileSpec, compiled compiler.CompiledCommand, onTranscodeDone func()) error {
	start := time.Now().UTC()
	log.Printf("Starting job %s (worker=%s, file=%s)", job.ID, job.WorkerType, mf.Path)
	job.NodeID = "local"
	job.Status = db.JobStatusRunning
	job.StartedAt = &start
	_ = s.store.MarkJobStartedWithWorker(job.ID, start, job.WorkerType)
	_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusRunning, "")

	var logBuf strings.Builder
	fmt.Fprintf(&logBuf, "[orchestration] job_id=%s node=%s worker=%s pipeline=%s\n", job.ID, job.NodeID, job.WorkerType, compiled.PipelineMode)
	s.setLiveLog(job.ID, logBuf.String())
	defer s.deleteLiveLog(job.ID)

	// If compiled input points to a staged cache path, copy the source file there before running FFmpeg.
	inputPath := ""
	for i := 0; i+1 < len(compiled.Args); i++ {
		if compiled.Args[i] == "-i" {
			inputPath = compiled.Args[i+1]
			break
		}
	}
	var stagedInput string
	var copyRate float64
	if inputPath != "" && inputPath != mf.Path {
		stagedInput = inputPath
		if s.Tracker != nil {
			s.Tracker.SetStage(job.ID, "Copy to cache")
		}
		fmt.Fprintf(&logBuf, "[orchestration] staging_input=%s -> %s\n", mf.Path, stagedInput)
		s.setLiveLog(job.ID, logBuf.String())
		var copyErr error
		copyRate, copyErr = CopyFileWithProgress(mf.Path, stagedInput, func(copied, total int64, rate float64) {
			if s.Tracker == nil || total <= 0 {
				return
			}
			pct := float64(copied) / float64(total) * 100
			var stageETA float64
			if rate > 0 {
				copyBackEst := float64(total) * 0.5 / rate
				stageETA = float64(total-copied)/rate + copyBackEst + 1.0
			}
			s.Tracker.SetStageProgress(job.ID, "Copy to cache", pct, stageETA)
		})
		if copyErr != nil {
			_ = os.Remove(stagedInput)
			job.Status = db.JobStatusFailed
			job.ErrorSummary = fmt.Sprintf("stage input to cache failed: %v", copyErr)
			finished := time.Now().UTC()
			job.FinishedAt = &finished
			job.DurationMS = finished.Sub(start).Milliseconds()
			_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
			return s.store.UpdateJobCompletion(job)
		}
		defer os.Remove(stagedInput)
	}

	fmt.Fprintf(&logBuf, "[orchestration] command=%s %s\n", s.ffmpegPath, strings.Join(compiled.Args, " "))
	s.setLiveLog(job.ID, logBuf.String())

	var totalDur float64
	if mf.FFprobeJSON != "" {
		var pr scanner.ProbeResult
		if json.Unmarshal([]byte(mf.FFprobeJSON), &pr) == nil {
			totalDur = pr.DurationSeconds()
		}
	}

	jobCtx, jobCancel := context.WithCancel(ctx)
	s.cancelMu.Lock()
	s.activeCancels[job.ID] = jobCancel
	s.cancelMu.Unlock()
	defer func() {
		jobCancel()
		s.cancelMu.Lock()
		delete(s.activeCancels, job.ID)
		s.cancelMu.Unlock()
	}()

	var stdoutBuf, stderrBuf bytes.Buffer
	var liveStdout, liveStderr syncBuffer

	buildLiveSnapshot := func() string {
		var snap strings.Builder
		snap.WriteString(logBuf.String())
		if out := liveStdout.String(); out != "" {
			snap.WriteString("--- FFMPEG STDOUT ---\n")
			snap.WriteString(out)
		}
		if errOut := liveStderr.String(); errOut != "" {
			snap.WriteString("\n--- FFMPEG STDERR ---\n")
			snap.WriteString(errOut)
		}
		return snap.String()
	}

	if s.Tracker != nil {
		s.Tracker.SetStage(job.ID, "Transcoding")
		if copyRate > 0 && mf.SizeBytes > 0 {
			s.Tracker.SetExtraETA(job.ID, (float64(mf.SizeBytes)*0.5)/copyRate+1.0)
		} else {
			s.Tracker.SetExtraETA(job.ID, 1.5)
		}
	}

	runAttempt := func(ffmpegArgs []string) (*exec.Cmd, error) {
		stdoutBuf.Reset()
		stderrBuf.Reset()
		liveStdout.mu.Lock()
		liveStdout.buf.Reset()
		liveStdout.mu.Unlock()
		liveStderr.mu.Lock()
		liveStderr.buf.Reset()
		liveStderr.mu.Unlock()

		c := exec.CommandContext(jobCtx, s.ffmpegPath, ffmpegArgs...)
		c.Stdout = io.MultiWriter(&stdoutBuf, &liveStdout)
		c.Stderr = io.MultiWriter(progress.NewStderrWriter(s.Tracker, job.ID, totalDur, &stderrBuf), &liveStderr)

		if startErr := c.Start(); startErr != nil {
			return c, startErr
		}
		bnDone := make(chan struct{})
		go func() {
			t := time.NewTicker(1 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-bnDone:
					return
				case <-jobCtx.Done():
					return
				case <-t.C:
					s.setLiveLog(job.ID, buildLiveSnapshot())
				}
			}
		}()
		if s.Tracker != nil && c.Process != nil {
			pid := c.Process.Pid
			go func() {
				var procSampler metrics.ProcCPUSampler
				bnTracker := metrics.NewBottleneckTracker()
				procSampler.Sample(pid)
				t := time.NewTicker(1500 * time.Millisecond)
				defer t.Stop()
				for {
					select {
					case <-bnDone:
						return
					case <-jobCtx.Done():
						return
					case <-t.C:
						procCPU, inIOWait := procSampler.Sample(pid)
						gpu := metrics.SampleGPU()
						bn := bnTracker.Update("Transcoding", procCPU, inIOWait, gpu)
						s.Tracker.SetBottleneck(job.ID, bn)
					}
				}
			}()
		}
		wErr := c.Wait()
		close(bnDone)
		return c, wErr
	}

	cmd, runErr := runAttempt(compiled.Args)
	if runErr != nil && jobCtx.Err() == nil {
		if fallbackArgs, ok := compiler.StripCUDAOutputFormatFallback(compiled.Args, stderrBuf.String()); ok {
			_ = os.Remove(compiled.Args[len(compiled.Args)-1])
			fmt.Fprintf(&logBuf, "\n--- FFMPEG FILTER REINIT FAILURE (RETRYING WITHOUT -hwaccel_output_format cuda) ---\n%s\n", stderrBuf.String())
			fmt.Fprintf(&logBuf, "[orchestration] fallback_command=%s %s\n", s.ffmpegPath, strings.Join(fallbackArgs, " "))
			s.setLiveLog(job.ID, logBuf.String())
			cmd, runErr = runAttempt(fallbackArgs)
		} else if !compiler.IsNVENCConcurrencyLimitError(stderrBuf.String()) {
			if fallbackArgs, ok := compiler.StripOpenCLToCPUTonemap(compiled.Args); ok {
				_ = os.Remove(compiled.Args[len(compiled.Args)-1])
				fmt.Fprintf(&logBuf, "\n--- FFMPEG OPENCL TONEMAP FAILURE (RETRYING ON CPU ZSCALE+TONEMAP) ---\n%s\n", stderrBuf.String())
				fmt.Fprintf(&logBuf, "[orchestration] fallback_command=%s %s\n", s.ffmpegPath, strings.Join(fallbackArgs, " "))
				s.setLiveLog(job.ID, logBuf.String())
				cmd, runErr = runAttempt(fallbackArgs)
			}
		}
	}
	if s.Tracker != nil {
		defer s.Tracker.Delete(job.ID)
	}
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	job.ExitCode = &exitCode

	logBuf.WriteString("--- FFMPEG STDOUT ---\n")
	logBuf.WriteString(stdoutBuf.String())
	logBuf.WriteString("\n--- FFMPEG STDERR ---\n")
	logBuf.WriteString(stderrBuf.String())
	s.setLiveLog(job.ID, logBuf.String())

	tempOutPath := compiled.Args[len(compiled.Args)-1]
	finished := time.Now().UTC()
	job.FinishedAt = &finished
	job.DurationMS = finished.Sub(start).Milliseconds()

	if jobCtx.Err() != nil && ctx.Err() == nil {
		_ = os.Remove(tempOutPath)
		if st, found, err := s.store.GetJobStatus(job.ID); err == nil && found && st == db.JobStatusQueued {
			return nil
		}
		job.Status = db.JobStatusFailed
		job.ErrorSummary = "cancelled by user"
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
	} else if runErr != nil {
		_ = os.Remove(tempOutPath)
		if compiler.IsNVENCConcurrencyLimitError(stderrBuf.String()) && job.WorkerType == db.WorkerGPU {
			if s.burnMeter != nil {
				otherGPU := s.countRunningJobsForNode("local").GPU - 1
				s.burnMeter.RecordNVENCSessionLimit("local", otherGPU, time.Now())
			}
			if rqErr := s.store.RequeueStuckNodeJob(job.ID); rqErr == nil {
				log.Printf("Local node hit NVENC session limit on job %s; requeued automatically", job.ID)
				return nil
			}
		}
		job.Status = db.JobStatusFailed
		job.ErrorSummary = fmt.Sprintf("ffmpeg exited with code %d: %v", exitCode, runErr)
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
		if lib.AutoDeleteFailures {
			fmt.Fprintf(&logBuf, "\n[orchestration] auto_delete_failures=true: deleting %s\n", mf.Path)
			_ = os.Remove(mf.Path)
		}
	} else {
		if onTranscodeDone != nil {
			onTranscodeDone()
		}
		var stageFn func(string)
		var copyBackFn func(int64, int64, float64)
		if s.Tracker != nil {
			stageFn = func(st string) {
				var eta float64
				if st == "Verifying output (ffprobe)" {
					eta = 1.0
					if copyRate > 0 && mf.SizeBytes > 0 {
						eta += (float64(mf.SizeBytes) * 0.5) / copyRate
					}
				}
				s.Tracker.SetStageProgress(job.ID, st, 99, eta)
			}
			copyBackFn = func(copied, total int64, rate float64) {
				if total <= 0 {
					return
				}
				pct := float64(copied) / float64(total) * 100
				var eta float64
				if rate > 0 {
					eta = float64(total-copied) / rate
				}
				s.Tracker.SetStageProgress(job.ID, "Move to library", pct, eta)
			}
		}
		finalPath, ver, verErr := s.finalizeTranscode(
			ctx, job, mf, lib, spec.Guardrail.RequireSmaller, spec.Guardrail.MaxSizeRatio, tempOutPath, compiled.OutputExt, stageFn, copyBackFn,
		)
		if verErr != nil {
			fmt.Fprintf(&logBuf, "\n[orchestration] verification_failed=%s\n", verErr.Error())
		} else {
			fmt.Fprintf(&logBuf, "\n[orchestration] atomic_replace=%s original=%d output=%d\n", finalPath, ver.OriginalSize, ver.OutputSize)
		}
	}

	if s.logStore != nil {
		if relPath, logSize, err := s.logStore.WriteJobLog(job.ID, logBuf.String()); err == nil {
			job.LogPath = relPath
			job.LogSizeBytes = logSize
		} else {
			log.Printf("job %s WriteJobLog warning: %v", job.ID, err)
		}
	}

	if err := s.store.UpdateJobCompletion(job); err != nil {
		return err
	}
	if job.LogPath != "" {
		s.PruneFileLogs(mf.ID)
	}
	return nil
}

func (s *Scheduler) finalizeTranscode(
	ctx context.Context,
	job *db.Job,
	mf db.MediaFile,
	lib db.Library,
	requireSmaller bool,
	maxSizeRatio float64,
	outputPath string,
	targetExt string,
	stageFn func(string),
	copyBackFn func(int64, int64, float64),
) (string, VerificationResult, error) {
	var verErr error
	var finalPath string
	var ver VerificationResult
	if lib.ThoroughHealthCheck {
		if stageFn != nil {
			stageFn("Health check (output)")
		} else if s.Tracker != nil {
			s.Tracker.SetStageProgress(job.ID, "Health check (output)", 98, 2.0)
		}
		if hcErr := RunThoroughHealthCheck(ctx, s.ffmpegPath, outputPath); hcErr != nil {
			_ = os.Remove(outputPath)
			verErr = hcErr
		}
	}
	var beforePreviewPath, afterPreviewPath string
	var previewTS float64
	var hasLocalPreview bool
	if verErr == nil && (job.NodeID == "" || job.NodeID == "local") && preview.HasVideoTranscode(job.TaskDiffJSON) {
		beforePreviewPath, afterPreviewPath = preview.PreviewPaths(s.cfg.ConfigDir, job.ID)
		ts, prevErr := preview.CaptureComparisonPair(ctx, s.ffmpegPath, s.ffprobePath, mf.Path, outputPath, 0, beforePreviewPath, afterPreviewPath)
		if prevErr != nil {
			log.Printf("preview capture warning (job=%s): %v", job.ID, prevErr)
			_ = os.Remove(beforePreviewPath)
			_ = os.Remove(afterPreviewPath)
		} else {
			previewTS = ts
			hasLocalPreview = true
		}
	}
	if verErr == nil {
		finalPath, ver, verErr = VerifyAndDeliverWithCallbacks(
			ctx, s.ffprobePath, mf.Path, outputPath,
			targetExt, requireSmaller, maxSizeRatio,
			lib.OutputDir, lib.Paths, stageFn, copyBackFn,
		)
	}
	if verErr != nil && hasLocalPreview {
		_ = os.Remove(beforePreviewPath)
		_ = os.Remove(afterPreviewPath)
		hasLocalPreview = false
	}
	verBytes, _ := json.Marshal(ver)
	job.VerificationJSON = string(verBytes)
	if ver.OriginalSize > 0 {
		job.OriginalSizeBytes = ver.OriginalSize
	}
	if ver.OutputSize > 0 {
		job.OutputSizeBytes = &ver.OutputSize
	}
	if verErr != nil {
		job.Status = db.JobStatusFailed
		job.ErrorSummary = verErr.Error()
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
		return "", ver, verErr
	}
	if hasLocalPreview {
		_ = s.store.SetJobPreviewTimestamp(job.ID, previewTS)
	}
	job.Status = db.JobStatusSuccess
	newPath := ""
	if lib.OutputDir == "" && finalPath != mf.Path {
		newPath = finalPath
	}
	_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusSuccess, newPath)
	return finalPath, ver, nil
}

type slotPool struct {
	mu                sync.Mutex
	activeCounts      map[db.WorkerType]int
	inFlight          map[string]bool
	pendingDeliveries int
	deliverySem       chan struct{} // 1 dedicated reserved I/O delivery worker fallback when deliveryPool is nil
	deliveryPool      *deliveryLimiter
	deliveryConcs     map[string]int
}

func newSlotPool() *slotPool {
	return &slotPool{
		activeCounts: map[db.WorkerType]int{
			db.WorkerGPU: 0,
			db.WorkerCPU: 0,
			db.WorkerIO:  0,
		},
		inFlight:      make(map[string]bool),
		deliverySem:   make(chan struct{}, 1),
		deliveryConcs: make(map[string]int),
	}
}

func (p *slotPool) tryAcquire(jobID string, slotType db.WorkerType, limits WorkerCounts) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight[jobID] {
		return false
	}
	// Backpressure: allow 1 finished output to be delivering while starting the next job;
	// pause new GPU/CPU dispatches once 2+ outputs are backed up awaiting/in delivery.
	if slotType != db.WorkerIO && p.pendingDeliveries >= 2 {
		return false
	}
	limit := limits.IO
	switch slotType {
	case db.WorkerGPU:
		limit = limits.GPU
	case db.WorkerCPU:
		limit = limits.CPU
	}
	if p.activeCounts[slotType] >= limit {
		return false
	}
	p.activeCounts[slotType]++
	p.inFlight[jobID] = true
	return true
}

func (p *slotPool) handoffToIO(ctx context.Context, jobID string, fromSlot db.WorkerType, getLimits func() WorkerCounts) (heldSlot db.WorkerType, wasDelivery bool) {
	if fromSlot == db.WorkerIO {
		return db.WorkerIO, false
	}
	p.mu.Lock()
	p.activeCounts[fromSlot]--
	p.pendingDeliveries++
	dp := p.deliveryPool
	p.mu.Unlock()

	if dp != nil {
		conc, ok := dp.Acquire(ctx, func() int {
			if getLimits != nil {
				return getLimits().IO
			}
			return 1
		})
		p.mu.Lock()
		if p.pendingDeliveries > 0 {
			p.pendingDeliveries--
		}
		if ok {
			p.deliveryConcs[jobID] = conc
		}
		p.mu.Unlock()
		return "", ok
	}

	select {
	case p.deliverySem <- struct{}{}:
		p.mu.Lock()
		if p.pendingDeliveries > 0 {
			p.pendingDeliveries--
		}
		p.mu.Unlock()
		return "", true
	case <-ctx.Done():
		p.mu.Lock()
		if p.pendingDeliveries > 0 {
			p.pendingDeliveries--
		}
		p.mu.Unlock()
		return "", false
	}
}

func (p *slotPool) releaseDelivery(jobID string, bytesWritten int64, elapsed time.Duration, ioWaitPct float64, maxIO int) {
	p.mu.Lock()
	dp := p.deliveryPool
	conc, ok := p.deliveryConcs[jobID]
	if ok {
		delete(p.deliveryConcs, jobID)
	}
	p.mu.Unlock()
	if dp != nil && ok {
		dp.Release(conc, bytesWritten, elapsed, ioWaitPct, maxIO, time.Now())
	}
}

func (p *slotPool) release(jobID string, heldSlot db.WorkerType, wasDelivery bool) {
	if wasDelivery {
		p.mu.Lock()
		dp := p.deliveryPool
		_, hasConc := p.deliveryConcs[jobID]
		p.mu.Unlock()
		if dp != nil {
			if hasConc {
				p.releaseDelivery(jobID, 0, 0, 0, 1)
			}
		} else {
			select {
			case <-p.deliverySem:
			default:
			}
		}
	}
	p.mu.Lock()
	if heldSlot != "" && p.activeCounts[heldSlot] > 0 {
		p.activeCounts[heldSlot]--
	}
	delete(p.inFlight, jobID)
	p.mu.Unlock()
}

// Start runs the background worker dispatch loop until ctx is canceled,
// respecting live GPU, CPU, and I/O worker concurrency limits.
func (s *Scheduler) Start(ctx context.Context) {
	s.ResumeLocalVSR(ctx)

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	purgeTicker := time.NewTicker(10 * time.Minute)
	defer purgeTicker.Stop()

	pool := newSlotPool()
	pool.deliveryPool = s.deliveryPool

	for {
		select {
		case <-ctx.Done():
			return
		case <-purgeTicker.C:
			s.PurgeOrphanedCacheFiles(time.Now())
			if s.store != nil {
				_ = s.store.PruneSchedulerTelemetry(time.Now().Add(-7 * 24 * time.Hour))
			}
		case <-ticker.C:
			if s.burnMeter != nil {
				nowTick := time.Now()
				if s.store != nil {
					if running, rErr := s.store.ListJobsByStatus(db.JobStatusRunning, 500); rErr == nil {
						activeIDs := make(map[string]struct{}, len(running))
						for _, rj := range running {
							activeIDs[rj.ID] = struct{}{}
							if !s.burnMeter.HasActiveJob(rj.ID) {
								nid := rj.NodeID
								if nid == "" {
									nid = "local"
								}
								var curPct float64
								if s.Tracker != nil {
									if info, ok := s.Tracker.Get(rj.ID); ok {
										curPct = info.Percent
									}
								}
								feat, workSec := s.loadJobFeaturesAndWork(nid, rj, rj.WorkerType == db.WorkerCPU)
								s.burnMeter.AdoptRunningJob(rj.ID, nid, feat, workSec, nid != "local", curPct, nowTick)
							}
						}
						s.burnMeter.PruneInactive(activeIDs, nowTick)
					}
				}
				s.burnMeter.SampleAndEvaluateProbes(s.Tracker, nowTick)
				s.saveWorkModelState(false, nowTick)
				s.recordTelemetrySnapshots(nowTick)
			}
			if s.IsPaused() {
				continue
			}
			smart := s.GetIntelligentQueuing()
			effectiveAuto := smart
			var queued []db.Job
			var err error
			if smart {
				queued, err = s.store.ListEnabledQueuedJobs(500)
			} else {
				queued, err = s.store.ListEnabledQueuedJobsSorted(500, s.GetQueueSort())
			}
			if err != nil || len(queued) == 0 {
				continue
			}
			s.dispatchSubtitleRemovalIfIdle(ctx, queued)
			baseCaps := s.GetWorkerCounts()
			if smart {
				baseCaps = s.GetMaxWorkerCounts()
			}
			schedDec := s.GetNodeScheduleDecision("local", baseCaps, time.Now())
			baseCaps = schedDec.Caps
			limits := baseCaps
			hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
			cpuPct, ioWaitPct := s.cpuSampler.SampleBreakdown()
			prevIOWait := math.Float64frombits(s.serverIOWaitBits.Load())
			smoothedIOWait := ioWaitPct
			if prevIOWait > 0 {
				smoothedIOWait = 0.3*ioWaitPct + 0.7*prevIOWait
			}
			s.serverIOWaitBits.Store(math.Float64bits(smoothedIOWait))
			if !schedDec.Allowed {
				continue
			}

			var bnCtx BottleneckContext
			var localHR NodeHeadroom
			if effectiveAuto {
				bnCtx = s.buildBottleneckContext("local")
				if smart {
					queued = prioritizeQueuedJobsForNode(queued, bnCtx, "local", hasNVENC, false)
				}
				gpu := metrics.SampleGPU()
				localHR = NodeHeadroom{
					CPUPercent:     cpuPct,
					EncoderPercent: gpu.Encoder,
					DecoderPercent: gpu.Decoder,
					GPUPercent:     gpu.GPU,
					IOWaitPercent:  ioWaitPct,
					HasNVENC:       hasNVENC,
					GPUBurnRate:    bnCtx.GPUBurnRate,
					CPUBurnRate:    bnCtx.CPUBurnRate,
					IOBurnRate:     bnCtx.IOBurnRate,
				}
				s.setNodeHeadroom("local", localHR)
				if !smart {
					pool.mu.Lock()
					activeCounts := WorkerCounts{
						GPU: pool.activeCounts[db.WorkerGPU],
						CPU: pool.activeCounts[db.WorkerCPU],
						IO:  pool.activeCounts[db.WorkerIO],
					}
					pool.mu.Unlock()
					limits = s.AssessAutoLimits("local", baseCaps, activeCounts, localHR, bnCtx, hasNVENC, time.Now())
				}
			}

			tryDispatch := func(j db.Job, slotType db.WorkerType, forceCPU bool) bool {
				if profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
					return false
				}
				if slotType == db.WorkerGPU && s.burnMeter != nil && s.burnMeter.AtNVENCSessionCap("local", time.Now()) {
					return false
				}
				if !pool.tryAcquire(j.ID, slotType, limits) {
					return false
				}

				j.WorkerType = slotType
				jobStart := time.Now()
				if s.burnMeter != nil {
					feat, workSec := s.loadJobFeaturesAndWork("local", j, forceCPU)
					s.burnMeter.RegisterDispatch(j.ID, "local", feat, workSec, false, jobStart)
				}
				s.activeWG.Add(1)
				go func(job db.Job, slot db.WorkerType, useCPU bool, startedAt time.Time) {
					defer s.activeWG.Done()
					var slotMu sync.Mutex
					heldSlot := slot
					wasDelivery := false
					var delivStart time.Time
					defer func() {
						if s.burnMeter != nil {
							s.burnMeter.UnregisterJob(job.ID, job.Status == db.JobStatusSuccess, time.Since(startedAt).Seconds())
						}
						slotMu.Lock()
						hs, wd, ds := heldSlot, wasDelivery, delivStart
						slotMu.Unlock()
						if wd && pool.deliveryPool != nil {
							var outBytes int64
							if job.OutputSizeBytes != nil && *job.OutputSizeBytes > 0 {
								outBytes = *job.OutputSizeBytes
							}
							_, ioWait := s.cpuSampler.SampleBreakdown()
							var elapsed time.Duration
							if !ds.IsZero() {
								elapsed = time.Since(ds)
							}
							pool.releaseDelivery(job.ID, outBytes, elapsed, ioWait, s.GetWorkerCounts().IO)
						}
						pool.release(job.ID, hs, wd)
					}()
					onTranscodeDone := func() {
						if slot == db.WorkerIO {
							return
						}
						if s.Tracker != nil {
							s.Tracker.SetStage(job.ID, "Waiting for I/O")
						}
						nextSlot, delivery := pool.handoffToIO(ctx, job.ID, slot, s.GetWorkerCounts)
						slotMu.Lock()
						heldSlot = nextSlot
						wasDelivery = delivery
						if delivery {
							delivStart = time.Now()
						}
						slotMu.Unlock()
					}
					s.dispatchJobWithHandoff(ctx, &job, useCPU, onTranscodeDone)
				}(j, slotType, forceCPU, jobStart)
				return true
			}

			if smart {
				allowCPU, allowGPU := s.GetLocalOverflow()
				pool.mu.Lock()
				activeCounts := WorkerCounts{
					GPU: pool.activeCounts[db.WorkerGPU],
					CPU: pool.activeCounts[db.WorkerCPU],
					IO:  pool.activeCounts[db.WorkerIO],
				}
				pool.mu.Unlock()
				localSlotOK := func(st db.WorkerType) bool {
					switch st {
					case db.WorkerGPU:
						return hasNVENC && activeCounts.GPU < limits.GPU
					case db.WorkerCPU:
						return activeCounts.CPU < limits.CPU
					case db.WorkerIO:
						return activeCounts.IO < limits.IO
					default:
						return false
					}
				}
				if best, bestSlot, _, _, ok := s.SelectBestQueuedJob(
					"local", queued, false, localSlotOK,
					allowCPU, allowGPU,
					baseCaps.CPU > 0, baseCaps.GPU > 0 && hasNVENC,
					time.Now(),
				); ok {
					tryDispatch(best, bestSlot, bestSlot == db.WorkerCPU && best.WorkerType == db.WorkerGPU)
				}
				continue
			}

			// Pass 1: Dispatch native jobs to their matching worker type.
			for i := range queued {
				if baseCaps.CPU == 0 {
					if queued[i].WorkerType == db.WorkerCPU {
						continue
					}
					if f, _ := s.loadJobFeaturesAndWork("local", queued[i], false); f.UsesCPUTonemap() || f.AudioEncodeCount > 0 {
						continue
					}
				}
				if baseCaps.GPU == 0 && queued[i].WorkerType == db.WorkerGPU {
					continue
				}
				tryDispatch(queued[i], queued[i].WorkerType, false)
			}

			// Track whether native jobs remain queued for each worker type after Pass 1.
			hasNativeQueued := map[db.WorkerType]bool{}
			pool.mu.Lock()
			for i := range queued {
				if !pool.inFlight[queued[i].ID] {
					hasNativeQueued[queued[i].WorkerType] = true
				}
			}
			pool.mu.Unlock()

			// Pass 2: Overflow fill-in only when a worker type has no native jobs queued.
			for i := range queued {
				pool.mu.Lock()
				alreadyRunning := pool.inFlight[queued[i].ID]
				pool.mu.Unlock()
				if alreadyRunning {
					continue
				}
				j := queued[i]
				allowCPU, allowGPU := s.GetLocalOverflow()
				schedSpec := profile.SchedulingSpec{
					AllowCPUForGPU: allowCPU && baseCaps.CPU > 0,
					AllowGPUForCPU: allowGPU && baseCaps.GPU > 0 && hasNVENC,
				}
				if effectiveAuto {
					if schedSpec.AllowCPUForGPU && (localHR.CPUPercent >= 65 || bnCtx.HasCPUBound) {
						schedSpec.AllowCPUForGPU = false
					}
					if schedSpec.AllowGPUForCPU && (!localHR.HasNVENC || localHR.EncoderPercent >= 65 || bnCtx.HasGPUBound) {
						schedSpec.AllowGPUForCPU = false
					}
				}
				if slot, forceCPU, ok := PickOverflowSlot(j.WorkerType, schedSpec, hasNativeQueued[db.WorkerCPU], hasNativeQueued[db.WorkerGPU]); ok && (!effectiveAuto || allowOverflowForBottleneck(slot, bnCtx)) {
					tryDispatch(j, slot, forceCPU)
				}
			}
		}
	}
}

func (s *Scheduler) loadProfileScheduling(libraryID int64) profile.SchedulingSpec {
	lib, err := s.store.GetLibrary(libraryID)
	if err != nil {
		return profile.SchedulingSpec{}
	}
	prof, err := s.store.GetProfile(lib.ProfileID)
	if err != nil {
		return profile.SchedulingSpec{}
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		return profile.SchedulingSpec{}
	}
	return spec.Scheduling
}

// PickOverflowSlot determines if a queued job can overflow to an idle non-native worker slot.

func (s *Scheduler) resolveJobContext(job *db.Job) (*db.Library, *db.MediaFile, profile.TargetProfileSpec, scanner.ProbeResult, profile.DiffResult, error) {
	lib, err := s.store.GetLibrary(job.LibraryID)
	if err != nil {
		return nil, nil, profile.TargetProfileSpec{}, scanner.ProbeResult{}, profile.DiffResult{}, err
	}
	prof, err := s.store.GetProfile(lib.ProfileID)
	if err != nil {
		return nil, nil, profile.TargetProfileSpec{}, scanner.ProbeResult{}, profile.DiffResult{}, err
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		return nil, nil, profile.TargetProfileSpec{}, scanner.ProbeResult{}, profile.DiffResult{}, err
	}
	mf, err := s.store.GetMediaFile(job.FileID)
	if err != nil {
		return nil, nil, profile.TargetProfileSpec{}, scanner.ProbeResult{}, profile.DiffResult{}, fmt.Errorf("media file %d not found: %w", job.FileID, err)
	}
	var probe scanner.ProbeResult
	_ = json.Unmarshal([]byte(mf.FFprobeJSON), &probe)
	diff := profile.Evaluate(spec, &probe, mf.Path)
	return lib, mf, spec, probe, diff, nil
}

func (s *Scheduler) dispatchJob(ctx context.Context, job *db.Job, forceCPU bool) {
	s.dispatchJobWithHandoff(ctx, job, forceCPU, nil)
}

func (s *Scheduler) dispatchJobWithHandoff(ctx context.Context, job *db.Job, forceCPU bool, onTranscodeDone func()) {
	lib, mf, spec, probe, diff, err := s.resolveJobContext(job)
	if err != nil || !lib.Enabled {
		return
	}
	if strings.TrimSpace(mf.FFprobeJSON) != "" && diff.WorkerType != "" && diff.WorkerType != job.WorkerType {
		if !forceCPU || (diff.WorkerType != db.WorkerGPU && diff.WorkerType != db.WorkerCPU) {
			_ = s.store.UpdateJobWorkerType(job.ID, diff.WorkerType)
			return
		}
	}
	cacheDir := strings.TrimSpace(lib.CacheDir)
	if cacheDir == "" {
		cacheDir = s.GetCacheDir()
	}
	inputPath := mf.Path
	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0o755)
		if s.GetCacheInput() {
			inputPath = filepath.Join(cacheDir, fmt.Sprintf("%s.squisharr.src%s", job.ID, filepath.Ext(mf.Path)))
		}
	}
	tempOut := filepath.Join(cacheDir, fmt.Sprintf("%s.squisharr.tmp.%s", job.ID, diff.TargetContainer))
	enc := s.encoder
	if forceCPU {
		enc = compiler.CPUProvider{}
	}
	compiled := compiler.CompileWithOptions(diff, spec, &probe, enc, inputPath, tempOut, compiler.CompileOptions{
		UseOpenCLTonemap: s.HasOpenCLTonemap(),
	})
	if diffBytes, mErr := json.Marshal(diff.Tasks); mErr == nil {
		job.TaskDiffJSON = string(diffBytes)
	}
	job.FFmpegCommand = s.ffmpegPath + " " + strings.Join(compiled.Args, " ")
	if st, sErr := os.Stat(mf.Path); sErr == nil && st.Size() > 0 {
		job.OriginalSizeBytes = st.Size()
	} else if mf.SizeBytes > 0 {
		job.OriginalSizeBytes = mf.SizeBytes
	}
	_ = s.store.UpdateJobExecutionDetails(job.ID, job.OriginalSizeBytes, job.TaskDiffJSON, job.FFmpegCommand)
	_ = s.executeJob(ctx, job, *mf, *lib, spec, compiled, onTranscodeDone)
}

// GetServerIOWait returns the smoothed server CPU I/O wait percentage.
