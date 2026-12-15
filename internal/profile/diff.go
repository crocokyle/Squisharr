package profile

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

// TaskType identifies an atomic media transformation step.
type TaskType string

const (
	TaskVideoTranscode  TaskType = "video_transcode"
	TaskAudioFilter     TaskType = "audio_filter"
	TaskSubtitleFilter  TaskType = "subtitle_filter"
	TaskContainerRemux  TaskType = "container_remux"
	TaskSubtitleRemoval TaskType = "subtitle_removal"
)

// IsSubtitleRemovalTaskJSON reports whether taskDiffJSON describes a sidecar subtitle-removal job.
func IsSubtitleRemovalTaskJSON(raw string) bool {
	return strings.Contains(raw, string(TaskSubtitleRemoval))
}

// ExtractSubtitleRegion returns the optional normalized "x,y,w,h" ROI from a subtitle-removal TaskDiffJSON.
func ExtractSubtitleRegion(raw string) string {
	if !IsSubtitleRemovalTaskJSON(raw) {
		return ""
	}
	var tasks []Task
	if err := json.Unmarshal([]byte(raw), &tasks); err != nil {
		return ""
	}
	for _, t := range tasks {
		if t.Type == TaskSubtitleRemoval && strings.TrimSpace(t.SubtitleRegion) != "" {
			return strings.TrimSpace(t.SubtitleRegion)
		}
	}
	return ""
}

// Task represents a single declarative diff item required to reach the TargetProfile.
type Task struct {
	Type             TaskType `json:"type"`
	SourceCodec      string   `json:"source_codec,omitempty"`
	TargetCodec      string   `json:"target_codec,omitempty"`
	TargetHeight     int      `json:"target_height,omitempty"`
	MaxBitrateKbps   int      `json:"max_bitrate_kbps,omitempty"`
	QualityPreset    string   `json:"quality_preset,omitempty"`
	TonemapSDR       bool     `json:"tonemap_sdr,omitempty"`
	PreserveHDR10    bool     `json:"preserve_hdr10,omitempty"`
	KeepIndices      []int    `json:"keep_indices,omitempty"`
	MaxChannels      int      `json:"max_channels,omitempty"`
	LanguageFiltered bool     `json:"language_filtered,omitempty"`
	TargetFormat     string   `json:"target_format,omitempty"`
	StripAll         bool     `json:"strip_all,omitempty"`
	SubtitleRegion   string   `json:"subtitle_region,omitempty"`
}

// DiffResult holds the evaluation outcome of a file against a TargetProfile.
type DiffResult struct {
	Compliant       bool          `json:"compliant"`
	Tasks           []Task        `json:"tasks"`
	Warnings        []string      `json:"warnings,omitempty"`
	WorkerType      db.WorkerType `json:"worker_type"`
	TargetContainer string        `json:"target_container,omitempty"`
}

// Evaluate compares probe metadata for filePath against spec and produces a DiffResult.
func Evaluate(spec TargetProfileSpec, probe *scanner.ProbeResult, filePath string) DiffResult {
	res := DiffResult{
		Compliant:  true,
		WorkerType: db.WorkerIO,
	}
	if probe == nil {
		return res
	}

	currentExt := strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), ".")
	targetContainer := currentExt
	if spec.Container.Mode != ModeIgnore && spec.Container.Target != "" {
		want := strings.ToLower(spec.Container.Target)
		if currentExt != want {
			res.Compliant = false
			targetContainer = want
			res.Tasks = append(res.Tasks, Task{
				Type:         TaskContainerRemux,
				TargetFormat: want,
			})
		}
	}
	res.TargetContainer = targetContainer

	// Evaluate video stream(s)
	videos := probe.VideoStreams()
	if len(videos) > 0 {
		v := videos[0]
		needVideoTranscode := false
		sourceCodec := strings.ToLower(v.CodecName)
		targetCodec := sourceCodec
		targetHeight := 0
		maxBitrateCap := 0
		tonemapSDR := false
		preserveHDR10 := v.IsHDR() && spec.Video.HDRMode == HDRPreserve

		if spec.Video.Mode != ModeIgnore && len(spec.Video.Codecs) > 0 {
			if !containsFold(spec.Video.Codecs, v.CodecName) {
				needVideoTranscode = true
				targetCodec = strings.ToLower(spec.Video.Codecs[0])
			}
		}

		if spec.Resolution.Operator != ResIgnore && spec.Resolution.Height > 0 && v.Height > 0 {
			switch spec.Resolution.Operator {
			case ResLTE:
				if v.Height > spec.Resolution.Height {
					needVideoTranscode = true
					targetHeight = spec.Resolution.Height
				}
			case ResGTE:
				if v.Height < spec.Resolution.Height {
					needVideoTranscode = true
					targetHeight = spec.Resolution.Height
				}
			case ResEQ:
				if v.Height != spec.Resolution.Height {
					needVideoTranscode = true
					targetHeight = spec.Resolution.Height
				}
			}
		}

		if v.DolbyVisionProfile() == 5 && spec.Video.ConvertDVProfile5 {
			needVideoTranscode = true
			tonemapSDR = true
			preserveHDR10 = false
		} else if v.IsHDR() && spec.Video.HDRMode == HDRTonemapSDR {
			needVideoTranscode = true
			tonemapSDR = true
			preserveHDR10 = false
		}

		if maxKbps := EffectiveMaxBitrateKbps(spec.Video); maxKbps > 0 {
			// Allow 15% VBR headroom so files encoded near -maxrate don't re-trigger on rescan.
			thresholdKbps := int(float64(maxKbps) * 1.15)
			if v.BitrateKbps(probe.Format.BitRate) > thresholdKbps {
				needVideoTranscode = true
				maxBitrateCap = maxKbps
			}
		}

		if needVideoTranscode {
			res.Compliant = false
			res.WorkerType = db.WorkerGPU
			res.Tasks = append(res.Tasks, Task{
				Type:           TaskVideoTranscode,
				SourceCodec:    sourceCodec,
				TargetCodec:    targetCodec,
				TargetHeight:   targetHeight,
				MaxBitrateKbps: maxBitrateCap,
				QualityPreset:  string(spec.Video.QualityPreset),
				TonemapSDR:     tonemapSDR,
				PreserveHDR10:  preserveHDR10,
			})
		}
	}

	// Evaluate audio streams with language safety fallback
	audios := probe.AudioStreams()
	if len(audios) > 0 {
		keepIndices := make([]int, 0, len(audios))
		droppedAny := false
		needAudioTranscode := false
		needChannelDownmix := false

		if len(spec.Audio.KeepLanguages) > 0 {
			for _, a := range audios {
				if containsFold(spec.Audio.KeepLanguages, a.Language()) {
					keepIndices = append(keepIndices, a.Index)
				} else {
					droppedAny = true
				}
			}
			// Safety fallback: never strip all audio if zero tracks match.
			if len(keepIndices) == 0 {
				res.Warnings = append(res.Warnings, "audio language filter matched zero tracks; keeping original audio")
				droppedAny = false
				for _, a := range audios {
					keepIndices = append(keepIndices, a.Index)
				}
			}
		} else {
			for _, a := range audios {
				keepIndices = append(keepIndices, a.Index)
			}
		}

		for _, a := range audios {
			if !slices.Contains(keepIndices, a.Index) {
				continue
			}
			if spec.Audio.Codec != "" && spec.Audio.Codec != "ignore" && spec.Audio.Codec != "copy" {
				if !strings.EqualFold(a.CodecName, spec.Audio.Codec) {
					needAudioTranscode = true
				}
			}
			if spec.Audio.MaxChannels > 0 && a.Channels > spec.Audio.MaxChannels {
				needAudioTranscode = true
				needChannelDownmix = true
			}
		}

		if droppedAny || needAudioTranscode {
			res.Compliant = false
			if needAudioTranscode && res.WorkerType == db.WorkerIO {
				res.WorkerType = db.WorkerCPU
			}
			codec := "copy"
			if needAudioTranscode && spec.Audio.Codec != "" && spec.Audio.Codec != "ignore" {
				codec = spec.Audio.Codec
			}
			maxCh := 0
			if needChannelDownmix {
				maxCh = spec.Audio.MaxChannels
			}
			res.Tasks = append(res.Tasks, Task{
				Type:             TaskAudioFilter,
				KeepIndices:      keepIndices,
				TargetCodec:      codec,
				MaxChannels:      maxCh,
				LanguageFiltered: droppedAny,
			})
		}
	}

	// Evaluate subtitle streams
	subs := probe.SubtitleStreams()
	if len(subs) > 0 {
		switch spec.Subtitles.Mode {
		case SubStripAll:
			res.Compliant = false
			res.Tasks = append(res.Tasks, Task{
				Type:     TaskSubtitleFilter,
				StripAll: true,
			})
		case SubKeepLangs:
			if len(spec.Subtitles.KeepLanguages) > 0 {
				var keep []int
				dropped := false
				for _, s := range subs {
					if isUnsupportedSubtitleCodec(s.CodecName) {
						dropped = true
						continue
					}
					if containsFold(spec.Subtitles.KeepLanguages, s.Language()) {
						keep = append(keep, s.Index)
					} else {
						dropped = true
					}
				}
				if dropped {
					res.Compliant = false
					res.Tasks = append(res.Tasks, Task{
						Type:         TaskSubtitleFilter,
						KeepIndices:  keep,
						TargetFormat: spec.Subtitles.TargetFormat,
						StripAll:     len(keep) == 0,
					})
				}
			}
		}
	}

	return res
}

func isUnsupportedSubtitleCodec(codec string) bool {
	c := strings.TrimSpace(strings.ToLower(codec))
	return c == "" || c == "none"
}

func containsFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}
