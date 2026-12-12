package scheduler

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

const featureVecLen = 12

// WorkloadClass groups jobs by their dominant bottleneck for proportional queue drain.
type WorkloadClass string

const (
	ClassTonemap  WorkloadClass = "tonemap"
	ClassVideoGPU WorkloadClass = "video_gpu"
	ClassVideoCPU WorkloadClass = "video_cpu"
	ClassAudioCPU WorkloadClass = "audio_cpu"
	ClassIOOnly   WorkloadClass = "io_only"
)

// JobFeatures holds engineered input features (X) extracted from media metadata and compiled tasks.
type JobFeatures struct {
	Megapixels        float64
	BitrateMbps       float64
	FileSizeGB        float64
	DurationSec       float64
	Is10Bit           float64
	IsHDR             float64
	IsDV5             float64
	HasVideoTranscode float64
	HasTonemap        float64
	HasDownscale      float64
	AudioEncodeCount  float64
	IsIOOnly          float64
	OnCPUOverflow     bool
	HasOpenCLTonemap  bool
	WorkloadClass     WorkloadClass
}

// UsesCPUTonemap reports whether HDR->SDR tone-mapping for this job runs on CPU (zscale+tonemap)
// rather than GPU OpenCL (tonemap_opencl).
func (f JobFeatures) UsesCPUTonemap() bool {
	return f.HasTonemap > 0 && (!f.HasOpenCLTonemap || f.IsDV5 > 0 || f.OnCPUOverflow)
}

// ActiveMix summarizes the currently running workload on a single node.
type ActiveMix struct {
	TotalJobs        int
	ActiveVideo      float64
	ActiveCPUVideo   float64
	ActiveTonemap    float64
	ActiveCPUTonemap float64
	ActiveAudio      float64
	ActiveIO         float64
}

// ExtractJobFeatures builds engineered input features from a job's media metadata and task diff.
func ExtractJobFeatures(mf *db.MediaFile, probe *scanner.ProbeResult, taskDiffJSON string) JobFeatures {
	var f JobFeatures
	if mf != nil {
		f.FileSizeGB = float64(mf.SizeBytes) / (1024 * 1024 * 1024)
	}
	if probe != nil {
		f.DurationSec = probe.VideoDurationSeconds()
		if vs := probe.VideoStreams(); len(vs) > 0 {
			v := vs[0]
			if v.Width > 0 && v.Height > 0 {
				f.Megapixels = float64(v.Width*v.Height) / 1_000_000.0
			}
			if strings.Contains(strings.ToLower(v.PixFmt), "10") {
				f.Is10Bit = 1
			}
			if v.IsHDR() {
				f.IsHDR = 1
			}
			if v.DolbyVisionProfile() == 5 {
				f.IsDV5 = 1
			}
		}
	}
	if f.Megapixels <= 0 {
		f.Megapixels = 2.07 // default 1080p if unprobed
	}
	if f.DurationSec > 0 && mf != nil && mf.SizeBytes > 0 {
		f.BitrateMbps = (float64(mf.SizeBytes) * 8.0 / f.DurationSec) / 1_000_000.0
	}

	if strings.TrimSpace(taskDiffJSON) != "" {
		var tasks []profile.Task
		if err := json.Unmarshal([]byte(taskDiffJSON), &tasks); err == nil {
			for _, t := range tasks {
				switch t.Type {
				case profile.TaskVideoTranscode:
					f.HasVideoTranscode = 1
					if t.TonemapSDR {
						f.HasTonemap = 1
					}
					if t.TargetHeight > 0 {
						f.HasDownscale = 1
					}
				case profile.TaskAudioFilter:
					f.AudioEncodeCount++
				}
			}
		}
	}

	if f.HasVideoTranscode == 0 && f.AudioEncodeCount == 0 {
		f.IsIOOnly = 1
	}
	switch {
	case f.HasTonemap > 0:
		f.WorkloadClass = ClassTonemap
	case f.HasVideoTranscode > 0:
		f.WorkloadClass = ClassVideoGPU
	case f.AudioEncodeCount > 0:
		f.WorkloadClass = ClassAudioCPU
	default:
		f.WorkloadClass = ClassIOOnly
	}
	return f
}

// BuildFeatureVector combines job features, node active mix, and cluster I/O pressure into normalized inputs X.
func BuildFeatureVector(f JobFeatures, mix ActiveMix, isRemote bool, clusterActiveIO float64) [featureVecLen]float64 {
	remote := 0.0
	if isRemote {
		remote = 1.0
	}
	usesCPULoad := 0.0
	if f.AudioEncodeCount > 0 || f.OnCPUOverflow || f.UsesCPUTonemap() {
		usesCPULoad = 1.0
	}
	usesGPUVideo := f.HasVideoTranscode
	if f.OnCPUOverflow {
		usesGPUVideo = 0
	}
	return [featureVecLen]float64{
		1.0,                                                   // 0: bias
		usesGPUVideo,                                          // 1: video transcode on GPU
		f.HasTonemap,                                          // 2: HDR tonemap workload
		math.Min(2.0, f.Megapixels/8.29),                      // 3: resolution normalized to 4K
		math.Min(2.0, f.AudioEncodeCount/4.0),                 // 4: audio encode tracks
		f.IsIOOnly,                                            // 5: I/O-only remux
		math.Min(2.5, f.FileSizeGB/20.0),                      // 6: file size pressure
		remote,                                                // 7: remote HTTP streaming
		f.HasTonemap * mix.ActiveTonemap,                      // 8: tonemap stacking contention
		usesGPUVideo * mix.ActiveVideo,                        // 9: GPU/NVENC contention
		usesCPULoad * (mix.ActiveAudio + mix.ActiveCPUTonemap + mix.ActiveCPUVideo), // 10: CPU audio/software-video/CPU-tonemap contention
		(remote + f.IsIOOnly) * math.Min(4.0, clusterActiveIO),                      // 11: server disk/NIC I/O contention
	}
}

func defaultGainWeights() [featureVecLen]float64 {
	return [featureVecLen]float64{
		0.75,  // 0: baseline gain for adding a compatible job
		0.10,  // 1: video GPU job
		-0.05, // 2: tonemap slightly heavier
		-0.04, // 3: 4K resolution load
		0.02,  // 4: audio tracks
		0.05,  // 5: io only
		-0.03, // 6: large file I/O
		-0.06, // 7: remote streaming overhead
		-0.35, // 8: stacking multiple CPU tonemaps saturates fast
		-0.18, // 9: stacking multiple GPU video jobs
		-0.12, // 10: stacking CPU audio + tonemaps
		-0.15, // 11: cluster server I/O saturation
	}
}

const workModelSettingKey = "work_model_v1"

type persistedWorkModel struct {
	Weights   map[string][featureVecLen]float64     `json:"weights,omitempty"`
	SoloScale map[string]map[WorkloadClass]float64 `json:"solo_scale,omitempty"`
}

// WorkModel learns solo job durations (W_j) and empirical cluster burn-rate gains (delta B_cluster) per node.
type WorkModel struct {
	mu        sync.RWMutex
	weights   map[string][featureVecLen]float64
	soloScale map[string]map[WorkloadClass]float64
	dirty     bool
	lastSaved time.Time
}

func NewWorkModel() *WorkModel {
	return &WorkModel{
		weights:   make(map[string][featureVecLen]float64),
		soloScale: make(map[string]map[WorkloadClass]float64),
	}
}

func (m *WorkModel) Reset() {
	m.mu.Lock()
	m.weights = make(map[string][featureVecLen]float64)
	m.soloScale = make(map[string]map[WorkloadClass]float64)
	m.dirty = false
	m.lastSaved = time.Time{}
	m.mu.Unlock()
}

func (m *WorkModel) MarshalState() (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snap := persistedWorkModel{
		Weights:   make(map[string][featureVecLen]float64, len(m.weights)),
		SoloScale: make(map[string]map[WorkloadClass]float64, len(m.soloScale)),
	}
	for k, v := range m.weights {
		snap.Weights[k] = v
	}
	for nid, byClass := range m.soloScale {
		cp := make(map[WorkloadClass]float64, len(byClass))
		for c, s := range byClass {
			cp[c] = s
		}
		snap.SoloScale[nid] = cp
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (m *WorkModel) UnmarshalState(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var snap persistedWorkModel
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if snap.Weights != nil {
		m.weights = snap.Weights
	}
	if snap.SoloScale != nil {
		m.soloScale = snap.SoloScale
	}
	m.dirty = false
	return nil
}

// EstimateSoloWorkSec predicts end-to-end solo wall-clock seconds (W_j) for a job on a baseline worker.
func (m *WorkModel) EstimateSoloWorkSec(nodeID string, f JobFeatures) float64 {
	dur := f.DurationSec
	if dur <= 0 {
		dur = 1200 // 20m fallback for unprobed files
	}
	var prior float64
	switch f.WorkloadClass {
	case ClassTonemap:
		if f.HasOpenCLTonemap && f.IsDV5 == 0 && !f.OnCPUOverflow {
			// OpenCL GPU tonemap: 4K ~0.32x realtime; 1080p ~0.18x realtime
			scaleFactor := math.Max(0.18, f.Megapixels/26.0)
			prior = dur*scaleFactor + f.AudioEncodeCount*dur*0.03 + f.FileSizeGB*0.7
		} else {
			// CPU zscale+tonemap: 4K is ~1.2x realtime; 1080p is ~0.4x realtime
			scaleFactor := math.Max(0.35, f.Megapixels/6.5)
			prior = dur*scaleFactor + f.AudioEncodeCount*dur*0.04 + f.FileSizeGB*0.8
		}
	case ClassVideoCPU:
		// Software CPU video encode (overflowed GPU job) is significantly slower than NVENC
		scaleFactor := math.Max(0.75, f.Megapixels/2.2)
		prior = dur*scaleFactor + f.AudioEncodeCount*dur*0.04 + f.FileSizeGB*0.8
	case ClassVideoGPU:
		// 4K NVENC ~0.35x realtime; 1080p ~0.15x realtime
		scaleFactor := math.Max(0.12, f.Megapixels/22.0)
		prior = dur*scaleFactor + f.AudioEncodeCount*dur*0.03 + f.FileSizeGB*0.7
	case ClassAudioCPU:
		prior = f.AudioEncodeCount*dur*0.05 + f.FileSizeGB*0.8 + 4.0
	default:
		prior = f.FileSizeGB*1.2 + 3.0
	}
	if prior < 2.0 {
		prior = 2.0
	}

	m.mu.RLock()
	scale := 1.0
	if byClass, ok := m.soloScale[nodeID]; ok {
		if s, ok2 := byClass[f.WorkloadClass]; ok2 && s > 0 {
			scale = s
		}
	}
	m.mu.RUnlock()
	return prior * scale
}

// ObserveCompletion calibrates the solo work estimator using actual completed duration.
func (m *WorkModel) ObserveCompletion(nodeID string, f JobFeatures, actualSec float64) {
	if actualSec <= 1.0 {
		return
	}
	est := m.EstimateSoloWorkSec(nodeID, f)
	if est <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	byClass := m.soloScale[nodeID]
	if byClass == nil {
		byClass = make(map[WorkloadClass]float64)
		m.soloScale[nodeID] = byClass
	}
	cur := byClass[f.WorkloadClass]
	if cur <= 0 {
		cur = 1.0
	}
	ratio := (actualSec / est) * cur
	if ratio < 0.2 {
		ratio = 0.2
	} else if ratio > 5.0 {
		ratio = 5.0
	}
	byClass[f.WorkloadClass] = 0.85*cur + 0.15*ratio
	m.dirty = true
}

// PredictGain predicts marginal cluster work burn-rate gain (delta B_cluster) from adding job f onto nodeID.
func (m *WorkModel) PredictGain(nodeID string, x [featureVecLen]float64) float64 {
	m.mu.RLock()
	w, ok := m.weights[nodeID]
	m.mu.RUnlock()
	if !ok {
		w = defaultGainWeights()
	}
	var sum float64
	for i := 0; i < featureVecLen; i++ {
		sum += w[i] * x[i]
	}
	return sum
}

// ObserveGain updates the node's online linear predictor with the empirically observed delta B_cluster.
func (m *WorkModel) ObserveGain(nodeID string, x [featureVecLen]float64, observedDelta float64) {
	if math.IsNaN(observedDelta) || math.IsInf(observedDelta, 0) {
		return
	}
	if observedDelta < -1.5 {
		observedDelta = -1.5
	} else if observedDelta > 2.0 {
		observedDelta = 2.0
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.weights[nodeID]
	if !ok {
		w = defaultGainWeights()
	}
	prior := defaultGainWeights()

	var pred float64
	var normSq float64
	for i := 0; i < featureVecLen; i++ {
		pred += w[i] * x[i]
		normSq += x[i] * x[i]
	}
	err := observedDelta - pred
	if normSq < 1.0 {
		normSq = 1.0
	}
	const lr = 0.12
	const l2 = 0.005
	for i := 0; i < featureVecLen; i++ {
		w[i] += lr*(err*x[i])/normSq - l2*(w[i]-prior[i])
	}
	m.weights[nodeID] = w
	m.dirty = true
}
