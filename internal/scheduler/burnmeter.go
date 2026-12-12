package scheduler

import (
	"encoding/json"
	"math"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

const (
	probeSettleDuration = 10 * time.Second
	probeMaxWait        = 18 * time.Second
	probeFailCooldown   = 12 * time.Second
	minAdmissionGain    = 0.05
)

type activeBurnJob struct {
	JobID        string
	NodeID       string
	Features     JobFeatures
	WorkSec      float64
	IsRemote     bool
	LastPercent  float64
	LastSampleAt time.Time
	BurnEMA      float64
	Samples      int
	InIOStage    bool
}

type admissionProbe struct {
	JobID        string
	NodeID       string
	FeatureVec   [featureVecLen]float64
	BaselineBurn float64
	DispatchedAt time.Time
}

// BurnMeter tracks cluster-wide queue work burn rate (B_cluster) and runs 10-second
// empirical before/after probes whenever concurrency increases on a node.
type BurnMeter struct {
	mu            sync.Mutex
	model         *WorkModel
	active        map[string]*activeBurnJob
	probes        map[string]*admissionProbe
	cooldownUntil map[string]time.Time
}

func NewBurnMeter(model *WorkModel) *BurnMeter {
	if model == nil {
		model = NewWorkModel()
	}
	return &BurnMeter{
		model:         model,
		active:        make(map[string]*activeBurnJob),
		probes:        make(map[string]*admissionProbe),
		cooldownUntil: make(map[string]time.Time),
	}
}

// RegisterDispatch records a newly dispatched job and starts a 10s empirical probe
// if the target node already had active jobs running.
func (bm *BurnMeter) RegisterDispatch(jobID, nodeID string, f JobFeatures, workSec float64, isRemote bool, now time.Time) {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	mix, clusterIO := bm.nodeMixLocked(nodeID)
	baselineBurn := bm.clusterBurnLocked()

	if mix.TotalJobs > 0 {
		fv := BuildFeatureVector(f, mix, isRemote, clusterIO)
		bm.probes[jobID] = &admissionProbe{
			JobID:        jobID,
			NodeID:       nodeID,
			FeatureVec:   fv,
			BaselineBurn: baselineBurn,
			DispatchedAt: now,
		}
	}

	bm.active[jobID] = &activeBurnJob{
		JobID:        jobID,
		NodeID:       nodeID,
		Features:     f,
		WorkSec:      workSec,
		IsRemote:     isRemote,
		LastSampleAt: now,
	}
}

// UnregisterJob removes a finished/cancelled job and calibrates the solo work model on success.
func (bm *BurnMeter) UnregisterJob(jobID string, completed bool, actualDurSec float64) {
	bm.mu.Lock()
	st, ok := bm.active[jobID]
	delete(bm.active, jobID)
	delete(bm.probes, jobID)
	bm.mu.Unlock()

	if ok && completed && actualDurSec > 1.0 {
		bm.model.ObserveCompletion(st.NodeID, st.Features, actualDurSec)
	}
}

// CanAdmitAdditional returns true when nodeID is not waiting on an active 10s probe
// or in a post-saturation cooldown. Idle nodes (0 active jobs) always return true.
func (bm *BurnMeter) CanAdmitAdditional(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	hasActive := false
	for _, st := range bm.active {
		if st.NodeID == nodeID {
			hasActive = true
			break
		}
	}
	if !hasActive {
		return true
	}
	for _, p := range bm.probes {
		if p.NodeID == nodeID {
			return false
		}
	}
	if until, ok := bm.cooldownUntil[nodeID]; ok && now.Before(until) {
		return false
	}
	return true
}

// NodeContext returns the node's current active mix and cluster-wide I/O pressure.
func (bm *BurnMeter) NodeContext(nodeID string) (ActiveMix, float64) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	return bm.nodeMixLocked(nodeID)
}

// ClusterBurnRate returns the current smoothed cluster work burn rate in work-sec/sec.
func (bm *BurnMeter) ClusterBurnRate() float64 {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	return bm.clusterBurnLocked()
}

// SampleAndEvaluateProbes updates active job burn rates from live progress and resolves
// any 10-second empirical probes that have settled.
func (bm *BurnMeter) SampleAndEvaluateProbes(tracker *progress.Tracker, now time.Time) float64 {
	var snap map[string]progress.Info
	if tracker != nil {
		snap = tracker.Snapshot()
	}

	bm.mu.Lock()
	for jobID, st := range bm.active {
		if snap == nil {
			continue
		}
		info, ok := snap[jobID]
		if !ok {
			continue
		}
		st.InIOStage = info.Stage == "Sending to node" || info.Stage == "Sending to server" || info.Stage == "Move to library"
		if info.Percent > st.LastPercent {
			dt := now.Sub(st.LastSampleAt).Seconds()
			if dt >= 0.5 {
				rate := (info.Percent - st.LastPercent) / 100.0 / dt
				instBurn := math.Min(5.0, math.Max(0.0, st.WorkSec*rate))
				if st.Samples == 0 {
					st.BurnEMA = instBurn
				} else {
					st.BurnEMA = 0.6*st.BurnEMA + 0.4*instBurn
				}
				st.LastPercent = info.Percent
				st.LastSampleAt = now
				st.Samples++
			}
		}
	}

	clusterBurn := bm.clusterBurnLocked()
	type resolved struct {
		nodeID string
		fv     [featureVecLen]float64
		delta  float64
	}
	var toUpdate []resolved

	for jobID, p := range bm.probes {
		elapsed := now.Sub(p.DispatchedAt)
		if elapsed < probeSettleDuration {
			continue
		}
		st := bm.active[jobID]
		settled := st != nil && (st.Samples >= 2 || elapsed >= probeMaxWait)
		if !settled {
			continue
		}
		delta := clusterBurn - p.BaselineBurn
		toUpdate = append(toUpdate, resolved{
			nodeID: p.NodeID,
			fv:     p.FeatureVec,
			delta:  delta,
		})
		if delta <= minAdmissionGain {
			bm.cooldownUntil[p.NodeID] = now.Add(probeFailCooldown)
		} else {
			delete(bm.cooldownUntil, p.NodeID)
		}
		delete(bm.probes, jobID)
	}
	bm.mu.Unlock()

	for _, r := range toUpdate {
		bm.model.ObserveGain(r.nodeID, r.fv, r.delta)
	}
	return clusterBurn
}

func (bm *BurnMeter) clusterBurnLocked() float64 {
	var total float64
	for _, st := range bm.active {
		total += st.BurnEMA
	}
	return total
}

func (bm *BurnMeter) nodeMixLocked(nodeID string) (ActiveMix, float64) {
	var mix ActiveMix
	var clusterIO float64
	for _, st := range bm.active {
		if st.IsRemote || st.Features.IsIOOnly > 0 || st.InIOStage {
			clusterIO += 1.0
		}
		if st.NodeID != nodeID {
			continue
		}
		mix.TotalJobs++
		mix.ActiveVideo += st.Features.HasVideoTranscode
		mix.ActiveTonemap += st.Features.HasTonemap
		if st.Features.AudioEncodeCount > 0 {
			mix.ActiveAudio += 1.0
		}
		mix.ActiveIO += st.Features.IsIOOnly
	}
	return mix, clusterIO
}

func (s *Scheduler) loadJobFeaturesAndWork(nodeID string, j db.Job) (JobFeatures, float64) {
	var mf *db.MediaFile
	var probe *scanner.ProbeResult
	if s.store != nil {
		if m, err := s.store.GetMediaFile(j.FileID); err == nil && m != nil {
			mf = m
			if m.FFprobeJSON != "" {
				var p scanner.ProbeResult
				if json.Unmarshal([]byte(m.FFprobeJSON), &p) == nil {
					probe = &p
				}
			}
		}
	}
	feat := ExtractJobFeatures(mf, probe, j.TaskDiffJSON)
	workSec := s.workModel.EstimateSoloWorkSec(nodeID, feat)
	return feat, workSec
}

type jobCandidate struct {
	job     db.Job
	slot    db.WorkerType
	feat    JobFeatures
	workSec float64
	score   float64
}

// SelectBestQueuedJob picks the candidate job from queued that maximizes predicted
// cluster work burn-rate gain (delta B_cluster) while preserving proportional queue drain
// and LPT anchoring for heavy jobs.
func (s *Scheduler) SelectBestQueuedJob(
	nodeID string,
	queued []db.Job,
	isRemote bool,
	slotAvailable func(db.WorkerType) bool,
	allowCPUForGPU bool,
	allowGPUForCPU bool,
	now time.Time,
) (db.Job, db.WorkerType, JobFeatures, float64, bool) {
	var zeroJob db.Job
	var zeroFeat JobFeatures
	if len(queued) == 0 || s.burnMeter == nil || s.workModel == nil {
		return zeroJob, "", zeroFeat, 0, false
	}
	if !s.burnMeter.CanAdmitAdditional(nodeID, now) {
		return zeroJob, "", zeroFeat, 0, false
	}

	limit := len(queued)
	if limit > 80 {
		limit = 80
	}

	bucketWork := make(map[WorkloadClass]float64, 4)
	var totalWork float64
	feats := make([]JobFeatures, limit)
	works := make([]float64, limit)
	for i := 0; i < limit; i++ {
		f, w := s.loadJobFeaturesAndWork(nodeID, queued[i])
		feats[i] = f
		works[i] = w
		bucketWork[f.WorkloadClass] += w
		totalWork += w
	}
	if totalWork <= 0 {
		totalWork = 1
	}

	activeMix, clusterIO := s.burnMeter.NodeContext(nodeID)
	var best *jobCandidate

	for i := 0; i < limit; i++ {
		j := queued[i]
		var slot db.WorkerType
		switch j.WorkerType {
		case db.WorkerGPU:
			if slotAvailable(db.WorkerGPU) {
				slot = db.WorkerGPU
			} else if allowCPUForGPU && slotAvailable(db.WorkerCPU) {
				slot = db.WorkerCPU
			}
		case db.WorkerCPU:
			if slotAvailable(db.WorkerCPU) {
				slot = db.WorkerCPU
			} else if allowGPUForCPU && slotAvailable(db.WorkerGPU) {
				slot = db.WorkerGPU
			}
		case db.WorkerIO:
			if slotAvailable(db.WorkerIO) {
				slot = db.WorkerIO
			}
		}
		if slot == "" {
			continue
		}

		f := feats[i]
		w := works[i]
		fv := BuildFeatureVector(f, activeMix, isRemote, clusterIO)
		predGain := s.workModel.PredictGain(nodeID, fv)
		if activeMix.TotalJobs > 0 && predGain < minAdmissionGain {
			continue
		}

		lptBoost := math.Min(0.25, (w/3600.0)*0.15)
		bucketShare := bucketWork[f.WorkloadClass] / totalWork
		ageBoost := math.Min(0.20, (now.Sub(j.QueuedAt).Minutes()/120.0)*0.20)
		score := predGain + 0.15*bucketShare + lptBoost + ageBoost

		if best == nil || score > best.score {
			best = &jobCandidate{
				job:     j,
				slot:    slot,
				feat:    f,
				workSec: w,
				score:   score,
			}
		}
	}

	if best == nil {
		return zeroJob, "", zeroFeat, 0, false
	}
	return best.job, best.slot, best.feat, best.workSec, true
}
