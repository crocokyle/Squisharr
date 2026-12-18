package scheduler

import (
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

const (
	probeWarmupDuration  = 10 * time.Second
	probeFastAbortAfter  = 18 * time.Second
	probeSettleDuration  = 35 * time.Second
	probeMaxWait         = 60 * time.Second
	probeFailCooldown    = 12 * time.Second
	probeExploreInterval = 2 * time.Minute
	nvencCapTTL          = 15 * time.Minute
	rollingBurnWindow    = 45 * time.Second
	minAdmissionGain     = 0.05
	minGainRatio         = 1.05 // Require >=5% total node work-rate gain to justify +1 worker
	downKeepRatio        = 0.96 // Scale down if N-1 retains >=96% of N's steady-state work rate
)

type burnSample struct {
	at     time.Time
	burn   float64
	active int
}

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

type exitProbe struct {
	NodeID       string
	FeatureVec   [featureVecLen]float64
	BaselineBurn float64
	ExitedAt     time.Time
}

// BurnMeter tracks cluster-wide queue work burn rate (B_cluster) and runs
// empirical before/after probes symmetrically when concurrency increases (+1) or decreases (-1)
// using a 1-minute rolling average work rate per node.
type BurnMeter struct {
	mu                   sync.Mutex
	model                *WorkModel
	active               map[string]*activeBurnJob
	probes               map[string]*admissionProbe
	exitProbes           map[string]*exitProbe
	cooldownUntil        map[string]time.Time
	lastExplore          map[string]time.Time
	lastDownExplore      map[string]time.Time
	lastExploreDir       map[string]int
	downExplorePending   map[string]bool
	scaleBackTarget      map[string]int
	optimalCap           map[string]int
	nodeSamples          map[string][]burnSample
	lastActiveCount      map[string]int
	concurrencyEnteredAt map[string]time.Time
	nvencSessionCap      map[string]int
	nvencCapUntil        map[string]time.Time
}

func NewBurnMeter(model *WorkModel) *BurnMeter {
	if model == nil {
		model = NewWorkModel()
	}
	return &BurnMeter{
		model:                model,
		active:               make(map[string]*activeBurnJob),
		probes:               make(map[string]*admissionProbe),
		exitProbes:           make(map[string]*exitProbe),
		cooldownUntil:        make(map[string]time.Time),
		lastExplore:          make(map[string]time.Time),
		lastDownExplore:      make(map[string]time.Time),
		lastExploreDir:       make(map[string]int),
		downExplorePending:   make(map[string]bool),
		scaleBackTarget:      make(map[string]int),
		optimalCap:           make(map[string]int),
		nodeSamples:          make(map[string][]burnSample),
		lastActiveCount:      make(map[string]int),
		concurrencyEnteredAt: make(map[string]time.Time),
		nvencSessionCap:      make(map[string]int),
		nvencCapUntil:        make(map[string]time.Time),
	}
}

// RegisterDispatch records a newly dispatched job and starts a 10s empirical probe
// if the target node already had active jobs running.
func (bm *BurnMeter) RegisterDispatch(jobID, nodeID string, f JobFeatures, workSec float64, isRemote bool, now time.Time) {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	mix, clusterIO := bm.nodeMixLocked(nodeID)
	baselineBurn, _, _ := bm.rollingNodeBurnStatsLocked(nodeID, mix.TotalJobs, 0, now)

	if mix.TotalJobs == 0 {
		bm.lastExplore[nodeID] = now
		bm.lastDownExplore[nodeID] = now
		delete(bm.exitProbes, nodeID)
		delete(bm.downExplorePending, nodeID)
	} else {
		delete(bm.exitProbes, nodeID)
		delete(bm.downExplorePending, nodeID)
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
	bm.lastActiveCount[nodeID] = mix.TotalJobs + 1
	bm.concurrencyEnteredAt[nodeID] = now
}

// HasActiveJob reports whether jobID is currently tracked in BurnMeter's active set.
func (bm *BurnMeter) HasActiveJob(jobID string) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	_, ok := bm.active[jobID]
	return ok
}

// AdoptRunningJob registers an already-running job (e.g. a remote job surviving a server restart)
// into BurnMeter's active set without triggering an admission probe, initializing LastPercent to
// its current progress so the next tick measures true incremental work/s.
func (bm *BurnMeter) AdoptRunningJob(jobID, nodeID string, f JobFeatures, workSec float64, isRemote bool, curPercent float64, now time.Time) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if _, exists := bm.active[jobID]; exists {
		return
	}
	if nodeID == "" {
		nodeID = "local"
	}
	bm.active[jobID] = &activeBurnJob{
		JobID:        jobID,
		NodeID:       nodeID,
		Features:     f,
		WorkSec:      workSec,
		IsRemote:     isRemote,
		LastPercent:  curPercent,
		LastSampleAt: now,
	}
	cnt := 0
	for _, a := range bm.active {
		if a.NodeID == nodeID {
			cnt++
		}
	}
	bm.lastActiveCount[nodeID] = cnt
	if _, ok := bm.concurrencyEnteredAt[nodeID]; !ok {
		bm.concurrencyEnteredAt[nodeID] = now
	}
}

// UnregisterJob removes a finished/cancelled job, calibrates the solo work model, and
// starts a symmetric -1 empirical exit probe when concurrency drops from N to N-1.
func (bm *BurnMeter) UnregisterJob(jobID string, completed bool, actualDurSec float64) {
	bm.mu.Lock()
	st, ok := bm.active[jobID]
	var baselineBurn float64
	if ok {
		now := st.LastSampleAt
		if now.IsZero() {
			now = time.Now()
		}
		var activeN int
		for _, a := range bm.active {
			if a.NodeID == st.NodeID {
				activeN++
			}
		}
		baselineBurn, _, _ = bm.rollingNodeBurnStatsLocked(st.NodeID, activeN, 0, now)
	}
	delete(bm.active, jobID)
	delete(bm.probes, jobID)
	if ok {
		if target, has := bm.scaleBackTarget[st.NodeID]; has {
			rem := 0
			for _, a := range bm.active {
				if a.NodeID == st.NodeID {
					rem++
				}
			}
			if rem <= target {
				delete(bm.scaleBackTarget, st.NodeID)
			}
		}
		if completed && st.BurnEMA > 0 && bm.exitProbes[st.NodeID] == nil {
			hasAdmissionProbe := false
			for _, p := range bm.probes {
				if p.NodeID == st.NodeID {
					hasAdmissionProbe = true
					break
				}
			}
			if !hasAdmissionProbe {
				now := st.LastSampleAt
				if now.IsZero() {
					now = time.Now()
				}
				lastDown, hasLastDown := bm.lastDownExplore[st.NodeID]
				if bm.downExplorePending[st.NodeID] || !hasLastDown || now.Sub(lastDown) >= probeExploreInterval {
					remMix, remClusterIO := bm.nodeMixLocked(st.NodeID)
					if remMix.TotalJobs >= 1 {
						fv := BuildFeatureVector(st.Features, remMix, st.IsRemote, remClusterIO)
						bm.exitProbes[st.NodeID] = &exitProbe{
							NodeID:       st.NodeID,
							FeatureVec:   fv,
							BaselineBurn: baselineBurn,
							ExitedAt:     now,
						}
						bm.lastDownExplore[st.NodeID] = now
						delete(bm.downExplorePending, st.NodeID)
					}
				}
			}
		}
		remNow := 0
		for _, a := range bm.active {
			if a.NodeID == st.NodeID {
				remNow++
			}
		}
		bm.lastActiveCount[st.NodeID] = remNow
		if !st.LastSampleAt.IsZero() {
			bm.concurrencyEnteredAt[st.NodeID] = st.LastSampleAt
		} else {
			bm.concurrencyEnteredAt[st.NodeID] = time.Now()
		}
	}
	bm.mu.Unlock()

	if ok && completed && actualDurSec > 1.0 {
		bm.model.ObserveCompletion(st.NodeID, st.Features, actualDurSec)
	}
}

// PruneInactive removes any tracked jobs that are no longer running in the database
// (e.g. cancelled or recovered) so ghost jobs cannot block new admissions or skew status.
func (bm *BurnMeter) PruneInactive(runningIDs map[string]struct{}, now time.Time) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	for jobID, st := range bm.active {
		if _, ok := runningIDs[jobID]; ok {
			continue
		}
		if now.Sub(st.LastSampleAt) < 5*time.Second {
			continue
		}
		delete(bm.active, jobID)
		delete(bm.probes, jobID)
		if target, has := bm.scaleBackTarget[st.NodeID]; has {
			rem := 0
			for _, a := range bm.active {
				if a.NodeID == st.NodeID {
					rem++
				}
			}
			if rem <= target {
				delete(bm.scaleBackTarget, st.NodeID)
			}
		}
	}
}

// CanAdmitAdditional returns true when nodeID is not waiting on an active 10s probe
// or in a post-saturation cooldown. Idle nodes (0 active jobs) always return true.
func (bm *BurnMeter) CanAdmitAdditional(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	activeCount := 0
	for _, st := range bm.active {
		if st.NodeID == nodeID {
			activeCount++
		}
	}
	if activeCount == 0 {
		return true
	}
	if bm.downExplorePending[nodeID] {
		return false
	}
	if target, has := bm.scaleBackTarget[nodeID]; has && activeCount >= target {
		return false
	}
	if bm.exitProbes[nodeID] != nil {
		return false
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

// RecordNVENCSessionLimit records that nodeID hit the GPU driver's concurrent NVENC session cap
// so the scheduler stops pushing additional GPU encodes past that limit.
func (bm *BurnMeter) RecordNVENCSessionLimit(nodeID string, otherActiveGPU int, now time.Time) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	cap := otherActiveGPU
	if cap < 1 {
		cap = 1
	}
	if prev, has := bm.nvencSessionCap[nodeID]; has && now.Before(bm.nvencCapUntil[nodeID]) && prev < cap {
		cap = prev
	}
	bm.nvencSessionCap[nodeID] = cap
	bm.nvencCapUntil[nodeID] = now.Add(nvencCapTTL)
	bm.cooldownUntil[nodeID] = now.Add(probeFailCooldown)
	bm.lastExplore[nodeID] = now
	bm.scaleBackTarget[nodeID] = cap
}

// AtNVENCSessionCap reports whether nodeID is currently at or above a recently observed
// hardware NVENC session limit.
func (bm *BurnMeter) AtNVENCSessionCap(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	cap, has := bm.nvencSessionCap[nodeID]
	if !has || !now.Before(bm.nvencCapUntil[nodeID]) {
		return false
	}
	activeNVENC := 0
	for _, st := range bm.active {
		if st.NodeID == nodeID && st.Features.HasVideoTranscode > 0 && !st.Features.OnCPUOverflow {
			activeNVENC++
		}
	}
	return activeNVENC >= cap
}

// AtOptimalCap reports whether nodeID has reached its learned empirical concurrency cap.
func (bm *BurnMeter) AtOptimalCap(nodeID string, activeCount int) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	cap, has := bm.optimalCap[nodeID]
	return has && cap > 0 && activeCount >= cap
}

// OptimalCap returns the learned concurrency cap for nodeID (0 if uncapped).
func (bm *BurnMeter) OptimalCap(nodeID string) int {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	return bm.optimalCap[nodeID]
}

// ShouldExplore reports whether enough time has elapsed to empirically re-probe concurrency
// symmetrically (+1 or -1). When activeCount >= 2 and the last exploration was not -1,
// it schedules a -1 down-exploration hold instead of admitting +1 so the node explores both directions.
func (bm *BurnMeter) ShouldExplore(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if bm.exitProbes[nodeID] != nil || bm.downExplorePending[nodeID] {
		return false
	}
	activeOnNode := 0
	for _, a := range bm.active {
		if a.NodeID == nodeID {
			activeOnNode++
		}
	}
	if target, has := bm.scaleBackTarget[nodeID]; has && activeOnNode >= target {
		return false
	}
	last, ok := bm.lastExplore[nodeID]
	if ok && now.Sub(last) < probeExploreInterval {
		return false
	}
	if activeOnNode >= 2 && bm.lastExploreDir[nodeID] != -1 {
		// Alternate direction: explore scaling down (-1) by holding admissions until 1 job exits.
		bm.downExplorePending[nodeID] = true
		bm.lastExploreDir[nodeID] = -1
		bm.lastExplore[nodeID] = now
		bm.scaleBackTarget[nodeID] = activeOnNode - 1
		return false
	}
	return true
}

// MarkExplored records that an empirical +1 exploration probe was just dispatched on nodeID.
func (bm *BurnMeter) MarkExplored(nodeID string, now time.Time) {
	bm.mu.Lock()
	bm.lastExplore[nodeID] = now
	bm.lastExploreDir[nodeID] = 1
	bm.mu.Unlock()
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

// ActiveBurnRateByNode returns the sum of active job burn rates (BurnEMA, in work units/sec) per node ID.
func (s *Scheduler) ActiveBurnRateByNode() map[string]float64 {
	out := make(map[string]float64)
	if s == nil || s.burnMeter == nil {
		return out
	}
	s.burnMeter.mu.Lock()
	for _, st := range s.burnMeter.active {
		nodeID := st.NodeID
		if nodeID == "" {
			nodeID = "local"
		}
		out[nodeID] += st.BurnEMA
	}
	s.burnMeter.mu.Unlock()
	return out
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
				instBurn := math.Min(25.0, math.Max(0.0, st.WorkSec*rate))
				if st.Samples == 0 {
					st.BurnEMA = instBurn
				} else {
					st.BurnEMA = 0.8*st.BurnEMA + 0.2*instBurn
				}
				st.LastPercent = info.Percent
				st.LastSampleAt = now
				st.Samples++
			}
		}
	}

	// Record 1-minute rolling work-rate samples per active node.
	activeByNode := make(map[string]int)
	for _, st := range bm.active {
		activeByNode[st.NodeID]++
	}
	for nodeID, cnt := range activeByNode {
		bm.recordNodeSampleLocked(nodeID, cnt, now)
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
		activeOnNode := activeByNode[p.NodeID]
		afterBurn, stdErr, _ := bm.rollingNodeBurnStatsLocked(p.NodeID, activeOnNode, probeWarmupDuration, now)
		fastAbort := elapsed >= probeFastAbortAfter && p.BaselineBurn > 0 && afterBurn < p.BaselineBurn*0.85
		if !fastAbort {
			if elapsed < probeSettleDuration {
				continue
			}
			st := bm.active[jobID]
			settled := st != nil && (st.Samples >= 5 || elapsed >= probeMaxWait)
			if !settled {
				continue
			}
		}
		delta := afterBurn - p.BaselineBurn
		toUpdate = append(toUpdate, resolved{
			nodeID: p.NodeID,
			fv:     p.FeatureVec,
			delta:  delta,
		})
		reqGain := math.Max(minAdmissionGain, stdErr)
		improved := !fastAbort && delta > reqGain && (p.BaselineBurn <= 0 || afterBurn >= p.BaselineBurn*minGainRatio)
		if !improved {
			bm.cooldownUntil[p.NodeID] = now.Add(probeFailCooldown)
			bm.lastExplore[p.NodeID] = now
			bm.lastExploreDir[p.NodeID] = 1
			target := activeOnNode - 1
			if target < 1 {
				target = 1
			}
			bm.scaleBackTarget[p.NodeID] = target
			bm.optimalCap[p.NodeID] = target
		} else {
			delete(bm.cooldownUntil, p.NodeID)
			delete(bm.scaleBackTarget, p.NodeID)
			if curCap := bm.optimalCap[p.NodeID]; curCap > 0 && activeOnNode > curCap {
				bm.optimalCap[p.NodeID] = activeOnNode
			}
		}
		delete(bm.probes, jobID)
	}

	for nodeID, ep := range bm.exitProbes {
		remCount := activeByNode[nodeID]
		if remCount == 0 {
			delete(bm.exitProbes, nodeID)
			continue
		}
		elapsed := now.Sub(ep.ExitedAt)
		if elapsed < probeSettleDuration {
			continue
		}
		afterBurn, _, _ := bm.rollingNodeBurnStatsLocked(ep.NodeID, remCount, probeWarmupDuration, now)
		delta := ep.BaselineBurn - afterBurn
		toUpdate = append(toUpdate, resolved{
			nodeID: ep.NodeID,
			fv:     ep.FeatureVec,
			delta:  delta,
		})
		// If N-1 workers retains >=97% (or beats) N workers' 1m rolling work rate, scale down and hold at N-1.
		keepScaledDown := afterBurn >= ep.BaselineBurn*downKeepRatio || delta <= minAdmissionGain
		if keepScaledDown {
			bm.cooldownUntil[ep.NodeID] = now.Add(probeFailCooldown)
			bm.optimalCap[ep.NodeID] = remCount
			bm.lastExplore[ep.NodeID] = now
			bm.lastExploreDir[ep.NodeID] = -1
		} else {
			delete(bm.cooldownUntil, ep.NodeID)
			if curCap := bm.optimalCap[ep.NodeID]; curCap > 0 && curCap <= remCount {
				bm.optimalCap[ep.NodeID] = remCount + 1
			}
		}
		delete(bm.exitProbes, nodeID)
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

func (bm *BurnMeter) nodeBurnLocked(nodeID string) float64 {
	var total float64
	for _, st := range bm.active {
		if st.NodeID == nodeID {
			total += st.BurnEMA
		}
	}
	return total
}

func (bm *BurnMeter) recordNodeSampleLocked(nodeID string, activeN int, now time.Time) {
	if bm.lastActiveCount[nodeID] != activeN {
		bm.lastActiveCount[nodeID] = activeN
		bm.concurrencyEnteredAt[nodeID] = now
	}
	burn := bm.nodeBurnLocked(nodeID)
	samples := append(bm.nodeSamples[nodeID], burnSample{
		at:     now,
		burn:   burn,
		active: activeN,
	})
	cutoff := now.Add(-rollingBurnWindow)
	keepIdx := 0
	for keepIdx < len(samples) && samples[keepIdx].at.Before(cutoff) {
		keepIdx++
	}
	if keepIdx > 0 {
		samples = append([]burnSample(nil), samples[keepIdx:]...)
	}
	bm.nodeSamples[nodeID] = samples
}

// rollingNodeBurnStatsLocked returns the steady-state rolling average node burn rate and standard error
// for activeN over rollingBurnWindow (skipping skipWarmup after concurrencyEnteredAt when enough samples exist).
func (bm *BurnMeter) rollingNodeBurnStatsLocked(nodeID string, activeN int, skipWarmup time.Duration, now time.Time) (float64, float64, int) {
	samples := bm.nodeSamples[nodeID]
	if len(samples) == 0 || activeN <= 0 {
		return bm.nodeBurnLocked(nodeID), 0, 0
	}
	collect := func(warmup time.Duration) []float64 {
		cutoff := now.Add(-rollingBurnWindow)
		if entered, ok := bm.concurrencyEnteredAt[nodeID]; ok {
			start := entered.Add(warmup)
			if start.After(cutoff) {
				cutoff = start
			}
		}
		var vals []float64
		for _, s := range samples {
			if s.active == activeN && !s.at.Before(cutoff) {
				vals = append(vals, s.burn)
			}
		}
		return vals
	}
	vals := collect(skipWarmup)
	if len(vals) < 2 && skipWarmup > 0 {
		vals = collect(0)
	}
	if len(vals) == 0 {
		return bm.nodeBurnLocked(nodeID), 0, 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	if len(vals) < 2 {
		return mean, 0, len(vals)
	}
	var sqDiff float64
	for _, v := range vals {
		d := v - mean
		sqDiff += d * d
	}
	stdErr := math.Sqrt((sqDiff / float64(len(vals)-1)) / float64(len(vals)))
	return mean, stdErr, len(vals)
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
		if st.Features.OnCPUOverflow {
			mix.ActiveCPUVideo += 1.0
		} else {
			mix.ActiveVideo += st.Features.HasVideoTranscode
		}
		mix.ActiveTonemap += st.Features.HasTonemap
		if st.Features.UsesCPUTonemap() {
			mix.ActiveCPUTonemap += st.Features.HasTonemap
		}
		if st.Features.AudioEncodeCount > 0 {
			mix.ActiveAudio += 1.0
		}
		mix.ActiveIO += st.Features.IsIOOnly
	}
	return mix, clusterIO
}

func (s *Scheduler) loadJobFeaturesAndWork(nodeID string, j db.Job, onCPUOverflow bool) (JobFeatures, float64) {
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
	feat.HasOpenCLTonemap = s.nodeHasOpenCLTonemap(nodeID)
	if onCPUOverflow && feat.HasVideoTranscode > 0 {
		feat.OnCPUOverflow = true
		if feat.HasTonemap == 0 {
			feat.WorkloadClass = ClassVideoCPU
		}
	}
	workSec := s.workModel.EstimateSoloWorkSec(nodeID, feat)
	return feat, workSec
}

func (s *Scheduler) nodeHasOpenCLTonemap(nodeID string) bool {
	if nodeID == "" || nodeID == "local" {
		return s.HasOpenCLTonemap()
	}
	s.remoteOpenCLMu.RLock()
	has := s.remoteOpenCL[nodeID]
	s.remoteOpenCLMu.RUnlock()
	return has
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
	cpuHardwareAllowed bool,
	gpuHardwareAllowed bool,
	now time.Time,
) (db.Job, db.WorkerType, JobFeatures, float64, bool) {
	var zeroJob db.Job
	var zeroFeat JobFeatures
	if len(queued) == 0 || s.burnMeter == nil || s.workModel == nil {
		return zeroJob, "", zeroFeat, 0, false
	}
	if !cpuHardwareAllowed {
		allowCPUForGPU = false
		allowGPUForCPU = false
	}
	if !gpuHardwareAllowed {
		allowGPUForCPU = false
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
		f, w := s.loadJobFeaturesAndWork(nodeID, queued[i], false)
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
	var bestExplore *jobCandidate

	for i := 0; i < limit; i++ {
		j := queued[i]
		if profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
			continue
		}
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
		usesCPUTonemap := f.HasTonemap > 0 && (!f.HasOpenCLTonemap || f.IsDV5 > 0 || slot == db.WorkerCPU)
		if !cpuHardwareAllowed && (j.WorkerType == db.WorkerCPU || slot == db.WorkerCPU || usesCPUTonemap || f.AudioEncodeCount > 0) {
			continue
		}
		if !gpuHardwareAllowed && slot == db.WorkerGPU {
			continue
		}
		w := works[i]
		if j.WorkerType == db.WorkerGPU && slot == db.WorkerCPU && f.HasVideoTranscode > 0 {
			f.OnCPUOverflow = true
			if f.HasTonemap == 0 {
				f.WorkloadClass = ClassVideoCPU
			}
			w = s.workModel.EstimateSoloWorkSec(nodeID, f)
		}
		fv := BuildFeatureVector(f, activeMix, isRemote, clusterIO)
		predGain := s.workModel.PredictGain(nodeID, fv)

		bucketShare := bucketWork[f.WorkloadClass] / totalWork
		ageBoost := math.Min(0.20, (now.Sub(j.QueuedAt).Minutes()/120.0)*0.20)
		var sizeWeight float64
		if slot != j.WorkerType {
			// Comparative advantage: overflow slots should pick the lightest jobs
			// so heavy 4K/HDR jobs are preserved for native GPU/CPU hardware.
			sizeWeight = -math.Min(0.85, (f.Megapixels/8.29)*0.35+(f.FileSizeGB/20.0)*0.25+(w/3600.0)*0.15)
		} else {
			// Native slots use LPT anchoring so heavy jobs start early and don't pile up at the end.
			sizeWeight = math.Min(0.25, (w/3600.0)*0.15)
		}
		score := predGain + 0.15*bucketShare + sizeWeight + ageBoost
		cand := &jobCandidate{
			job:     j,
			slot:    slot,
			feat:    f,
			workSec: w,
			score:   score,
		}

		if activeMix.TotalJobs > 0 && (predGain < minAdmissionGain || s.burnMeter.AtOptimalCap(nodeID, activeMix.TotalJobs)) {
			if bestExplore == nil || j.Priority > bestExplore.job.Priority || (j.Priority == bestExplore.job.Priority && score > bestExplore.score) {
				bestExplore = cand
			}
			continue
		}

		if best == nil || j.Priority > best.job.Priority || (j.Priority == best.job.Priority && score > best.score) {
			best = cand
		}
	}

	if best == nil && activeMix.TotalJobs > 0 && bestExplore != nil && s.burnMeter.ShouldExplore(nodeID, now) {
		s.burnMeter.MarkExplored(nodeID, now)
		best = bestExplore
	}

	if best == nil {
		return zeroJob, "", zeroFeat, 0, false
	}
	return best.job, best.slot, best.feat, best.workSec, true
}

// ClusterStatusReason returns a concise human-readable summary of global cluster scheduling state.
func (s *Scheduler) ClusterStatusReason(paused bool) string {
	if paused {
		return "Queue paused"
	}
	srvPending := s.remoteDeliveryPending.Load()
	srvIOWait := s.GetServerIOWait()
	if srvIOWait >= 70 || srvPending >= 4 {
		return fmt.Sprintf("Server disk busy (%.0f%% I/O wait · %d uploads waiting)", srvIOWait, srvPending)
	}
	if srvIOWait >= 55 || srvPending >= 2 {
		return fmt.Sprintf("Slowing new jobs while %d uploads finish", srvPending)
	}

	var clusterBurn float64
	var activeCount, probingUp, probingDown int
	if s.burnMeter != nil {
		s.burnMeter.mu.Lock()
		clusterBurn = s.burnMeter.clusterBurnLocked()
		activeCount = len(s.burnMeter.active)
		probingUp = len(s.burnMeter.probes)
		probingDown = len(s.burnMeter.exitProbes) + len(s.burnMeter.downExplorePending)
		s.burnMeter.mu.Unlock()
	}

	if !s.GetIntelligentQueuing() {
		if activeCount > 0 {
			return fmt.Sprintf("Manual mode · %d active jobs", activeCount)
		}
		return "Manual mode · Idle"
	}
	if probingUp > 0 {
		return fmt.Sprintf("Testing +1 worker (%.2f work/s · %d active)", clusterBurn, activeCount)
	}
	if probingDown > 0 {
		return fmt.Sprintf("Testing fewer workers (%.2f work/s · %d active)", clusterBurn, activeCount)
	}
	if activeCount > 0 {
		return fmt.Sprintf("Running at %.2f work/s · %d active jobs", clusterBurn, activeCount)
	}
	return "Idle · Waiting for jobs"
}

// NodeStatusReason returns a finite, interpretable reason for nodeID's current concurrency and job mix.
func (s *Scheduler) NodeStatusReason(nodeID string, isRemote, paused bool, schedState string, caps WorkerCounts, now time.Time) string {
	if paused {
		return "Paused"
	}
	if schedState == "scheduled_off" {
		return "Off schedule · Finishing current jobs"
	}
	active := s.countRunningJobsForNode(nodeID)
	totalActive := active.GPU + active.CPU + active.IO
	if !s.GetIntelligentQueuing() {
		if totalActive > 0 {
			return "Manual mode · Fixed worker limits"
		}
		return "Manual mode · Idle"
	}

	if s.burnMeter == nil || s.workModel == nil {
		if totalActive > 0 {
			return "Processing jobs"
		}
		return "Idle · Waiting for jobs"
	}

	s.burnMeter.mu.Lock()
	mix, clusterIO := s.burnMeter.nodeMixLocked(nodeID)
	hasProbe := false
	for _, p := range s.burnMeter.probes {
		if p.NodeID == nodeID {
			hasProbe = true
			break
		}
	}
	hasExitProbe := s.burnMeter.exitProbes[nodeID] != nil
	downPending := s.burnMeter.downExplorePending[nodeID]
	optCap := s.burnMeter.optimalCap[nodeID]
	atOptCap := optCap > 0 && mix.TotalJobs >= optCap
	until, hasCooldown := s.burnMeter.cooldownUntil[nodeID]
	inCooldown := hasCooldown && now.Before(until)
	target, hasScaleBack := s.burnMeter.scaleBackTarget[nodeID]
	scalingBack := hasScaleBack && mix.TotalJobs > target
	nvencCap, hasNVENCCap := s.burnMeter.nvencSessionCap[nodeID]
	atNVENCCap := hasNVENCCap && now.Before(s.burnMeter.nvencCapUntil[nodeID]) && active.GPU >= nvencCap
	s.burnMeter.mu.Unlock()

	if hasProbe {
		return "Testing +1 worker to check speed"
	}
	if hasExitProbe {
		return "Testing fewer workers to check speed"
	}
	if downPending {
		return "Testing fewer workers · Waiting for a job to finish"
	}
	if atNVENCCap {
		return fmt.Sprintf("GPU session limit reached · Holding at %d GPU jobs", nvencCap)
	}
	if inCooldown {
		return "Extra worker didn't improve speed · Scaling down"
	}
	if scalingBack {
		return "Scaling down as current jobs finish"
	}
	if mix.TotalJobs == 0 && totalActive == 0 {
		if isRemote && (s.GetServerIOWait() >= 55 || s.remoteDeliveryPending.Load() >= 2) {
			return "Waiting for server disk I/O to clear"
		}
		if schedState == "throttled" {
			return "Reduced limits on schedule"
		}
		return "Idle · Waiting for jobs"
	}

	// Check dominant learned contention term if adding another similar job is gated.
	hasOpenCL := s.nodeHasOpenCLTonemap(nodeID)
	probeFeat := JobFeatures{HasVideoTranscode: 1, Megapixels: 2.07}
	if mix.ActiveTonemap > 0 {
		probeFeat.HasTonemap = 1
		probeFeat.HasOpenCLTonemap = hasOpenCL && mix.ActiveCPUTonemap == 0
		probeFeat.Megapixels = 8.29
	} else if mix.ActiveVideo == 0 && mix.ActiveCPUVideo > 0 {
		probeFeat.OnCPUOverflow = true
		probeFeat.Megapixels = 8.29
	} else if mix.ActiveVideo == 0 && mix.ActiveAudio > 0 {
		probeFeat.HasVideoTranscode = 0
		probeFeat.AudioEncodeCount = 1
	} else if mix.ActiveVideo == 0 && mix.ActiveIO > 0 {
		probeFeat.HasVideoTranscode = 0
		probeFeat.IsIOOnly = 1
	}
	fv := BuildFeatureVector(probeFeat, mix, isRemote, clusterIO)
	predGain := s.workModel.PredictGain(nodeID, fv)
	if mix.TotalJobs > 0 && (predGain < minAdmissionGain || atOptCap) {
		if mix.TotalJobs == 1 && (mix.ActiveTonemap >= 1 || mix.ActiveCPUVideo >= 1) {
			return "Running 1 heavy job · Holding steady"
		}
		s.workModel.mu.RLock()
		w, ok := s.workModel.weights[nodeID]
		s.workModel.mu.RUnlock()
		if !ok {
			w = defaultGainWeights()
		}
		serverIOBusy := s.GetServerIOWait() >= 50 || s.remoteDeliveryPending.Load() >= 2
		worstIdx := -1
		worstContrib := 0.0
		for _, idx := range []int{8, 9, 10, 11} {
			if idx == 11 && !serverIOBusy {
				continue
			}
			c := w[idx] * fv[idx]
			if c < worstContrib {
				worstContrib = c
				worstIdx = idx
			}
		}
		switch worstIdx {
		case 8:
			if mix.ActiveCPUTonemap > 0 {
				return "CPU tone-mapping at limit · Holding steady"
			}
			return "GPU tone-mapping at limit · Holding steady"
		case 9:
			return "GPU encoder at limit · Holding steady"
		case 10:
			return "CPU threads at limit · Holding steady"
		case 11:
			return "Server disk/network at limit · Holding steady"
		default:
			if atOptCap {
				return fmt.Sprintf("At optimal worker count (%d) · Holding steady", optCap)
			}
			return "At optimal worker count · Holding steady"
		}
	}

	if mix.TotalJobs >= 2 && ((active.GPU > 0 && active.CPU > 0) || (mix.ActiveVideo > 0 && (mix.ActiveCPUVideo > 0 || mix.ActiveCPUTonemap > 0))) {
		return "Running GPU & CPU jobs · Room for more"
	}
	if mix.ActiveCPUVideo > 0 {
		return "Running video job on CPU · Room for more"
	}
	if mix.ActiveTonemap > 0 {
		return "Processing HDR tone-mapping · Room for more"
	}
	if mix.ActiveVideo > 0 || active.GPU > 0 {
		return "Processing GPU video · Room for more"
	}
	if mix.ActiveAudio > 0 || active.CPU > 0 {
		return "Processing CPU audio · Room for more"
	}
	return "Processing remux/copy · Room for more"
}
