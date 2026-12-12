package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ProbeResult represents the JSON output of ffprobe -show_format -show_streams.
type ProbeResult struct {
	Format  ProbeFormat   `json:"format"`
	Streams []ProbeStream `json:"streams"`
}

// ProbeFormat holds container-level metadata from ffprobe.
type ProbeFormat struct {
	Filename   string `json:"filename"`
	FormatName string `json:"format_name"`
	Duration   string `json:"duration"`
	Size       string `json:"size"`
	BitRate    string `json:"bit_rate"`
}

// ProbeStream holds stream-level metadata for video, audio, and subtitle streams.
type ProbeStream struct {
	Index          int               `json:"index"`
	CodecName      string            `json:"codec_name"`
	CodecType      string            `json:"codec_type"`
	CodecTagString string            `json:"codec_tag_string"`
	BitRate        string            `json:"bit_rate"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	Duration       string            `json:"duration"`
	PixFmt         string            `json:"pix_fmt"`
	ColorSpace     string            `json:"color_space"`
	ColorTransfer  string            `json:"color_transfer"`
	ColorPrimaries string            `json:"color_primaries"`
	Channels       int               `json:"channels"`
	ChannelLayout  string            `json:"channel_layout"`
	Tags           map[string]string `json:"tags"`
	SideDataList   []SideData        `json:"side_data_list"`
}

// SideData captures stream side-data such as Dolby Vision configuration records.
type SideData struct {
	SideDataType string `json:"side_data_type"`
	DVProfile    int    `json:"dv_profile"`
}

// Probe executes ffprobe on filePath and returns the parsed ProbeResult and raw JSON.
func Probe(ctx context.Context, ffprobePath, filePath string) (*ProbeResult, string, error) {
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		probeCtx,
		ffprobePath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		filePath,
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, "", fmt.Errorf("ffprobe %q: %w (stderr: %s)", filePath, err, strings.TrimSpace(stderr.String()))
	}

	raw := stdout.String()
	var res ProbeResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return nil, "", fmt.Errorf("parse ffprobe json: %w", err)
	}
	return &res, raw, nil
}

// DurationSeconds parses the container duration in seconds.
func (p *ProbeResult) DurationSeconds() float64 {
	if p == nil || p.Format.Duration == "" {
		return 0
	}
	v, _ := strconv.ParseFloat(p.Format.Duration, 64)
	return v
}

// VideoDurationSeconds returns the primary video stream's duration in seconds
// (handling MKV DURATION tags where subtitle tracks extend past the video),
// falling back to container DurationSeconds() if unavailable.
func (p *ProbeResult) VideoDurationSeconds() float64 {
	if p == nil {
		return 0
	}
	if vs := p.VideoStreams(); len(vs) > 0 {
		v := vs[0]
		if v.Duration != "" {
			if d, err := strconv.ParseFloat(strings.TrimSpace(v.Duration), 64); err == nil && d > 0 {
				return d
			}
		}
		for _, k := range []string{"DURATION", "duration"} {
			if raw := strings.TrimSpace(v.Tags[k]); raw != "" {
				if d := parseClockDuration(raw); d > 0 {
					return d
				}
			}
		}
		for k, rawVal := range v.Tags {
			if strings.HasPrefix(strings.ToUpper(k), "DURATION-") {
				if d := parseClockDuration(strings.TrimSpace(rawVal)); d > 0 {
					return d
				}
			}
		}
	}
	return p.DurationSeconds()
}

func parseClockDuration(raw string) float64 {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		v, _ := strconv.ParseFloat(raw, 64)
		return v
	}
	h, err1 := strconv.ParseFloat(parts[0], 64)
	m, err2 := strconv.ParseFloat(parts[1], 64)
	s, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0
	}
	return h*3600 + m*60 + s
}

// BitrateKbps returns the stream's bitrate in kbps, falling back to MKV BPS tags and container bitrate.
func (s *ProbeStream) BitrateKbps(formatBitRate string) int {
	if s == nil {
		return 0
	}
	for _, raw := range []string{s.BitRate, s.Tags["BPS"], s.Tags["bps"], formatBitRate} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if bps, err := strconv.ParseInt(raw, 10, 64); err == nil && bps > 0 {
			return int(bps / 1000)
		}
	}
	return 0
}

// VideoStreams returns all video streams in index order.
func (p *ProbeResult) VideoStreams() []ProbeStream {
	return p.streamsByType("video")
}

// AudioStreams returns all audio streams in index order.
func (p *ProbeResult) AudioStreams() []ProbeStream {
	return p.streamsByType("audio")
}

// SubtitleStreams returns all subtitle streams in index order.
func (p *ProbeResult) SubtitleStreams() []ProbeStream {
	return p.streamsByType("subtitle")
}

func (p *ProbeResult) streamsByType(kind string) []ProbeStream {
	var out []ProbeStream
	if p == nil {
		return out
	}
	for _, s := range p.Streams {
		if strings.EqualFold(s.CodecType, kind) {
			out = append(out, s)
		}
	}
	return out
}

// Language returns the lowercased language tag (e.g. "eng") or "und" if missing.
func (s ProbeStream) Language() string {
	for k, v := range s.Tags {
		if strings.EqualFold(k, "language") && strings.TrimSpace(v) != "" {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return "und"
}

// IsHDR returns true if the stream uses HDR transfer characteristics (PQ/HLG) or Dolby Vision.
func (s ProbeStream) IsHDR() bool {
	ct := strings.ToLower(s.ColorTransfer)
	if ct == "smpte2084" || ct == "arib-std-b67" {
		return true
	}
	return s.DolbyVisionProfile() > 0
}

// DolbyVisionProfile returns the DV profile number (e.g., 5, 7, 8) or 0 if not Dolby Vision.
func (s ProbeStream) DolbyVisionProfile() int {
	for _, sd := range s.SideDataList {
		if sd.DVProfile > 0 {
			return sd.DVProfile
		}
		if strings.Contains(strings.ToLower(sd.SideDataType), "dovi") && sd.DVProfile > 0 {
			return sd.DVProfile
		}
	}
	return 0
}
