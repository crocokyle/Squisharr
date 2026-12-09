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
	"sort"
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
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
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

	mu                  sync.RWMutex
	counts              WorkerCounts
	paused              bool
	localAutoWorkers    bool
	localCacheDir       string
	cacheInput          bool
	localAllowCPUForGPU bool
	localAllowGPUForCPU bool
	intelligentQueuing  bool
	queueSort           string
	maxLogsPerFile      int
	cpuSampler          metrics.CPUSampler
	autoScaleMu         sync.Mutex
	autoScale           map[string]*nodeAutoScaleState
	lastAutoScaleSave   time.Time
	cancelMu            sync.Mutex
	activeCancels map[string]context.CancelFunc
	claimMu       sync.Mutex
	enqueueMu     sync.Mutex
	liveLogMu     sync.RWMutex
	liveLogs              map[string]string
	activeWG              sync.WaitGroup
	deliveryPool          *deliveryLimiter
	remoteDeliveryPending atomic.Int32
	serverIOWaitBits      atomic.Uint64
	reconcileMu           sync.Mutex
	lastReconcile         map[string]time.Time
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
	paused := true
	localAutoWorkers := true
	maxLogsPerFile := 3
	if store != nil {
		if g, c, i, err := store.GetWorkerSettings(false); err == nil {
			counts = WorkerCounts{GPU: g, CPU: c, IO: i}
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
	s := &Scheduler{
		store:              store,
		logStore:           logStore,
		cfg:                cfg,
		encoder:            encoder,
		Tracker:            progress.NewTracker(),
		ffmpegPath:         ffmpegPath,
		ffprobePath:        ffprobePath,
		counts:             counts,
		paused:             paused,
		localAutoWorkers:   localAutoWorkers,
		maxLogsPerFile:     maxLogsPerFile,
		localCacheDir:      cfg.CacheDir,
		intelligentQueuing: true,
		autoScale:          make(map[string]*nodeAutoScaleState),
		activeCancels:      make(map[string]context.CancelFunc),
		liveLogs:           make(map[string]string),
		deliveryPool:       newDeliveryLimiter(),
	}
	s.loadAutoScaleState()
	return s
}

// CancelJob cancels a currently running job by ID, returning true if it was active.
func (s *Scheduler) CancelJob(jobID string) bool {
	s.cancelMu.Lock()
	cancel, ok := s.activeCancels[jobID]
	s.cancelMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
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
func (s *Scheduler) ReportRemoteProgress(_ context.Context, req *nodegrpc.JobProgressRequest) (*nodegrpc.JobProgressResponse, error) {
	if s.store != nil {
		if st, ok, err := s.store.GetJobStatus(req.JobID); err == nil && (!ok || st != db.JobStatusRunning) {
			return &nodegrpc.JobProgressResponse{OK: false, Cancelled: true}, nil
		}
	}
	if s.Tracker != nil {
		bottleneck := ""
		if req.Stage == "Transcoding" {
			bottleneck = req.Bottleneck
		}
		s.Tracker.Set(req.JobID, progress.Info{
			Percent:    req.Percent,
			FPS:        req.FPS,
			Speed:      req.Speed,
			OutTimeSec:         req.OutTimeSec,
			ETASec:             req.ETASec,
			CurrentSizeBytes:   req.CurrentSizeBytes,
			ProjectedSizeBytes: req.ProjectedSizeBytes,
			Stage:              req.Stage,
			Bottleneck: bottleneck,
		})
	}
	if req.LogText != "" {
		s.liveLogMu.Lock()
		s.liveLogs[req.JobID] = req.LogText
		s.liveLogMu.Unlock()
	}
	return &nodegrpc.JobProgressResponse{OK: true}, nil
}

// GetLocalOverflow returns whether the host node allows CPU→GPU and GPU→CPU overflow.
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

// PruneFileLogs removes stored log files for fileID exceeding MaxLogsPerFile and clears their DB log_path.
func (s *Scheduler) PruneFileLogs(fileID int64) int {
	keep := s.GetMaxLogsPerFile()
	if keep <= 0 || s.store == nil {
		return 0
	}
	paths, err := s.store.ListPrunableLogPathsForFile(fileID, keep)
	if err != nil || len(paths) == 0 {
		return 0
	}
	pruned := 0
	for _, rel := range paths {
		if s.logStore != nil {
			_ = s.logStore.DeleteLog(rel)
		}
		if err := s.store.ClearPrunedLogPath(rel); err == nil {
			pruned++
		}
	}
	return pruned
}

// PruneAllLogs removes stored log files across all media files exceeding MaxLogsPerFile.
func (s *Scheduler) PruneAllLogs() (int, error) {
	keep := s.GetMaxLogsPerFile()
	if keep <= 0 || s.store == nil {
		return 0, nil
	}
	paths, err := s.store.ListAllPrunableLogPaths(keep)
	if err != nil {
		return 0, err
	}
	pruned := 0
	for _, rel := range paths {
		if s.logStore != nil {
			_ = s.logStore.DeleteLog(rel)
		}
		if err := s.store.ClearPrunedLogPath(rel); err == nil {
			pruned++
		}
	}
	return pruned, nil
}

// SetLocalOverflow configures whether the host node allows CPU→GPU and GPU→CPU overflow.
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
type NodeHeadroom struct {
	CPUPercent     float64
	EncoderPercent float64
	DecoderPercent float64
	GPUPercent     float64
	IOWaitPercent  float64
	HasNVENC       bool
	GPUBurnRate    float64 // Sum of realtime speed multipliers (x) for active GPU jobs
	CPUBurnRate    float64 // Sum of realtime speed multipliers (x) for active CPU jobs
	IOBurnRate     float64 // Active I/O job burn rate
}

type nodeAutoScaleState struct {
	initialized   bool
	target        WorkerCounts
	lastScaleUp   [3]time.Time
	lastScaleDown [3]time.Time
	burnEMA       [3]map[int]float64
	learnedCap    [3]int
	learnedAt     [3]time.Time
	pairArms      map[string]*PairArmStats
	updatedAt     time.Time
}

// PairArmStats tracks empirical total node burn-rate observations for a specific (active_gpu, active_cpu) pair.
type PairArmStats struct {
	ActiveGPU    int       `json:"active_gpu"`
	ActiveCPU    int       `json:"active_cpu"`
	Samples      int       `json:"samples"`
	TotalBurnEMA float64   `json:"total_burn_ema"`
	GPUBurnEMA   float64   `json:"gpu_burn_ema"`
	CPUBurnEMA   float64   `json:"cpu_burn_ema"`
	IOWaitEMA    float64   `json:"io_wait_ema"`
	LastSeen     time.Time `json:"last_seen"`
}

// AutoScalePoolSnapshot exposes one resource pool's learned target, knee cap, and burn-rate EMA curve.
type AutoScalePoolSnapshot struct {
	Target        int             `json:"target"`
	LearnedCap    int             `json:"learned_cap"`
	LearnedAgeSec float64         `json:"learned_age_sec,omitempty"`
	BurnEMA       map[int]float64 `json:"burn_ema"`
}

// AutoScaleNodeSnapshot exposes a node's learned auto-scaling state for diagnostics.
type AutoScaleNodeSnapshot struct {
	NodeID           string                `json:"node_id"`
	Initialized      bool                  `json:"initialized"`
	Target           WorkerCounts          `json:"target"`
	GPU              AutoScalePoolSnapshot `json:"gpu"`
	CPU              AutoScalePoolSnapshot `json:"cpu"`
	IO               AutoScalePoolSnapshot `json:"io"`
	PairArms         []PairArmStats        `json:"pair_arms,omitempty"`
	HypotheticalBest *PairArmStats         `json:"hypothetical_best,omitempty"`
	UpdatedAt        time.Time             `json:"updated_at,omitempty"`
}

type persistedAutoScaleNode struct {
	Target     WorkerCounts              `json:"target"`
	BurnEMA    [3]map[int]float64        `json:"burn_ema"`
	LearnedCap [3]int                    `json:"learned_cap"`
	LearnedAt  [3]time.Time              `json:"learned_at"`
	PairArms   map[string]*PairArmStats  `json:"pair_arms,omitempty"`
	UpdatedAt  time.Time                 `json:"updated_at"`
}

const autoScaleSettingKey = "autoscale_state_v1"

const (
	poolIdxGPU = 0
	poolIdxCPU = 1
	poolIdxIO  = 2

	autoScaleUpCooldown   = 12 * time.Second
	autoScaleDownCooldown = 6 * time.Second
	burnReprobeTTL        = 60 * time.Second
	burnMinGainRatio      = 1.08 // Require >=8% marginal burn-rate gain to justify +1 worker
)

func clampWorkerTarget(val, capVal int) int {
	if capVal <= 0 {
		return 0
	}
	if val < 1 {
		return 1
	}
	if val > capVal {
		return capVal
	}
	return val
}

func initialAutoTarget(cap WorkerCounts) WorkerCounts {
	return WorkerCounts{
		GPU: min(1, max(0, cap.GPU)),
		CPU: min(1, max(0, cap.CPU)),
		IO:  min(2, max(0, cap.IO)),
	}
}

// GetEffectiveNodeWorkers returns the active worker limit for nodeID given its configured max caps,
// per-node auto_workers flag, NVENC capability, and global Intelligent Hardware Queuing state.
func (s *Scheduler) GetEffectiveNodeWorkers(nodeID string, cap WorkerCounts, autoWorkers bool, hasNVENC bool) WorkerCounts {
	if !hasNVENC {
		cap.GPU = 0
	}
	if !(s.GetIntelligentQueuing() || autoWorkers) {
		return WorkerCounts{
			GPU: max(0, cap.GPU),
			CPU: max(0, cap.CPU),
			IO:  max(0, cap.IO),
		}
	}
	s.autoScaleMu.Lock()
	defer s.autoScaleMu.Unlock()
	if st, ok := s.autoScale[nodeID]; ok && st != nil && st.initialized {
		return WorkerCounts{
			GPU: clampWorkerTarget(st.target.GPU, cap.GPU),
			CPU: clampWorkerTarget(st.target.CPU, cap.CPU),
			IO:  clampWorkerTarget(st.target.IO, cap.IO),
		}
	}
	return initialAutoTarget(cap)
}

// AssessAutoLimits dynamically scales effective worker targets up to cap when headroom allows
// and backs off under GPU, CPU, or holistic I/O bottlenecks.
func (s *Scheduler) AssessAutoLimits(
	nodeID string,
	cap WorkerCounts,
	active WorkerCounts,
	hr NodeHeadroom,
	bn BottleneckContext,
	hasNVENC bool,
	now time.Time,
) WorkerCounts {
	if !hasNVENC {
		cap.GPU = 0
	}
	s.autoScaleMu.Lock()
	if s.autoScale == nil {
		s.autoScale = make(map[string]*nodeAutoScaleState)
	}
	st := s.autoScale[nodeID]
	if st == nil {
		st = &nodeAutoScaleState{}
		s.autoScale[nodeID] = st
	}
	wasInit := st.initialized
	if !st.initialized {
		st.target = initialAutoTarget(cap)
		for i := range st.lastScaleUp {
			st.lastScaleUp[i] = now
			st.lastScaleDown[i] = now
			st.burnEMA[i] = make(map[int]float64)
		}
		st.initialized = true
	}
	prevTarget := st.target
	prevCap := st.learnedCap
	st.target.GPU = clampWorkerTarget(st.target.GPU, cap.GPU)
	st.target.CPU = clampWorkerTarget(st.target.CPU, cap.CPU)
	st.target.IO = clampWorkerTarget(st.target.IO, cap.IO)

	updateBurnEMA := func(idx, activeVal int, burnVal float64) float64 {
		if activeVal <= 0 || burnVal <= 0 {
			return 0
		}
		if st.burnEMA[idx] == nil {
			st.burnEMA[idx] = make(map[int]float64)
		}
		prev, ok := st.burnEMA[idx][activeVal]
		if !ok || prev <= 0 {
			st.burnEMA[idx][activeVal] = burnVal
		} else {
			st.burnEMA[idx][activeVal] = 0.35*burnVal + 0.65*prev
		}
		return st.burnEMA[idx][activeVal]
	}

	// Cross-pool interference: check before updating GPU EMA so CPU contention doesn't
	// poison the learned solo GPU baseline.
	cpuHurtsGPU := false
	if active.GPU > 0 && active.CPU > 0 && hr.GPUBurnRate > 0 {
		if baseGPU := st.burnEMA[poolIdxGPU][active.GPU]; baseGPU > 0 && hr.GPUBurnRate < baseGPU*0.85 {
			cpuHurtsGPU = true
		}
	}

	var gpuEMA float64
	if !cpuHurtsGPU {
		gpuEMA = updateBurnEMA(poolIdxGPU, active.GPU, hr.GPUBurnRate)
	} else {
		gpuEMA = st.burnEMA[poolIdxGPU][active.GPU]
	}
	cpuEMA := updateBurnEMA(poolIdxCPU, active.CPU, hr.CPUBurnRate)
	ioEMA := updateBurnEMA(poolIdxIO, active.IO, hr.IOBurnRate)

	ioStressed := hr.IOWaitPercent >= 25

	adjustPool := func(cur, capVal, activeVal int, curEMA float64, stressed, canGrow bool, idx int) int {
		if capVal <= 0 {
			return 0
		}
		if st.learnedCap[idx] > 0 && now.Sub(st.learnedAt[idx]) >= burnReprobeTTL {
			// TTL expired: clear stale learned cap and higher-concurrency EMAs so
			// reprobing measures fresh throughput instead of tripping on old samples.
			oldCap := st.learnedCap[idx]
			st.learnedCap[idx] = 0
			for k := range st.burnEMA[idx] {
				if k > oldCap {
					delete(st.burnEMA[idx], k)
				}
			}
		}
		// Knee detection: if adding worker activeVal produced <8% marginal burn-rate gain over (activeVal - 1),
		// lock the empirical sweet spot at (activeVal - 1) for burnReprobeTTL.
		if activeVal >= 2 && curEMA > 0 {
			if prevEMA := st.burnEMA[idx][activeVal-1]; prevEMA > 0 && curEMA < prevEMA*burnMinGainRatio {
				st.learnedCap[idx] = activeVal - 1
				st.learnedAt[idx] = now
				if cur > activeVal-1 && now.Sub(st.lastScaleDown[idx]) >= autoScaleDownCooldown {
					st.lastScaleDown[idx] = now
					return activeVal - 1
				}
			}
		}
		effectiveCap := capVal
		if st.learnedCap[idx] > 0 && now.Sub(st.learnedAt[idx]) < burnReprobeTTL && st.learnedCap[idx] < effectiveCap {
			effectiveCap = st.learnedCap[idx]
		}
		if stressed {
			if cur > 1 && now.Sub(st.lastScaleDown[idx]) >= autoScaleDownCooldown {
				st.lastScaleDown[idx] = now
				return cur - 1
			}
			return cur
		}
		if activeVal >= cur && cur < effectiveCap && canGrow && now.Sub(st.lastScaleUp[idx]) >= autoScaleUpCooldown {
			st.lastScaleUp[idx] = now
			return cur + 1
		}
		return cur
	}

	gpuStressed := hr.EncoderPercent >= 85 || hr.GPUPercent >= 90 || hr.DecoderPercent >= 85 || ioStressed
	gpuCanGrow := hr.EncoderPercent < 80 && hr.GPUPercent < 85 && hr.DecoderPercent < 80 && hr.CPUPercent < 85 && hr.IOWaitPercent < 20
	st.target.GPU = adjustPool(st.target.GPU, cap.GPU, active.GPU, gpuEMA, gpuStressed, gpuCanGrow, poolIdxGPU)

	cpuStressed := hr.CPUPercent >= 85 || ioStressed || cpuHurtsGPU
	cpuCanGrow := hr.CPUPercent < 80 && hr.IOWaitPercent < 20 && !cpuHurtsGPU
	st.target.CPU = adjustPool(st.target.CPU, cap.CPU, active.CPU, cpuEMA, cpuStressed, cpuCanGrow, poolIdxCPU)

	ioCanGrow := hr.IOWaitPercent < 15 && hr.CPUPercent < 85
	st.target.IO = adjustPool(st.target.IO, cap.IO, active.IO, ioEMA, ioStressed, ioCanGrow, poolIdxIO)

	// Shadow metric collection: record empirical total burn rate for the active (GPU, CPU) concurrency pair
	// so we can compare the current threshold model against a single-metric (G, C) bandit.
	totalBurn := hr.GPUBurnRate + hr.CPUBurnRate
	if (active.GPU > 0 || active.CPU > 0) && totalBurn > 0 {
		if st.pairArms == nil {
			st.pairArms = make(map[string]*PairArmStats)
		}
		armKey := fmt.Sprintf("%dG+%dC", active.GPU, active.CPU)
		arm := st.pairArms[armKey]
		if arm == nil {
			arm = &PairArmStats{
				ActiveGPU:    active.GPU,
				ActiveCPU:    active.CPU,
				Samples:      1,
				TotalBurnEMA: totalBurn,
				GPUBurnEMA:   hr.GPUBurnRate,
				CPUBurnEMA:   hr.CPUBurnRate,
				IOWaitEMA:    hr.IOWaitPercent,
				LastSeen:     now,
			}
			st.pairArms[armKey] = arm
		} else {
			arm.Samples++
			arm.TotalBurnEMA = 0.35*totalBurn + 0.65*arm.TotalBurnEMA
			arm.GPUBurnEMA = 0.35*hr.GPUBurnRate + 0.65*arm.GPUBurnEMA
			arm.CPUBurnEMA = 0.35*hr.CPUBurnRate + 0.65*arm.CPUBurnEMA
			arm.IOWaitEMA = 0.35*hr.IOWaitPercent + 0.65*arm.IOWaitEMA
			arm.LastSeen = now
		}
	}

	st.updatedAt = now
	targetOut := st.target
	changed := !wasInit || st.target != prevTarget || st.learnedCap != prevCap
	var persistPayload string
	if s.store != nil && (changed || now.Sub(s.lastAutoScaleSave) >= 30*time.Second) {
		persistPayload = s.marshalAutoScaleStateLocked()
		if persistPayload != "" {
			s.lastAutoScaleSave = now
		}
	}
	s.autoScaleMu.Unlock()

	if persistPayload != "" && s.store != nil {
		_ = s.store.SetAppSetting(autoScaleSettingKey, persistPayload)
	}
	return targetOut
}

func (s *Scheduler) marshalAutoScaleStateLocked() string {
	out := make(map[string]persistedAutoScaleNode, len(s.autoScale))
	for id, st := range s.autoScale {
		if st == nil || !st.initialized {
			continue
		}
		var emaCopy [3]map[int]float64
		for i := range st.burnEMA {
			if len(st.burnEMA[i]) > 0 {
				m := make(map[int]float64, len(st.burnEMA[i]))
				for k, v := range st.burnEMA[i] {
					m[k] = v
				}
				emaCopy[i] = m
			}
		}
		var pairCopy map[string]*PairArmStats
		if len(st.pairArms) > 0 {
			pairCopy = make(map[string]*PairArmStats, len(st.pairArms))
			for k, v := range st.pairArms {
				if v != nil {
					cp := *v
					pairCopy[k] = &cp
				}
			}
		}
		out[id] = persistedAutoScaleNode{
			Target:     st.target,
			BurnEMA:    emaCopy,
			LearnedCap: st.learnedCap,
			LearnedAt:  st.learnedAt,
			PairArms:   pairCopy,
			UpdatedAt:  st.updatedAt,
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (s *Scheduler) loadAutoScaleState() {
	if s.store == nil {
		return
	}
	raw, err := s.store.GetAppSetting(autoScaleSettingKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var saved map[string]persistedAutoScaleNode
	if json.Unmarshal([]byte(raw), &saved) != nil || len(saved) == 0 {
		return
	}
	now := time.Now().UTC()
	s.autoScaleMu.Lock()
	defer s.autoScaleMu.Unlock()
	if s.autoScale == nil {
		s.autoScale = make(map[string]*nodeAutoScaleState)
	}
	for id, p := range saved {
		st := &nodeAutoScaleState{
			initialized: true,
			target:      p.Target,
			learnedCap:  p.LearnedCap,
			learnedAt:   p.LearnedAt,
			pairArms:    make(map[string]*PairArmStats, len(p.PairArms)),
			updatedAt:   p.UpdatedAt,
		}
		for k, v := range p.PairArms {
			if v != nil {
				cp := *v
				st.pairArms[k] = &cp
			}
		}
		for i := range st.burnEMA {
			if len(p.BurnEMA[i]) > 0 {
				m := make(map[int]float64, len(p.BurnEMA[i]))
				for k, v := range p.BurnEMA[i] {
					m[k] = v
				}
				st.burnEMA[i] = m
			} else {
				st.burnEMA[i] = make(map[int]float64)
			}
			st.lastScaleUp[i] = now.Add(-autoScaleUpCooldown)
			st.lastScaleDown[i] = now.Add(-autoScaleDownCooldown)
		}
		s.autoScale[id] = st
	}
}

// GetAutoScaleSnapshot returns a sorted snapshot of every node's learned auto-scaler state and burn-rate EMAs.
func (s *Scheduler) GetAutoScaleSnapshot() []AutoScaleNodeSnapshot {
	now := time.Now().UTC()
	s.autoScaleMu.Lock()
	defer s.autoScaleMu.Unlock()
	out := make([]AutoScaleNodeSnapshot, 0, len(s.autoScale))
	copyPool := func(st *nodeAutoScaleState, idx int, tgt int) AutoScalePoolSnapshot {
		ema := make(map[int]float64, len(st.burnEMA[idx]))
		for k, v := range st.burnEMA[idx] {
			ema[k] = v
		}
		var ageSec float64
		if st.learnedCap[idx] > 0 && !st.learnedAt[idx].IsZero() {
			ageSec = now.Sub(st.learnedAt[idx]).Seconds()
			if ageSec < 0 {
				ageSec = 0
			}
		}
		return AutoScalePoolSnapshot{
			Target:        tgt,
			LearnedCap:    st.learnedCap[idx],
			LearnedAgeSec: ageSec,
			BurnEMA:       ema,
		}
	}
	for id, st := range s.autoScale {
		if st == nil {
			continue
		}
		arms := make([]PairArmStats, 0, len(st.pairArms))
		for _, a := range st.pairArms {
			if a != nil {
				arms = append(arms, *a)
			}
		}
		sort.Slice(arms, func(i, j int) bool {
			if arms[i].TotalBurnEMA != arms[j].TotalBurnEMA {
				return arms[i].TotalBurnEMA > arms[j].TotalBurnEMA
			}
			return arms[i].Samples > arms[j].Samples
		})
		var best *PairArmStats
		for i := range arms {
			if arms[i].Samples >= 3 {
				cp := arms[i]
				best = &cp
				break
			}
		}
		if best == nil && len(arms) > 0 {
			cp := arms[0]
			best = &cp
		}
		out = append(out, AutoScaleNodeSnapshot{
			NodeID:           id,
			Initialized:      st.initialized,
			Target:           st.target,
			GPU:              copyPool(st, poolIdxGPU, st.target.GPU),
			CPU:              copyPool(st, poolIdxCPU, st.target.CPU),
			IO:               copyPool(st, poolIdxIO, st.target.IO),
			PairArms:         arms,
			HypotheticalBest: best,
			UpdatedAt:        st.updatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NodeID == "local" {
			return true
		}
		if out[j].NodeID == "local" {
			return false
		}
		return strings.ToLower(out[i].NodeID) < strings.ToLower(out[j].NodeID)
	})
	return out
}

// ResetAutoScaleState clears all learned auto-scaler weights in memory and SQLite.
func (s *Scheduler) ResetAutoScaleState() error {
	s.autoScaleMu.Lock()
	s.autoScale = make(map[string]*nodeAutoScaleState)
	s.lastAutoScaleSave = time.Time{}
	s.autoScaleMu.Unlock()
	if s.store != nil {
		return s.store.SetAppSetting(autoScaleSettingKey, "{}")
	}
	return nil
}

// AssessHardwareLimits dynamically scales worker concurrency up within safe bounds
// when intelligent hardware queuing detects idle CPU, GPU/Encoder, or I/O headroom.
func AssessHardwareLimits(base WorkerCounts, hr NodeHeadroom, bn BottleneckContext) WorkerCounts {
	out := base
	if hr.HasNVENC && base.GPU > 0 && hr.EncoderPercent < 65 && hr.GPUPercent < 75 && !bn.HasGPUBound && !bn.HasIOBound {
		if out.GPU < 3 {
			out.GPU = min(3, base.GPU+1)
		}
	}
	if base.CPU > 0 && hr.CPUPercent < 65 && !bn.HasCPUBound {
		if out.CPU < 4 {
			out.CPU = min(4, base.CPU+1)
		}
	}
	if base.IO > 0 && hr.IOWaitPercent < 20 && !bn.HasIOBound {
		if out.IO < 4 {
			out.IO = min(4, base.IO+1)
		}
	}
	return out
}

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

// RecoverOnStartup marks interrupted running jobs as failed and purges orphaned cache temp files.
func (s *Scheduler) RecoverOnStartup() (int64, error) {
	affected, err := s.store.MarkRunningJobsInterrupted()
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
		if diff.Compliant {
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
		job.Status = db.JobStatusFailed
		job.ErrorSummary = "cancelled by user"
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
	} else if runErr != nil {
		_ = os.Remove(tempOutPath)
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
	if verErr == nil {
		finalPath, ver, verErr = VerifyAndDeliverWithCallbacks(
			ctx, s.ffprobePath, mf.Path, outputPath,
			targetExt, requireSmaller, maxSizeRatio,
			lib.OutputDir, lib.Paths, stageFn, copyBackFn,
		)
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
		case <-ticker.C:
			if s.IsPaused() {
				continue
			}
			smart := s.GetIntelligentQueuing()
			effectiveAuto := smart || s.GetLocalAutoWorkers()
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
			baseCaps := s.GetWorkerCounts()
			limits := baseCaps
			hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
			cpuPct, ioWaitPct := s.cpuSampler.SampleBreakdown()
			prevIOWait := math.Float64frombits(s.serverIOWaitBits.Load())
			smoothedIOWait := ioWaitPct
			if prevIOWait > 0 {
				smoothedIOWait = 0.3*ioWaitPct + 0.7*prevIOWait
			}
			s.serverIOWaitBits.Store(math.Float64bits(smoothedIOWait))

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
				pool.mu.Lock()
				activeCounts := WorkerCounts{
					GPU: pool.activeCounts[db.WorkerGPU],
					CPU: pool.activeCounts[db.WorkerCPU],
					IO:  pool.activeCounts[db.WorkerIO],
				}
				pool.mu.Unlock()
				limits = s.AssessAutoLimits("local", baseCaps, activeCounts, localHR, bnCtx, hasNVENC, time.Now())
			}

			tryDispatch := func(j db.Job, slotType db.WorkerType, forceCPU bool) bool {
				if !pool.tryAcquire(j.ID, slotType, limits) {
					return false
				}

				j.WorkerType = slotType
				s.activeWG.Add(1)
				go func(job db.Job, slot db.WorkerType, useCPU bool) {
					defer s.activeWG.Done()
					var slotMu sync.Mutex
					heldSlot := slot
					wasDelivery := false
					var delivStart time.Time
					defer func() {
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
				}(j, slotType, forceCPU)
				return true
			}

			// Pass 1: Dispatch native jobs to their matching worker type.
			for i := range queued {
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
					AllowCPUForGPU: allowCPU,
					AllowGPUForCPU: allowGPU,
				}
				if effectiveAuto {
					if localHR.CPUPercent < 65 && !bnCtx.HasCPUBound {
						schedSpec.AllowCPUForGPU = true
					}
					if localHR.HasNVENC && localHR.EncoderPercent < 65 && !bnCtx.HasGPUBound {
						schedSpec.AllowGPUForCPU = true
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
func PickOverflowSlot(jobType db.WorkerType, sched profile.SchedulingSpec, hasNativeCPU, hasNativeGPU bool) (slot db.WorkerType, forceCPU bool, ok bool) {
	if jobType == db.WorkerGPU && sched.AllowCPUForGPU && !hasNativeCPU {
		return db.WorkerCPU, true, true
	}
	if jobType == db.WorkerCPU && sched.AllowGPUForCPU && !hasNativeGPU {
		return db.WorkerGPU, false, true
	}
	return "", false, false
}

// BottleneckContext summarizes active transcode bottlenecks and empirical burn rates on a node.
type BottleneckContext struct {
	HasIOBound           bool
	HasCPUBound          bool
	HasGPUBound          bool
	IOContendedLibraries map[int64]bool
	GPUBurnRate          float64
	CPUBurnRate          float64
	IOBurnRate           float64
}

func parseSpeedMultiplier(speed string, fps float64) float64 {
	s := strings.TrimSpace(strings.TrimSuffix(strings.ToLower(speed), "x"))
	if s != "" {
		if v, err := strconv.ParseFloat(s, 64); err == nil && v > 0 {
			return v
		}
	}
	if fps > 0 {
		return fps / 24.0
	}
	return 0
}

func (s *Scheduler) buildBottleneckContext(nodeID string) BottleneckContext {
	ctx := BottleneckContext{
		IOContendedLibraries: make(map[int64]bool),
	}
	if s.Tracker == nil || s.store == nil {
		return ctx
	}
	snap := s.Tracker.Snapshot()
	if len(snap) == 0 {
		return ctx
	}
	running, err := s.store.ListJobsByStatus(db.JobStatusRunning, 200)
	if err != nil {
		return ctx
	}
	for _, rj := range running {
		if nodeID != "" && rj.NodeID != nodeID {
			continue
		}
		info, ok := snap[rj.ID]
		if !ok {
			continue
		}
		spd := parseSpeedMultiplier(info.Speed, info.FPS)
		switch rj.WorkerType {
		case db.WorkerGPU:
			ctx.GPUBurnRate += spd
		case db.WorkerCPU:
			ctx.CPUBurnRate += spd
		case db.WorkerIO:
			if spd > 0 {
				ctx.IOBurnRate += spd
			} else {
				ctx.IOBurnRate += 1.0
			}
		}
		switch info.Bottleneck {
		case "io":
			ctx.HasIOBound = true
			ctx.IOContendedLibraries[rj.LibraryID] = true
		case "cpu":
			ctx.HasCPUBound = true
		case "gpu":
			ctx.HasGPUBound = true
		}
	}
	return ctx
}

func isHybridGPUJob(taskDiffJSON string) bool {
	return strings.Contains(taskDiffJSON, `"video_transcode"`) && strings.Contains(taskDiffJSON, `"audio_filter"`)
}

func scoreQueuedJob(j db.Job, ctx BottleneckContext) int {
	score := 0
	if ctx.HasIOBound {
		if ctx.IOContendedLibraries[j.LibraryID] {
			score -= 20
		} else {
			score += 20
		}
		if j.WorkerType == db.WorkerIO {
			score -= 10
		}
	}
	if ctx.HasCPUBound {
		if j.WorkerType == db.WorkerGPU && !isHybridGPUJob(j.TaskDiffJSON) {
			score += 15
		} else if j.WorkerType == db.WorkerCPU || isHybridGPUJob(j.TaskDiffJSON) {
			score -= 15
		}
	}
	if ctx.HasGPUBound {
		if j.WorkerType == db.WorkerCPU || j.WorkerType == db.WorkerIO {
			score += 10
		}
	}
	return score
}

func prioritizeQueuedJobs(queued []db.Job, ctx BottleneckContext) []db.Job {
	if !ctx.HasIOBound && !ctx.HasCPUBound && !ctx.HasGPUBound {
		return queued
	}
	out := make([]db.Job, len(queued))
	copy(out, queued)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return scoreQueuedJob(out[i], ctx) > scoreQueuedJob(out[j], ctx)
	})
	return out
}

func prioritizeQueuedJobsForNode(queued []db.Job, ctx BottleneckContext, nodeID string, hasNVENC bool, otherNVENCOnline bool) []db.Job {
	out := make([]db.Job, len(queued))
	copy(out, queued)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return scoreQueuedJobForNode(out[i], ctx, nodeID, hasNVENC, otherNVENCOnline) > scoreQueuedJobForNode(out[j], ctx, nodeID, hasNVENC, otherNVENCOnline)
	})
	return out
}

func scoreQueuedJobForNode(j db.Job, ctx BottleneckContext, nodeID string, hasNVENC bool, otherNVENCOnline bool) int {
	score := scoreQueuedJob(j, ctx)
	if j.WorkerType == db.WorkerIO {
		// I/O remux/subtitle jobs run fastest with zero network copy on the local host.
		if nodeID == "" || nodeID == "local" {
			if !ctx.HasIOBound {
				score += 12
			}
		} else {
			score -= 8
		}
	}
	if hasNVENC && j.WorkerType == db.WorkerGPU {
		score += 12
	} else if !hasNVENC && otherNVENCOnline && j.WorkerType == db.WorkerGPU {
		// Let GPU-capable nodes take heavy GPU transcodes when available; keep CPU nodes on CPU/IO first.
		score -= 15
		if j.OriginalSizeBytes >= 1024*1024*1024 {
			score -= 10
		}
	}
	return score
}

// PrioritizeEnrichedJobs orders queued EnrichedJobs using the same intelligent
// hardware-aware scoring used for job dispatch.
func (s *Scheduler) PrioritizeEnrichedJobs(queued []db.EnrichedJob) []db.EnrichedJob {
	ctx := s.buildBottleneckContext("local")
	if !ctx.HasIOBound && !ctx.HasCPUBound && !ctx.HasGPUBound {
		return queued
	}
	out := make([]db.EnrichedJob, len(queued))
	copy(out, queued)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return scoreQueuedJob(out[i].Job, ctx) > scoreQueuedJob(out[j].Job, ctx)
	})
	return out
}

func allowOverflowForBottleneck(slot db.WorkerType, ctx BottleneckContext) bool {
	if slot == db.WorkerCPU && ctx.HasCPUBound {
		return false
	}
	if slot == db.WorkerGPU && ctx.HasGPUBound {
		return false
	}
	return true
}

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
	compiled := compiler.Compile(diff, spec, &probe, enc, inputPath, tempOut)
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
func (s *Scheduler) GetServerIOWait() float64 {
	return math.Float64frombits(s.serverIOWaitBits.Load())
}

// ReconcileRemoteNodeJobs requeues any jobs stuck in "Starting on node" for >60s
// that the remote node is no longer reporting in its activeJobIDs heartbeat.
func (s *Scheduler) ReconcileRemoteNodeJobs(nodeID string, activeJobIDs []string) {
	if s.store == nil || nodeID == "" {
		return
	}
	now := time.Now()
	s.reconcileMu.Lock()
	if s.lastReconcile == nil {
		s.lastReconcile = make(map[string]time.Time)
	}
	if prev, ok := s.lastReconcile[nodeID]; ok && now.Sub(prev) < 20*time.Second {
		s.reconcileMu.Unlock()
		return
	}
	s.lastReconcile[nodeID] = now
	s.reconcileMu.Unlock()

	running, err := s.store.ListJobsByStatus(db.JobStatusRunning, 200)
	if err != nil || len(running) == 0 {
		return
	}
	activeSet := make(map[string]struct{}, len(activeJobIDs))
	for _, id := range activeJobIDs {
		activeSet[id] = struct{}{}
	}
	for _, j := range running {
		if j.NodeID != nodeID || j.StartedAt == nil {
			continue
		}
		if _, active := activeSet[j.ID]; active {
			continue
		}
		if now.Sub(*j.StartedAt) < 60*time.Second {
			continue
		}
		stage := ""
		if s.Tracker != nil {
			if info, ok := s.Tracker.Get(j.ID); ok {
				stage = strings.TrimSpace(info.Stage)
			}
		}
		// Only recover jobs that never actually progressed past "Starting on node".
		if stage != "" && stage != "Starting on node" {
			continue
		}
		if err := s.store.RequeueStuckNodeJob(j.ID); err == nil {
			if s.Tracker != nil {
				s.Tracker.Delete(j.ID)
			}
			log.Printf("Recovered orphaned job %s (node=%s, stage=%q) back to queue", j.ID, nodeID, stage)
		}
	}
}

// countRunningJobsForNode counts running jobs currently assigned to nodeID in SQLite,
// excluding jobs already handed off to server-side delivery stages.
func (s *Scheduler) countRunningJobsForNode(nodeID string) WorkerCounts {
	var counts WorkerCounts
	if s.store == nil || nodeID == "" {
		return counts
	}
	running, err := s.store.ListJobsByStatus(db.JobStatusRunning, 500)
	if err != nil {
		return counts
	}
	for _, j := range running {
		if j.NodeID != nodeID {
			continue
		}
		if s.Tracker != nil {
			if info, ok := s.Tracker.Get(j.ID); ok {
				st := strings.ToLower(strings.TrimSpace(info.Stage))
				if st == "queued for server" || strings.HasPrefix(st, "verifying output") || st == "move to library" {
					continue
				}
			}
		}
		switch j.WorkerType {
		case db.WorkerGPU:
			counts.GPU++
		case db.WorkerCPU:
			counts.CPU++
		case db.WorkerIO:
			counts.IO++
		}
	}
	return counts
}

// ClaimRemoteJob claims the next queued job compatible with the remote node's capabilities.
// Pass 1 matches native worker types; Pass 2 uses PickOverflowSlot lookahead to saturate idle CPU/GPU slots.
func (s *Scheduler) ClaimRemoteJob(ctx context.Context, req *nodegrpc.ClaimJobRequest) (*nodegrpc.ClaimJobResponse, error) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	smart := s.GetIntelligentQueuing()
	effectiveAuto := smart || req.AutoWorkers
	var queued []db.Job
	var err error
	if smart {
		queued, err = s.store.ListEnabledQueuedJobs(100)
	} else {
		queued, err = s.store.ListEnabledQueuedJobsSorted(100, s.GetQueueSort())
	}
	if err != nil || len(queued) == 0 {
		return &nodegrpc.ClaimJobResponse{HasJob: false}, nil
	}
	serverActive := s.countRunningJobsForNode(req.NodeID)
	activeGPU := max(req.ActiveWorkers.GPU, serverActive.GPU)
	activeCPU := max(req.ActiveWorkers.CPU, serverActive.CPU)
	activeIO := max(req.ActiveWorkers.IO, serverActive.IO)

	var bnCtx BottleneckContext
	var effectiveLimits *WorkerCounts
	if effectiveAuto {
		bnCtx = s.buildBottleneckContext(req.NodeID)
		otherNVENC := req.OtherNVENCOnline || (!s.IsPaused() && s.encoder != nil && s.encoder.Name() == "nvenc" && s.GetWorkerCounts().GPU > 0)
		if smart {
			queued = prioritizeQueuedJobsForNode(queued, bnCtx, req.NodeID, req.HasNVENC, otherNVENC)
		}
		if req.MaxWorkers != nil {
			cap := WorkerCounts{GPU: req.MaxWorkers.GPU, CPU: req.MaxWorkers.CPU, IO: req.MaxWorkers.IO}
			active := WorkerCounts{GPU: activeGPU, CPU: activeCPU, IO: activeIO}
			srvIOWait := s.GetServerIOWait()
			effectiveIOWait := req.IOWaitPercent
			if srvIOWait >= 35 && srvIOWait > effectiveIOWait {
				effectiveIOWait = srvIOWait
			}
			remoteHR := NodeHeadroom{
				CPUPercent:     req.CPUPercent,
				GPUPercent:     req.GPUPercent,
				EncoderPercent: req.EncoderPercent,
				DecoderPercent: req.DecoderPercent,
				IOWaitPercent:  effectiveIOWait,
				HasNVENC:       req.HasNVENC,
				GPUBurnRate:    bnCtx.GPUBurnRate,
				CPUBurnRate:    bnCtx.CPUBurnRate,
				IOBurnRate:     bnCtx.IOBurnRate,
			}
			eff := s.AssessAutoLimits(req.NodeID, cap, active, remoteHR, bnCtx, req.HasNVENC, time.Now())
			effectiveLimits = &eff
		}
	}

	slotAvailable := func(slot db.WorkerType) bool {
		if slot == db.WorkerGPU && !req.HasNVENC {
			return false
		}
		// Backpressure: allow 1 local delivery in flight, pause at 2+ pending node deliveries.
		// On the server delivery queue, scale backpressure dynamically with the adaptive delivery concurrency
		// (hard pause at max(4, 2*delivTarget), soft ramp at max(2, delivTarget)).
		if slot != db.WorkerIO {
			if req.PendingDeliveries >= 2 {
				return false
			}
			delivTarget := 1
			if s.deliveryPool != nil {
				delivTarget = s.deliveryPool.Target(s.GetWorkerCounts().IO)
			}
			hardPauseAt := int32(max(4, delivTarget*2))
			softRampAt := int32(max(2, delivTarget))
			srvPending := s.remoteDeliveryPending.Load()
			if srvPending >= hardPauseAt {
				return false
			}
			remoteActive := activeGPU + activeCPU
			if srvPending >= softRampAt && remoteActive >= 1 {
				return false
			}
			// Server I/O wait backpressure: remote jobs stream source files from the server's disk.
			// Hold off on adding more concurrent streams when server storage I/O wait is saturated.
			srvIOWait := s.GetServerIOWait()
			if srvIOWait >= 75 && remoteActive >= 1 {
				return false
			}
			if srvIOWait >= 55 && remoteActive >= 2 {
				return false
			}
		}
		if effectiveLimits != nil {
			switch slot {
			case db.WorkerGPU:
				return activeGPU < effectiveLimits.GPU
			case db.WorkerCPU:
				return activeCPU < effectiveLimits.CPU
			case db.WorkerIO:
				return activeIO < effectiveLimits.IO
			}
			return false
		}
		if req.MaxWorkers == nil {
			return true
		}
		switch slot {
		case db.WorkerGPU:
			return activeGPU < req.MaxWorkers.GPU
		case db.WorkerCPU:
			return activeCPU < req.MaxWorkers.CPU
		case db.WorkerIO:
			return activeIO < req.MaxWorkers.IO
		}
		return false
	}

	claimWithSlot := func(job *db.Job, slot db.WorkerType, forceCPU bool) (*nodegrpc.ClaimJobResponse, bool) {
		if !slotAvailable(slot) {
			return nil, false
		}
		lib, mf, spec, probe, diff, err := s.resolveJobContext(job)
		if err != nil || !lib.Enabled {
			return nil, false
		}
		actualType := job.WorkerType
		if strings.TrimSpace(mf.FFprobeJSON) != "" && diff.WorkerType != "" {
			actualType = diff.WorkerType
		}
		if actualType != job.WorkerType {
			job.WorkerType = actualType
			_ = s.store.UpdateJobWorkerType(job.ID, actualType)
		}
		if !forceCPU {
			// Native dispatch must use the live evaluated worker type, never a stale queued worker_type
			// (e.g. a job queued as WorkerIO before the profile was updated to require video transcoding).
			if slot != actualType {
				slot = actualType
				if !slotAvailable(slot) {
					return nil, false
				}
			}
		} else if actualType != db.WorkerGPU && actualType != db.WorkerCPU {
			return nil, false
		}
		var enc compiler.EncoderProvider = compiler.CPUProvider{}
		if !forceCPU && req.HasNVENC && slot == db.WorkerGPU {
			enc = compiler.NVENCProvider{}
		}
		if ctx.Err() != nil {
			return nil, false
		}
		if err := s.store.MarkJobStartedForNode(job.ID, req.NodeID, time.Now().UTC(), slot); err != nil {
			return nil, false
		}
		compiled := compiler.Compile(diff, spec, &probe, enc, "{{INPUT}}", "{{OUTPUT}}")
		origSize := mf.SizeBytes
		taskDiffJSON := job.TaskDiffJSON
		if diffBytes, mErr := json.Marshal(diff.Tasks); mErr == nil {
			taskDiffJSON = string(diffBytes)
		}
		cmdStr := "ffmpeg " + strings.Join(compiled.Args, " ")
		_ = s.store.UpdateJobExecutionDetails(job.ID, origSize, taskDiffJSON, cmdStr)
		if s.Tracker != nil {
			s.Tracker.SetStage(job.ID, "Starting on node")
		}
		return &nodegrpc.ClaimJobResponse{
			HasJob:         true,
			JobID:          job.ID,
			WorkerType:     string(slot),
			InputPath:      mf.Path,
			InputSizeBytes: origSize,
			DurationSec:    probe.DurationSeconds(),
			OutputExt:      diff.TargetContainer,
			FFmpegArgs:     compiled.Args,
			FFmpegCommand:  strings.Join(compiled.Args, " "),
		}, true
	}

	hasNativeQueued := map[db.WorkerType]bool{}
	for i := range queued {
		resp, claimed := claimWithSlot(&queued[i], queued[i].WorkerType, false)
		hasNativeQueued[queued[i].WorkerType] = true
		if claimed {
			return resp, nil
		}
	}

	// Pass 2: Lookahead overflow backfill so idle remote CPU/GPU slots stay saturated.
	for i := range queued {
		schedSpec := profile.SchedulingSpec{
			AllowCPUForGPU: req.AllowCPUForGPU,
			AllowGPUForCPU: req.AllowGPUForCPU,
		}
		if effectiveAuto {
			if !bnCtx.HasCPUBound && (!effectiveAuto || req.CPUPercent < 70) {
				schedSpec.AllowCPUForGPU = true
			}
			if req.HasNVENC && !bnCtx.HasGPUBound && req.EncoderPercent < 70 && req.GPUPercent < 80 {
				schedSpec.AllowGPUForCPU = true
			}
		}
		if slot, forceCPU, ok := PickOverflowSlot(queued[i].WorkerType, schedSpec, hasNativeQueued[db.WorkerCPU], hasNativeQueued[db.WorkerGPU]); ok && (!effectiveAuto || allowOverflowForBottleneck(slot, bnCtx)) {
			if resp, claimed := claimWithSlot(&queued[i], slot, forceCPU); claimed {
				return resp, nil
			}
		}
	}

	return &nodegrpc.ClaimJobResponse{HasJob: false}, nil
}

// CompleteRemoteJob verifies and delivers the output streamed back from a remote node and updates SQLite/logs.
func (s *Scheduler) CompleteRemoteJob(ctx context.Context, req *nodegrpc.CompleteJobRequest) (*nodegrpc.CompleteJobResponse, error) {
	now := time.Now().UTC()
	var job db.Job
	jobs, err := s.store.ListJobsByStatus(db.JobStatusRunning, 500)
	if err != nil {
		return &nodegrpc.CompleteJobResponse{OK: false}, err
	}
	found := false
	for i := range jobs {
		if jobs[i].ID == req.JobID {
			job = jobs[i]
			found = true
			break
		}
	}
	remoteOut := filepath.Join(s.GetCacheDir(), fmt.Sprintf("%s.remote.out", req.JobID))
	if !found {
		_ = os.Remove(remoteOut)
		return &nodegrpc.CompleteJobResponse{OK: false}, fmt.Errorf("running job %q not found", req.JobID)
	}

	lib, mf, spec, _, diff, err := s.resolveJobContext(&job)
	if err != nil {
		_ = os.Remove(remoteOut)
		return &nodegrpc.CompleteJobResponse{OK: false}, err
	}

	job.NodeID = req.NodeID
	exitCode := req.ExitCode
	job.ExitCode = &exitCode
	job.DurationMS = req.DurationMS
	job.FinishedAt = &now

	if s.logStore != nil && req.LogText != "" {
		if relPath, logSize, err := s.logStore.WriteJobLog(job.ID, req.LogText); err == nil {
			job.LogPath = relPath
			job.LogSizeBytes = logSize
		}
	}

	var stageFn func(string)
	var copyBackFn func(int64, int64, float64)
	if s.Tracker != nil {
		stageFn = func(st string) { s.Tracker.SetStageProgress(job.ID, st, 99, 1.0) }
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
	s.liveLogMu.Lock()
	delete(s.liveLogs, job.ID)
	s.liveLogMu.Unlock()

	if req.ExitCode != 0 {
		_ = os.Remove(remoteOut)
		if s.Tracker != nil {
			s.Tracker.Delete(job.ID)
		}
		job.Status = db.JobStatusFailed
		job.ErrorSummary = req.ErrorSummary
		if job.ErrorSummary == "" {
			job.ErrorSummary = fmt.Sprintf("remote ffmpeg exited with code %d", req.ExitCode)
		}
		_ = s.store.UpdateJobCompletion(&job)
		_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
		if job.LogPath != "" {
			s.PruneFileLogs(mf.ID)
		}
		return &nodegrpc.CompleteJobResponse{OK: true}, nil
	}

	if s.Tracker != nil {
		s.Tracker.SetStageProgress(job.ID, "Queued for server", 99, 1.0)
	}
	s.remoteDeliveryPending.Add(1)
	s.activeWG.Add(1)
	go func(j db.Job, m db.MediaFile, l db.Library, requireSmaller bool, maxSizeRatio float64, rOut, targetExt string) {
		defer s.activeWG.Done()
		defer s.remoteDeliveryPending.Add(-1)
		defer os.Remove(rOut)
		if s.Tracker != nil {
			defer s.Tracker.Delete(j.ID)
		}
		var fileSize int64
		if st, err := os.Stat(rOut); err == nil {
			fileSize = st.Size()
		}
		conc := 1
		if s.deliveryPool != nil {
			conc, _ = s.deliveryPool.Acquire(context.Background(), func() int { return s.GetWorkerCounts().IO })
		}
		delivStart := time.Now()
		_, _, _ = s.finalizeTranscode(
			context.Background(), &j, m, l, requireSmaller, maxSizeRatio, rOut, targetExt, stageFn, copyBackFn,
		)
		if s.deliveryPool != nil {
			if j.OutputSizeBytes != nil && *j.OutputSizeBytes > 0 {
				fileSize = *j.OutputSizeBytes
			}
			_, ioWait := s.cpuSampler.SampleBreakdown()
			s.deliveryPool.Release(conc, fileSize, time.Since(delivStart), ioWait, s.GetWorkerCounts().IO, time.Now())
		}
		_ = s.store.UpdateJobCompletion(&j)
		if j.LogPath != "" {
			s.PruneFileLogs(m.ID)
		}
	}(job, *mf, *lib, spec.Guardrail.RequireSmaller, spec.Guardrail.MaxSizeRatio, remoteOut, diff.TargetContainer)

	return &nodegrpc.CompleteJobResponse{OK: true}, nil
}
