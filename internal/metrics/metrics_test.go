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
			stage:    "Move to library",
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

func TestBottleneckTrackerSmoothingAndHysteresis(t *testing.T) {
	tr := NewBottleneckTracker()

	// Initial sample establishes "io" (low CPU and low GPU/Encoder).
	if got := tr.Update("Transcoding", 20, false, GPUUtil{GPU: 15, Encoder: 15}); got != "io" {
		t.Fatalf("expected initial 'io', got %q", got)
	}

	// Single brief Wi-Fi read burst spiking GPU encoder must NOT flip away from "io".
	if got := tr.Update("Transcoding", 30, false, GPUUtil{GPU: 40, Encoder: 90}); got != "io" {
		t.Fatalf("expected single burst to stay 'io', got %q", got)
	}

	// Sustained GPU saturation across enough samples eventually transitions to "gpu".
	var last string
	for i := 0; i < 10; i++ {
		last = tr.Update("Transcoding", 25, false, GPUUtil{GPU: 50, Encoder: 95})
	}
	if last != "gpu" {
		t.Fatalf("expected sustained encoder saturation to transition to 'gpu', got %q", last)
	}

	// Leaving Transcoding resets state and returns "".
	if got := tr.Update("Move to library", 0, false, GPUUtil{}); got != "" {
		t.Fatalf("expected '' outside Transcoding, got %q", got)
	}
}
