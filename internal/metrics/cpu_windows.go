//go:build windows

package metrics

import (
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes = kernel32DLL.NewProc("GetSystemTimes")
)

type filetime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

func ftToUint64(ft filetime) uint64 {
	return (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
}

// CPUSampler tracks cumulative CPU ticks across calls to compute utilization percentage.
type CPUSampler struct {
	mu         sync.Mutex
	prevIdle   uint64
	prevKernel uint64
	prevUser   uint64
	hasPrev    bool
}

// SampleBreakdown returns CPU utilization % and 0 for iowait on Windows.
func (s *CPUSampler) SampleBreakdown() (float64, float64) {
	return s.Sample(), 0
}

// Sample returns CPU utilization percentage (0-100) since the previous call.
func (s *CPUSampler) Sample() float64 {
	var idleFT, kernelFT, userFT filetime
	r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idleFT)),
		uintptr(unsafe.Pointer(&kernelFT)),
		uintptr(unsafe.Pointer(&userFT)),
	)
	if r1 == 0 {
		return 0
	}
	idle := ftToUint64(idleFT)
	kernel := ftToUint64(kernelFT)
	user := ftToUint64(userFT)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPrev {
		s.prevIdle = idle
		s.prevKernel = kernel
		s.prevUser = user
		s.hasPrev = true
		return 0
	}
	dIdle := idle - s.prevIdle
	dTotal := (kernel - s.prevKernel) + (user - s.prevUser)
	s.prevIdle = idle
	s.prevKernel = kernel
	s.prevUser = user
	if dTotal == 0 || dIdle > dTotal {
		return 0
	}
	pct := float64(dTotal-dIdle) / float64(dTotal) * 100.0
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}
