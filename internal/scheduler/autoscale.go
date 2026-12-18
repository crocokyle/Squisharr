package scheduler

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
)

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
	Target     WorkerCounts             `json:"target"`
	BurnEMA    [3]map[int]float64       `json:"burn_ema"`
	LearnedCap [3]int                   `json:"learned_cap"`
	LearnedAt  [3]time.Time             `json:"learned_at"`
	PairArms   map[string]*PairArmStats `json:"pair_arms,omitempty"`
	UpdatedAt  time.Time                `json:"updated_at"`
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
// NVENC capability, and global Intelligent Hardware Queuing state.
func (s *Scheduler) GetEffectiveNodeWorkers(nodeID string, cap WorkerCounts, _ bool, hasNVENC bool) WorkerCounts {
	if !hasNVENC {
		cap.GPU = 0
	}
	if !s.GetIntelligentQueuing() {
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
			if hr.IOWaitPercent >= 25 && activeVal >= 2 {
				safeCap := activeVal - 1
				if st.learnedCap[idx] == 0 || safeCap < st.learnedCap[idx] {
					st.learnedCap[idx] = safeCap
					st.learnedAt[idx] = now
				}
			}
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

// ResetAutoScaleState clears all learned auto-scaler and WorkModel weights in memory and SQLite.
func (s *Scheduler) ResetAutoScaleState() error {
	s.autoScaleMu.Lock()
	s.autoScale = make(map[string]*nodeAutoScaleState)
	s.lastAutoScaleSave = time.Time{}
	s.autoScaleMu.Unlock()
	if s.workModel != nil {
		s.workModel.Reset()
	}
	if s.burnMeter != nil {
		s.burnMeter.ResetCaps()
	}
	if s.store != nil {
		_ = s.store.SetAppSetting(workModelSettingKey, "{}")
		_ = s.store.SetAppSetting(burnMeterSettingKey, "{}")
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
