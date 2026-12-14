package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	vsrRepoZipURL = "https://github.com/YaoFANGUK/video-subtitle-remover/archive/refs/heads/main.zip"
	uvWindowsURL  = "https://github.com/astral-sh/uv/releases/latest/download/uv-x86_64-pc-windows-msvc.zip"
	uvLinuxURL    = "https://github.com/astral-sh/uv/releases/latest/download/uv-x86_64-unknown-linux-gnu.tar.gz"
)

type vsrManager struct {
	mu      sync.Mutex
	baseDir string
	status  string // "not_installed", "installing", "installed", "uninstalling", "error"
	errMsg  string
}

func newVSRManager(installDir string) *vsrManager {
	m := &vsrManager{
		baseDir: filepath.Join(installDir, "vsr"),
		status:  "not_installed",
	}
	if m.hasReadyFiles() {
		m.status = "installed"
	}
	return m
}

func (m *vsrManager) venvPythonPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.baseDir, "venv", "Scripts", "python.exe")
	}
	return filepath.Join(m.baseDir, "venv", "bin", "python")
}

func (m *vsrManager) readyMarkerPath() string {
	return filepath.Join(m.baseDir, "vsr-ready.json")
}

func (m *vsrManager) runnerScriptPath() string {
	return filepath.Join(m.baseDir, "vsr_runner.py")
}

func (m *vsrManager) repoDir() string {
	return filepath.Join(m.baseDir, "repo")
}

func (m *vsrManager) hasReadyFiles() bool {
	data, err := os.ReadFile(m.readyMarkerPath())
	if err != nil {
		return false
	}
	var marker struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &marker) != nil || marker.Version < 3 {
		return false
	}
	if _, err := os.Stat(m.venvPythonPath()); err != nil {
		return false
	}
	if _, err := os.Stat(m.runnerScriptPath()); err != nil {
		return false
	}
	return true
}

func (m *vsrManager) getState() (status, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, m.errMsg
}

func (m *vsrManager) isInstalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status == "installed"
}

func (m *vsrManager) syncDesired(ctx context.Context, desired bool, hasNVENC bool) {
	m.mu.Lock()
	cur := m.status
	if desired {
		if cur == "installed" || cur == "installing" || cur == "uninstalling" {
			m.mu.Unlock()
			return
		}
		m.status = "installing"
		m.errMsg = ""
		m.mu.Unlock()
		go func() {
			if err := m.install(ctx, hasNVENC); err != nil {
				log.Printf("VSR install failed: %v", err)
				m.mu.Lock()
				m.status = "error"
				m.errMsg = err.Error()
				m.mu.Unlock()
			}
		}()
		return
	}

	// desired == false
	if cur == "not_installed" || cur == "uninstalling" || cur == "installing" {
		m.mu.Unlock()
		return
	}
	m.status = "uninstalling"
	m.errMsg = ""
	m.mu.Unlock()
	go func() {
		if err := m.uninstall(); err != nil {
			log.Printf("VSR uninstall failed: %v", err)
			m.mu.Lock()
			m.status = "error"
			m.errMsg = err.Error()
			m.mu.Unlock()
		}
	}()
}

func (m *vsrManager) install(ctx context.Context, hasNVENC bool) error {
	log.Printf("Installing VSR runtime into %s (cuda=%v)...", m.baseDir, hasNVENC)
	if err := os.MkdirAll(m.baseDir, 0o755); err != nil {
		return err
	}

	uvPath, err := m.ensureUV(ctx)
	if err != nil {
		return fmt.Errorf("install uv: %w", err)
	}

	pyDir := filepath.Join(m.baseDir, "python")
	uvEnv := append(os.Environ(),
		"UV_PYTHON_INSTALL_DIR="+pyDir,
		"UV_CACHE_DIR="+filepath.Join(m.baseDir, "uv-cache"),
	)

	runUV := func(args ...string) error {
		cmd := exec.CommandContext(ctx, uvPath, args...)
		cmd.Env = uvEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if len(msg) > 800 {
				msg = msg[len(msg)-800:]
			}
			return fmt.Errorf("uv %s: %w (%s)", strings.Join(args, " "), err, msg)
		}
		return nil
	}

	if err := runUV("python", "install", "3.11"); err != nil {
		return err
	}
	venvDir := filepath.Join(m.baseDir, "venv")
	if err := runUV("venv", venvDir, "--python", "3.11", "--clear"); err != nil {
		return err
	}

	if err := m.downloadAndPatchVSRRepo(ctx); err != nil {
		return fmt.Errorf("download video-subtitle-remover: %w", err)
	}

	pyExe := m.venvPythonPath()
	if hasNVENC {
		if err := runUV("pip", "install", "--python", pyExe, "torch==2.4.1", "torchvision==0.19.1", "--index-url", "https://download.pytorch.org/whl/cu124"); err != nil {
			return err
		}
	} else {
		if err := runUV("pip", "install", "--python", pyExe, "torch==2.4.1", "torchvision==0.19.1", "--index-url", "https://download.pytorch.org/whl/cpu"); err != nil {
			return err
		}
	}

	deps := []string{
		"paddlepaddle",
		"paddleocr",
		"onnxruntime",
		"opencv-python-headless",
		"numpy<2",
	}
	reqFile := filepath.Join(m.repoDir(), "requirements.txt")
	if _, err := os.Stat(reqFile); err == nil {
		if err := runUV("pip", "install", "--python", pyExe, "-r", reqFile); err != nil {
			return err
		}
	}
	pipArgs := append([]string{"pip", "install", "--python", pyExe}, deps...)
	if err := runUV(pipArgs...); err != nil {
		return err
	}

	if err := os.WriteFile(m.runnerScriptPath(), []byte(vsrRunnerPy), 0o644); err != nil {
		return err
	}

	verifyCmd := exec.CommandContext(ctx, pyExe, "-c", "import sys, torch, paddleocr, cv2; sys.path.insert(0, sys.argv[1]); from backend.main import SubtitleRemover; print(torch.cuda.is_available())", m.repoDir())
	verifyCmd.Env = append(os.Environ(), "QT_QPA_PLATFORM=offscreen", "PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK=True", "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("verify VSR python environment: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	marker, _ := json.Marshal(map[string]any{
		"version":      3,
		"installed_at": time.Now().UTC().Format(time.RFC3339),
		"cuda":         hasNVENC,
	})
	if err := os.WriteFile(m.readyMarkerPath(), marker, 0o644); err != nil {
		return err
	}

	m.mu.Lock()
	m.status = "installed"
	m.errMsg = ""
	m.mu.Unlock()
	log.Printf("VSR runtime installed successfully in %s", m.baseDir)
	return nil
}

func (m *vsrManager) uninstall() error {
	log.Printf("Uninstalling VSR runtime from %s...", m.baseDir)
	if err := os.RemoveAll(m.baseDir); err != nil {
		return err
	}
	m.mu.Lock()
	m.status = "not_installed"
	m.errMsg = ""
	m.mu.Unlock()
	log.Printf("VSR runtime uninstalled")
	return nil
}

func (m *vsrManager) ensureUV(ctx context.Context) (string, error) {
	if p, err := exec.LookPath("uv"); err == nil {
		return p, nil
	}
	binName := "uv"
	dlURL := uvLinuxURL
	if runtime.GOOS == "windows" {
		binName = "uv.exe"
		dlURL = uvWindowsURL
	} else if runtime.GOOS != "linux" {
		return "", fmt.Errorf("unsupported OS %s for automatic uv install", runtime.GOOS)
	}
	target := filepath.Join(m.baseDir, "bin", binName)
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download uv returned HTTP %d", resp.StatusCode)
	}
	tmpArc, err := os.CreateTemp("", "squisharr-uv-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmpArc.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmpArc, resp.Body); err != nil {
		tmpArc.Close()
		return "", err
	}
	tmpArc.Close()

	if runtime.GOOS == "windows" {
		zr, err := zip.OpenReader(tmpPath)
		if err != nil {
			return "", err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if strings.EqualFold(filepath.Base(f.Name), binName) {
				rc, err := f.Open()
				if err != nil {
					return "", err
				}
				out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
				if err != nil {
					rc.Close()
					return "", err
				}
				_, cerr := io.Copy(out, rc)
				rc.Close()
				out.Close()
				return target, cerr
			}
		}
		return "", fmt.Errorf("%s not found in uv archive", binName)
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == binName {
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				return "", err
			}
			_, cerr := io.Copy(out, tr)
			out.Close()
			return target, cerr
		}
	}
	return "", fmt.Errorf("%s not found in uv archive", binName)
}

func (m *vsrManager) downloadAndPatchVSRRepo(ctx context.Context) error {
	repoDir := m.repoDir()
	_ = os.RemoveAll(repoDir)
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, vsrRepoZipURL, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d downloading VSR repo", resp.StatusCode)
	}
	tmpZip, err := os.CreateTemp("", "squisharr-vsr-repo-*.zip")
	if err != nil {
		return err
	}
	tmpPath := tmpZip.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmpZip, resp.Body); err != nil {
		tmpZip.Close()
		return err
	}
	tmpZip.Close()

	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	for _, f := range zr.File {
		parts := strings.SplitN(filepath.ToSlash(f.Name), "/", 2)
		if len(parts) < 2 || parts[1] == "" {
			continue
		}
		rel := filepath.FromSlash(parts[1])
		dst := filepath.Join(repoDir, rel)
		if !strings.HasPrefix(filepath.Clean(dst), filepath.Clean(repoDir)) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(dst, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		_, cerr := io.Copy(out, rc)
		rc.Close()
		out.Close()
		if cerr != nil {
			return cerr
		}
	}

	sttnPatchTarget := filepath.Join(repoDir, "backend", "inpaint", "sttn_auto_inpaint.py")
	if data, err := os.ReadFile(sttnPatchTarget); err == nil {
		patched := strings.ReplaceAll(string(data), "frame_info['len']", `frame_info["len"]`)
		_ = os.WriteFile(sttnPatchTarget, []byte(patched), 0o644)
	}
	return nil
}

func (m *vsrManager) runJob(
	ctx context.Context,
	ffmpegPath, inputPath, outputPath string,
	onLog func(string),
	onProgress func(stage string, pct float64),
) (float64, error) {
	pyExe := m.venvPythonPath()
	cmd := exec.CommandContext(ctx, pyExe, m.runnerScriptPath(), inputPath, outputPath, ffmpegPath)
	cmd.Env = append(os.Environ(),
		"VSR_DIR="+m.repoDir(),
		"PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK=True",
		"FLAGS_use_mkldnn=0",
		"QT_QPA_PLATFORM=offscreen",
		"PYTHONUNBUFFERED=1",
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return 0, err
	}

	curStage := "Detecting subtitles (PaddleOCR)"
	var hitTS float64
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[vsr-stage] ") {
			curStage = strings.TrimPrefix(line, "[vsr-stage] ")
			onLog("[vsr] stage: " + curStage)
			continue
		}
		if strings.HasPrefix(line, "[vsr-prog] ") {
			if p, perr := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "[vsr-prog] ")), 64); perr == nil {
				onProgress(curStage, p)
			}
			continue
		}
		if strings.HasPrefix(line, "[vsr-hit-ts] ") {
			if ts, terr := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "[vsr-hit-ts] ")), 64); terr == nil && ts > 0 {
				hitTS = ts
			}
			continue
		}
		onLog(line)
	}
	if err := cmd.Wait(); err != nil {
		return 0, err
	}
	if _, err := os.Stat(outputPath); err != nil {
		return 0, fmt.Errorf("VSR output missing: %w", err)
	}
	return hitTS, nil
}

const vsrRunnerPy = `import os
import re
import subprocess
import sys
import tempfile
import threading
from pathlib import Path

import cv2
import torch

VSR_DIR = os.environ.get("VSR_DIR", "")
if VSR_DIR and os.path.isdir(VSR_DIR) and VSR_DIR not in sys.path:
    sys.path.insert(0, VSR_DIR)


def detect_subtitles(video_path: str, sample_count: int = 20, min_hits: int = 2):
    import paddleocr

    if hasattr(paddleocr, "TextDetection"):
        mode, det = "v3", paddleocr.TextDetection(enable_mkldnn=False)
    else:
        mode, det = "v2", paddleocr.PaddleOCR(
            use_angle_cls=False, det=True, rec=False, show_log=False, use_gpu=False
        )

    cap = cv2.VideoCapture(video_path)
    if not cap.isOpened():
        raise RuntimeError(f"failed to open video: {video_path}")
    try:
        total = int(cap.get(cv2.CAP_PROP_FRAME_COUNT) or 0)
        fps = float(cap.get(cv2.CAP_PROP_FPS) or 0.0)
        if total <= 0:
            return False, 0, 0, 0.0, None
        start_f = int(total * 0.10)
        end_f = max(start_f + 1, int(total * 0.90))
        step = max(1, (end_f - start_f) // max(1, sample_count))
        hits = 0
        sampled = 0
        hit_times = []
        frame_h, frame_w = 0, 0
        zones = {
            "bottom": {"frames": 0, "ymin": None, "ymax": None},
            "top": {"frames": 0, "ymin": None, "ymax": None},
            "mid": {"frames": 0, "ymin": None, "ymax": None},
        }
        for f_idx in range(start_f, end_f, step):
            if sampled >= sample_count:
                break
            cap.set(cv2.CAP_PROP_POS_FRAMES, f_idx)
            ok, frame = cap.read()
            if not ok or frame is None:
                continue
            sampled += 1
            h, w = frame.shape[:2]
            frame_h, frame_w = h, w
            polys_found = []
            if mode == "v3":
                for item in det.predict(frame) or []:
                    polys = item.get("dt_polys") if hasattr(item, "get") else getattr(item, "dt_polys", None)
                    if polys is not None and len(polys) > 0:
                        polys_found.extend(polys)
            else:
                res = det.ocr(frame, rec=False, cls=False)
                boxes = res[0] if res and isinstance(res[0], list) else []
                polys_found.extend(boxes)
            has_text = len(polys_found) > 0
            if has_text:
                hits += 1
                seen_zones = set()
                for poly in polys_found:
                    ys = [int(pt[1]) for pt in poly]
                    py_min, py_max = min(ys), max(ys)
                    cy = (py_min + py_max) / 2.0
                    zname = "bottom" if cy >= h * 0.60 else ("top" if cy <= h * 0.35 else "mid")
                    seen_zones.add(zname)
                    z = zones[zname]
                    z["ymin"] = py_min if z["ymin"] is None else min(z["ymin"], py_min)
                    z["ymax"] = py_max if z["ymax"] is None else max(z["ymax"], py_max)
                for zname in seen_zones:
                    zones[zname]["frames"] += 1
                ts_sec = float(cap.get(cv2.CAP_PROP_POS_MSEC) or 0.0) / 1000.0
                if ts_sec <= 0 and fps > 0:
                    ts_sec = float(f_idx) / fps
                if ts_sec > 0:
                    hit_times.append(ts_sec)
            pct = (sampled / max(1, sample_count)) * 100.0
            print(f"[vsr-prog] {pct:.2f}", flush=True)
            print(f"[vsr] Detecting subtitles: sampled {sampled}/{sample_count} (hits={hits})", flush=True)
        mid_ts = hit_times[len(hit_times) // 2] if hit_times else 0.0
        sub_areas = []
        if frame_h > 0 and frame_w > 0:
            pad_y = max(24, int(frame_h * 0.04))
            for zname in ("bottom", "top", "mid"):
                z = zones[zname]
                if z["frames"] >= min_hits and z["ymin"] is not None and z["ymax"] is not None:
                    sub_areas.append((max(0, z["ymin"] - pad_y), min(frame_h, z["ymax"] + pad_y), 0, frame_w))
            if not sub_areas and hits >= min_hits:
                for zname in ("bottom", "top", "mid"):
                    z = zones[zname]
                    if z["frames"] > 0 and z["ymin"] is not None and z["ymax"] is not None:
                        sub_areas.append((max(0, z["ymin"] - pad_y), min(frame_h, z["ymax"] + pad_y), 0, frame_w))
        return hits >= min_hits, hits, sampled, mid_ts, sub_areas
    finally:
        cap.release()


def main():
    if len(sys.argv) < 4:
        print("usage: vsr_runner.py <input> <output> <ffmpeg>", flush=True)
        sys.exit(2)
    input_path, output_path, ffmpeg_bin = sys.argv[1], sys.argv[2], sys.argv[3]

    print("[vsr-stage] Detecting subtitles (PaddleOCR)", flush=True)
    detected, hits, sampled, hit_ts, sub_areas = detect_subtitles(input_path)
    if not detected:
        print(f"[vsr] no burned-in subtitles detected ({hits}/{sampled} sampled frames)", flush=True)
        sys.exit(3)
    if hit_ts > 0:
        print(f"[vsr-hit-ts] {hit_ts:.3f}", flush=True)
    if sub_areas:
        print(f"[vsr] detected subtitle area(s): {sub_areas}", flush=True)

    print(f"[vsr-stage] Inpainting subtitles (STTN)", flush=True)
    print(f"[vsr-prog] 0.00", flush=True)

    from backend.main import SubtitleRemover
    import backend.config as cfg

    sttn_det = getattr(cfg.InpaintMode, "STTN_DET", getattr(cfg.InpaintMode, "STTN_AUTO", list(cfg.InpaintMode)[0]))
    if hasattr(cfg, "config") and hasattr(cfg.config, "inpaintMode"):
        cfg.config.inpaintMode.value = sttn_det
    cfg.MODE = sttn_det

    with tempfile.TemporaryDirectory(prefix="vsr_work_") as tmp:
        raw_out = str(Path(tmp) / "inpainted.mp4")
        sr = SubtitleRemover(input_path, gui_mode=False)
        if sub_areas:
            sr.sub_areas = sub_areas
        sr.video_out_path = raw_out
        stop_ev = threading.Event()

        def _watch():
            while not stop_ev.wait(1.0):
                p = getattr(sr, "progress_total", None)
                if p is not None:
                    print(f"[vsr-prog] {float(p):.2f}", flush=True)

        t = threading.Thread(target=_watch, daemon=True)
        t.start()
        sr.run()
        stop_ev.set()

        if not os.path.exists(raw_out):
            raise RuntimeError("STTN completed without producing video output")

        print("[vsr-stage] Muxing cleaned video", flush=True)
        print("[vsr-prog] 99.00", flush=True)
        mux_cmd = [
            ffmpeg_bin,
            "-y",
            "-hide_banner",
            "-i",
            raw_out,
            "-i",
            input_path,
            "-map",
            "0:v:0",
            "-map",
            "1:a?",
            "-map",
            "1:s?",
            "-map_chapters",
            "1",
            "-c:v",
            "copy",
            "-c:a",
            "copy",
            "-c:s",
            "copy",
            output_path,
        ]
        mux = subprocess.run(mux_cmd, capture_output=True, text=True, encoding="utf-8", errors="replace")
        if mux.returncode != 0 or not os.path.exists(output_path):
            stderr_tail = (mux.stderr or "")[-1000:]
            raise RuntimeError(f"ffmpeg mux failed ({mux.returncode}): {stderr_tail}")
        print("[vsr-prog] 100.00", flush=True)


if __name__ == "__main__":
    main()
`
