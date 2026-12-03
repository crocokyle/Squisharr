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
