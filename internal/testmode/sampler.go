package testmode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

// FeatureSignature captures the 6-tuple diversity signature for a media file.
type FeatureSignature struct {
	Container    string `json:"container"`
	VideoCodec   string `json:"video_codec"`
	HeightBucket string `json:"height_bucket"`
	DynamicRange string `json:"dynamic_range"`
	AudioCodec   string `json:"audio_codec"`
	SubType      string `json:"sub_type"`
}

func (f FeatureSignature) Key() string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s", f.Container, f.VideoCodec, f.HeightBucket, f.DynamicRange, f.AudioCodec, f.SubType)
}

func (f FeatureSignature) Distance(other FeatureSignature) int {
	d := 0
	if f.Container != other.Container {
		d++
	}
	if f.VideoCodec != other.VideoCodec {
		d++
	}
	if f.HeightBucket != other.HeightBucket {
		d++
	}
	if f.DynamicRange != other.DynamicRange {
		d++
	}
	if f.AudioCodec != other.AudioCodec {
		d++
	}
	if f.SubType != other.SubType {
		d++
	}
	return d
}

// ComputeSignature builds a FeatureSignature from a file path and its FFprobe result.
func ComputeSignature(path string, probe *scanner.ProbeResult) FeatureSignature {
	sig := FeatureSignature{
		Container:    strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
		VideoCodec:   "none",
		HeightBucket: "unknown",
		DynamicRange: "sdr",
		AudioCodec:   "none",
		SubType:      "none",
	}
	if probe == nil {
		return sig
	}
	if vs := probe.VideoStreams(); len(vs) > 0 {
		v := vs[0]
		sig.VideoCodec = strings.ToLower(v.CodecName)
		switch {
		case v.Height >= 2160:
			sig.HeightBucket = "2160p+"
		case v.Height >= 1080:
			sig.HeightBucket = "1080p"
		case v.Height >= 720:
			sig.HeightBucket = "720p"
		case v.Height > 0:
			sig.HeightBucket = "sd"
		}
		if v.DolbyVisionProfile() > 0 {
			sig.DynamicRange = fmt.Sprintf("dv%d", v.DolbyVisionProfile())
		} else if v.IsHDR() {
			sig.DynamicRange = "hdr"
		}
	}
	if as := probe.AudioStreams(); len(as) > 0 {
		sig.AudioCodec = strings.ToLower(as[0].CodecName)
	}
	if ss := probe.SubtitleStreams(); len(ss) > 0 {
		sig.SubType = strings.ToLower(ss[0].CodecName)
	}
	return sig
}

// Candidate pairs a MediaFile with its parsed ProbeResult and FeatureSignature.
type Candidate struct {
	File      db.MediaFile
	Probe     scanner.ProbeResult
	Signature FeatureSignature
}

// CountUniqueSignatures returns the number of unique FeatureSignatures and total probed files.
func CountUniqueSignatures(files []db.MediaFile) (uniqueCount int, probedCount int) {
	seen := make(map[string]bool)
	for _, mf := range files {
		if mf.FFprobeJSON == "" {
			continue
		}
		var pr scanner.ProbeResult
		if err := json.Unmarshal([]byte(mf.FFprobeJSON), &pr); err != nil {
			continue
		}
		probedCount++
		seen[ComputeSignature(mf.Path, &pr).Key()] = true
	}
	return len(seen), probedCount
}

// SelectOnePerSignature groups files by unique FeatureSignature and picks one file
// for each unique signature (ordered by farthest-point diversity), skipping any file ID in excludeIDs.
func SelectOnePerSignature(files []db.MediaFile, excludeIDs []int64) []Candidate {
	clusters := make(map[string][]Candidate)
	var clusterKeys []string

	for _, mf := range files {
		if slices.Contains(excludeIDs, mf.ID) || mf.FFprobeJSON == "" {
			continue
		}
		var pr scanner.ProbeResult
		if err := json.Unmarshal([]byte(mf.FFprobeJSON), &pr); err != nil {
			continue
		}
		sig := ComputeSignature(mf.Path, &pr)
		key := sig.Key()
		if _, exists := clusters[key]; !exists {
			clusterKeys = append(clusterKeys, key)
		}
		clusters[key] = append(clusters[key], Candidate{File: mf, Probe: pr, Signature: sig})
	}

	if len(clusterKeys) == 0 {
		return nil
	}
	slices.Sort(clusterKeys)

	// Pick one representative from every unique signature cluster, ordered by farthest-point diversity.
	selected := make([]Candidate, 0, len(clusterKeys))
	usedClusters := make(map[string]bool, len(clusterKeys))

	firstKey := clusterKeys[0]
	selected = append(selected, clusters[firstKey][0])
	usedClusters[firstKey] = true

	for len(selected) < len(clusterKeys) {
		bestKey := ""
		bestDist := -1
		for _, k := range clusterKeys {
			if usedClusters[k] {
				continue
			}
			candSig := clusters[k][0].Signature
			minDist := 100
			for _, sel := range selected {
				if d := candSig.Distance(sel.Signature); d < minDist {
					minDist = d
				}
			}
			if minDist > bestDist {
				bestDist = minDist
				bestKey = k
			}
		}
		if bestKey == "" {
			break
		}
		selected = append(selected, clusters[bestKey][0])
		usedClusters[bestKey] = true
	}

	return selected
}

// SampleResult holds the side-by-side comparison for one Test Mode sample.
type SampleResult struct {
	FileID        int64            `json:"file_id"`
	InputPath     string           `json:"input_path"`
	OutputPath    string           `json:"output_path"`
	Signature     FeatureSignature `json:"signature"`
	OriginalBytes int64            `json:"original_bytes"`
	OutputBytes   int64            `json:"output_bytes"`
	DurationSec   float64          `json:"duration_sec"`
	ElapsedMS     int64            `json:"elapsed_ms"`
	FFmpegCommand string           `json:"ffmpeg_command"`
	Tasks         []profile.Task   `json:"tasks"`
	Error         string           `json:"error,omitempty"`
}

// RunSamples executes non-destructive test transcodes into outputDir.
func RunSamples(
	ctx context.Context,
	candidates []Candidate,
	spec profile.TargetProfileSpec,
	enc compiler.EncoderProvider,
	ffmpegPath string,
	outputDir string,
) ([]SampleResult, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, fmt.Errorf("create test output dir: %w", err)
	}

	results := make([]SampleResult, 0, len(candidates))
	for _, c := range candidates {
		diff := profile.Evaluate(spec, &c.Probe, c.File.Path)
		base := strings.TrimSuffix(filepath.Base(c.File.Path), filepath.Ext(c.File.Path))
		ext := diff.TargetContainer
		if ext == "" {
			ext = strings.TrimPrefix(filepath.Ext(c.File.Path), ".")
		}
		outPath := filepath.Join(outputDir, fmt.Sprintf("%s.test.%s", base, ext))

		sr := SampleResult{
			FileID:        c.File.ID,
			InputPath:     c.File.Path,
			OutputPath:    outPath,
			Signature:     c.Signature,
			OriginalBytes: c.File.SizeBytes,
			DurationSec:   c.Probe.DurationSeconds(),
			Tasks:         diff.Tasks,
		}

		if diff.Compliant {
			sr.OutputPath = ""
			sr.OutputBytes = c.File.SizeBytes
			sr.FFmpegCommand = "(Already compliant — no transcode needed)"
			results = append(results, sr)
			continue
		}

		compiled := compiler.Compile(diff, spec, &c.Probe, enc, c.File.Path, outPath)
		sr.FFmpegCommand = ffmpegPath + " " + strings.Join(compiled.Args, " ")

		start := time.Now()
		cmd := exec.CommandContext(ctx, ffmpegPath, compiled.Args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Remove(outPath)
			sr.OutputPath = ""
			sr.Error = fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out)))
		} else if info, err := os.Stat(outPath); err == nil {
			sr.OutputBytes = info.Size()
		}
		sr.ElapsedMS = time.Since(start).Milliseconds()
		results = append(results, sr)
	}
	return results, nil
}
