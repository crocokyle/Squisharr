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
}
