package metrics

// ClassifyBottleneck determines the active bottleneck ("gpu", "cpu", or "io") during Transcoding.
// Returns "" for non-transcoding stages.
func ClassifyBottleneck(stage string, procCPUPct float64, inIOWait bool, gpu GPUUtil) string {
	if stage != "Transcoding" {
		return ""
	}
	if gpu.Encoder >= 75 || gpu.GPU >= 80 {
		return "gpu"
	}
	if procCPUPct >= 70 && !inIOWait {
		return "cpu"
	}
	return "io"
}

// BottleneckTracker smooths per-job CPU/GPU/Encoder samples with an EMA (~10s window)
// and applies hysteresis (3 consecutive samples) so bursty NAS/Wi-Fi reads don't flicker.
type BottleneckTracker struct {
	alpha        float64
	requiredHits int
	hasSamples   bool
	emaCPU       float64
	emaEnc       float64
	emaGPU       float64
	current      string
	pending      string
	pendingCount int
}

// NewBottleneckTracker creates a BottleneckTracker with ~10s EMA smoothing and 3-sample hysteresis.
func NewBottleneckTracker() *BottleneckTracker {
	return &BottleneckTracker{
		alpha:        0.25,
		requiredHits: 3,
	}
}

// Update records a new sample and returns the smoothed, hysteresis-stabilized bottleneck.
func (b *BottleneckTracker) Update(stage string, procCPUPct float64, inIOWait bool, gpu GPUUtil) string {
	if stage != "Transcoding" {
		b.hasSamples = false
		b.current = ""
		b.pending = ""
		b.pendingCount = 0
		return ""
	}

	if !b.hasSamples {
		b.emaCPU = procCPUPct
		b.emaEnc = gpu.Encoder
		b.emaGPU = gpu.GPU
		b.hasSamples = true
	} else {
		b.emaCPU = b.alpha*procCPUPct + (1-b.alpha)*b.emaCPU
		b.emaEnc = b.alpha*gpu.Encoder + (1-b.alpha)*b.emaEnc
		b.emaGPU = b.alpha*gpu.GPU + (1-b.alpha)*b.emaGPU
	}

	candidate := ClassifyBottleneck(stage, b.emaCPU, inIOWait, GPUUtil{
		GPU:     b.emaGPU,
		Encoder: b.emaEnc,
		Decoder: gpu.Decoder,
	})

	if b.current == "" {
		b.current = candidate
		return b.current
	}
	if candidate == b.current {
		b.pending = ""
		b.pendingCount = 0
		return b.current
	}
	if candidate == b.pending {
		b.pendingCount++
		if b.pendingCount >= b.requiredHits {
			b.current = candidate
			b.pending = ""
			b.pendingCount = 0
		}
	} else {
		b.pending = candidate
		b.pendingCount = 1
	}
	return b.current
}
