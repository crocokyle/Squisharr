package compiler

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

// Capabilities describes hardware/software encoder support discovered at runtime.
type Capabilities struct {
	Available   bool
	Codecs      []string
	MaxSessions int
}

// EncoderProvider abstracts hardware/software video encoding flags for the FFmpeg compiler.
type EncoderProvider interface {
	Name() string
	Detect(ctx context.Context, ffmpegPath string) (Capabilities, error)
	BuildDecodeArgs(in scanner.ProbeStream, tonemapSDR bool) (args []string, gpuPipeline bool)
	BuildScaleFilter(targetHeight int, gpuPipeline bool, tenBit bool) string
	BuildEncodeArgs(task profile.Task, spec profile.TargetProfileSpec, gpuPipeline bool) []string
}

// NVENCProvider implements EncoderProvider for NVIDIA NVENC/CUVID.
type NVENCProvider struct{}

func (NVENCProvider) Name() string { return "nvenc" }

func (NVENCProvider) Detect(ctx context.Context, ffmpegPath string) (Capabilities, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-encoders")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return Capabilities{}, err
	}
	text := out.String()
	var codecs []string
	for _, c := range []string{"h264_nvenc", "hevc_nvenc", "av1_nvenc"} {
		if strings.Contains(text, c) {
			codecs = append(codecs, c)
		}
	}
	if len(codecs) == 0 {
		return Capabilities{Available: false}, fmt.Errorf("no *_nvenc encoders reported by %q", ffmpegPath)
	}
	// Verify CUDA device actually works with a 1-frame null probe.
	probeCodec := codecs[0]
	for _, c := range codecs {
		if c == "hevc_nvenc" {
			probeCodec = c
			break
		}
	}
	probeCmd := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=256x256:d=0.1",
		"-c:v", probeCodec, "-f", "null", "-",
	)
	var probeStderr bytes.Buffer
	probeCmd.Stderr = &probeStderr
	if err := probeCmd.Run(); err != nil {
		msg := strings.TrimSpace(probeStderr.String())
		if msg != "" {
			return Capabilities{Available: false}, fmt.Errorf("%s probe failed: %w (%s)", probeCodec, err, msg)
		}
		return Capabilities{Available: false}, fmt.Errorf("%s probe failed: %w", probeCodec, err)
	}
	return Capabilities{Available: true, Codecs: codecs, MaxSessions: 3}, nil
}

func (NVENCProvider) BuildDecodeArgs(in scanner.ProbeStream, tonemapSDR bool) ([]string, bool) {
	// Hybrid fallback: CPU tonemapping, 10-bit H.264, non-4:2:0 chroma (4:4:4 / 4:2:2),
	// or codecs not supported by NVDEC decode/filter on CPU and encode on NVENC.
	codec := strings.ToLower(in.CodecName)
	pixFmt := strings.ToLower(in.PixFmt)
	is10BitH264 := codec == "h264" && strings.Contains(pixFmt, "10")
	isNon420 := strings.Contains(pixFmt, "444") || strings.Contains(pixFmt, "422")
	nvdecSupported := codec == "h264" || codec == "hevc" || codec == "vp9" || codec == "av1" || codec == "mpeg2video" || codec == "vc1"
	if is10BitH264 || isNon420 || !nvdecSupported {
		return nil, false
	}
	if tonemapSDR {
		// Decode on NVDEC and transfer frames to system RAM for safe CPU tonemapping.
		return []string{"-hwaccel", "cuda"}, false
	}
	return []string{"-hwaccel", "cuda", "-hwaccel_output_format", "cuda"}, true
}

func (NVENCProvider) BuildScaleFilter(targetHeight int, gpuPipeline bool, tenBit bool) string {
	if gpuPipeline {
		if targetHeight > 0 && tenBit {
			return fmt.Sprintf("scale_cuda=-2:%d:format=p010le", targetHeight)
		}
		if targetHeight > 0 {
			return fmt.Sprintf("scale_cuda=-2:%d", targetHeight)
		}
		if tenBit {
			return "scale_cuda=format=p010le"
		}
		return ""
	}
	if targetHeight <= 0 {
		return ""
	}
	return fmt.Sprintf("scale=-2:%d", targetHeight)
}

func wantsNVENC10Bit(task profile.Task, spec profile.TargetProfileSpec) bool {
	if spec.Video.Advanced.TenBit != nil {
		return *spec.Video.Advanced.TenBit
	}
	return task.PreserveHDR10
}

func resolutionQualityValue(height int, q profile.QualityPreset) int {
	if height <= 0 {
		height = 1080
	}
	base := 26
	switch {
	case height <= 360:
		base = 35
	case height <= 480:
		base = 33
	case height <= 720:
		base = 30
	case height <= 1080:
		base = 29
	case height <= 1440:
		base = 27
	}
	switch q {
	case profile.QualityHighQuality:
		return base
	case profile.QualitySmaller:
		return base + 2
	default:
		return base + 1
	}
}

func (NVENCProvider) BuildEncodeArgs(task profile.Task, spec profile.TargetProfileSpec, gpuPipeline bool) []string {
	enc := "hevc_nvenc"
	switch strings.ToLower(task.TargetCodec) {
	case "h264":
		enc = "h264_nvenc"
	case "av1":
		enc = "av1_nvenc"
	}

	cq := resolutionQualityValue(task.TargetHeight, spec.Video.QualityPreset)
	preset := "p5"
	switch spec.Video.QualityPreset {
	case profile.QualitySmaller:
		preset = "p6"
	case profile.QualityHighQuality:
		preset = "p7"
	}
	if spec.Video.Advanced.CQ != nil {
		cq = *spec.Video.Advanced.CQ
	}
	if spec.Video.Advanced.EncoderPreset != "" {
		preset = spec.Video.Advanced.EncoderPreset
	}

	args := []string{"-c:v", enc, "-preset", preset, "-rc", "vbr", "-cq", fmt.Sprintf("%d", cq)}
	// In full-GPU CUDA pipeline mode, pixel format conversion is handled inside scale_cuda
	// (via :format=p010le); passing -pix_fmt p010le inserts a software format filter that fails
	// to link against CUDA hardware frames.
	if !gpuPipeline && wantsNVENC10Bit(task, spec) {
		args = append(args, "-pix_fmt", "p010le")
	}
	if maxKbps := profile.EffectiveMaxBitrateKbps(spec.Video); maxKbps > 0 {
		maxRate := fmt.Sprintf("%dk", maxKbps)
		args = append(args, "-maxrate", maxRate, "-bufsize", fmt.Sprintf("%dk", maxKbps*2))
	}
	return args
}

// CPUProvider implements EncoderProvider for software encoding (libx265, libx264, libsvtav1).
type CPUProvider struct{}

func (CPUProvider) Name() string { return "cpu" }

func (CPUProvider) Detect(_ context.Context, _ string) (Capabilities, error) {
	return Capabilities{Available: true, Codecs: []string{"libx264", "libx265", "libsvtav1"}, MaxSessions: 1}, nil
}

func (CPUProvider) BuildDecodeArgs(_ scanner.ProbeStream, _ bool) ([]string, bool) {
	return nil, false
}

func (CPUProvider) BuildScaleFilter(targetHeight int, _ bool, _ bool) string {
	if targetHeight <= 0 {
		return ""
	}
	return fmt.Sprintf("scale=-2:%d", targetHeight)
}

func (CPUProvider) BuildEncodeArgs(task profile.Task, spec profile.TargetProfileSpec, _ bool) []string {
	enc := "libx265"
	switch strings.ToLower(task.TargetCodec) {
	case "h264":
		enc = "libx264"
	case "av1":
		enc = "libsvtav1"
	}

	crf := resolutionQualityValue(task.TargetHeight, spec.Video.QualityPreset)
	preset := "medium"
	if spec.Video.Advanced.CQ != nil {
		crf = *spec.Video.Advanced.CQ
	}
	if spec.Video.Advanced.EncoderPreset != "" {
		preset = spec.Video.Advanced.EncoderPreset
	}

	args := []string{"-c:v", enc, "-preset", preset, "-crf", fmt.Sprintf("%d", crf)}
	if task.PreserveHDR10 {
		args = append(args, "-pix_fmt", "yuv420p10le")
	}
	if maxKbps := profile.EffectiveMaxBitrateKbps(spec.Video); maxKbps > 0 {
		maxRate := fmt.Sprintf("%dk", maxKbps)
		args = append(args, "-maxrate", maxRate, "-bufsize", fmt.Sprintf("%dk", maxKbps*2))
	}
	return args
}

// StripCUDAOutputFormatFallback checks whether FFmpeg failed due to a mid-stream filter graph
// reconfiguration error while keeping frames on CUDA surfaces (-hwaccel_output_format cuda).
// When true and no CUDA-only video filters (e.g. scale_cuda, tonemap_cuda) are present, it
// returns a copy of args without "-hwaccel_output_format cuda" for a safe retry.
func StripCUDAOutputFormatFallback(args []string, stderrText string) ([]string, bool) {
	if !strings.Contains(stderrText, "Error reinitializing filters") &&
		!strings.Contains(stderrText, "Impossible to convert between the formats supported by the filter") {
		return nil, false
	}
	hasOutputFormatCUDA := false
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-hwaccel_output_format" && args[i+1] == "cuda" {
			hasOutputFormatCUDA = true
		}
		if args[i] == "-vf" && (strings.Contains(args[i+1], "_cuda") || strings.Contains(args[i+1], "hwupload")) {
			return nil, false
		}
	}
	if !hasOutputFormatCUDA {
		return nil, false
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && args[i] == "-hwaccel_output_format" && args[i+1] == "cuda" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out, true
}

// IsNVENCConcurrencyLimitError reports whether FFmpeg stderr indicates the NVIDIA driver's
// concurrent NVENC encode session limit was reached (e.g. consumer GeForce "incompatible client key (21)").
func IsNVENCConcurrencyLimitError(stderrText string) bool {
	low := strings.ToLower(stderrText)
	if strings.Contains(low, "incompatible client key") {
		return true
	}
	return strings.Contains(low, "openencodesessionex failed") && strings.Contains(low, "too many")
}
