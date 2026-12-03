//go:build !linux

package metrics

// ProcCPUSampler is a fallback sampler on non-Linux OSes.
type ProcCPUSampler struct{}

// Sample returns 0, false on non-Linux OSes.
func (p *ProcCPUSampler) Sample(_ int) (float64, bool) {
	return 0, false
}
