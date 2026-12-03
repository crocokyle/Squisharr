//go:build linux

package metrics

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

// CPUSampler tracks cumulative CPU ticks across calls to compute utilization percentage.
type CPUSampler struct {
	mu         sync.Mutex
	prevTotal  uint64
	prevIdle   uint64
	prevIOWait uint64
	hasPrev    bool
}

// Sample returns CPU utilization percentage (0-100) since the previous call.
func (s *CPUSampler) Sample() float64 {
	cpuPct, _ := s.SampleBreakdown()
	return cpuPct
}

// SampleBreakdown returns CPU utilization % and I/O wait % (0-100) since the previous call.
func (s *CPUSampler) SampleBreakdown() (float64, float64) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) == 0 {
		return 0, 0
	}
	fields := strings.Fields(lines[0])
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0
	}
	var total, idle, iowait uint64
	for i, f := range fields[1:] {
		v, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 3 || i == 4 { // idle + iowait
			idle += v
		}
		if i == 4 {
			iowait = v
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPrev {
		s.prevTotal = total
		s.prevIdle = idle
		s.prevIOWait = iowait
		s.hasPrev = true
		return 0, 0
	}
	dt := total - s.prevTotal
	di := idle - s.prevIdle
	dw := iowait - s.prevIOWait
	s.prevTotal = total
	s.prevIdle = idle
	s.prevIOWait = iowait
	if dt == 0 {
		return 0, 0
	}
	cpuPct := clampPct(float64(dt-di) / float64(dt) * 100.0)
	ioPct := clampPct(float64(dw) / float64(dt) * 100.0)
	return cpuPct, ioPct
}
