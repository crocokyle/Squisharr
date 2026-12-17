package compiler

import (
	"encoding/json"
	"os/exec"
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
	vfIdx := slices.Index(cmd.Args, "-vf")
	if vfIdx < 0 || vfIdx+1 >= len(cmd.Args) {
		t.Fatalf("expected -vf filter in hybrid tonemap command: %v", cmd.Args)
	}
	if !strings.Contains(cmd.Args[vfIdx+1], "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,zscale=") {
		t.Fatalf("expected setparams defaults before zscale for untagged DV5 stream, got %q", cmd.Args[vfIdx+1])
	}
}

func TestCompileTonemapPreservesHLGTransfer(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video: profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, HDRMode: profile.HDRTonemapSDR},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 2160, ColorPrimaries: "bt2020", ColorTransfer: "arib-std-b67", ColorSpace: "bt2020nc"},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/hlg.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/hlg.mkv", "/cache/hlg.tmp.mkv")
	vfIdx := slices.Index(cmd.Args, "-vf")
	if vfIdx < 0 || vfIdx+1 >= len(cmd.Args) {
		t.Fatalf("expected -vf filter in HLG tonemap command: %v", cmd.Args)
	}
	if !strings.Contains(cmd.Args[vfIdx+1], "setparams=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc:range=tv,zscale=") {
		t.Fatalf("expected HLG transfer to be preserved in setparams, got %q", cmd.Args[vfIdx+1])
	}
}

func TestCompileTonemapDownscalesBeforeTonemapAndUsesNVDEC(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video:      profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, HDRMode: profile.HDRTonemapSDR},
		Resolution: profile.ResolutionSpec{Operator: profile.ResLTE, Height: 1080},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", PixFmt: "yuv420p10le", Height: 2160, ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc"},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/4k_hdr.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/4k_hdr.mkv", "/cache/4k_hdr.tmp.mkv")

	if cmd.PipelineMode != "hybrid" {
		t.Fatalf("expected hybrid pipeline, got %s", cmd.PipelineMode)
	}
	hwIdx := slices.Index(cmd.Args, "-hwaccel")
	if hwIdx < 0 || hwIdx+1 >= len(cmd.Args) || cmd.Args[hwIdx+1] != "cuda" {
		t.Fatalf("expected -hwaccel cuda (NVDEC decode) in hybrid tonemap command: %v", cmd.Args)
	}
	if slices.Contains(cmd.Args, "-hwaccel_output_format") {
		t.Fatalf("did not expect -hwaccel_output_format cuda in hybrid tonemap command: %v", cmd.Args)
	}
	vfIdx := slices.Index(cmd.Args, "-vf")
	if vfIdx < 0 || vfIdx+1 >= len(cmd.Args) {
		t.Fatalf("expected -vf filter in hybrid tonemap command: %v", cmd.Args)
	}
	wantPrefix := "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,scale=-2:1080,zscale=t=linear"
	if !strings.Contains(cmd.Args[vfIdx+1], wantPrefix) {
		t.Fatalf("expected scale=-2:1080 after setparams and before zscale=t=linear, got %q", cmd.Args[vfIdx+1])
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

func TestCompileHybridFallbackOnYUV444(t *testing.T) {
	tenBit := true
	spec := profile.TargetProfileSpec{
		Container: profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mkv"},
		Video:     profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"h264"}, Advanced: profile.VideoAdvanced{TenBit: &tenBit}},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 1080, PixFmt: "yuv444p10le"},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/dracula.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/dracula.mkv", "/cache/dracula.tmp.mkv")
	if cmd.PipelineMode != "hybrid" {
		t.Fatalf("expected hybrid pipeline for yuv444p10le, got %s", cmd.PipelineMode)
	}
	if slices.Contains(cmd.Args, "-hwaccel_output_format") {
		t.Fatalf("did not expect -hwaccel_output_format cuda for yuv444p10le: %v", cmd.Args)
	}
}

func TestCompilePerStreamAudioDownmixAndAC3CapAndDVBSubtitle(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Container: profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mp4"},
		Audio:     profile.AudioSpec{KeepLanguages: []string{"eng"}, Codec: "ac3"},
	}
	probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", Height: 1080, PixFmt: "yuv420p"},
			{Index: 1, CodecType: "audio", CodecName: "truehd", Channels: 8, Tags: map[string]string{"language": "eng"}},
			{Index: 2, CodecType: "audio", CodecName: "aac", Channels: 2, Tags: map[string]string{"language": "eng"}},
			{Index: 3, CodecType: "subtitle", CodecName: "dvb_subtitle"},
			{Index: 4, CodecType: "subtitle", CodecName: "subrip"},
		},
	}
	diff := profile.Evaluate(spec, probe, "/media/movie.mkv")
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/movie.mkv", "/cache/movie.tmp.mp4")
	joined := strings.Join(cmd.Args, " ")

	// 8ch stream (output index 0) must be downmixed to 6ch for ac3, while 2ch stream (index 1) must NOT be upmixed.
	if !strings.Contains(joined, "-ac:a:0 6") {
		t.Fatalf("expected -ac:a:0 6 for 8ch audio targeting ac3: %s", joined)
	}
	if strings.Contains(joined, "-ac:a:1") || strings.Contains(joined, " -ac ") {
		t.Fatalf("did not expect stereo stream 1 to be upmixed or global -ac used: %s", joined)
	}
	// Bitmap dvb_subtitle (0:3) must be dropped for mp4 mov_text while subrip (0:4) is kept.
	if slices.Contains(cmd.Args, "0:3") || !slices.Contains(cmd.Args, "0:4") {
		t.Fatalf("expected dvb_subtitle 0:3 dropped and subrip 0:4 kept: %v", cmd.Args)
	}
}

func TestResolutionScaledCQAndCRF(t *testing.T) {
	cases := []struct {
		height  int
		quality profile.QualityPreset
		want    string
	}{
		{360, profile.QualityHighQuality, "35"},
		{480, profile.QualityBalanced, "34"},
		{720, profile.QualitySmaller, "32"},
		{1080, profile.QualityBalanced, "30"},
		{1440, profile.QualityHighQuality, "27"},
		{2160, profile.QualityBalanced, "27"},
	}
	for _, tc := range cases {
		spec := profile.TargetProfileSpec{
			Container: profile.ContainerSpec{Mode: profile.ModeAnyOf, Target: "mkv"},
			Video:     profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: tc.quality},
		}
		probe := &scanner.ProbeResult{
			Streams: []scanner.ProbeStream{{Index: 0, CodecType: "video", CodecName: "h264", Height: tc.height, PixFmt: "yuv420p"}},
		}
		diff := profile.Evaluate(spec, probe, "/media/video.mkv")

		gpuCmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/video.mkv", "/cache/out.mkv")
		if !strings.Contains(strings.Join(gpuCmd.Args, " "), "-cq "+tc.want) {
			t.Fatalf("height=%d quality=%s: expected -cq %s in %v", tc.height, tc.quality, tc.want, gpuCmd.Args)
		}

		cpuCmd := Compile(diff, spec, probe, CPUProvider{}, "/media/video.mkv", "/cache/out.mkv")
		if !strings.Contains(strings.Join(cpuCmd.Args, " "), "-crf "+tc.want) {
			t.Fatalf("height=%d quality=%s: expected -crf %s in %v", tc.height, tc.quality, tc.want, cpuCmd.Args)
		}
	}
}

func TestStripCUDAOutputFormatFallback(t *testing.T) {
	args := []string{"-y", "-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-i", "in.mkv", "-c:v", "hevc_nvenc", "out.mkv"}
	stderr := "Impossible to convert between the formats supported by the filter 'Parsed_null_0' and the filter 'auto_scale_0'\n[vf#0:0] Error reinitializing filters!"
	got, ok := StripCUDAOutputFormatFallback(args, stderr)
	if !ok {
		t.Fatal("expected fallback to trigger")
	}
	if slices.Contains(got, "-hwaccel_output_format") {
		t.Fatalf("expected -hwaccel_output_format stripped, got %v", got)
	}
	if !slices.Contains(got, "-hwaccel") {
		t.Fatalf("expected -hwaccel cuda preserved, got %v", got)
	}

	// Must not strip when scale_cuda is present in -vf.
	cudaFilterArgs := []string{"-y", "-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-i", "in.mkv", "-vf", "scale_cuda=-2:1080", "-c:v", "hevc_nvenc", "out.mkv"}
	if _, ok := StripCUDAOutputFormatFallback(cudaFilterArgs, stderr); ok {
		t.Fatal("expected fallback skipped when _cuda filter is present")
	}
}

func TestBuildEncodeArgsAppliesPresetDefaultMaxRate(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video: profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, QualityPreset: profile.QualityBalanced},
	}
	task := profile.Task{Type: profile.TaskVideoTranscode, TargetCodec: "hevc", TargetHeight: 1080}

	nvArgs := (NVENCProvider{}).BuildEncodeArgs(task, spec, false)
	if !slices.Contains(nvArgs, "-maxrate") || !slices.Contains(nvArgs, "18000k") {
		t.Fatalf("expected NVENC args to include default -maxrate 18000k, got %v", nvArgs)
	}
	cpuArgs := (CPUProvider{}).BuildEncodeArgs(task, spec, false)
	if !slices.Contains(cpuArgs, "-maxrate") || !slices.Contains(cpuArgs, "18000k") {
		t.Fatalf("expected CPU args to include default -maxrate 18000k, got %v", cpuArgs)
	}
}

func TestCompileWithOptionsOpenCLTonemap(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video:      profile.VideoSpec{Mode: profile.ModeAnyOf, Codecs: []string{"hevc"}, HDRMode: profile.HDRTonemapSDR},
		Resolution: profile.ResolutionSpec{Operator: profile.ResLTE, Height: 1080},
	}
	hdr10Probe := &scanner.ProbeResult{
		Streams: []scanner.ProbeStream{
			{Index: 0, CodecType: "video", CodecName: "hevc", PixFmt: "yuv420p10le", Height: 2160, ColorPrimaries: "bt2020", ColorTransfer: "smpte2084", ColorSpace: "bt2020nc"},
		},
	}
	diff := profile.Evaluate(spec, hdr10Probe, "/media/4k_hdr.mkv")
	cmd := CompileWithOptions(diff, spec, hdr10Probe, NVENCProvider{}, "/media/4k_hdr.mkv", "/cache/4k_hdr.tmp.mkv", CompileOptions{UseOpenCLTonemap: true})
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "-init_hw_device opencl=ocl:0") || !strings.Contains(joined, "-filter_hw_device ocl") {
		t.Fatalf("expected OpenCL hw device flags in HDR10 command: %s", joined)
	}
	vfIdx := slices.Index(cmd.Args, "-vf")
	if vfIdx < 0 || vfIdx+1 >= len(cmd.Args) {
		t.Fatalf("expected -vf filter in OpenCL HDR10 command: %v", cmd.Args)
	}
	if !strings.Contains(cmd.Args[vfIdx+1], "hwupload,tonemap_opencl=tonemap=hable:desat=0:format=nv12,hwdownload,format=nv12") {
		t.Fatalf("expected tonemap_opencl filter chain in -vf, got %q", cmd.Args[vfIdx+1])
	}

	// Dolby Vision Profile 5 must stay on CPU zscale+tonemap even when UseOpenCLTonemap is true.
	var dv5Probe scanner.ProbeResult
	if err := json.Unmarshal([]byte(`{
		"streams": [{
			"index": 0, "codec_type": "video", "codec_name": "hevc",
			"pix_fmt": "yuv420p10le", "height": 2160,
			"color_primaries": "bt2020", "color_transfer": "smpte2084", "color_space": "bt2020nc",
			"side_data_list": [{"side_data_type": "DOVI configuration record", "dv_profile": 5}]
		}]
	}`), &dv5Probe); err != nil {
		t.Fatalf("unmarshal dv5 probe: %v", err)
	}
	dv5Diff := profile.Evaluate(spec, &dv5Probe, "/media/dv5.mkv")
	dv5Cmd := CompileWithOptions(dv5Diff, spec, &dv5Probe, NVENCProvider{}, "/media/dv5.mkv", "/cache/dv5.tmp.mkv", CompileOptions{UseOpenCLTonemap: true})
	dv5Joined := strings.Join(dv5Cmd.Args, " ")
	if strings.Contains(dv5Joined, "tonemap_opencl") || strings.Contains(dv5Joined, "opencl=ocl:0") {
		t.Fatalf("expected DV5 to stay on CPU zscale+tonemap, got %s", dv5Joined)
	}
	if !strings.Contains(dv5Joined, "zscale=t=linear") {
		t.Fatalf("expected zscale CPU tonemap for DV5, got %s", dv5Joined)
	}
}

func TestCompileNVENCConvertsNon420PixFmt(t *testing.T) {
	spec := profile.TargetProfileSpec{
		Video: profile.VideoSpec{
			Mode:          profile.ModeAnyOf,
			Codecs:        []string{"hevc"},
			QualityPreset: profile.QualityBalanced,
		},
	}
	probe := &scanner.ProbeResult{
		Format: scanner.ProbeFormat{FormatName: "matroska,webm"},
		Streams: []scanner.ProbeStream{{
			Index: 0, CodecType: "video", CodecName: "hevc",
			PixFmt: "yuv444p10le", Width: 1920, Height: 1080,
		}},
	}
	diff := profile.DiffResult{
		WorkerType: db.WorkerGPU,
		Tasks: []profile.Task{{
			Type:        profile.TaskVideoTranscode,
			TargetCodec: "hevc",
		}},
	}
	cmd := Compile(diff, spec, probe, NVENCProvider{}, "/media/dracula.mkv", "/cache/dracula.tmp.mkv")
	vfIdx := slices.Index(cmd.Args, "-vf")
	if vfIdx < 0 || vfIdx+1 >= len(cmd.Args) || !strings.Contains(cmd.Args[vfIdx+1], "format=nv12") {
		t.Fatalf("expected -vf format=nv12 for yuv444p10le NVENC input, got %v", cmd.Args)
	}
}

func TestStripOpenCLToCPUTonemap(t *testing.T) {
	args := []string{
		"-y", "-hide_banner",
		"-init_hw_device", "opencl=ocl:0", "-filter_hw_device", "ocl",
		"-i", "in.mkv",
		"-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,scale=-2:1080,hwupload,tonemap_opencl=tonemap=hable:desat=0:format=nv12,hwdownload,format=nv12",
		"-c:v", "hevc_nvenc", "out.mkv",
	}
	got, ok := StripOpenCLToCPUTonemap(args)
	if !ok {
		t.Fatal("expected StripOpenCLToCPUTonemap to succeed")
	}
	joined := strings.Join(got, " ")
	if strings.Contains(joined, "-init_hw_device") || strings.Contains(joined, "-filter_hw_device") || strings.Contains(joined, "tonemap_opencl") {
		t.Fatalf("expected OpenCL flags and filter stripped, got %s", joined)
	}
	if !strings.Contains(joined, "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p") {
		t.Fatalf("expected CPU zscale+tonemap replacement, got %s", joined)
	}

	if _, ok := StripOpenCLToCPUTonemap([]string{"-y", "-i", "in.mkv", "-c:v", "copy", "out.mkv"}); ok {
		t.Fatal("expected StripOpenCLToCPUTonemap to return false when no OpenCL flags exist")
	}
}

func TestValidateNonGreenRGB24(t *testing.T) {
	w, h := 16, 16
	n := w * h
	fill := func(r, g, b byte) []byte {
		buf := make([]byte, n*3)
		for i := 0; i < n; i++ {
			buf[i*3] = r
			buf[i*3+1] = g
			buf[i*3+2] = b
		}
		return buf
	}
	if !validateNonGreenRGB24(fill(128, 128, 128), w, h) {
		t.Fatal("expected neutral gray frame to pass")
	}
	if validateNonGreenRGB24(fill(0, 0, 0), w, h) {
		t.Fatal("expected black frame to fail")
	}
	if validateNonGreenRGB24(fill(0, 255, 0), w, h) {
		t.Fatal("expected green frame to fail")
	}
	if validateNonGreenRGB24([]byte{128, 128, 128}, w, h) {
		t.Fatal("expected truncated buffer to fail")
	}
}

func TestOpenCLProbeDiagnostic(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	ok, reason := ProbeOpenCLTonemapWithReason(t.Context(), "ffmpeg")
	t.Logf("ProbeOpenCLTonemapWithReason: ok=%v reason=%q", ok, reason)
}

func TestIsNVENCConcurrencyLimitError(t *testing.T) {
	if !IsNVENCConcurrencyLimitError("[hevc_nvenc @ 0000023d] OpenEncodeSessionEx failed: incompatible client key (21): (no details)") {
		t.Fatal("expected incompatible client key (21) to be detected as NVENC concurrency limit error")
	}
	if IsNVENCConcurrencyLimitError("Error reinitializing filters! Invalid argument") {
		t.Fatal("did not expect generic filter error to be treated as NVENC concurrency limit error")
	}
}
