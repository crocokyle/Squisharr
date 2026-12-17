package compiler

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

// CompiledCommand represents the single-pass FFmpeg invocation compiled from a DiffResult.
type CompiledCommand struct {
	Args         []string
	WorkerType   db.WorkerType
	OutputExt    string
	PipelineMode string // "gpu", "hybrid", "cpu", "io"
}

// CompileOptions configures optional runtime-probed acceleration features.
type CompileOptions struct {
	UseOpenCLTonemap bool
}

// Compile merges all diff tasks into a single-pass FFmpeg argument list.
func Compile(
	diff profile.DiffResult,
	spec profile.TargetProfileSpec,
	probe *scanner.ProbeResult,
	provider EncoderProvider,
	inputPath string,
	outputPath string,
) CompiledCommand {
	return CompileWithOptions(diff, spec, probe, provider, inputPath, outputPath, CompileOptions{})
}

// CompileWithOptions merges all diff tasks into a single-pass FFmpeg argument list with optional acceleration flags.
func CompileWithOptions(
	diff profile.DiffResult,
	spec profile.TargetProfileSpec,
	probe *scanner.ProbeResult,
	provider EncoderProvider,
	inputPath string,
	outputPath string,
	opts CompileOptions,
) CompiledCommand {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(outputPath)), ".")
	if diff.TargetContainer != "" {
		ext = diff.TargetContainer
	}

	var videoTask *profile.Task
	var audioTask *profile.Task
	var subTask *profile.Task
	for i := range diff.Tasks {
		switch diff.Tasks[i].Type {
		case profile.TaskVideoTranscode:
			videoTask = &diff.Tasks[i]
		case profile.TaskAudioFilter:
			audioTask = &diff.Tasks[i]
		case profile.TaskSubtitleFilter:
			subTask = &diff.Tasks[i]
		}
	}

	args := []string{"-y", "-hide_banner", "-stats_period", "0.5"}
	pipelineMode := string(diff.WorkerType)

	isDV5 := probe != nil && len(probe.VideoStreams()) > 0 && probe.VideoStreams()[0].DolbyVisionProfile() == 5
	useOpenCL := opts.UseOpenCLTonemap && videoTask != nil && videoTask.TonemapSDR && !isDV5
	if useOpenCL {
		args = append(args, "-init_hw_device", "opencl=ocl:0", "-filter_hw_device", "ocl")
	}

	// Decode args (GPU vs Hybrid)
	if videoTask != nil && provider != nil && probe != nil && len(probe.VideoStreams()) > 0 {
		decArgs, gpuPipe := provider.BuildDecodeArgs(probe.VideoStreams()[0], videoTask.TonemapSDR)
		args = append(args, decArgs...)
		if provider.Name() == "nvenc" {
			if gpuPipe {
				pipelineMode = "gpu"
			} else {
				pipelineMode = "hybrid"
			}
		} else {
			pipelineMode = "cpu"
		}
	}

	args = append(args, "-i", inputPath)

	// Stream mapping
	args = append(args, "-map", "0:v:0?")

	var mappedAudio []scanner.ProbeStream
	if audioTask != nil {
		for _, idx := range audioTask.KeepIndices {
			args = append(args, "-map", fmt.Sprintf("0:%d", idx))
			if s, ok := findStreamByIndex(probe, idx); ok {
				mappedAudio = append(mappedAudio, s)
			}
		}
	} else {
		args = append(args, "-map", "0:a?")
		if probe != nil {
			mappedAudio = probe.AudioStreams()
		}
	}

	// Subtitles: handle strip_all, keep_langs, and container/text-encoder incompatibility (e.g. PGS/VobSub/DVB).
	dropAllSubs := subTask != nil && subTask.StripAll
	targetSubText := ext == "mp4" || ext == "m4v" || (subTask != nil && subTask.TargetFormat != "" && subTask.TargetFormat != "copy")
	if !dropAllSubs {
		if subTask != nil && len(subTask.KeepIndices) > 0 {
			for _, idx := range subTask.KeepIndices {
				if isSubtitleCompatible(probe, idx, targetSubText) {
					args = append(args, "-map", fmt.Sprintf("0:%d", idx))
				}
			}
		} else if targetSubText || hasIncompatibleSubtitles(probe, targetSubText) {
			for _, s := range probe.SubtitleStreams() {
				if isSubtitleCompatible(probe, s.Index, targetSubText) {
					args = append(args, "-map", fmt.Sprintf("0:%d", s.Index))
				}
			}
		} else {
			args = append(args, "-map", "0:s?")
		}
	}

	// Video encoding & filters
	if videoTask != nil && provider != nil {
		gpuPipe := pipelineMode == "gpu"
		var filters []string
		tenBit := videoTask.PreserveHDR10
		if spec.Video.Advanced.TenBit != nil {
			tenBit = *spec.Video.Advanced.TenBit
		}
		sf := provider.BuildScaleFilter(videoTask.TargetHeight, gpuPipe, tenBit)
		if videoTask.TonemapSDR {
			// When downscaling + tonemapping, scale after setparams but before
			// linear float conversion/tonemap so we process ~4x fewer pixels on 4K->1080p.
			preScale := ""
			postScale := sf
			if sf != "" && videoTask.TargetHeight > 0 {
				srcHeight := 0
				if probe != nil && len(probe.VideoStreams()) > 0 {
					srcHeight = probe.VideoStreams()[0].Height
				}
				if srcHeight == 0 || srcHeight > videoTask.TargetHeight {
					preScale = sf
					postScale = ""
				}
			}
			filters = append(filters, buildTonemapFilter(probe, preScale, useOpenCL))
			if postScale != "" {
				filters = append(filters, postScale)
			}
		} else if sf != "" {
			filters = append(filters, sf)
		}
		if provider.Name() == "nvenc" && !gpuPipe && !videoTask.TonemapSDR && probe != nil && len(probe.VideoStreams()) > 0 {
			srcPix := strings.ToLower(probe.VideoStreams()[0].PixFmt)
			srcCodec := strings.ToLower(probe.VideoStreams()[0].CodecName)
			if strings.Contains(srcPix, "444") || strings.Contains(srcPix, "422") || (srcCodec == "h264" && strings.Contains(srcPix, "10")) {
				if tenBit {
					filters = append(filters, "format=p010le")
				} else {
					filters = append(filters, "format=nv12")
				}
			}
		}
		if len(filters) > 0 {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		taskForEnc := *videoTask
		if taskForEnc.TargetHeight <= 0 {
			if probe != nil && len(probe.VideoStreams()) > 0 && probe.VideoStreams()[0].Height > 0 {
				taskForEnc.TargetHeight = probe.VideoStreams()[0].Height
			} else if spec.Resolution.Operator != profile.ResIgnore && spec.Resolution.Height > 0 {
				taskForEnc.TargetHeight = spec.Resolution.Height
			} else {
				taskForEnc.TargetHeight = 1080
			}
		}
		args = append(args, provider.BuildEncodeArgs(taskForEnc, spec, gpuPipe)...)
		if (ext == "mp4" || ext == "m4v") && strings.EqualFold(videoTask.TargetCodec, "hevc") {
			args = append(args, "-tag:v", "hvc1")
		}
	} else {
		args = append(args, "-c:v", "copy")
	}

	// Audio encoding
	if audioTask != nil && audioTask.TargetCodec != "" && audioTask.TargetCodec != "copy" {
		args = append(args, "-c:a", audioTask.TargetCodec)
		maxCh := audioTask.MaxChannels
		codecLower := strings.ToLower(audioTask.TargetCodec)
		if codecLower == "aac" {
			// Normalize unspecified channel layouts (e.g. "6 channels") so native FFmpeg AAC doesn't reject them.
			args = append(args, "-af", "aformat=channel_layouts=mono|stereo|5.1|5.1(side)|7.1")
		}
		// FFmpeg's ac3/eac3 encoders only support up to 6 channels (5.1).
		if (codecLower == "ac3" || codecLower == "eac3") && (maxCh == 0 || maxCh > 6) {
			maxCh = 6
		}
		if maxCh > 0 {
			if len(mappedAudio) > 0 {
				// Downmix only streams that exceed maxCh so 2.0 stereo tracks are never upmixed.
				for outIdx, s := range mappedAudio {
					if s.Channels > maxCh {
						args = append(args, fmt.Sprintf("-ac:a:%d", outIdx), fmt.Sprintf("%d", maxCh))
					}
				}
			} else {
				args = append(args, "-ac", fmt.Sprintf("%d", maxCh))
			}
		}
	} else {
		args = append(args, "-c:a", "copy")
	}

	// Subtitle encoding
	if !dropAllSubs {
		if ext == "mp4" || ext == "m4v" {
			args = append(args, "-c:s", "mov_text")
		} else if subTask != nil && subTask.TargetFormat != "" && subTask.TargetFormat != "copy" {
			args = append(args, "-c:s", subTask.TargetFormat)
		} else if hasSubtitleCodec(probe, "mov_text") {
			// MKV/WebM cannot stream-copy MP4 mov_text; convert to SRT.
			args = append(args, "-c:s", "srt")
		} else {
			args = append(args, "-c:s", "copy")
		}
	}

	// Container flags
	if spec.Container.StripMetadata {
		args = append(args, "-map_metadata", "-1")
	}
	if spec.Container.StripChapters {
		args = append(args, "-map_chapters", "-1")
	}
	if ext == "mp4" || ext == "m4v" {
		args = append(args, "-movflags", "+faststart")
	}

	args = append(args, outputPath)
	return CompiledCommand{
		Args:         args,
		WorkerType:   diff.WorkerType,
		OutputExt:    ext,
		PipelineMode: pipelineMode,
	}
}

func hasSubtitleCodec(probe *scanner.ProbeResult, codec string) bool {
	if probe == nil {
		return false
	}
	for _, s := range probe.SubtitleStreams() {
		if strings.EqualFold(s.CodecName, codec) {
			return true
		}
	}
	return false
}

func buildTonemapFilter(probe *scanner.ProbeResult, preScaleFilter string, useOpenCL bool) string {
	primaries := "bt2020"
	transfer := "smpte2084"
	colorspace := "bt2020nc"
	if probe != nil {
		if vs := probe.VideoStreams(); len(vs) > 0 {
			if p := normalizeColorTag(vs[0].ColorPrimaries); p != "" {
				primaries = p
			}
			if t := normalizeColorTag(vs[0].ColorTransfer); t != "" {
				transfer = t
			}
			if c := normalizeColorTag(vs[0].ColorSpace); c != "" {
				colorspace = c
			}
		}
	}
	scalePart := ""
	if preScaleFilter != "" {
		scalePart = preScaleFilter + ","
	}
	if useOpenCL {
		return fmt.Sprintf(
			"setparams=color_primaries=%s:color_trc=%s:colorspace=%s:range=tv,%shwupload,tonemap_opencl=tonemap=hable:desat=0:format=nv12,hwdownload,format=nv12",
			primaries, transfer, colorspace, scalePart,
		)
	}
	return fmt.Sprintf(
		"setparams=color_primaries=%s:color_trc=%s:colorspace=%s:range=tv,%szscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p",
		primaries, transfer, colorspace, scalePart,
	)
}

func normalizeColorTag(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" || s == "unknown" || s == "unspecified" || s == "reserved" {
		return ""
	}
	return s
}

func findStreamByIndex(probe *scanner.ProbeResult, idx int) (scanner.ProbeStream, bool) {
	if probe == nil {
		return scanner.ProbeStream{}, false
	}
	for _, s := range probe.Streams {
		if s.Index == idx {
			return s, true
		}
	}
	return scanner.ProbeStream{}, false
}

func isSubtitleCompatible(probe *scanner.ProbeResult, streamIdx int, targetText bool) bool {
	if probe == nil {
		return true
	}
	for _, s := range probe.Streams {
		if s.Index == streamIdx {
			c := strings.TrimSpace(strings.ToLower(s.CodecName))
			if c == "" || c == "none" {
				return false
			}
			if targetText && (c == "hdmv_pgs_subtitle" || c == "dvd_subtitle" || c == "dvb_subtitle") {
				return false
			}
		}
	}
	return true
}

func hasIncompatibleSubtitles(probe *scanner.ProbeResult, targetText bool) bool {
	if probe == nil {
		return false
	}
	for _, s := range probe.SubtitleStreams() {
		if !isSubtitleCompatible(probe, s.Index, targetText) {
			return true
		}
	}
	return false
}
