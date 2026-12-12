package profile

import (
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

func TestEvaluateCompliantFile(t *testing.T) {
	spec := TargetProfileSpec{
		Container:  ContainerSpec{Mode: ModeAnyOf, Target: "mkv"},
		Video:      VideoSpec{Mode: ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: QualityBalanced},
		Resolution: ResolutionSpec{Operator: ResLTE, Height: 1080},
		Audio:      AudioSpec{KeepLanguages: []string{"eng"}, Codec: "aac", MaxChannels: 6},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 1080},
			{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2, Tags: map[string]string{"language": "eng"}},
		},
	}

	res := Evaluate(spec, probe, "/media/movie.mkv")
	if !res.Compliant || len(res.Tasks) != 0 {
		t.Fatalf("expected compliant file with 0 tasks, got %+v", res)
	}
}

func TestEvaluateAudioSafetyFallbackAndDV5(t *testing.T) {
	spec := TargetProfileSpec{
		Container: ContainerSpec{Mode: ModeAnyOf, Target: "mp4"},
		Video:     VideoSpec{Mode: ModeAnyOf, Codecs: []string{"hevc"}, ConvertDVProfile5: true},
		Audio:     AudioSpec{KeepLanguages: []string{"eng"}, Codec: "aac"},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{
				Index: 0, CodecType: "video", CodecName: "hevc", Height: 2160,
				SideDataList: []scanner.SideData{{SideDataType: "DOVI", DVProfile: 5}},
			},
			{Index: 1, CodecType: "audio", CodecName: "eac3", Channels: 6, Tags: map[string]string{"language": "fra"}},
		},
	}

	res := Evaluate(spec, probe, "/media/french.mkv")
	if res.Compliant {
		t.Fatal("expected non-compliant due to container, DV5, and audio codec")
	}
	if res.WorkerType != db.WorkerGPU {
		t.Fatalf("expected GPU worker type, got %s", res.WorkerType)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected audio language safety fallback warning")
	}
	var audioTask *Task
	for i := range res.Tasks {
		if res.Tasks[i].Type == TaskAudioFilter {
			audioTask = &res.Tasks[i]
		}
	}
	if audioTask == nil || len(audioTask.KeepIndices) != 1 || audioTask.KeepIndices[0] != 1 {
		t.Fatalf("expected safety fallback to keep stream 1, got %+v", audioTask)
	}
}

func TestParseSpecAllowsMaxSizeRatioOver100Percent(t *testing.T) {
	spec, err := ParseSpec(`{"guardrail":{"require_smaller":true,"max_size_ratio":1.3}}`)
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	if !spec.Guardrail.RequireSmaller || spec.Guardrail.MaxSizeRatio != 1.3 {
		t.Fatalf("expected require_smaller=true and max_size_ratio=1.3, got %+v", spec.Guardrail)
	}
}

func TestEvaluateDropsUnsupportedSubtitleCodec(t *testing.T) {
	spec := TargetProfileSpec{
		Container: ContainerSpec{Mode: ModeAnyOf, Target: "mkv"},
		Video:     VideoSpec{Mode: ModeAnyOf, Codecs: []string{"hevc"}},
		Subtitles: SubtitleSpec{Mode: SubKeepLangs, KeepLanguages: []string{"eng"}},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 1080},
			{Index: 1, CodecType: "subtitle", CodecName: "subrip", Tags: map[string]string{"language": "eng"}},
			{Index: 2, CodecType: "subtitle", CodecName: "", Tags: map[string]string{"language": "eng"}},
			{Index: 3, CodecType: "subtitle", CodecName: "none", Tags: map[string]string{"language": "eng"}},
		},
	}

	res := Evaluate(spec, probe, "/media/futurama.mkv")
	if res.Compliant {
		t.Fatal("expected non-compliant when unsupported subtitle streams are present")
	}
	var subTask *Task
	for i := range res.Tasks {
		if res.Tasks[i].Type == TaskSubtitleFilter {
			subTask = &res.Tasks[i]
		}
	}
	if subTask == nil || subTask.StripAll || len(subTask.KeepIndices) != 1 || subTask.KeepIndices[0] != 1 {
		t.Fatalf("expected only stream 1 to be kept, got %+v", subTask)
	}
}

func TestEvaluateMaxBitrateTriggersCompliantCodecTranscodeWithHeadroom(t *testing.T) {
	maxKbps := 8000
	spec := TargetProfileSpec{
		Container: ContainerSpec{Mode: ModeAnyOf, Target: "mkv"},
		Video: VideoSpec{
			Mode:          ModeAnyOf,
			Codecs:        []string{"hevc"},
			QualityPreset: QualityBalanced,
			Advanced:      VideoAdvanced{MaxBitrateKbps: &maxKbps},
		},
		Resolution: ResolutionSpec{Operator: ResLTE, Height: 1080},
	}

	// Already HEVC 1080p, but bitrate is 32,500 kbps (> 8000 * 1.15 = 9200 kbps) -> must transcode.
	bloated := &scanner.ProbeResult{
		Format: scanner.ProbeFormat{BitRate: "33000000"},
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Width: 1920, Height: 1080, Tags: map[string]string{"BPS": "32500000"}},
		},
	}
	resBloated := Evaluate(spec, bloated, "/media/predator.mkv")
	if resBloated.Compliant || resBloated.WorkerType != db.WorkerGPU {
		t.Fatalf("expected bloated HEVC file to trigger GPU transcode, got compliant=%v worker=%s", resBloated.Compliant, resBloated.WorkerType)
	}
	if len(resBloated.Tasks) == 0 || resBloated.Tasks[0].Type != TaskVideoTranscode || resBloated.Tasks[0].TargetCodec != "hevc" {
		t.Fatalf("expected video_transcode to hevc, got %+v", resBloated.Tasks)
	}

	// Already HEVC 1080p at 8,500 kbps (<= 9,200 kbps VBR margin) -> stays compliant.
	nearCap := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Width: 1920, Height: 1080, BitRate: "8500000"},
		},
	}
	resNearCap := Evaluate(spec, nearCap, "/media/predator-encoded.mkv")
	if !resNearCap.Compliant || len(resNearCap.Tasks) != 0 {
		t.Fatalf("expected file within 15%% VBR margin to remain compliant, got compliant=%v tasks=%+v", resNearCap.Compliant, resNearCap.Tasks)
	}
}

func TestEvaluatePresetDefaultMaxBitrateAndUnlimitedOverride(t *testing.T) {
	// Balanced preset without explicit max_bitrate_kbps defaults to 18000 kbps (threshold 20700 kbps).
	balanced := TargetProfileSpec{
		Container: ContainerSpec{Mode: ModeAnyOf, Target: "mkv"},
		Video:     VideoSpec{Mode: ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: QualityBalanced},
	}
	bloated1080p := &scanner.ProbeResult{
		Format: scanner.ProbeFormat{BitRate: "50879000"},
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Width: 1920, Height: 1080, BitRate: "49786329"},
		},
	}
	res := Evaluate(balanced, bloated1080p, "/media/Dracula (2025).mkv")
	if res.Compliant || len(res.Tasks) == 0 || res.Tasks[0].Type != TaskVideoTranscode {
		t.Fatalf("expected default balanced max bitrate to trigger video_transcode on 50Mbps 1080p HEVC, got %+v", res)
	}

	// Explicit override 0 disables max bitrate gating.
	zero := 0
	balanced.Video.Advanced.MaxBitrateKbps = &zero
	resUnlimited := Evaluate(balanced, bloated1080p, "/media/Dracula (2025).mkv")
	if !resUnlimited.Compliant {
		t.Fatalf("expected MaxBitrateKbps=0 override to allow unlimited bitrate, got %+v", resUnlimited)
	}
}

func TestEvaluateTaskReasonFields(t *testing.T) {
	spec := TargetProfileSpec{
		Container: ContainerSpec{Mode: ModeAnyOf, Target: "mkv"},
		Video:     VideoSpec{Mode: ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: QualityBalanced},
		Audio:     AudioSpec{KeepLanguages: []string{"eng"}, Codec: "aac", MaxChannels: 6},
	}
	probe := &scanner.ProbeResult{
		Format: scanner.ProbeFormat{BitRate: "50879000"},
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Width: 1920, Height: 1080, BitRate: "49786329"},
			{Index: 1, CodecType: "audio", CodecName: "ac3", Channels: 2, Tags: map[string]string{"language": "eng"}},
			{Index: 2, CodecType: "audio", CodecName: "ac3", Channels: 2, Tags: map[string]string{"language": "jpn"}},
		},
	}
	res := Evaluate(spec, probe, "/media/dracula.mkv")
	if len(res.Tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %+v", res.Tasks)
	}
	vt := res.Tasks[0]
	if vt.SourceCodec != "hevc" || vt.TargetCodec != "hevc" || vt.MaxBitrateKbps <= 0 {
		t.Fatalf("expected hevc->hevc with MaxBitrateKbps set, got %+v", vt)
	}
	at := res.Tasks[1]
	if at.MaxChannels != 0 || !at.LanguageFiltered || at.TargetCodec != "aac" {
		t.Fatalf("expected MaxChannels=0 (2ch <= 6ch), LanguageFiltered=true, TargetCodec=aac, got %+v", at)
	}
}
