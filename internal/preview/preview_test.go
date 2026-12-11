package preview

import "testing"

func TestHasVideoTranscode(t *testing.T) {
	if HasVideoTranscode("") || HasVideoTranscode("[]") {
		t.Fatal("expected empty tasks not to have video transcode")
	}
	if HasVideoTranscode(`[{"type":"audio_filter"},{"type":"subtitle_filter"},{"type":"container_remux"}]`) {
		t.Fatal("expected audio/subtitle/container-only tasks to skip preview capture")
	}
	if !HasVideoTranscode(`[{"type":"audio_filter"},{"type":"video_transcode","target_codec":"hevc"}]`) {
		t.Fatal("expected video_transcode task to trigger preview capture")
	}
}

func TestSumPacketSizes(t *testing.T) {
	csv := "12000\n45000\r\n\n8000,extra\n"
	if got := sumPacketSizes(csv); got != 65000 {
		t.Fatalf("expected 65000, got %d", got)
	}
}
