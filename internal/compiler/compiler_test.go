package compiler

import (
	"slices"
	"strings"
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

func TestCompileFullGPUPipelineAndMP4Rules(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Container:  profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mp4"},
		Video:      profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: profile.QualityBalanced},
		Resolution: profile.ResolutionSpec{Operator: profile.ResLTE, Height: 1080},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "h264", Height: 2160, PixFmt: "yuv420p"},
			{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2},
			{Index: 2, CodecType: "subtitle", CodecName: "hdmv_pgs_subtitle"},
			{Index: 3, CodecType: "subtitle", CodecName: "subrip"},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/movie.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/movie.mkv", "/cache/movie.squisharr.tmp.mp4")

	if cmd.PipelineMode != "gpu" {
		t.Fatalf("expected gpu pipeline, got %s", cmd.PipelineMode)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"-hwaccel cuda", "-hwaccel_output_format cuda", "scale_cuda=-2:1080", "hevc_nvenc", "-tag:v hvc1", "-movflags +faststart", "-c:s mov_text"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in args: %s", want, joined)
		}
	}
	// PGS subtitle stream 2 should be excluded while SRT stream 3 is mapped.
	if slices.Contains(cmd.Args, "0:2") {
		t.Fatalf("expected PGS stream 0:2 to be dropped for mp4: %v", cmd.Args)
	}
	if !slices.Contains(cmd.Args, "0:3") {
		t.Fatalf("expected SRT stream 0:3 to be kept for mp4: %v", cmd.Args)
	}
}

func TestCompileHybridFallbackOnTonemap(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video: profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, ConvertDVProfile5: true},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 2160, SideDataList: []scanner.SideData{{DVProfile: 5}}},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/dv5.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/dv5.mkv", "/cache/dv5.tmp.mkv")

	if cmd.PipelineMode != "hybrid" {
		t.Fatalf("expected hybrid pipeline for DV5 tonemap, got %s", cmd.PipelineMode)
	}
	if slices.Contains(cmd.Args, "-hwaccel_output_format") {
		t.Fatalf("did not expect -hwaccel_output_format cuda in hybrid mode: %v", cmd.Args)
	}
}

func TestCompileIOOnlyRemux(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Container: profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mkv"},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 1080},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/movie.mp4")
	if diff.WorkerType != db.WorkerIO {
		t.Fatalf("expected IO worker, got %s", diff.WorkerType)
	}
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/movie.mp4", "/cache/movie.tmp.mkv")
	if !slices.Contains(cmd.Args, "-c:v") || !slices.Contains(cmd.Args, "copy") {
		t.Fatalf("expected stream copy for IO remux: %v", cmd.Args)
	}
}

func TestCompileFullGPUPipeline10BitUsesScaleCudaFormat(t *testing.T) {
	tenBit := true
	spec := profile.TargetProfileSpec{
		Container:  profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mkv"},
		Video:      profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: profile.QualityBalanced, Advanced: profile.VideoAdvanced{TenBit: &tenBit}},
		Resolution: profile.ResolutionSpec{Operator: profile.ResLTE, Height: 1080},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 2160, PixFmt: "yuv420p10le"},
			{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/theboys.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/theboys.mkv", "/cache/theboys.tmp.mkv")

	if cmd.PipelineMode != "gpu" {
		t.Fatalf("expected gpu pipeline, got %s", cmd.PipelineMode)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "scale_cuda=-2:1080:format=p010le") {
		t.Fatalf("expected scale_cuda=-2:1080:format=p010le in args: %s", joined)
	}
	if slices.Contains(cmd.Args, "-pix_fmt") {
		t.Fatalf("did not expect software -pix_fmt flag in full-GPU CUDA pipeline: %v", cmd.Args)
	}
}

func TestCompileSkipsUnsupportedSubtitleStreamWhenSubKeepAll(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Container: profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mkv"},
		Video:     profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "h264", Height: 1080, PixFmt: "yuv420p"},
			{Index: 1, CodecType: "subtitle", CodecName: "subrip"},
			{Index: 2, CodecType: "subtitle", CodecName: ""},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/show.mkv")
	cmd := Compile(diff, spec, probe, CPUProvider{}, "/media/show.mkv", "/cache/show.tmp.mkv")

	if slices.Contains(cmd.Args, "0:s?") {
		t.Fatalf("expected explicit compatible subtitle mapping instead of 0:s?: %v", cmd.Args)
	}
	if !slices.Contains(cmd.Args, "0:1") || slices.Contains(cmd.Args, "0:2") {
		t.Fatalf("expected stream 0:1 mapped and unsupported stream 0:2 skipped: %v", cmd.Args)
	}
}
