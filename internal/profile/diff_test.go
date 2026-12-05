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
