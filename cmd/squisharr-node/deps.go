package main

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
)

const (
	defaultWindowsFFmpegURL = "https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip"
	defaultLinuxFFmpegURL   = "https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-linux64-gpl.tar.xz"
)

func ffmpegBinaryName() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

func managedFFmpegPath() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return "", fmt.Errorf("cannot determine cache/home directory: %v", err)
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "squisharr", "bin", ffmpegBinaryName()), nil
}

func defaultFFmpegDownloadURL() (string, error) {
	if override := strings.TrimSpace(os.Getenv("SQUISHARR_FFMPEG_URL")); override != "" {
		return override, nil
	}
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return defaultWindowsFFmpegURL, nil
	case "linux/amd64":
		return defaultLinuxFFmpegURL, nil
	default:
		return "", fmt.Errorf("automatic ffmpeg download is not configured for %s/%s; install ffmpeg or set FFMPEG_PATH", runtime.GOOS, runtime.GOARCH)
	}
}

// ensureFFmpeg locates an existing ffmpeg binary or downloads a static build with NVENC support.
func ensureFFmpeg(ctx context.Context) (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("FFMPEG_PATH")); envPath != "" {
		return envPath, nil
	}

	if exePath, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exePath), ffmpegBinaryName())
		if info, serr := os.Stat(sibling); serr == nil && !info.IsDir() {
			return sibling, nil
		}
	}

	managedPath, mErr := managedFFmpegPath()
	if mErr == nil {
		if info, err := os.Stat(managedPath); err == nil && !info.IsDir() {
			return managedPath, nil
		}
	}

	if pathBin, err := exec.LookPath("ffmpeg"); err == nil {
		if !shouldReplacePathFFmpeg(ctx, pathBin) {
			return pathBin, nil
		}
		log.Printf("Existing ffmpeg at %s lacks NVENC encoders while an NVIDIA GPU is present; downloading NVENC-enabled ffmpeg", pathBin)
	}

	if mErr != nil {
		return "ffmpeg", mErr
	}
	dlURL, err := defaultFFmpegDownloadURL()
	if err != nil {
		return "ffmpeg", err
	}

	log.Printf("FFmpeg not found; downloading static FFmpeg with NVENC support...")
	if err := downloadAndInstallFFmpeg(ctx, dlURL, managedPath); err != nil {
		return "ffmpeg", err
	}
	log.Printf("Installed FFmpeg to %s", managedPath)
	return managedPath, nil
}

// shouldReplacePathFFmpeg returns true when the PATH ffmpeg has no *_nvenc encoders
// even though nvidia-smi reports an NVIDIA GPU on this host.
func shouldReplacePathFFmpeg(ctx context.Context, ffmpegPath string) bool {
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		return false
	}
	if err := exec.CommandContext(ctx, "nvidia-smi", "-L").Run(); err != nil {
		return false
	}
	caps, err := (compiler.NVENCProvider{}).Detect(ctx, ffmpegPath)
	if err == nil && caps.Available {
		return false
	}
	// If Detect failed specifically because no *_nvenc encoders were compiled into ffmpeg, replace it.
	return err != nil && strings.Contains(err.Error(), "no *_nvenc encoders")
}

func downloadAndInstallFFmpeg(ctx context.Context, dlURL, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("create ffmpeg dir: %w", err)
	}

	dlCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return fmt.Errorf("build ffmpeg request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download ffmpeg: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download ffmpeg: HTTP %d", resp.StatusCode)
	}

	tmpArchive, err := os.CreateTemp(filepath.Dir(destPath), "ffmpeg-archive-*")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	archivePath := tmpArchive.Name()
	defer os.Remove(archivePath)

	if _, err := io.Copy(tmpArchive, resp.Body); err != nil {
		_ = tmpArchive.Close()
		return fmt.Errorf("save ffmpeg archive: %w", err)
	}
	if err := tmpArchive.Close(); err != nil {
		return fmt.Errorf("close ffmpeg archive: %w", err)
	}

	if strings.HasSuffix(strings.ToLower(dlURL), ".zip") || runtime.GOOS == "windows" {
		return extractFFmpegFromZip(archivePath, destPath)
	}
	return extractFFmpegFromTarXZ(dlCtx, archivePath, destPath)
}

func extractFFmpegFromZip(archivePath, destPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open ffmpeg zip: %w", err)
	}
	defer zr.Close()

	wantName := ffmpegBinaryName()
	var target *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		norm := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasSuffix(norm, "/bin/"+wantName) || filepath.Base(norm) == wantName {
			target = f
			break
		}
	}
	if target == nil {
		return fmt.Errorf("%s not found in zip archive", wantName)
	}

	rc, err := target.Open()
	if err != nil {
		return fmt.Errorf("open %s in zip: %w", wantName, err)
	}
	defer rc.Close()

	tmpBin := destPath + ".tmp"
	out, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmpBin, err)
	}
	if _, err := io.Copy(out, rc); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpBin)
		return fmt.Errorf("extract %s: %w", wantName, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpBin)
		return fmt.Errorf("close %s: %w", wantName, err)
	}
	if err := os.Rename(tmpBin, destPath); err != nil {
		_ = os.Remove(tmpBin)
		return fmt.Errorf("install %s: %w", destPath, err)
	}
	return nil
}

func extractFFmpegFromTarXZ(ctx context.Context, archivePath, destPath string) error {
	tmpDir, err := os.MkdirTemp(filepath.Dir(destPath), "ffmpeg-extract-*")
	if err != nil {
		return fmt.Errorf("create extract dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cmd := exec.CommandContext(ctx, "tar", "-xJf", archivePath, "-C", tmpDir, "--wildcards", "*/bin/ffmpeg")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("extract tar.xz: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	var found string
	_ = filepath.WalkDir(tmpDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "ffmpeg" {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	if found == "" {
		return fmt.Errorf("ffmpeg binary not found in tar.xz archive")
	}
	if err := os.Chmod(found, 0o755); err != nil {
		return fmt.Errorf("chmod ffmpeg: %w", err)
	}
	if err := os.Rename(found, destPath); err != nil {
		return fmt.Errorf("install ffmpeg: %w", err)
	}
	return nil
}
