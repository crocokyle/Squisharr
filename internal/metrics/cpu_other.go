//go:build !linux && !windows

package metrics

// CPUSampler is a fallback sampler on unsupported OSes.
type CPUSampler struct{}

// Sample returns 0 on unsupported OSes.
func (s *CPUSampler) Sample() float64 { return 0 }

// SampleBreakdown returns 0, 0 on unsupported OSes.
func (s *CPUSampler) SampleBreakdown() (float64, float64) { return 0, 0 }
