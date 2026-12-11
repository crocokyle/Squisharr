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

func TestScoreRGB24Frame(t *testing.T) {
	w, h := 160, 90
	dark := make([]byte, w*h*3)
	for i := 0; i < len(dark); i += 3 {
		dark[i], dark[i+1], dark[i+2] = 10, 12, 15
	}

	brightFlat := make([]byte, w*h*3)
	for i := 0; i < len(brightFlat); i += 3 {
		brightFlat[i], brightFlat[i+1], brightFlat[i+2] = 240, 240, 240
	}

	colorfulDetailed := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			idx := (y*w + x) * 3
			if (x+y)%2 == 0 {
				colorfulDetailed[idx], colorfulDetailed[idx+1], colorfulDetailed[idx+2] = 220, 60, 40
			} else {
				colorfulDetailed[idx], colorfulDetailed[idx+1], colorfulDetailed[idx+2] = 30, 180, 230
			}
		}
	}

	darkScore := scoreRGB24Frame(dark, w, h)
	flatScore := scoreRGB24Frame(brightFlat, w, h)
	richScore := scoreRGB24Frame(colorfulDetailed, w, h)

	if richScore <= darkScore*10 {
		t.Fatalf("expected rich detailed frame (%f) to vastly outscore dark frame (%f)", richScore, darkScore)
	}
	if richScore <= flatScore*10 {
		t.Fatalf("expected rich detailed frame (%f) to vastly outscore flat frame (%f)", richScore, flatScore)
	}
}
