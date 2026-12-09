package profile

import "encoding/json"

// MatchMode defines declarative matching semantics ("I don't care", "Any of", "All of").
type MatchMode string

const (
	ModeIgnore MatchMode = "ignore"
	ModeAnyOf  MatchMode = "any_of"
	ModeAllOf  MatchMode = "all_of"
)

// QualityPreset maps user-friendly quality names to encoder CQ/CRF settings.
type QualityPreset string

const (
	QualitySmaller     QualityPreset = "smaller"
	QualityBalanced    QualityPreset = "balanced"
	QualityHighQuality QualityPreset = "high_quality"
)

// HDRMode controls how HDR10/Dolby Vision streams are handled during video transcode.
type HDRMode string

const (
	HDRPreserve   HDRMode = "preserve"
	HDRTonemapSDR HDRMode = "tonemap_sdr"
	HDRIgnore     HDRMode = "ignore"
)

// ResolutionOp defines height comparison operators.
type ResolutionOp string

const (
	ResIgnore ResolutionOp = "ignore"
	ResLTE    ResolutionOp = "lte"
	ResGTE    ResolutionOp = "gte"
	ResEQ     ResolutionOp = "eq"
)

// SubtitleMode controls subtitle stream handling.
type SubtitleMode string

const (
	SubIgnore    SubtitleMode = "ignore"
	SubKeepLangs SubtitleMode = "keep_langs"
	SubStripAll  SubtitleMode = "strip_all"
)

// TargetProfileSpec is the declarative desired-state configuration for a library.
type TargetProfileSpec struct {
	Container  ContainerSpec  `json:"container"`
	Video      VideoSpec      `json:"video"`
	Resolution ResolutionSpec `json:"resolution"`
	Audio      AudioSpec      `json:"audio"`
	Subtitles  SubtitleSpec   `json:"subtitles"`
	Guardrail  GuardrailSpec  `json:"guardrail"`
	Scheduling SchedulingSpec `json:"scheduling"`
}

type SchedulingSpec struct {
	AllowCPUForGPU bool `json:"allow_cpu_for_gpu"`
	AllowGPUForCPU bool `json:"allow_gpu_for_cpu"`
}

type ContainerSpec struct {
	Mode          MatchMode `json:"mode"`
	Target        string    `json:"target"` // e.g., "mkv", "mp4", "m4v", "webm", "mov"
	StripMetadata bool      `json:"strip_metadata,omitempty"`
	StripChapters bool      `json:"strip_chapters,omitempty"`
}

type VideoSpec struct {
	Mode              MatchMode     `json:"mode"`
	Codecs            []string      `json:"codecs"` // e.g., ["hevc", "av1"]
	QualityPreset     QualityPreset `json:"quality_preset"`
	HDRMode           HDRMode       `json:"hdr_mode"`
	ConvertDVProfile5 bool          `json:"convert_dv_profile5"`
	Advanced          VideoAdvanced `json:"advanced"`
}

type VideoAdvanced struct {
	CQ             *int   `json:"cq,omitempty"`
	EncoderPreset  string `json:"encoder_preset,omitempty"`
	TenBit         *bool  `json:"ten_bit,omitempty"`
	MaxBitrateKbps *int   `json:"max_bitrate_kbps,omitempty"`
}

type ResolutionSpec struct {
	Operator ResolutionOp `json:"operator"`
	Height   int          `json:"height"` // e.g., 2160, 1080, 720
}

type AudioSpec struct {
	KeepLanguages []string `json:"keep_languages"` // empty = I don't care
	Codec         string   `json:"codec"`          // "", "copy", "aac", "eac3", "opus"
	MaxChannels   int      `json:"max_channels"`   // 0 = ignore, e.g., 6 (5.1) or 2 (stereo)
}

type SubtitleSpec struct {
	Mode          SubtitleMode `json:"mode"`
	KeepLanguages []string     `json:"keep_languages"`
	TargetFormat  string       `json:"target_format"` // "", "copy", "mov_text", "srt"
}

type GuardrailSpec struct {
	RequireSmaller bool    `json:"require_smaller"`
	MaxSizeRatio   float64 `json:"max_size_ratio"` // e.g., 0.98
}

// ParseSpec parses a TargetProfileSpec from JSON, applying safe defaults.
func ParseSpec(raw string) (TargetProfileSpec, error) {
	spec := TargetProfileSpec{
		Container:  ContainerSpec{Mode: ModeIgnore},
		Video:      VideoSpec{Mode: ModeIgnore, QualityPreset: QualityBalanced, HDRMode: HDRPreserve, ConvertDVProfile5: true},
		Resolution: ResolutionSpec{Operator: ResIgnore},
		Subtitles:  SubtitleSpec{Mode: SubIgnore},
		Guardrail:  GuardrailSpec{MaxSizeRatio: 0.98},
	}
	if raw == "" || raw == "{}" {
		return spec, nil
	}
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		return spec, err
	}
	if spec.Guardrail.MaxSizeRatio <= 0 || spec.Guardrail.MaxSizeRatio > 10.0 {
		spec.Guardrail.MaxSizeRatio = 0.98
	}
	if spec.Video.QualityPreset == "" {
		spec.Video.QualityPreset = QualityBalanced
	}
	return spec, nil
}

// DefaultMaxBitrateKbps returns a generous default max bitrate (in kbps) for each quality preset.
func DefaultMaxBitrateKbps(q QualityPreset) int {
	switch q {
	case QualitySmaller:
		return 12000
	case QualityHighQuality:
		return 28000
	default:
		return 18000
	}
}

// EffectiveMaxBitrateKbps returns the configured MaxBitrateKbps override if set
// (including 0 for unlimited), or the quality preset's default cap otherwise.
func EffectiveMaxBitrateKbps(v VideoSpec) int {
	if v.Advanced.MaxBitrateKbps != nil {
		return *v.Advanced.MaxBitrateKbps
	}
	return DefaultMaxBitrateKbps(v.QualityPreset)
}
