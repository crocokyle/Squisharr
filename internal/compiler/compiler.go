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

// Compile merges all diff tasks into a single-pass FFmpeg argument list.
func Compile(
	diff profile.DiffResult,
	spec profile.TargetProfileSpec,
	probe *scanner.ProbeResult,
	provider EncoderProvider,
	inputPath string,
	outputPath string,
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

	if audioTask != nil {
		for _, idx := range audioTask.KeepIndices {
			args = append(args, "-map", fmt.Sprintf("0:%d", idx))
		}
	} else {
		args = append(args, "-map", "0:a?")
	}

	// Subtitles: handle strip_all, keep_langs, and MP4 incompatibility (e.g. PGS/VobSub)
	dropAllSubs := subTask != nil && subTask.StripAll
	if !dropAllSubs {
		if subTask != nil && len(subTask.KeepIndices) > 0 {
			for _, idx := range subTask.KeepIndices {
				if isSubtitleCompatible(probe, idx, ext) {
					args = append(args, "-map", fmt.Sprintf("0:%d", idx))
				}
			}
		} else if ext == "mp4" || ext == "m4v" || hasIncompatibleSubtitles(probe, ext) {
			for _, s := range probe.SubtitleStreams() {
				if isSubtitleCompatible(probe, s.Index, ext) {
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
		if videoTask.TonemapSDR {
			filters = append(filters, "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p")
		}
		tenBit := videoTask.PreserveHDR10
		if spec.Video.Advanced.TenBit != nil {
			tenBit = *spec.Video.Advanced.TenBit
		}
		if sf := provider.BuildScaleFilter(videoTask.TargetHeight, gpuPipe, tenBit); sf != "" {
			filters = append(filters, sf)
		}
		if len(filters) > 0 {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		args = append(args, provider.BuildEncodeArgs(*videoTask, spec, gpuPipe)...)
		if (ext == "mp4" || ext == "m4v") && strings.EqualFold(videoTask.TargetCodec, "hevc") {
			args = append(args, "-tag:v", "hvc1")
		}
	} else {
		args = append(args, "-c:v", "copy")
	}

	// Audio encoding
	if audioTask != nil && audioTask.TargetCodec != "" && audioTask.TargetCodec != "copy" {
		args = append(args, "-c:a", audioTask.TargetCodec)
		if audioTask.MaxChannels > 0 {
			args = append(args, "-ac", fmt.Sprintf("%d", audioTask.MaxChannels))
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

func isSubtitleCompatible(probe *scanner.ProbeResult, streamIdx int, ext string) bool {
	if probe == nil {
		return true
	}
	for _, s := range probe.Streams {
		if s.Index == streamIdx {
			c := strings.TrimSpace(strings.ToLower(s.CodecName))
			if c == "" || c == "none" {
				return false
			}
			if (ext == "mp4" || ext == "m4v") && (c == "hdmv_pgs_subtitle" || c == "dvd_subtitle") {
				return false
			}
		}
	}
	return true
}

func hasIncompatibleSubtitles(probe *scanner.ProbeResult, ext string) bool {
	if probe == nil {
		return false
	}
	for _, s := range probe.SubtitleStreams() {
		if !isSubtitleCompatible(probe, s.Index, ext) {
			return true
		}
	}
	return false
}
