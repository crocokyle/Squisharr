package testmode

import (
	"encoding/json"
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

func makeProbeJSON(vCodec string, height int, aCodec string) string {
	pr := scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: vCodec, Height: height},
			{Index: 1, CodecType: "audio", CodecName: aCodec, Channels: 2},
		},
	}
	b, _ := json.Marshal(pr)
	return string(b)
}

func TestSelectDiverseSamplesAndReroll(t *testing.T) {
	files := []db.MediaFile{
		{ID: 1, Path: "/m/a1.mkv", FFprobeJSON: makeProbeJSON("h264", 1080, "aac")},
		{ID: 2, Path: "/m/a2.mkv", FFprobeJSON: makeProbeJSON("h264", 1080, "aac")},
		{ID: 3, Path: "/m/b1.mp4", FFprobeJSON: makeProbeJSON("hevc", 2160, "eac3")},
		{ID: 4, Path: "/m/c1.avi", FFprobeJSON: makeProbeJSON("mpeg4", 480, "mp3")},
	}

	// Asking for 3 samples should pick 1 from each of the 3 distinct clusters.
	sel := SelectDiverseSamples(files, 3, nil)
	if len(sel) != 3 {
		t.Fatalf("expected 3 diverse samples, got %d", len(sel))
	}
	seenKeys := make(map[string]bool)
	for _, s := range sel {
		seenKeys[s.Signature.Key()] = true
	}
	if len(seenKeys) != 3 {
		t.Fatalf("expected 3 distinct feature clusters, got %d", len(seenKeys))
	}

	// Re-roll excluding [1, 3, 4] should pick file 2 without repeats.
	reroll := SelectDiverseSamples(files, 3, []int64{1, 3, 4})
	if len(reroll) != 1 || reroll[0].File.ID != 2 {
		t.Fatalf("expected reroll to select remaining file 2, got %+v", reroll)
	}
}
