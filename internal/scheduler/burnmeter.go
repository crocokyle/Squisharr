package scheduler

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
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
	probeSettleDuration  = 45 * time.Second
	refillSettleDuration = 45 * time.Second
	probeMaxWait         = 60 * time.Second
	probeFailCooldown    = 12 * time.Second
	probeExploreInterval  = 2 * time.Minute
	safetyReprobeInterval = 10 * time.Minute
	nvencCapTTL          = 15 * time.Minute
	rollingBurnWindow    = 30 * time.Second
	minAdmissionGain     = 0.05
	minGainRatio         = 1.05 // Base AIMD: require >=5% gain for 1->2, >=8% for 2->3, >=10% for 3->4+
	downKeepRatio        = 0.96 // Exit probe: scale down if N-1 retains >=96% of N's work/s
	steadyDropRatio      = 0.78 // AIMD step-down: if steady work/s at cap drops >22%, step cap down by 1
)

func requiredGainRatio(targetActive int) float64 {
	switch {
	case targetActive <= 2:
		return 1.05
	case targetActive == 3:
		return 1.08
	default:
		return 1.10
	}
}

func exploreBackoffDuration(failStreak int) time.Duration {
	if failStreak <= 0 {
		return probeExploreInterval // 2m
	}
	if failStreak >= 4 {
		return 10 * time.Minute
	}
	return probeExploreInterval + time.Duration(failStreak)*time.Minute // 3m, 4m, 5m
}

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
	JobID          string
	NodeID         string
	FeatureVec     [featureVecLen]float64
	BaselineBurn   float64
	ExpectedActive int
	DispatchedAt   time.Time
	ProbeClass     WorkloadClass
	WasAtOptCap    bool
}

type exitProbe struct {
	NodeID       string
	FeatureVec   [featureVecLen]float64
	BaselineBurn float64
	ExitedAt     time.Time
}

// BurnMeter tracks per-node aggregate work/s over a 30s rolling window and runs
// AIMD (Additive Increase, Multiplicative/Step Decrease) with exponential backoff to find
// each node's optimal concurrency cap.
type BurnMeter struct {
	mu                     sync.Mutex
	model                  *WorkModel
	active                 map[string]*activeBurnJob
	probes                 map[string]*admissionProbe
	exitProbes             map[string]*exitProbe
	cooldownUntil          map[string]time.Time
	lastExplore            map[string]time.Time
	nextExploreAt          map[string]time.Time
	exploreAfterNextFinish map[string]bool
	lastExitProbeAt        map[string]time.Time
	failStreak                map[string]int
	failStreakByClass         map[string]map[WorkloadClass]int
	nextExploreByClass        map[string]map[WorkloadClass]time.Time
	exploreAfterFinishByClass map[string]map[WorkloadClass]bool
	triedClassesAtCap         map[string]map[WorkloadClass]bool
	untriedClassesCount       map[string]int
	triedAtBurn               map[string]float64
	triedExhaustedAt          map[string]time.Time
	classCap                  map[string]map[WorkloadClass]int
	scaleBackTarget           map[string]int
	optimalCap             map[string]int
	bestSteadyBurn         map[string]float64
	steadyBurnByCap        map[string]map[int]float64
	lastDominantClass      map[string]WorkloadClass
	nodeSamples            map[string][]burnSample
	lastActiveCount        map[string]int
	concurrencyEnteredAt   map[string]time.Time
	nvencSessionCap        map[string]int
	nvencCapUntil          map[string]time.Time
	onScaleDownRequeue     func(jobID string)
	dirty                  bool
}

func NewBurnMeter(model *WorkModel) *BurnMeter {
	if model == nil {
		model = NewWorkModel()
	}
	return &BurnMeter{
		model:                  model,
		active:                 make(map[string]*activeBurnJob),
		probes:                 make(map[string]*admissionProbe),
		exitProbes:             make(map[string]*exitProbe),
		cooldownUntil:          make(map[string]time.Time),
		lastExplore:            make(map[string]time.Time),
		nextExploreAt:          make(map[string]time.Time),
		exploreAfterNextFinish: make(map[string]bool),
		lastExitProbeAt:        make(map[string]time.Time),
		failStreak:                make(map[string]int),
		failStreakByClass:         make(map[string]map[WorkloadClass]int),
		nextExploreByClass:        make(map[string]map[WorkloadClass]time.Time),
		exploreAfterFinishByClass: make(map[string]map[WorkloadClass]bool),
		triedClassesAtCap:         make(map[string]map[WorkloadClass]bool),
		untriedClassesCount:       make(map[string]int),
		triedAtBurn:               make(map[string]float64),
		triedExhaustedAt:          make(map[string]time.Time),
		classCap:                  make(map[string]map[WorkloadClass]int),
		scaleBackTarget:           make(map[string]int),
		optimalCap:             make(map[string]int),
		bestSteadyBurn:         make(map[string]float64),
		steadyBurnByCap:        make(map[string]map[int]float64),
		lastDominantClass:      make(map[string]WorkloadClass),
		nodeSamples:            make(map[string][]burnSample),
		lastActiveCount:        make(map[string]int),
		concurrencyEnteredAt:   make(map[string]time.Time),
		nvencSessionCap:        make(map[string]int),
		nvencCapUntil:          make(map[string]time.Time),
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
		bm.lastExitProbeAt[nodeID] = now
		delete(bm.exitProbes, nodeID)
	} else {
		delete(bm.exitProbes, nodeID)
		if bm.steadyBurnByCap[nodeID] == nil {
			bm.steadyBurnByCap[nodeID] = make(map[int]float64)
		}
		if baselineBurn > 0 {
			bm.steadyBurnByCap[nodeID][mix.TotalJobs] = baselineBurn
		}
		opt := bm.optimalCap[nodeID]
		atClassCap := false
		if f.WorkloadClass != "" {
			if cc := bm.classCap[nodeID][f.WorkloadClass]; cc > 0 {
				activeCls := 0
				for _, a := range bm.active {
					if a.NodeID == nodeID && a.Features.WorkloadClass == f.WorkloadClass {
						activeCls++
					}
				}
				atClassCap = activeCls >= cc
			}
		}
		if opt == 0 || mix.TotalJobs+1 > opt || atClassCap {
			fv := BuildFeatureVector(f, mix, isRemote, clusterIO)
			bm.probes[jobID] = &admissionProbe{
				JobID:          jobID,
				NodeID:         nodeID,
				FeatureVec:     fv,
				BaselineBurn:   baselineBurn,
				ExpectedActive: mix.TotalJobs + 1,
				DispatchedAt:   now,
				ProbeClass:     f.WorkloadClass,
				WasAtOptCap:    opt > 0 && mix.TotalJobs >= opt,
			}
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
	delete(bm.exitProbes, nodeID)
	if dom := bm.dominantClassLocked(nodeID); dom != "" && bm.lastDominantClass[nodeID] != "" && bm.lastDominantClass[nodeID] != dom {
		// Workload class shifted: reset exponential backoff so AIMD re-tunes for the new workload.
		bm.failStreak[nodeID] = 0
		bm.nextExploreAt[nodeID] = now
		delete(bm.bestSteadyBurn, nodeID)
	} else if bm.lastDominantClass[nodeID] == "" {
		bm.lastDominantClass[nodeID] = f.WorkloadClass
	}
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
		// Concurrency shifted mid-probe: void any in-flight admission probes on this node
		// so we never judge a probe against mixed worker counts.
		for pid, p := range bm.probes {
			if p.NodeID == st.NodeID {
				delete(bm.probes, pid)
			}
		}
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
		if completed {
			delete(bm.exploreAfterNextFinish, st.NodeID)
			delete(bm.exploreAfterFinishByClass, st.NodeID)
			delete(bm.triedClassesAtCap, st.NodeID)
			delete(bm.untriedClassesCount, st.NodeID)
			delete(bm.triedAtBurn, st.NodeID)
			delete(bm.triedExhaustedAt, st.NodeID)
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
				lastExit, hasLastExit := bm.lastExitProbeAt[st.NodeID]
				if !hasLastExit || now.Sub(lastExit) >= probeExploreInterval {
					remMix, remClusterIO := bm.nodeMixLocked(st.NodeID)
					if remMix.TotalJobs >= 1 {
						fv := BuildFeatureVector(st.Features, remMix, st.IsRemote, remClusterIO)
						bm.exitProbes[st.NodeID] = &exitProbe{
							NodeID:       st.NodeID,
							FeatureVec:   fv,
							BaselineBurn: baselineBurn,
							ExitedAt:     now,
						}
						bm.lastExitProbeAt[st.NodeID] = now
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
		for pid, p := range bm.probes {
			if p.NodeID == st.NodeID {
				delete(bm.probes, pid)
			}
		}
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

// ShouldExploreAny reports whether nodeID is past its settle/exit/scale-back gates to
// test a +1 worker probe (possibly with an alternative task class that is not in backoff).
func (bm *BurnMeter) ShouldExploreAny(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if bm.exitProbes[nodeID] != nil {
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
	if entered, ok := bm.concurrencyEnteredAt[nodeID]; ok && now.Sub(entered) < refillSettleDuration {
		return false
	}
	return true
}

// SetUntriedClassesCount records how many distinct untried WorkloadClasses remain in queued for nodeID.
func (bm *BurnMeter) SetUntriedClassesCount(nodeID string, count int) {
	bm.mu.Lock()
	bm.untriedClassesCount[nodeID] = count
	bm.mu.Unlock()
}

// IsClassTriedAtCap reports whether cls has already been tested and failed at the current cap/mix on nodeID.
func (bm *BurnMeter) IsClassTriedAtCap(nodeID string, cls WorkloadClass) bool {
	if cls == "" {
		return false
	}
	bm.mu.Lock()
	defer bm.mu.Unlock()
	return bm.triedClassesAtCap[nodeID][cls]
}

// ShouldExploreClass reports whether a specific WorkloadClass may be probed as +1 (or above its classCap) on nodeID.
func (bm *BurnMeter) ShouldExploreClass(nodeID string, cls WorkloadClass, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if bm.exitProbes[nodeID] != nil {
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
	if entered, ok := bm.concurrencyEnteredAt[nodeID]; ok && now.Sub(entered) < refillSettleDuration {
		return false
	}
	if cls != "" {
		return !bm.triedClassesAtCap[nodeID][cls]
	}
	return !bm.exploreAfterNextFinish[nodeID]
}

// ClassCap returns the learned max concurrency for cls on nodeID (0 if uncapped).
func (bm *BurnMeter) ClassCap(nodeID string, cls WorkloadClass) int {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	return bm.classCap[nodeID][cls]
}

// ActiveCountByClass returns how many active jobs on nodeID have each WorkloadClass.
func (bm *BurnMeter) ActiveCountByClass(nodeID string) map[WorkloadClass]int {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	counts := make(map[WorkloadClass]int, 4)
	for _, a := range bm.active {
		if a.NodeID == nodeID && a.Features.WorkloadClass != "" {
			counts[a.Features.WorkloadClass]++
		}
	}
	return counts
}

// ShouldExplore reports whether nodeID is past its settle/exit/scale-back gates
// and still has untried queued task types (or hasn't exhausted them yet).
func (bm *BurnMeter) ShouldExplore(nodeID string, now time.Time) bool {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if bm.exitProbes[nodeID] != nil {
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
	if entered, ok := bm.concurrencyEnteredAt[nodeID]; ok && now.Sub(entered) < refillSettleDuration {
		return false
	}
	if cnt, has := bm.untriedClassesCount[nodeID]; has && cnt == 0 {
		return false
	}
	if bm.exploreAfterNextFinish[nodeID] && len(bm.triedClassesAtCap[nodeID]) == 0 {
		return false
	}
	return true
}

// MarkExplored records that an AIMD +1 probe was just dispatched on nodeID.
func (bm *BurnMeter) MarkExplored(nodeID string, now time.Time) {
	bm.mu.Lock()
	bm.lastExplore[nodeID] = now
	bm.mu.Unlock()
}

// MarkExploredClass records that an AIMD +1 probe for cls was just dispatched on nodeID.
func (bm *BurnMeter) MarkExploredClass(nodeID string, cls WorkloadClass, now time.Time) {
	bm.mu.Lock()
	bm.lastExplore[nodeID] = now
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
	var toRequeue []string

	for jobID, p := range bm.probes {
		elapsed := now.Sub(p.DispatchedAt)
		activeOnNode := activeByNode[p.NodeID]
		if p.ExpectedActive > 0 && activeOnNode != p.ExpectedActive {
			delete(bm.probes, jobID)
			continue
		}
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
		gainRatio := requiredGainRatio(activeOnNode)
		improved := !fastAbort && delta > reqGain && (p.BaselineBurn <= 0 || afterBurn >= p.BaselineBurn*gainRatio)
		if !improved {
			bm.cooldownUntil[p.NodeID] = now.Add(probeFailCooldown)
			bm.lastExplore[p.NodeID] = now
			bm.exploreAfterNextFinish[p.NodeID] = true
			if afterBurn > 0 {
				bm.triedAtBurn[p.NodeID] = afterBurn
			}
			bm.triedExhaustedAt[p.NodeID] = now
			if p.ProbeClass != "" {
				if bm.triedClassesAtCap[p.NodeID] == nil {
					bm.triedClassesAtCap[p.NodeID] = make(map[WorkloadClass]bool)
				}
				bm.triedClassesAtCap[p.NodeID][p.ProbeClass] = true
				otherOfClass := 0
				for jid, a := range bm.active {
					if jid != jobID && a.NodeID == p.NodeID && a.Features.WorkloadClass == p.ProbeClass {
						otherOfClass++
					}
				}
				if otherOfClass >= 1 {
					if bm.classCap[p.NodeID] == nil {
						bm.classCap[p.NodeID] = make(map[WorkloadClass]int)
					}
					bm.classCap[p.NodeID][p.ProbeClass] = otherOfClass
				}
			}
			target := activeOnNode - 1
			if target < 1 {
				target = 1
			}
			bm.scaleBackTarget[p.NodeID] = target
			bm.optimalCap[p.NodeID] = target
			bm.dirty = true
			delete(bm.bestSteadyBurn, p.NodeID)
			toRequeue = append(toRequeue, jobID)
		} else {
			delete(bm.cooldownUntil, p.NodeID)
			delete(bm.scaleBackTarget, p.NodeID)
			delete(bm.exploreAfterNextFinish, p.NodeID)
			if p.ProbeClass != "" {
				delete(bm.triedClassesAtCap[p.NodeID], p.ProbeClass)
				activeOfProbeClass := 0
				for _, a := range bm.active {
					if a.NodeID == p.NodeID && a.Features.WorkloadClass == p.ProbeClass {
						activeOfProbeClass++
					}
				}
				if curCC := bm.classCap[p.NodeID][p.ProbeClass]; curCC > 0 && activeOfProbeClass > curCC {
					bm.classCap[p.NodeID][p.ProbeClass] = activeOfProbeClass
				}
			}
			if curCap := bm.optimalCap[p.NodeID]; curCap > 0 && activeOnNode > curCap {
				// If a complementary class succeeded at +1, keep the previously saturated class capped
				// so it doesn't backfill the new slot when the complementary job finishes.
				if p.WasAtOptCap && p.ProbeClass != "" {
					if dom := bm.dominantClassLocked(p.NodeID); dom != "" && dom != p.ProbeClass && bm.classCap[p.NodeID][dom] == 0 {
						domCount := 0
						for _, a := range bm.active {
							if a.NodeID == p.NodeID && a.Features.WorkloadClass == dom {
								domCount++
							}
						}
						if domCount >= 1 {
							if bm.classCap[p.NodeID] == nil {
								bm.classCap[p.NodeID] = make(map[WorkloadClass]int)
							}
							bm.classCap[p.NodeID][dom] = domCount
						}
					}
				}
				bm.optimalCap[p.NodeID] = activeOnNode
				delete(bm.triedClassesAtCap, p.NodeID)
				delete(bm.untriedClassesCount, p.NodeID)
				delete(bm.triedAtBurn, p.NodeID)
				delete(bm.triedExhaustedAt, p.NodeID)
				bm.dirty = true
			}
			bm.bestSteadyBurn[p.NodeID] = afterBurn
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
		// If N-1 workers retains >=96% (or beats) N workers' 30s rolling work/s, scale down and hold at N-1.
		keepScaledDown := afterBurn >= ep.BaselineBurn*downKeepRatio || delta <= minAdmissionGain
		if keepScaledDown {
			bm.cooldownUntil[ep.NodeID] = now.Add(probeFailCooldown)
			bm.optimalCap[ep.NodeID] = remCount
			bm.dirty = true
			bm.lastExplore[ep.NodeID] = now
			bm.exploreAfterNextFinish[ep.NodeID] = true
			if afterBurn > 0 {
				bm.triedAtBurn[ep.NodeID] = afterBurn
			}
			bm.triedExhaustedAt[ep.NodeID] = now
			if dom := bm.dominantClassLocked(ep.NodeID); dom != "" {
				if bm.triedClassesAtCap[ep.NodeID] == nil {
					bm.triedClassesAtCap[ep.NodeID] = make(map[WorkloadClass]bool)
				}
				bm.triedClassesAtCap[ep.NodeID][dom] = true
			}
			bm.bestSteadyBurn[ep.NodeID] = afterBurn
		} else {
			delete(bm.cooldownUntil, ep.NodeID)
			if curCap := bm.optimalCap[ep.NodeID]; curCap > 0 && curCap <= remCount {
				bm.optimalCap[ep.NodeID] = remCount + 1
				bm.dirty = true
			}
		}
		delete(bm.exitProbes, nodeID)
	}

	// AIMD steady-state monitoring:
	// 1. If steady work/s drops >22% from when task types were marked tried (even at optimalCap=1),
	//    or after safetyReprobeInterval (10m), reset triedClassesAtCap so the node can re-test +1.
	// 2. If optimalCap >= 2 and steady work/s drops >22% (or tapers below N-1), step optimalCap down by 1.
	for nodeID, activeN := range activeByNode {
		capVal := bm.optimalCap[nodeID]
		if capVal < 1 || activeN < capVal || bm.exitProbes[nodeID] != nil {
			continue
		}
		hasProbe := false
		for _, p := range bm.probes {
			if p.NodeID == nodeID {
				hasProbe = true
				break
			}
		}
		if hasProbe {
			continue
		}
		if entered, ok := bm.concurrencyEnteredAt[nodeID]; !ok || now.Sub(entered) < probeSettleDuration {
			continue
		}
		if len(bm.triedClassesAtCap[nodeID]) > 0 {
			if exAt := bm.triedExhaustedAt[nodeID]; !exAt.IsZero() && now.Sub(exAt) >= safetyReprobeInterval {
				delete(bm.triedClassesAtCap, nodeID)
				delete(bm.untriedClassesCount, nodeID)
				delete(bm.triedAtBurn, nodeID)
				delete(bm.triedExhaustedAt, nodeID)
				delete(bm.exploreAfterNextFinish, nodeID)
			}
		}
		steadyBurn, _, cnt := bm.rollingNodeBurnStatsLocked(nodeID, activeN, probeWarmupDuration, now)
		if cnt < 4 || steadyBurn <= 0 {
			continue
		}
		if len(bm.triedClassesAtCap[nodeID]) > 0 {
			if refBurn := bm.triedAtBurn[nodeID]; refBurn > 0 && steadyBurn < refBurn*steadyDropRatio {
				delete(bm.triedClassesAtCap, nodeID)
				delete(bm.untriedClassesCount, nodeID)
				delete(bm.triedAtBurn, nodeID)
				delete(bm.triedExhaustedAt, nodeID)
				delete(bm.exploreAfterNextFinish, nodeID)
			}
		}
		if capVal < 2 {
			continue
		}
		if bm.steadyBurnByCap[nodeID] == nil {
			bm.steadyBurnByCap[nodeID] = make(map[int]float64)
		}
		if prev := bm.steadyBurnByCap[nodeID][activeN]; prev <= 0 {
			bm.steadyBurnByCap[nodeID][activeN] = steadyBurn
		} else {
			bm.steadyBurnByCap[nodeID][activeN] = 0.7*prev + 0.3*steadyBurn
		}

		// Thermal/boost taper check: if after >=60s at activeN, steady throughput tapers down
		// below what activeN-1 achieved (+2% margin), step optimalCap back down to activeN-1.
		taperedBelowPrev := false
		if entered, ok := bm.concurrencyEnteredAt[nodeID]; ok && now.Sub(entered) >= 60*time.Second {
			if prevCapBurn := bm.steadyBurnByCap[nodeID][activeN-1]; prevCapBurn > 0 && steadyBurn < prevCapBurn*1.02 {
				taperedBelowPrev = true
			}
		}
		best := bm.bestSteadyBurn[nodeID]
		if taperedBelowPrev || (best > 0 && steadyBurn < best*steadyDropRatio) {
			newCap := capVal - 1
			bm.optimalCap[nodeID] = newCap
			bm.dirty = true
			bm.scaleBackTarget[nodeID] = newCap
			bm.bestSteadyBurn[nodeID] = 0
			bm.cooldownUntil[nodeID] = now.Add(probeFailCooldown)
			bm.lastExplore[nodeID] = now
			bm.exploreAfterNextFinish[nodeID] = true
			bm.triedAtBurn[nodeID] = steadyBurn
			bm.triedExhaustedAt[nodeID] = now
			if dom := bm.dominantClassLocked(nodeID); dom != "" {
				if bm.triedClassesAtCap[nodeID] == nil {
					bm.triedClassesAtCap[nodeID] = make(map[WorkloadClass]bool)
				}
				bm.triedClassesAtCap[nodeID][dom] = true
			}
			if earlyID := bm.newestEarlyJobLocked(nodeID); earlyID != "" {
				toRequeue = append(toRequeue, earlyID)
			}
		} else if best <= 0 || steadyBurn > best {
			bm.bestSteadyBurn[nodeID] = steadyBurn
		}
	}
	requeueFn := bm.onScaleDownRequeue
	bm.mu.Unlock()

	for _, r := range toUpdate {
		bm.model.ObserveGain(r.nodeID, r.fv, r.delta)
	}
	for _, jid := range toRequeue {
		if requeueFn != nil {
			requeueFn(jid)
		}
	}
	return clusterBurn
}

// newestEarlyJobLocked returns the most recently sampled active job on nodeID if it is still
// early (<20% complete and not uploading), so steady-state scale-down never wastes major progress.
func (bm *BurnMeter) newestEarlyJobLocked(nodeID string) string {
	var bestID string
	var bestPct float64
	var bestTime time.Time
	for jobID, st := range bm.active {
		if st.NodeID != nodeID || st.InIOStage || st.LastPercent >= 20.0 {
			continue
		}
		if bestID == "" || st.LastSampleAt.After(bestTime) || (st.LastSampleAt.Equal(bestTime) && st.LastPercent < bestPct) {
			bestID = jobID
			bestPct = st.LastPercent
			bestTime = st.LastSampleAt
		}
	}
	return bestID
}

func (bm *BurnMeter) clusterBurnLocked() float64 {
	var total float64
	for _, st := range bm.active {
		total += st.BurnEMA
	}
	return total
}

func (bm *BurnMeter) dominantClassLocked(nodeID string) WorkloadClass {
	counts := make(map[WorkloadClass]int, 4)
	var bestClass WorkloadClass
	bestCount := 0
	for _, st := range bm.active {
		if st.NodeID != nodeID {
			continue
		}
		counts[st.Features.WorkloadClass]++
		if counts[st.Features.WorkloadClass] > bestCount {
			bestCount = counts[st.Features.WorkloadClass]
			bestClass = st.Features.WorkloadClass
		}
	}
	return bestClass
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
	job      db.Job
	slot     db.WorkerType
	feat     JobFeatures
	workSec  float64
	score    float64
	isProbe  bool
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
	atOptCap := s.burnMeter.AtOptimalCap(nodeID, activeMix.TotalJobs)
	activeByClass := s.burnMeter.ActiveCountByClass(nodeID)

	srvPending := s.remoteDeliveryPending.Load()
	srvIOWait := s.GetServerIOWait()
	serverIOBusy := srvPending >= 1 || srvIOWait >= 40 || clusterIO >= 3

	var best *jobCandidate
	var slotBuf [2]db.WorkerType
	untriedClasses := make(map[WorkloadClass]bool, 5)

	for i := 0; i < limit; i++ {
		j := queued[i]
		if profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
			continue
		}
		slots := slotBuf[:0]
		switch j.WorkerType {
		case db.WorkerGPU:
			if slotAvailable(db.WorkerGPU) {
				slots = append(slots, db.WorkerGPU)
			}
			if allowCPUForGPU && slotAvailable(db.WorkerCPU) {
				slots = append(slots, db.WorkerCPU)
			}
		case db.WorkerCPU:
			if slotAvailable(db.WorkerCPU) {
				slots = append(slots, db.WorkerCPU)
			}
			if allowGPUForCPU && slotAvailable(db.WorkerGPU) {
				slots = append(slots, db.WorkerGPU)
			}
		case db.WorkerIO:
			if slotAvailable(db.WorkerIO) {
				slots = append(slots, db.WorkerIO)
			}
		}
		if len(slots) == 0 {
			continue
		}

		for _, slot := range slots {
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

			cc := s.burnMeter.ClassCap(nodeID, f.WorkloadClass)
			atClassCap := cc > 0 && activeByClass[f.WorkloadClass] >= cc
			isProbe := atOptCap || atClassCap
			if f.WorkloadClass != "" && !s.burnMeter.IsClassTriedAtCap(nodeID, f.WorkloadClass) {
				untriedClasses[f.WorkloadClass] = true
			}
			if isProbe && !s.burnMeter.ShouldExploreClass(nodeID, f.WorkloadClass, now) {
				continue
			}

			// Pure heuristic scoring: complementary hardware mix + server I/O staggering + queue age.
			mixScore := 0.5
			if f.HasTonemap > 0 && activeMix.ActiveTonemap > 0 {
				mixScore -= 0.35 * math.Min(2.0, activeMix.ActiveTonemap)
			}
			if f.HasVideoTranscode > 0 && !f.OnCPUOverflow && activeMix.ActiveVideo > 0 {
				mixScore -= 0.15 * math.Min(3.0, activeMix.ActiveVideo)
			}
			if (f.AudioEncodeCount > 0 || f.IsIOOnly > 0) && activeMix.ActiveVideo > 0 {
				// Complementary light CPU/IO job alongside active GPU video
				mixScore += 0.25
			}
			ioStaggerPenalty := 0.0
			if serverIOBusy && f.FileSizeGB > 6.0 {
				ioStaggerPenalty = math.Min(0.45, ((f.FileSizeGB-6.0)/20.0)*0.30+float64(srvPending)*0.08)
			}

			bucketShare := bucketWork[f.WorkloadClass] / totalWork
			ageBoost := math.Min(0.20, (now.Sub(j.QueuedAt).Minutes()/120.0)*0.20)
			var sizeWeight float64
			overflowPenalty := 0.0
			if slot != j.WorkerType {
				// Comparative advantage: overflow slots should pick the lightest jobs
				// so heavy 4K/HDR jobs are preserved for native GPU/CPU hardware.
				sizeWeight = -math.Min(0.85, (f.Megapixels/8.29)*0.35+(f.FileSizeGB/20.0)*0.25+(w/3600.0)*0.15)
				overflowPenalty = 0.30
			} else {
				// Native slots use LPT anchoring so heavy jobs start early and don't pile up at the end.
				sizeWeight = math.Min(0.25, (w/3600.0)*0.15)
			}
			score := mixScore + 0.15*bucketShare + sizeWeight + ageBoost - ioStaggerPenalty - overflowPenalty
			if isProbe {
				fv := BuildFeatureVector(f, activeMix, isRemote, clusterIO)
				predGain := s.workModel.PredictGain(nodeID, fv)
				score += 0.45 * math.Max(-0.5, math.Min(0.8, predGain))
			}
			cand := &jobCandidate{
				job:     j,
				slot:    slot,
				feat:    f,
				workSec: w,
				score:   score,
				isProbe: isProbe,
			}

			if best == nil || j.Priority > best.job.Priority || (j.Priority == best.job.Priority && score > best.score) {
				best = cand
			}
		}
	}

	if atOptCap {
		s.burnMeter.SetUntriedClassesCount(nodeID, len(untriedClasses))
	}
	if best == nil {
		return zeroJob, "", zeroFeat, 0, false
	}
	if best.isProbe {
		s.burnMeter.MarkExploredClass(nodeID, best.feat.WorkloadClass, now)
	}
	return best.job, best.slot, best.feat, best.workSec, true
}

// ClusterStatusReason returns a concise human-readable summary of global cluster scheduling state.
func (s *Scheduler) ClusterStatusReason(paused bool) string {
	if paused {
		return "Paused by user · No new jobs will start until resumed"
	}
	srvPending := s.remoteDeliveryPending.Load()
	srvIOWait := s.GetServerIOWait()
	if srvIOWait >= 70 || srvPending >= 4 {
		return fmt.Sprintf("Pausing new jobs now · Server disk busy (%.0f%% I/O · %d uploads) · Resumes when clear", srvIOWait, srvPending)
	}
	if srvIOWait >= 55 || srvPending >= 2 {
		return fmt.Sprintf("Slowing new jobs now · %d uploads finishing · Resumes shortly", srvPending)
	}

	var clusterBurn float64
	var activeCount, probingUp, probingExit int
	if s.burnMeter != nil {
		s.burnMeter.mu.Lock()
		clusterBurn = s.burnMeter.clusterBurnLocked()
		activeCount = len(s.burnMeter.active)
		probingUp = len(s.burnMeter.probes)
		probingExit = len(s.burnMeter.exitProbes)
		s.burnMeter.mu.Unlock()
	}

	if !s.GetIntelligentQueuing() {
		if activeCount > 0 {
			return fmt.Sprintf("Manual mode · Running %d active jobs at fixed limits", activeCount)
		}
		return "Manual mode · Idle until jobs are queued"
	}
	if probingUp > 0 {
		return fmt.Sprintf("Testing +1 worker now · Measuring 30s speed (%.2f work/s · %d active)", clusterBurn, activeCount)
	}
	if probingExit > 0 {
		return fmt.Sprintf("Checking speed now · Measuring fewer workers (%.2f work/s · %d active)", clusterBurn, activeCount)
	}
	if activeCount > 0 {
		return fmt.Sprintf("Running steadily now at %.2f work/s · %d active jobs", clusterBurn, activeCount)
	}
	return "Idle · Waiting for queued jobs"
}

// NodeStatusReason returns a finite, interpretable reason for nodeID's current concurrency and job mix.
func (s *Scheduler) NodeStatusReason(nodeID string, isRemote, paused bool, schedState string, caps WorkerCounts, now time.Time) string {
	if paused {
		return "Paused by user · Resumes when unpaused"
	}
	if schedState == "scheduled_off" {
		return "Off schedule now · Finishing current jobs only"
	}
	active := s.countRunningJobsForNode(nodeID)
	totalActive := active.GPU + active.CPU + active.IO
	if !s.GetIntelligentQueuing() {
		if totalActive > 0 {
			return "Manual mode · Running fixed worker limits now"
		}
		return "Manual mode · Idle until jobs are queued"
	}

	if s.burnMeter == nil || s.workModel == nil {
		if totalActive > 0 {
			return "Running jobs now"
		}
		return "Idle · Waiting for queued jobs"
	}

	s.burnMeter.mu.Lock()
	mix, _ := s.burnMeter.nodeMixLocked(nodeID)
	var activeProbe *admissionProbe
	for _, p := range s.burnMeter.probes {
		if p.NodeID == nodeID {
			activeProbe = p
			break
		}
	}
	exitProbe := s.burnMeter.exitProbes[nodeID]
	optCap := s.burnMeter.optimalCap[nodeID]
	atOptCap := optCap > 0 && mix.TotalJobs >= optCap
	untriedCount, hasUntriedCount := s.burnMeter.untriedClassesCount[nodeID]
	exhaustedAt := s.burnMeter.triedExhaustedAt[nodeID]
	waitForFinish := s.burnMeter.exploreAfterNextFinish[nodeID]
	enteredAt := s.burnMeter.concurrencyEnteredAt[nodeID]
	until, hasCooldown := s.burnMeter.cooldownUntil[nodeID]
	inCooldown := hasCooldown && now.Before(until)
	target, hasScaleBack := s.burnMeter.scaleBackTarget[nodeID]
	scalingBack := hasScaleBack && mix.TotalJobs > target
	nvencCap, hasNVENCCap := s.burnMeter.nvencSessionCap[nodeID]
	atNVENCCap := hasNVENCCap && now.Before(s.burnMeter.nvencCapUntil[nodeID]) && active.GPU >= nvencCap
	s.burnMeter.mu.Unlock()

	if activeProbe != nil {
		remSec := max(1, int(math.Ceil((probeSettleDuration - now.Sub(activeProbe.DispatchedAt)).Seconds())))
		return fmt.Sprintf("Testing +1 worker now · Checking if speed improves (~%ds left)", remSec)
	}
	if exitProbe != nil {
		remSec := max(1, int(math.Ceil((probeSettleDuration - now.Sub(exitProbe.ExitedAt)).Seconds())))
		return fmt.Sprintf("Checking speed at fewer workers now (~%ds left)", remSec)
	}
	if atNVENCCap {
		return fmt.Sprintf("Holding at %d GPU jobs now · Driver session limit reached", nvencCap)
	}
	if inCooldown {
		remSec := max(1, int(math.Ceil(until.Sub(now).Seconds())))
		return fmt.Sprintf("Scaling down now · +1 worker didn't improve speed (~%ds cooldown)", remSec)
	}
	if scalingBack {
		return fmt.Sprintf("Scaling down to %d workers as current jobs finish", target)
	}
	if mix.TotalJobs == 0 && totalActive == 0 {
		if isRemote && (s.GetServerIOWait() >= 55 || s.remoteDeliveryPending.Load() >= 2) {
			return "Holding new jobs now · Waiting for server disk I/O to clear"
		}
		if schedState == "throttled" {
			return "Idle · Reduced limits on schedule"
		}
		return "Idle · Waiting for queued jobs"
	}

	if atOptCap {
		if hasUntriedCount && untriedCount == 0 {
			if !exhaustedAt.IsZero() {
				remMin := max(1, int(math.Ceil(exhaustedAt.Add(safetyReprobeInterval).Sub(now).Minutes())))
				return fmt.Sprintf("Holding at %d workers (best speed) · All task types tested (re-checks in ~%dm or on finish)", optCap, remMin)
			}
			return fmt.Sprintf("Holding at %d workers (best speed) · All queued task types tested (re-checks on finish)", optCap)
		}
		if !enteredAt.IsZero() && now.Sub(enteredAt) < refillSettleDuration {
			remSec := max(1, int(math.Ceil(enteredAt.Add(refillSettleDuration).Sub(now).Seconds())))
			return fmt.Sprintf("Holding at %d workers (best speed) · Re-checks +1 in ~%ds", optCap, remSec)
		}
		if hasUntriedCount && untriedCount > 0 {
			return fmt.Sprintf("Holding at %d workers (best speed) · Ready to test +1 (%d task types left)", optCap, untriedCount)
		}
		if waitForFinish {
			return fmt.Sprintf("Holding at %d workers (best speed) · Re-checks +1 after a job finishes", optCap)
		}
		return fmt.Sprintf("Holding at %d workers (best speed) · Re-checking +1 soon", optCap)
	}

	maxTotal := caps.GPU + caps.CPU + caps.IO
	if maxTotal > 0 && totalActive >= maxTotal {
		return fmt.Sprintf("Holding at max limit (%d workers) · Configured cap reached", maxTotal)
	}
	if caps.GPU > 0 && active.GPU >= caps.GPU && active.CPU == 0 && caps.CPU == 0 {
		return fmt.Sprintf("Holding at max GPU limit (%d) · Configured cap reached", caps.GPU)
	}
	if isRemote && (s.GetServerIOWait() >= 55 || s.remoteDeliveryPending.Load() >= 2) {
		return "Holding new jobs now · Waiting for server disk I/O to clear"
	}
	n := max(1, mix.TotalJobs)
	if n == 1 {
		return "Running 1 job now · Ready to add +1 when queued"
	}
	return fmt.Sprintf("Running %d jobs now · Ready to add +1 when queued", n)
}

func (s *Scheduler) setNodeHeadroom(nodeID string, hr NodeHeadroom) {
	if s == nil || nodeID == "" {
		return
	}
	s.telemetryMu.Lock()
	if s.lastNodeHW == nil {
		s.lastNodeHW = make(map[string]NodeHeadroom)
	}
	s.lastNodeHW[nodeID] = hr
	s.telemetryMu.Unlock()
}

const burnMeterSettingKey = "burn_meter_v1"

type persistedBurnMeterState struct {
	OptimalCap      map[string]int             `json:"optimal_cap,omitempty"`
	FailStreak      map[string]int             `json:"fail_streak,omitempty"`
	SteadyBurnByCap map[string]map[int]float64 `json:"steady_burn_by_cap,omitempty"`
}

func (bm *BurnMeter) MarshalState() (string, error) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	snap := persistedBurnMeterState{
		OptimalCap:      make(map[string]int, len(bm.optimalCap)),
		FailStreak:      make(map[string]int, len(bm.failStreak)),
		SteadyBurnByCap: make(map[string]map[int]float64, len(bm.steadyBurnByCap)),
	}
	for k, v := range bm.optimalCap {
		if v > 0 {
			snap.OptimalCap[k] = v
		}
	}
	for k, v := range bm.failStreak {
		if v > 0 {
			snap.FailStreak[k] = v
		}
	}
	for nid, byCap := range bm.steadyBurnByCap {
		cp := make(map[int]float64, len(byCap))
		for c, b := range byCap {
			if b > 0 {
				cp[c] = b
			}
		}
		if len(cp) > 0 {
			snap.SteadyBurnByCap[nid] = cp
		}
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (bm *BurnMeter) UnmarshalState(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var snap persistedBurnMeterState
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return err
	}
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if snap.OptimalCap != nil {
		bm.optimalCap = snap.OptimalCap
	}
	if snap.FailStreak != nil {
		bm.failStreak = snap.FailStreak
	}
	if snap.SteadyBurnByCap != nil {
		bm.steadyBurnByCap = snap.SteadyBurnByCap
	}
	bm.dirty = false
	return nil
}

func (bm *BurnMeter) ResetCaps() {
	bm.mu.Lock()
	bm.optimalCap = make(map[string]int)
	bm.failStreak = make(map[string]int)
	bm.steadyBurnByCap = make(map[string]map[int]float64)
	bm.nextExploreAt = make(map[string]time.Time)
	bm.triedClassesAtCap = make(map[string]map[WorkloadClass]bool)
	bm.untriedClassesCount = make(map[string]int)
	bm.triedAtBurn = make(map[string]float64)
	bm.triedExhaustedAt = make(map[string]time.Time)
	bm.classCap = make(map[string]map[WorkloadClass]int)
	bm.exploreAfterNextFinish = make(map[string]bool)
	bm.bestSteadyBurn = make(map[string]float64)
	bm.dirty = false
	bm.mu.Unlock()
}

func (s *Scheduler) recordTelemetrySnapshots(now time.Time) {
	if s == nil || s.store == nil || s.burnMeter == nil {
		return
	}
	s.telemetryMu.Lock()
	if !s.lastTelemetrySave.IsZero() && now.Sub(s.lastTelemetrySave) < 30*time.Second {
		s.telemetryMu.Unlock()
		return
	}
	s.lastTelemetrySave = now
	hwCopy := make(map[string]NodeHeadroom, len(s.lastNodeHW))
	for k, v := range s.lastNodeHW {
		hwCopy[k] = v
	}
	s.telemetryMu.Unlock()

	type nodeCounts struct {
		gpu, cpu, io int
		workS        float64
	}
	byNode := make(map[string]*nodeCounts)
	s.burnMeter.mu.Lock()
	for _, st := range s.burnMeter.active {
		nid := st.NodeID
		if nid == "" {
			nid = "local"
		}
		nc := byNode[nid]
		if nc == nil {
			nc = &nodeCounts{}
			byNode[nid] = nc
		}
		nc.workS += st.BurnEMA
		if st.Features.IsIOOnly > 0 {
			nc.io++
		} else if st.Features.OnCPUOverflow || (st.Features.HasVideoTranscode == 0 && st.Features.AudioEncodeCount > 0) {
			nc.cpu++
		} else {
			nc.gpu++
		}
	}
	s.burnMeter.mu.Unlock()

	delivPending := int(s.remoteDeliveryPending.Load())
	for nid, nc := range byNode {
		hr := hwCopy[nid]
		_ = s.store.InsertSchedulerTelemetry(db.SchedulerTelemetryRow{
			TS:              now,
			NodeID:          nid,
			ActiveGPU:       nc.gpu,
			ActiveCPU:       nc.cpu,
			ActiveIO:        nc.io,
			AggWorkS:        nc.workS,
			CPUPct:          hr.CPUPercent,
			GPUPct:          hr.GPUPercent,
			EncPct:          hr.EncoderPercent,
			IOWaitPct:       hr.IOWaitPercent,
			DeliveryPending: delivPending,
		})
	}
}
