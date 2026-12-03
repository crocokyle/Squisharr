package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/crocokyle/Squisharr/internal/scanner"
)

// VerificationResult captures the post-transcode FFprobe and size-guardrail checks.
type VerificationResult struct {
	Passed           bool    `json:"passed"`
	Reason           string  `json:"reason,omitempty"`
	DurationDeltaPct float64 `json:"duration_delta_pct"`
	OriginalSize     int64   `json:"original_size_bytes"`
	OutputSize       int64   `json:"output_size_bytes"`
	SizeRatio        float64 `json:"size_ratio"`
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
		ver.Reason = fmt.Sprintf("rejected by size guardrail: output is %.1f%% of original (max %.1f%%)", ver.SizeRatio*100, maxSizeRatio*100)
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

	origDur := origProbe.DurationSeconds()
	outDur := outProbe.DurationSeconds()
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
		onStage("Copying back (SHA-256)")
	}
	if err := moveFile(tempOutPath, swapPath); err != nil {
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

// CopyFile copies src to dst without removing src (used for cache staging),
// verifying the destination matches the inline SHA-256 checksum of the source stream.
func CopyFile(src, dst string) error {
	_, err := copyFileVerified(src, dst)
	return err
}

func copyFileVerified(src, dst string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	srcHasher := sha256.New()
	if _, err := io.Copy(out, io.TeeReader(in, srcHasher)); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return "", err
	}

	expected := hex.EncodeToString(srcHasher.Sum(nil))
	verifyF, err := os.Open(dst)
	if err != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("verify copied file %q: %w", dst, err)
	}
	dstHasher := sha256.New()
	_, copyErr := io.Copy(dstHasher, verifyF)
	_ = verifyF.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("verify copied file %q: %w", dst, copyErr)
	}
	actual := hex.EncodeToString(dstHasher.Sum(nil))
	if actual != expected {
		_ = os.Remove(dst)
		return "", fmt.Errorf("copy checksum mismatch for %q: expected %s got %s", dst, expected, actual)
	}
	return expected, nil
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-device fallback (e.g., /cache -> /media) with SHA-256 verification.
	if _, err := copyFileVerified(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}
