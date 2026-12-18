package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/preview"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
)

type cachedJobRunning struct {
	running   bool
	checkedAt time.Time
}

const jobStatusCacheTTL = 5 * time.Second

func (s *Scheduler) isRemoteJobRunning(jobID string) bool {
	if s.store == nil || jobID == "" {
		return true
	}
	now := time.Now()
	if v, ok := s.remoteStatusCache.Load(jobID); ok {
		if entry, ok2 := v.(cachedJobRunning); ok2 && now.Sub(entry.checkedAt) < jobStatusCacheTTL {
			return entry.running
		}
	}
	st, ok, err := s.store.GetJobStatus(jobID)
	if err != nil {
		return true
	}
	running := ok && st == db.JobStatusRunning
	s.remoteStatusCache.Store(jobID, cachedJobRunning{running: running, checkedAt: now})
	return running
}

func (s *Scheduler) ReportRemoteProgress(_ context.Context, req *nodegrpc.JobProgressRequest) (*nodegrpc.JobProgressResponse, error) {
	if !s.isRemoteJobRunning(req.JobID) {
		return &nodegrpc.JobProgressResponse{OK: false, Cancelled: true}, nil
	}
	if s.Tracker != nil && (req.Stage != "" || req.Percent > 0 || req.ETASec > 0 || req.FPS > 0 || req.CurrentSizeBytes > 0) {
		bottleneck := ""
		if req.Stage == "Transcoding" {
			bottleneck = req.Bottleneck
		}
		s.Tracker.Set(req.JobID, progress.Info{
			Percent:            req.Percent,
			FPS:                req.FPS,
			Speed:              req.Speed,
			OutTimeSec:         req.OutTimeSec,
			ETASec:             req.ETASec,
			CurrentSizeBytes:   req.CurrentSizeBytes,
			ProjectedSizeBytes: req.ProjectedSizeBytes,
			Stage:              req.Stage,
			Bottleneck:         bottleneck,
		})
	}
	if req.LogText != "" {
		s.liveLogMu.Lock()
		s.liveLogs[req.JobID] = req.LogText
		s.liveLogMu.Unlock()
	}
	return &nodegrpc.JobProgressResponse{OK: true}, nil
}

// GetLocalOverflow returns whether the host node allows CPUâ†’GPU and GPUâ†’CPU overflow.

const serverIOReprobeTTL = 10 * time.Minute

// effectiveServerIORemoteCap updates and returns the learned maximum total remote GPU+CPU
// concurrency that the server's disk I/O can sustain without saturating.
func (s *Scheduler) effectiveServerIORemoteCap(srvIOWait float64, remoteActive int, now time.Time) int {
	s.serverIOCapMu.Lock()
	defer s.serverIOCapMu.Unlock()

	if s.serverIORemoteCap > 0 && now.Sub(s.serverIORemoteCapAt) >= serverIOReprobeTTL {
		s.serverIORemoteCap = 0
	}
	if srvIOWait >= 45 && remoteActive >= 2 {
		safeCap := remoteActive - 1
		if s.serverIORemoteCap == 0 || safeCap < s.serverIORemoteCap {
			s.serverIORemoteCap = safeCap
		}
		s.serverIORemoteCapAt = now
	} else if srvIOWait >= 70 && remoteActive >= 1 {
		s.serverIORemoteCap = 1
		s.serverIORemoteCapAt = now
	}
	return s.serverIORemoteCap
}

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
	s.SetNodeOpenCLTonemap(req.NodeID, req.HasOpenCLTonemap)

	smart := s.GetIntelligentQueuing()
	effectiveAuto := smart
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

	schedBase := WorkerCounts{GPU: 100, CPU: 100, IO: 100}
	if req.MaxWorkers != nil {
		schedBase = WorkerCounts{GPU: req.MaxWorkers.GPU, CPU: req.MaxWorkers.CPU, IO: req.MaxWorkers.IO}
	}
	schedDec := s.GetNodeScheduleDecision(req.NodeID, schedBase, time.Now())
	if !schedDec.Allowed {
		return &nodegrpc.ClaimJobResponse{HasJob: false}, nil
	}

	var bnCtx BottleneckContext
	var effectiveLimits *WorkerCounts
	if effectiveAuto {
		bnCtx = s.buildBottleneckContext(req.NodeID)
		otherNVENC := req.OtherNVENCOnline || (!s.IsPaused() && s.encoder != nil && s.encoder.Name() == "nvenc" && s.GetWorkerCounts().GPU > 0)
		if smart {
			queued = prioritizeQueuedJobsForNode(queued, bnCtx, req.NodeID, req.HasNVENC, otherNVENC)
		}
		if req.MaxWorkers != nil {
			if smart {
				cap := schedDec.Caps
				effectiveLimits = &cap
			} else {
				cap := schedDec.Caps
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
	}
	s.setNodeHeadroom(req.NodeID, NodeHeadroom{
		CPUPercent:     req.CPUPercent,
		GPUPercent:     req.GPUPercent,
		EncoderPercent: req.EncoderPercent,
		DecoderPercent: req.DecoderPercent,
		IOWaitPercent:  req.IOWaitPercent,
		HasNVENC:       req.HasNVENC,
	})

	slotAvailable := func(slot db.WorkerType) bool {
		if slot == db.WorkerGPU && !req.HasNVENC {
			return false
		}
		if slot == db.WorkerGPU && s.burnMeter != nil && s.burnMeter.AtNVENCSessionCap(req.NodeID, time.Now()) {
			return false
		}
		// Backpressure: allow 1 local delivery in flight, pause at 2+ pending node deliveries.
		// On the server delivery queue, scale backpressure dynamically with the adaptive delivery concurrency
		// (hard pause at max(4, 2*delivTarget), soft ramp at max(2, delivTarget)).
		// Apply to all remote worker types (including IO) so fast remux/copy jobs cannot flood Queued for server.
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
		remoteActive := activeGPU + activeCPU + activeIO
		if srvPending >= softRampAt && remoteActive >= 1 {
			return false
		}
		// Learned server I/O backpressure: remember the sustainable remote concurrency
		// for serverIOReprobeTTL instead of oscillating between 0% and 100% I/O wait.
		srvIOWait := s.GetServerIOWait()
		if learnedCap := s.effectiveServerIORemoteCap(srvIOWait, remoteActive, time.Now()); learnedCap > 0 && remoteActive >= learnedCap {
			return false
		}
		if srvIOWait >= 75 && remoteActive >= 1 {
			return false
		}
		if srvIOWait >= 55 && remoteActive >= 2 {
			return false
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
			return activeGPU < schedDec.Caps.GPU
		case db.WorkerCPU:
			return activeCPU < schedDec.Caps.CPU
		case db.WorkerIO:
			return activeIO < schedDec.Caps.IO
		}
		return false
	}

	if req.VSRInstalled {
		for i := range queued {
			j := &queued[i]
			if !profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
				continue
			}
			slot := db.WorkerCPU
			if req.HasNVENC && slotAvailable(db.WorkerGPU) {
				slot = db.WorkerGPU
			} else if !slotAvailable(db.WorkerCPU) {
				if slotAvailable(db.WorkerGPU) {
					slot = db.WorkerGPU
				} else {
					break
				}
			}
			lib, mf, _, probe, _, err := s.resolveJobContext(j)
			if err != nil || !lib.Enabled {
				continue
			}
			if ctx.Err() != nil {
				break
			}
			if err := s.store.MarkJobStartedForNode(j.ID, req.NodeID, time.Now().UTC(), slot); err != nil {
				continue
			}
			if s.Tracker != nil {
				s.Tracker.SetStage(j.ID, "Starting VSR on node")
			}
			return &nodegrpc.ClaimJobResponse{
				HasJob:         true,
				JobKind:        "subtitle_removal",
				JobID:          j.ID,
				WorkerType:     string(slot),
				InputPath:      mf.Path,
				InputSizeBytes: mf.SizeBytes,
				DurationSec:    probe.DurationSeconds(),
				OutputExt:      "mkv",
				SubtitleRegion: profile.ExtractSubtitleRegion(j.TaskDiffJSON),
			}, nil
		}
	}

	claimWithSlot := func(job *db.Job, slot db.WorkerType, forceCPU bool) (*nodegrpc.ClaimJobResponse, bool) {
		if profile.IsSubtitleRemovalTaskJSON(job.TaskDiffJSON) {
			return nil, false
		}
		if strings.TrimSpace(job.TaskDiffJSON) == "null" {
			_ = s.store.MarkJobCancelled(job.ID)
			_ = s.store.UpdateMediaFileStatus(job.FileID, db.FileStatusCompliant, "")
			return nil, false
		}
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
		if schedDec.Caps.CPU == 0 {
			if slot == db.WorkerCPU || forceCPU || actualType == db.WorkerCPU {
				return nil, false
			}
			f := ExtractJobFeatures(mf, &probe, job.TaskDiffJSON)
			f.HasOpenCLTonemap = req.HasOpenCLTonemap
			if f.UsesCPUTonemap() || f.AudioEncodeCount > 0 {
				return nil, false
			}
		}
		if schedDec.Caps.GPU == 0 && actualType == db.WorkerGPU {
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
		compiled := compiler.CompileWithOptions(diff, spec, &probe, enc, "{{INPUT}}", "{{OUTPUT}}", compiler.CompileOptions{
			UseOpenCLTonemap: req.HasOpenCLTonemap,
		})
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
		if s.burnMeter != nil {
			feat, workSec := s.loadJobFeaturesAndWork(req.NodeID, *job, forceCPU)
			s.burnMeter.RegisterDispatch(job.ID, req.NodeID, feat, workSec, true, time.Now())
		}
		return &nodegrpc.ClaimJobResponse{
			HasJob:            true,
			JobID:             job.ID,
			WorkerType:        string(slot),
			InputPath:         mf.Path,
			InputSizeBytes:    origSize,
			DurationSec:       probe.DurationSeconds(),
			OutputExt:         diff.TargetContainer,
			FFmpegArgs:        compiled.Args,
			FFmpegCommand:     strings.Join(compiled.Args, " "),
			HasVideoTranscode: preview.HasVideoTranscode(taskDiffJSON),
		}, true
	}

	if smart {
		if best, bestSlot, _, _, ok := s.SelectBestQueuedJob(
			req.NodeID, queued, true, slotAvailable,
			req.AllowCPUForGPU, req.AllowGPUForCPU,
			schedDec.Caps.CPU > 0, schedDec.Caps.GPU > 0,
			time.Now(),
		); ok {
			if resp, claimed := claimWithSlot(&best, bestSlot, bestSlot == db.WorkerCPU && best.WorkerType == db.WorkerGPU); claimed {
				return resp, nil
			}
		}
		return &nodegrpc.ClaimJobResponse{HasJob: false}, nil
	}

	hasNativeQueued := map[db.WorkerType]bool{}
	for i := range queued {
		if profile.IsSubtitleRemovalTaskJSON(queued[i].TaskDiffJSON) {
			continue
		}
		resp, claimed := claimWithSlot(&queued[i], queued[i].WorkerType, false)
		hasNativeQueued[queued[i].WorkerType] = true
		if claimed {
			return resp, nil
		}
	}

	// Pass 2: Lookahead overflow backfill so idle remote CPU/GPU slots stay saturated.
	for i := range queued {
		if profile.IsSubtitleRemovalTaskJSON(queued[i].TaskDiffJSON) {
			continue
		}
		schedSpec := profile.SchedulingSpec{
			AllowCPUForGPU: req.AllowCPUForGPU && schedDec.Caps.CPU > 0 && schedDec.Caps.GPU > 0,
			AllowGPUForCPU: req.AllowGPUForCPU && schedDec.Caps.CPU > 0 && schedDec.Caps.GPU > 0,
		}
		if effectiveAuto {
			if schedSpec.AllowCPUForGPU && (bnCtx.HasCPUBound || req.CPUPercent >= 70) {
				schedSpec.AllowCPUForGPU = false
			}
			if schedSpec.AllowGPUForCPU && (!req.HasNVENC || bnCtx.HasGPUBound || req.EncoderPercent >= 70 || req.GPUPercent >= 80) {
				schedSpec.AllowGPUForCPU = false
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
		if s.Tracker != nil {
			s.Tracker.Delete(req.JobID)
		}
		s.liveLogMu.Lock()
		delete(s.liveLogs, req.JobID)
		s.liveLogMu.Unlock()
		// Job was already cancelled or finalized on the server; acknowledge idempotently
		// so the remote node does not retry CompleteJob for 30 minutes and block self-updates.
		return &nodegrpc.CompleteJobResponse{OK: true}, nil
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
		if s.burnMeter != nil {
			s.burnMeter.UnregisterJob(job.ID, false, float64(req.DurationMS)/1000.0)
		}
		_ = os.Remove(remoteOut)
		if s.Tracker != nil {
			s.Tracker.Delete(job.ID)
		}
		if compiler.IsNVENCConcurrencyLimitError(req.LogText) && job.WorkerType == db.WorkerGPU {
			if s.burnMeter != nil {
				otherGPU := s.countRunningJobsForNode(req.NodeID).GPU - 1
				s.burnMeter.RecordNVENCSessionLimit(req.NodeID, otherGPU, time.Now())
			}
			if rqErr := s.store.RequeueStuckNodeJob(job.ID); rqErr == nil {
				log.Printf("Remote node %q hit NVENC session limit on job %s; requeued automatically", req.NodeID, job.ID)
				return &nodegrpc.CompleteJobResponse{OK: true}, nil
			}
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

	var beforePreviewPath, afterPreviewPath string
	if len(req.BeforePreviewJPEG) > 0 && len(req.AfterPreviewJPEG) > 0 && preview.HasVideoTranscode(job.TaskDiffJSON) {
		bp, ap := preview.PreviewPaths(s.cfg.ConfigDir, job.ID)
		if err := os.MkdirAll(filepath.Dir(bp), 0755); err == nil {
			if err1 := os.WriteFile(bp, req.BeforePreviewJPEG, 0644); err1 == nil {
				if err2 := os.WriteFile(ap, req.AfterPreviewJPEG, 0644); err2 == nil {
					beforePreviewPath = bp
					afterPreviewPath = ap
				} else {
					_ = os.Remove(bp)
				}
			}
		}
	}

	if s.Tracker != nil {
		s.Tracker.SetStageProgress(job.ID, "Queued for server", 99, 1.0)
	}
	s.remoteDeliveryPending.Add(1)
	s.activeWG.Add(1)
	go func(j db.Job, m db.MediaFile, l db.Library, requireSmaller bool, maxSizeRatio float64, rOut, targetExt, bp, ap string, previewTS float64) {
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
		finalPath, _, finErr := s.finalizeTranscode(
			context.Background(), &j, m, l, requireSmaller, maxSizeRatio, rOut, targetExt, stageFn, copyBackFn,
		)
		if finErr == nil && j.Status == db.JobStatusSuccess && bp != "" && ap != "" {
			_ = s.store.SetJobPreviewTimestamp(j.ID, previewTS)
		} else if bp != "" {
			_ = os.Remove(bp)
			_ = os.Remove(ap)
		}
		if s.deliveryPool != nil {
			if j.OutputSizeBytes != nil && *j.OutputSizeBytes > 0 {
				fileSize = *j.OutputSizeBytes
			}
			_, ioWait := s.cpuSampler.SampleBreakdown()
			s.deliveryPool.Release(conc, fileSize, time.Since(delivStart), ioWait, s.GetWorkerCounts().IO, time.Now())
		}
		_ = s.store.UpdateJobCompletion(&j)
		if finErr == nil && j.Status == db.JobStatusSuccess && profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
			s.requeueAfterSubtitleRemoval(context.Background(), m, l, finalPath)
		}
		if s.burnMeter != nil {
			s.burnMeter.UnregisterJob(j.ID, j.Status == db.JobStatusSuccess, float64(req.DurationMS)/1000.0)
		}
		if j.LogPath != "" {
			s.PruneFileLogs(m.ID)
		}
	}(job, *mf, *lib, spec.Guardrail.RequireSmaller, spec.Guardrail.MaxSizeRatio, remoteOut, diff.TargetContainer, beforePreviewPath, afterPreviewPath, req.PreviewTimestampSec)

	return &nodegrpc.CompleteJobResponse{OK: true}, nil
}
