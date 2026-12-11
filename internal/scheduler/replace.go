package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/scanner"
)

// RunThoroughHealthCheck decodes every frame of filePath via FFmpeg to detect bitstream corruption.
func RunThoroughHealthCheck(ctx context.Context, ffmpegPath, filePath string) error {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-v", "error", "-xerror", "-i", filePath, "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("thorough health check failed: %w (%s)", err, msg)
		}
		return fmt.Errorf("thorough health check failed: %w", err)
	}
	return nil
}

// VerificationResult captures the post-transcode FFprobe and size-guardrail checks.
type VerificationResult struct {
	Passed           bool    `json:"passed"`
	Reason           string  `json:"reason,omitempty"`
	DurationDeltaPct float64 `json:"duration_delta_pct"`
	OriginalSize     int64   `json:"original_size_bytes"`
	OutputSize       int64   `json:"output_size_bytes"`
	SizeRatio        float64 `json:"size_ratio"`
	OriginalWidth    int     `json:"original_width,omitempty"`
	OriginalHeight   int     `json:"original_height,omitempty"`
	OutputWidth      int     `json:"output_width,omitempty"`
	OutputHeight     int     `json:"output_height,omitempty"`
}

func formatHumanBytes(b int64) string {
	const unit = 1024.0
	f := float64(b)
	switch {
	case f >= unit*unit*unit:
		return fmt.Sprintf("%.2f GB", f/(unit*unit*unit))
	case f >= unit*unit:
		return fmt.Sprintf("%.2f MB", f/(unit*unit))
	case f >= unit:
		return fmt.Sprintf("%.2f KB", f/unit)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// VerifyAndReplace verifies tempOutPath with ffprobe, checks the optional smaller-than-original
// guardrail, and atomically swaps it into place. If targetExt differs from origPath's extension,
// the old path is safely unlinked after the new file is in place.
func VerifyAndReplace(
	ctx context.Context,
	ffprobePath string,
	origPath string,
	tempOutPath string,
	targetExt string,
	requireSmaller bool,
	maxSizeRatio float64,
) (string, VerificationResult, error) {
	return VerifyAndDeliver(ctx, ffprobePath, origPath, tempOutPath, targetExt, requireSmaller, maxSizeRatio, "", nil)
}

// VerifyAndDeliver verifies tempOutPath with ffprobe, checks the optional smaller-than-original
// guardrail, and delivers the verified output either to outputDir (preserving origPath's relative
// path under libRoots and leaving origPath untouched) or in-place overwriting origPath when outputDir is empty.
func VerifyAndDeliver(
	ctx context.Context,
	ffprobePath string,
	origPath string,
	tempOutPath string,
	targetExt string,
	requireSmaller bool,
	maxSizeRatio float64,
	outputDir string,
	libRoots []string,
) (string, VerificationResult, error) {
	return VerifyAndDeliverWithStage(ctx, ffprobePath, origPath, tempOutPath, targetExt, requireSmaller, maxSizeRatio, outputDir, libRoots, nil)
}

// VerifyAndDeliverWithStage behaves like VerifyAndDeliver while reporting individual stage transitions.
func VerifyAndDeliverWithStage(
	ctx context.Context,
	ffprobePath string,
	origPath string,
	tempOutPath string,
	targetExt string,
	requireSmaller bool,
	maxSizeRatio float64,
	outputDir string,
	libRoots []string,
	onStage func(string),
) (string, VerificationResult, error) {
	return VerifyAndDeliverWithCallbacks(ctx, ffprobePath, origPath, tempOutPath, targetExt, requireSmaller, maxSizeRatio, outputDir, libRoots, onStage, nil)
}

// VerifyAndDeliverWithCallbacks behaves like VerifyAndDeliver while reporting stage transitions and copy-back byte progress.
func VerifyAndDeliverWithCallbacks(
	ctx context.Context,
	ffprobePath string,
	origPath string,
	tempOutPath string,
	targetExt string,
	requireSmaller bool,
	maxSizeRatio float64,
	outputDir string,
	libRoots []string,
	onStage func(string),
	onCopyProgress func(copiedBytes, totalBytes int64, rateBytesPerSec float64),
) (string, VerificationResult, error) {
	if onStage != nil {
		onStage("Verifying output (ffprobe)")
	}
	var ver VerificationResult

	origInfo, err := os.Stat(origPath)
	if err != nil {
		return "", ver, fmt.Errorf("stat original %q: %w", origPath, err)
	}
	outInfo, err := os.Stat(tempOutPath)
	if err != nil {
		return "", ver, fmt.Errorf("stat output %q: %w", tempOutPath, err)
	}

	ver.OriginalSize = origInfo.Size()
	ver.OutputSize = outInfo.Size()
	if ver.OutputSize <= 0 {
		_ = os.Remove(tempOutPath)
		ver.Reason = "output file is empty (0 bytes)"
		return "", ver, fmt.Errorf("%s", ver.Reason)
	}
	if ver.OriginalSize > 0 {
		ver.SizeRatio = float64(ver.OutputSize) / float64(ver.OriginalSize)
	}

	if requireSmaller && maxSizeRatio > 0 && ver.SizeRatio > maxSizeRatio {
		_ = os.Remove(tempOutPath)
		ver.Reason = fmt.Sprintf(
			"rejected by size guardrail: %s -> %s (ratio %.1f%%, max %.1f%%)",
			formatHumanBytes(ver.OriginalSize),
			formatHumanBytes(ver.OutputSize),
			ver.SizeRatio*100,
			maxSizeRatio*100,
		)
		return "", ver, fmt.Errorf("%s", ver.Reason)
	}

	origProbe, _, err := scanner.Probe(ctx, ffprobePath, origPath)
	if err != nil {
		_ = os.Remove(tempOutPath)
		ver.Reason = fmt.Sprintf("ffprobe original failed: %v", err)
		return "", ver, fmt.Errorf("%s", ver.Reason)
	}
	outProbe, _, err := scanner.Probe(ctx, ffprobePath, tempOutPath)
	if err != nil {
		_ = os.Remove(tempOutPath)
		ver.Reason = fmt.Sprintf("ffprobe output failed: %v", err)
		return "", ver, fmt.Errorf("%s", ver.Reason)
	}
	if len(outProbe.Streams) == 0 {
		_ = os.Remove(tempOutPath)
		ver.Reason = "ffprobe output contains zero streams"
		return "", ver, fmt.Errorf("%s", ver.Reason)
	}
	if vs := origProbe.VideoStreams(); len(vs) > 0 {
		ver.OriginalWidth = vs[0].Width
		ver.OriginalHeight = vs[0].Height
	}
	if vs := outProbe.VideoStreams(); len(vs) > 0 {
		ver.OutputWidth = vs[0].Width
		ver.OutputHeight = vs[0].Height
	}

	origDur := origProbe.VideoDurationSeconds()
	outDur := outProbe.VideoDurationSeconds()
	if origDur > 0 {
		ver.DurationDeltaPct = math.Abs(outDur-origDur) / origDur * 100.0
		if ver.DurationDeltaPct > 1.0 {
			_ = os.Remove(tempOutPath)
			ver.Reason = fmt.Sprintf("duration mismatch: original=%.2fs output=%.2fs (delta %.2f%% > 1%%)", origDur, outDur, ver.DurationDeltaPct)
			return "", ver, fmt.Errorf("%s", ver.Reason)
		}
	}

	ver.Passed = true

	origBase := filepath.Base(origPath)
	stem := strings.TrimSuffix(origBase, filepath.Ext(origBase))
	if targetExt == "" {
		targetExt = strings.TrimPrefix(filepath.Ext(origBase), ".")
	}
	targetExt = strings.TrimPrefix(strings.ToLower(targetExt), ".")

	outputDir = strings.TrimSpace(outputDir)
	dir := filepath.Dir(origPath)
	if outputDir != "" {
		rel := origBase
		for _, root := range libRoots {
			cleanRoot := filepath.Clean(root)
			if r, err := filepath.Rel(cleanRoot, origPath); err == nil && r != "." && !strings.HasPrefix(r, "..") {
				rel = r
				break
			}
		}
		dir = filepath.Join(outputDir, filepath.Dir(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			_ = os.Remove(tempOutPath)
			return "", ver, fmt.Errorf("create output dir %q: %w", dir, err)
		}
	}
	finalPath := filepath.Join(dir, fmt.Sprintf("%s.%s", stem, targetExt))

	swapPath := filepath.Join(dir, fmt.Sprintf(".%s.squisharr.swap.%s", stem, targetExt))
	if onStage != nil {
		onStage("Move to library")
	}
	if err := moveFileWithProgress(tempOutPath, swapPath, onCopyProgress); err != nil {
		_ = os.Remove(swapPath)
		return "", ver, fmt.Errorf("stage swap in target dir: %w", err)
	}
	if err := os.Rename(swapPath, finalPath); err != nil {
		_ = os.Remove(swapPath)
		return "", ver, fmt.Errorf("atomic rename to %q: %w", finalPath, err)
	}
	if outputDir == "" && finalPath != origPath {
		// Unlink old container path safely (preserves hardlinked torrent inodes).
		_ = os.Remove(origPath)
	}

	return finalPath, ver, nil
}

// CopyProgressFunc receives periodic byte progress and throughput during file copies.
type CopyProgressFunc func(copiedBytes, totalBytes int64, rateBytesPerSec float64)

// CopyFile copies src to dst without removing src (used for cache staging),
// verifying the destination matches the inline SHA-256 checksum of the source stream.
func CopyFile(src, dst string) error {
	_, _, err := copyFileVerified(src, dst, nil)
	return err
}

// CopyFileWithProgress copies src to dst with SHA-256 verification, reporting transfer progress
// and returning the average transfer rate in bytes/sec.
func CopyFileWithProgress(src, dst string, onProgress CopyProgressFunc) (float64, error) {
	_, rate, err := copyFileVerified(src, dst, onProgress)
	return rate, err
}

type progressReader struct {
	r          io.Reader
	total      int64
	copied     int64
	start      time.Time
	lastReport time.Time
	onProgress CopyProgressFunc
}

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.copied += int64(n)
		now := time.Now()
		if pr.onProgress != nil && (now.Sub(pr.lastReport) >= 400*time.Millisecond || pr.copied >= pr.total) {
			elapsed := now.Sub(pr.start).Seconds()
			var rate float64
			if elapsed > 0 {
				rate = float64(pr.copied) / elapsed
			}
			pr.onProgress(pr.copied, pr.total, rate)
			pr.lastReport = now
		}
	}
	return n, err
}

func copyFileVerified(src, dst string, onProgress CopyProgressFunc) (string, float64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()

	var totalBytes int64
	if info, statErr := in.Stat(); statErr == nil {
		totalBytes = info.Size()
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", 0, err
	}
	start := time.Now()
	srcHasher := sha256.New()
	var reader io.Reader = io.TeeReader(in, srcHasher)
	if onProgress != nil {
		reader = &progressReader{
			r:          reader,
			total:      totalBytes,
			start:      start,
			lastReport: start,
			onProgress: func(copied, total int64, rate float64) {
				if total <= 0 {
					return
				}
				onProgress((copied*7)/10, total, rate)
			},
		}
	}
	written, err := io.Copy(out, reader)
	if err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", 0, err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return "", 0, err
	}
	elapsed := time.Since(start).Seconds()
	var rate float64
	if elapsed > 0 {
		rate = float64(written) / elapsed
	}

	expected := hex.EncodeToString(srcHasher.Sum(nil))
	verifyF, err := os.Open(dst)
	if err != nil {
		_ = os.Remove(dst)
		return "", 0, fmt.Errorf("verify copied file %q: %w", dst, err)
	}
	dstHasher := sha256.New()
	var verifyReader io.Reader = verifyF
	if onProgress != nil {
		verifyStart := time.Now()
		verifyReader = &progressReader{
			r:          verifyF,
			total:      totalBytes,
			start:      verifyStart,
			lastReport: verifyStart,
			onProgress: func(copied, total int64, vRate float64) {
				if total <= 0 {
					return
				}
				onProgress((total*7)/10+(copied*3)/10, total, vRate)
			},
		}
	}
	_, copyErr := io.Copy(dstHasher, verifyReader)
	_ = verifyF.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return "", 0, fmt.Errorf("verify copied file %q: %w", dst, copyErr)
	}
	actual := hex.EncodeToString(dstHasher.Sum(nil))
	if actual != expected {
		_ = os.Remove(dst)
		return "", 0, fmt.Errorf("copy checksum mismatch for %q: expected %s got %s", dst, expected, actual)
	}
	return expected, rate, nil
}

func moveFile(src, dst string) error {
	return moveFileWithProgress(src, dst, nil)
}

func moveFileWithProgress(src, dst string, onProgress CopyProgressFunc) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-device fallback (e.g., /cache -> /media) with SHA-256 verification.
	if _, _, err := copyFileVerified(src, dst, onProgress); err != nil {
		return err
	}
	return os.Remove(src)
}
