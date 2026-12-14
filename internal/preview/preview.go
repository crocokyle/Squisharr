package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type taskDiffItem struct {
	Type string `json:"type"`
}

// HasVideoTranscode reports whether taskDiffJSON contains a video_transcode task.
// Audio-only, subtitle-only, and container-remux jobs return false and skip preview capture.
func HasVideoTranscode(taskDiffJSON string) bool {
	if strings.TrimSpace(taskDiffJSON) == "" {
		return false
	}
	var tasks []taskDiffItem
	if err := json.Unmarshal([]byte(taskDiffJSON), &tasks); err != nil {
		return false
	}
	for _, t := range tasks {
		if t.Type == "video_transcode" {
			return true
		}
	}
	return false
}

// PreviewPaths returns the before and after JPEG paths for a job under configDir/previews.
func PreviewPaths(configDir, jobID string) (beforePath, afterPath string) {
	dir := filepath.Join(configDir, "previews")
	return filepath.Join(dir, jobID+"_before.jpg"), filepath.Join(dir, jobID+"_after.jpg")
}

// DeletePreviews removes any before/after preview JPEGs stored for jobID.
func DeletePreviews(configDir, jobID string) {
	if configDir == "" || jobID == "" {
		return
	}
	beforePath, afterPath := PreviewPaths(configDir, jobID)
	_ = os.Remove(beforePath)
	_ = os.Remove(afterPath)
}

// GetPreviewStorageStats returns the total count and byte size of preview JPEGs under configDir/previews.
func GetPreviewStorageStats(configDir string) (count int, totalBytes int64) {
	if configDir == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(filepath.Join(configDir, "previews"))
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".jpg") {
			continue
		}
		if info, err := entry.Info(); err == nil {
			count++
			totalBytes += info.Size()
		}
	}
	return count, totalBytes
}

// FindPeakBitrateTimestamp samples up to 4 short 2-second intervals across the video
// using fast keyframe seeking and returns the timestamp in the highest-bitrate window.
func FindPeakBitrateTimestamp(ctx context.Context, ffprobePath, inputPath string, durationSec float64) float64 {
	if durationSec <= 4 {
		if durationSec > 1 {
			return durationSec / 2
		}
		return 0
	}
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}

	fractions := []float64{0.20, 0.40, 0.60, 0.80}
	bestTS := durationSec * 0.35
	bestBytes := int64(-1)

	for _, frac := range fractions {
		if ctx.Err() != nil {
			break
		}
		start := durationSec * frac
		if start+2.5 > durationSec {
			start = durationSec - 2.5
		}
		if start < 0 {
			start = 0
		}
		interval := fmt.Sprintf("%.2f%%+2", start)
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		cmd := exec.CommandContext(probeCtx, ffprobePath,
			"-v", "error",
			"-select_streams", "v:0",
			"-read_intervals", interval,
			"-show_entries", "packet=size",
			"-of", "csv=p=0",
			inputPath,
		)
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		cancel()
		if err != nil {
			continue
		}
		total := sumPacketSizes(out.String())
		if total > bestBytes {
			bestBytes = total
			bestTS = start + 1.0
		}
	}
	return bestTS
}

func sumPacketSizes(csvOutput string) int64 {
	var total int64
	for _, line := range strings.Split(csvOutput, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		if idx := strings.IndexByte(line, ','); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if v, err := strconv.ParseInt(line, 10, 64); err == nil && v > 0 {
			total += v
		}
	}
	return total
}

// CaptureFrameJPEG extracts a single JPEG frame at tsSec, capped at 1920px wide.
func CaptureFrameJPEG(ctx context.Context, ffmpegPath, inputPath string, tsSec float64, outPath string) error {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	var args []string
	if tsSec > 2.0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", tsSec-2.0), "-i", inputPath, "-ss", "2.000")
	} else {
		args = append(args, "-ss", fmt.Sprintf("%.3f", maxFloat(0, tsSec)), "-i", inputPath)
	}
	args = append(args,
		"-frames:v", "1",
		"-vf", "scale='min(1920,iw)':-2",
		"-q:v", "3",
		"-y", outPath,
	)
	capCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(capCtx, ffmpegPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("capture frame %s: %w (%s)", outPath, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

const (
	sampleWidth  = 160
	sampleHeight = 90
	sampleBytes  = sampleWidth * sampleHeight * 3
)

// probeDurationSeconds returns the container duration of a local media file.
func probeDurationSeconds(ctx context.Context, ffprobePath, path string) float64 {
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pCtx, ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "csv=p=0",
		path,
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(out.String()), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// scoreRGB24Frame scores a decoded 160x90 RGB24 frame for visual interest:
// spatial edge detail + luminance contrast + color richness, while strongly
// penalizing mostly-dark or blown-out frames.
func scoreRGB24Frame(rgb []byte, w, h int) float64 {
	n := w * h
	if n <= 0 || len(rgb) < n*3 {
		return -1
	}
	lum := make([]float64, n)
	var sumL, sumChroma float64
	for i := 0; i < n; i++ {
		r := float64(rgb[i*3])
		g := float64(rgb[i*3+1])
		b := float64(rgb[i*3+2])
		l := 0.299*r + 0.587*g + 0.114*b
		lum[i] = l
		sumL += l
		maxC := math.Max(r, math.Max(g, b))
		minC := math.Min(r, math.Min(g, b))
		sumChroma += maxC - minC
	}
	meanL := sumL / float64(n)
	meanChroma := sumChroma / float64(n)

	var sumSq float64
	for i := 0; i < n; i++ {
		d := lum[i] - meanL
		sumSq += d * d
	}
	stdL := math.Sqrt(sumSq / float64(n))

	var edgeSum float64
	edgeCount := 0
	for y := 0; y < h-1; y++ {
		row := y * w
		for x := 0; x < w-1; x++ {
			idx := row + x
			edgeSum += math.Abs(lum[idx+1]-lum[idx]) + math.Abs(lum[idx+w]-lum[idx])
			edgeCount++
		}
	}
	meanEdge := 0.0
	if edgeCount > 0 {
		meanEdge = edgeSum / float64(edgeCount)
	}

	brightWeight := 1.0
	switch {
	case meanL < 22:
		brightWeight = 0.05
	case meanL < 50:
		brightWeight = 0.2 + 0.8*((meanL-22)/28.0)
	case meanL > 225:
		brightWeight = math.Max(0.2, 1.0-0.8*((meanL-225)/30.0))
	}

	return brightWeight * (meanEdge*1.5 + stdL + meanChroma*0.6)
}

// FindBestPreviewTimestamp samples 7 timestamps across the video body, decodes a tiny
// 160x90 RGB24 thumbnail at each via fast keyframe seek, and picks the most visually
// interesting frame (high detail, contrast, and color without being dark/flat).
func FindBestPreviewTimestamp(ctx context.Context, ffmpegPath, ffprobePath, samplePath string, durationSec float64) float64 {
	if durationSec <= 0 {
		durationSec = probeDurationSeconds(ctx, ffprobePath, samplePath)
	}
	if durationSec <= 4 {
		if durationSec > 1 {
			return durationSec / 2
		}
		return 0
	}
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}

	fractions := []float64{0.18, 0.28, 0.38, 0.48, 0.58, 0.68, 0.78}
	bestTS := durationSec * 0.38
	bestScore := -1.0

	for _, frac := range fractions {
		if ctx.Err() != nil {
			break
		}
		ts := durationSec * frac
		if ts+1 > durationSec {
			ts = durationSec - 1
		}
		if ts < 0 {
			ts = 0
		}
		sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		cmd := exec.CommandContext(sCtx, ffmpegPath,
			"-v", "error",
			"-ss", fmt.Sprintf("%.3f", ts),
			"-i", samplePath,
			"-frames:v", "1",
			"-vf", fmt.Sprintf("scale=%d:%d", sampleWidth, sampleHeight),
			"-f", "rawvideo",
			"-pix_fmt", "rgb24",
			"pipe:1",
		)
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		cancel()
		if err != nil || out.Len() < sampleBytes {
			continue
		}
		score := scoreRGB24Frame(out.Bytes(), sampleWidth, sampleHeight)
		if score > bestScore {
			bestScore = score
			bestTS = ts
		}
	}

	if bestScore < 0 {
		return FindPeakBitrateTimestamp(ctx, ffprobePath, samplePath, durationSec)
	}
	return bestTS
}

// CaptureComparisonPair picks the most visually interesting timestamp from the local
// output file and captures matching before/after JPEGs.
func CaptureComparisonPair(ctx context.Context, ffmpegPath, ffprobePath, inputPath, outputPath string, durationSec float64, beforePath, afterPath string) (float64, error) {
	capCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	ts := FindBestPreviewTimestamp(capCtx, ffmpegPath, ffprobePath, outputPath, durationSec)
	return CaptureComparisonPairAt(capCtx, ffmpegPath, inputPath, outputPath, ts, beforePath, afterPath)
}

// CaptureComparisonPairAt captures matching before/after JPEGs at an explicit timestamp.
func CaptureComparisonPairAt(ctx context.Context, ffmpegPath, inputPath, outputPath string, tsSec float64, beforePath, afterPath string) (float64, error) {
	capCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := CaptureFrameJPEG(capCtx, ffmpegPath, inputPath, tsSec, beforePath); err != nil {
		return 0, err
	}
	if err := CaptureFrameJPEG(capCtx, ffmpegPath, outputPath, tsSec, afterPath); err != nil {
		_ = os.Remove(beforePath)
		return 0, err
	}
	return tsSec, nil
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
