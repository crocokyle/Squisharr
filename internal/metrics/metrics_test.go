package metrics

import "testing"

func TestClassifyBottleneck(t *testing.T) {
	cases := []struct {
		name     string
		stage    string
		cpu      float64
		iowait   bool
		gpu      GPUUtil
		expected string
	}{
		{
			name:     "non-transcoding returns empty",
			stage:    "Copy to library",
			cpu:      95,
			gpu:      GPUUtil{GPU: 95, Encoder: 95},
			expected: "",
		},
		{
			name:     "encoder saturated is gpu bottleneck",
			stage:    "Transcoding",
			cpu:      80,
			gpu:      GPUUtil{GPU: 35, Encoder: 92},
			expected: "gpu",
		},
		{
			name:     "high cpu with low encoder is cpu bottleneck",
			stage:    "Transcoding",
			cpu:      88,
			gpu:      GPUUtil{GPU: 20, Encoder: 25},
			expected: "cpu",
		},
		{
			name:     "low cpu and low gpu is io bottleneck",
			stage:    "Transcoding",
			cpu:      15,
			gpu:      GPUUtil{GPU: 10, Encoder: 12},
			expected: "io",
		},
		{
			name:     "iowait flag overrides cpu to io bottleneck",
			stage:    "Transcoding",
			cpu:      80,
			iowait:   true,
			gpu:      GPUUtil{GPU: 10, Encoder: 12},
			expected: "io",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyBottleneck(tc.stage, tc.cpu, tc.iowait, tc.gpu); got != tc.expected {
				t.Fatalf("got %q, want %q", got, tc.expected)
			}
		})
	}
}
