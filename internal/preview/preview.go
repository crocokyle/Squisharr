package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// CaptureComparisonPair picks a peak-bitrate timestamp and captures before/after JPEGs.
func CaptureComparisonPair(ctx context.Context, ffmpegPath, ffprobePath, inputPath, outputPath string, durationSec float64, beforePath, afterPath string) (float64, error) {
	capCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	ts := FindPeakBitrateTimestamp(capCtx, ffprobePath, inputPath, durationSec)
	if err := CaptureFrameJPEG(capCtx, ffmpegPath, inputPath, ts, beforePath); err != nil {
		return 0, err
	}
	if err := CaptureFrameJPEG(capCtx, ffmpegPath, outputPath, ts, afterPath); err != nil {
		_ = os.Remove(beforePath)
		return 0, err
	}
	return ts, nil
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
