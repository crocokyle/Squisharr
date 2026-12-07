package progress

import "testing"

func TestParseFFmpegLine(t *testing.T) {
	line := "frame=  120 fps=142.5 q=24.0 size=    1024kB time=00:00:05.00 bitrate=1677.7kbits/s speed=5.94x"
	info, ok := ParseFFmpegLine(line, 10.0)
	if !ok {
		t.Fatal("expected ParseFFmpegLine to match")
	}
	if info.FPS != 142.5 {
		t.Fatalf("expected FPS 142.5, got %v", info.FPS)
	}
	if info.Percent != 50.0 {
		t.Fatalf("expected Percent 50.0, got %v", info.Percent)
	}
	if info.Speed != "5.94x" {
		t.Fatalf("expected Speed 5.94x, got %q", info.Speed)
	}
	if info.ETASec <= 0 {
		t.Fatalf("expected positive ETASec, got %v", info.ETASec)
	}
	if info.CurrentSizeBytes != 1024000 {
		t.Fatalf("expected CurrentSizeBytes 1024000, got %d", info.CurrentSizeBytes)
	}
	if info.ProjectedSizeBytes != 2048000 {
		t.Fatalf("expected ProjectedSizeBytes 2048000, got %d", info.ProjectedSizeBytes)
	}
}

func TestTrackerBottleneckClearedOutsideTranscoding(t *testing.T) {
	tr := NewTracker()
	tr.SetStage("j1", "Transcoding")
	tr.SetBottleneck("j1", "gpu")
	tr.Set("j1", Info{Percent: 45, FPS: 120})

	got, ok := tr.Get("j1")
	if !ok || got.Bottleneck != "gpu" {
		t.Fatalf("expected bottleneck 'gpu' preserved during Transcoding, got %+v", got)
	}

	tr.SetStage("j1", "Move to library")
	got2, _ := tr.Get("j1")
	if got2.Bottleneck != "" {
		t.Fatalf("expected bottleneck cleared when leaving Transcoding, got %q", got2.Bottleneck)
	}
}
