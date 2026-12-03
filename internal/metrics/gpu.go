package metrics

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GPUPercent queries nvidia-smi for current GPU utilization (0-100).
// Returns 0 if nvidia-smi is unavailable.
func GPUPercent() float64 {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0
	}
	var sum float64
	var count int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if v, err := strconv.ParseFloat(line, 64); err == nil {
			sum += v
			count++
		}
	}
	if count == 0 {
		return 0
	}
	pct := sum / float64(count)
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}
