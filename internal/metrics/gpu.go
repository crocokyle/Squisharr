package metrics

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GPUUtil holds NVIDIA GPU utilization percentages (0-100).
type GPUUtil struct {
	GPU     float64 `json:"gpu"`
	Encoder float64 `json:"encoder"`
	Decoder float64 `json:"decoder"`
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

var (
	gpuCacheMu   sync.Mutex
	gpuCachedAt  time.Time
	gpuCachedVal GPUUtil
)

// SampleGPU queries nvidia-smi for GPU core, encoder, and decoder utilization (0-100).
// Results are cached briefly (2s) so concurrent worker goroutines don't spawn nvidia-smi repeatedly.
// Returns zeros if nvidia-smi is unavailable.
func SampleGPU() GPUUtil {
	gpuCacheMu.Lock()
	if !gpuCachedAt.IsZero() && time.Since(gpuCachedAt) < 2*time.Second {
		val := gpuCachedVal
		gpuCacheMu.Unlock()
		return val
	}
	gpuCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=utilization.gpu,utilization.encoder,utilization.decoder", "--format=csv,noheader,nounits").Output()
	if err != nil {
		gpuCacheMu.Lock()
		gpuCachedVal = GPUUtil{}
		gpuCachedAt = time.Now()
		gpuCacheMu.Unlock()
		return GPUUtil{}
	}
	var sumGPU, sumEnc, sumDec float64
	var count int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 3 {
			continue
		}
		g, gErr := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		e, eErr := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		d, dErr := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		if gErr == nil || eErr == nil || dErr == nil {
			if gErr == nil {
				sumGPU += g
			}
			if eErr == nil {
				sumEnc += e
			}
			if dErr == nil {
				sumDec += d
			}
			count++
		}
	}
	var res GPUUtil
	if count > 0 {
		res = GPUUtil{
			GPU:     clampPct(sumGPU / float64(count)),
			Encoder: clampPct(sumEnc / float64(count)),
			Decoder: clampPct(sumDec / float64(count)),
		}
	}
	gpuCacheMu.Lock()
	gpuCachedVal = res
	gpuCachedAt = time.Now()
	gpuCacheMu.Unlock()
	return res
}

// GPUPercent queries nvidia-smi for current GPU utilization (0-100).
// Returns 0 if nvidia-smi is unavailable.
func GPUPercent() float64 {
	return SampleGPU().GPU
}
