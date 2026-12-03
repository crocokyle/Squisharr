//go:build linux

package metrics

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProcCPUSampler samples a process's CPU usage (% of 1 core) and uninterruptible I/O sleep state.
type ProcCPUSampler struct {
	mu        sync.Mutex
	prevTicks uint64
	prevTime  time.Time
	hasPrev   bool
}

// Sample reads /proc/<pid>/stat and returns single-core CPU % and whether the process is in 'D' state.
func (p *ProcCPUSampler) Sample(pid int) (float64, bool) {
	if pid <= 0 {
		return 0, false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	s := string(raw)
	// Process name inside (...) can contain spaces; parse after the last ')'.
	rparen := strings.LastIndexByte(s, ')')
	if rparen < 0 || rparen+2 >= len(s) {
		return 0, false
	}
	fields := strings.Fields(s[rparen+2:])
	// fields[0] = state, fields[11] = utime, fields[12] = stime
	if len(fields) < 13 {
		return 0, false
	}
	inIOWait := fields[0] == "D"
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, inIOWait
	}
	ticks := utime + stime
	now := time.Now()

	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.hasPrev {
		p.prevTicks = ticks
		p.prevTime = now
		p.hasPrev = true
		return 0, inIOWait
	}
	dtWall := now.Sub(p.prevTime).Seconds()
	dtTicks := ticks - p.prevTicks
	p.prevTicks = ticks
	p.prevTime = now
	if dtWall <= 0 {
		return 0, inIOWait
	}
	// Linux USER_HZ is 100 ticks/sec.
	cpuPct := (float64(dtTicks) / 100.0) / dtWall * 100.0
	if cpuPct < 0 {
		cpuPct = 0
	}
	return cpuPct, inIOWait
}
