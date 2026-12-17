package vsr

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
	bigLamaURL   = "https://github.com/enesmsahin/simple-lama-inpainting/releases/download/v0.1.0/big-lama.pt"
	uvWindowsURL = "https://github.com/astral-sh/uv/releases/latest/download/uv-x86_64-pc-windows-msvc.zip"
	uvLinuxURL   = "https://github.com/astral-sh/uv/releases/latest/download/uv-x86_64-unknown-linux-gnu.tar.gz"
)

type Manager struct {
	mu       sync.Mutex
	baseDir  string
	status   string // "not_installed", "installing", "installed", "uninstalling", "error"
	errMsg   string
	stage    string
	progress float64
}

func NewManager(installDir string) *Manager {
	m := &Manager{
		baseDir: filepath.Join(installDir, "vsr"),
		status:  "not_installed",
	}
	if m.hasReadyFiles() {
		m.status = "installed"
	}
	return m
}

func (m *Manager) venvPythonPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.baseDir, "venv", "Scripts", "python.exe")
	}
	return filepath.Join(m.baseDir, "venv", "bin", "python")
}

func (m *Manager) readyMarkerPath() string {
	return filepath.Join(m.baseDir, "vsr-ready.json")
}

func (m *Manager) runnerScriptPath() string {
	return filepath.Join(m.baseDir, "vsr_runner.py")
}

func (m *Manager) modelsDir() string {
	return filepath.Join(m.baseDir, "models")
}

func (m *Manager) lamaModelPath() string {
	return filepath.Join(m.modelsDir(), "big-lama.pt")
}

func (m *Manager) torchCacheDir() string {
	return filepath.Join(m.baseDir, "torch-cache")
}

func (m *Manager) hasReadyFiles() bool {
	data, err := os.ReadFile(m.readyMarkerPath())
	if err != nil {
		return false
	}
	var marker struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &marker) != nil || marker.Version < 4 {
		return false
	}
	if _, err := os.Stat(m.venvPythonPath()); err != nil {
		return false
	}
	if _, err := os.Stat(m.runnerScriptPath()); err != nil {
		return false
	}
	if _, err := os.Stat(m.lamaModelPath()); err != nil {
		return false
	}
	return true
}

func (m *Manager) GetState() (status, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, m.errMsg
}

func (m *Manager) GetProgress() (stage string, pct float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stage, m.progress
}

func (m *Manager) setProgress(stage string, pct float64) {
	m.mu.Lock()
	m.stage = stage
	m.progress = pct
	m.mu.Unlock()
	log.Printf("VSR install: %s (%.0f%%)", stage, pct)
}

func (m *Manager) IsInstalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status == "installed"
}

func (m *Manager) SyncDesired(ctx context.Context, desired bool, hasNVENC bool) {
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

func (m *Manager) install(ctx context.Context, hasNVENC bool) error {
	log.Printf("Installing VSR runtime into %s (cuda=%v)...", m.baseDir, hasNVENC)
	m.setProgress("Preparing VSR directory", 2)
	if err := os.MkdirAll(m.baseDir, 0o755); err != nil {
		return err
	}

	m.setProgress("Downloading uv package manager", 5)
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

	m.setProgress("Installing Python 3.11", 15)
	if err := runUV("python", "install", "3.11"); err != nil {
		return err
	}
	venvDir := filepath.Join(m.baseDir, "venv")
	pyExe := m.venvPythonPath()
	if _, err := os.Stat(pyExe); err != nil {
		m.setProgress("Creating Python virtual environment", 25)
		if err := runUV("venv", venvDir, "--python", "3.11", "--clear"); err != nil {
			return err
		}
	}
	if hasNVENC {
		m.setProgress("Installing PyTorch & TorchVision (CUDA 12.4)", 35)
		if err := runUV("pip", "install", "--python", pyExe, "torch==2.4.1", "torchvision==0.19.1", "--index-url", "https://download.pytorch.org/whl/cu124"); err != nil {
			return err
		}
	} else {
		m.setProgress("Installing PyTorch & TorchVision (CPU)", 35)
		if err := runUV("pip", "install", "--python", pyExe, "torch==2.4.1", "torchvision==0.19.1", "--index-url", "https://download.pytorch.org/whl/cpu"); err != nil {
			return err
		}
	}

	m.setProgress("Installing PaddleOCR & OpenCV", 60)
	deps := []string{
		"paddlepaddle",
		"paddleocr",
		"opencv-python-headless",
		"numpy<2",
	}
	pipArgs := append([]string{"pip", "install", "--python", pyExe}, deps...)
	if err := runUV(pipArgs...); err != nil {
		return err
	}

	m.setProgress("Downloading LaMa inpainting model", 80)
	if err := m.downloadFile(ctx, bigLamaURL, m.lamaModelPath(), func(done, total int64) {
		if total > 0 {
			pct := 80.0 + (float64(done)/float64(total))*13.0
			m.setProgress(fmt.Sprintf("Downloading LaMa model (%d / %d MB)", done/(1024*1024), total/(1024*1024)), pct)
		}
	}); err != nil {
		return fmt.Errorf("download big-lama model: %w", err)
	}

	if err := os.WriteFile(m.runnerScriptPath(), []byte(vsrRunnerPy), 0o644); err != nil {
		return err
	}

	m.setProgress("Verifying VSR Python runtime", 95)
	verifyCmd := exec.CommandContext(ctx, pyExe, "-c", "import torch, torchvision, paddleocr, cv2; from torchvision.models.optical_flow import raft_small, Raft_Small_Weights; torch.jit.load(r'''"+m.lamaModelPath()+"''', map_location='cpu'); print(torch.cuda.is_available())")
	verifyCmd.Env = append(os.Environ(),
		"TORCH_HOME="+m.torchCacheDir(),
		"PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK=True",
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("verify VSR python environment: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	marker, _ := json.Marshal(map[string]any{
		"version":      4,
		"installed_at": time.Now().UTC().Format(time.RFC3339),
		"cuda":         hasNVENC,
	})
	if err := os.WriteFile(m.readyMarkerPath(), marker, 0o644); err != nil {
		return err
	}

	m.mu.Lock()
	m.status = "installed"
	m.errMsg = ""
	m.stage = "Installed"
	m.progress = 100
	m.mu.Unlock()
	log.Printf("VSR runtime installed successfully in %s", m.baseDir)
	return nil
}

func (m *Manager) uninstall() error {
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

func (m *Manager) ensureUV(ctx context.Context) (string, error) {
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

func (m *Manager) downloadFile(ctx context.Context, dlURL, dstPath string, onProgress func(done, total int64)) error {
	if info, err := os.Stat(dstPath); err == nil && !info.IsDir() && info.Size() > 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d downloading %s", resp.StatusCode, dlURL)
	}
	tmpPath := dstPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	var cerr error
	if onProgress != nil && resp.ContentLength > 0 {
		buf := make([]byte, 256*1024)
		var written int64
		lastReport := time.Now()
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil {
					cerr = werr
					break
				}
				written += int64(n)
				if time.Since(lastReport) >= 500*time.Millisecond {
					onProgress(written, resp.ContentLength)
					lastReport = time.Now()
				}
			}
			if rerr == io.EOF {
				onProgress(written, resp.ContentLength)
				break
			}
			if rerr != nil {
				cerr = rerr
				break
			}
		}
	} else {
		_, cerr = io.Copy(out, resp.Body)
	}
	if closeErr := out.Close(); closeErr != nil && cerr == nil {
		cerr = closeErr
	}
	if cerr != nil {
		_ = os.Remove(tmpPath)
		return cerr
	}
	return os.Rename(tmpPath, dstPath)
}

func (m *Manager) RunJob(
	ctx context.Context,
	ffmpegPath, inputPath, outputPath, subtitleRegion string,
	onLog func(string),
	onProgress func(stage string, pct float64),
) (float64, error) {
	// Keep runner script in sync with the current binary version.
	_ = os.WriteFile(m.runnerScriptPath(), []byte(vsrRunnerPy), 0o644)

	pyExe := m.venvPythonPath()
	cmd := exec.CommandContext(ctx, pyExe, m.runnerScriptPath(), inputPath, outputPath, ffmpegPath)
	cmd.Env = append(os.Environ(),
		"LAMA_MODEL_PATH="+m.lamaModelPath(),
		"TORCH_HOME="+m.torchCacheDir(),
		"SQUISHARR_VSR_ROI="+strings.TrimSpace(subtitleRegion),
		"PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK=True",
		"FLAGS_use_mkldnn=0",
		"OMP_NUM_THREADS=4",
		"MKL_NUM_THREADS=4",
		"PYTORCH_CUDA_ALLOC_CONF=expandable_segments:True",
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

const vsrRunnerPy = `import gc
import os
import subprocess
import sys
import threading
import urllib.request

import cv2
import numpy as np
import torch
import torch.nn.functional as F

BIG_LAMA_URL = "https://github.com/enesmsahin/simple-lama-inpainting/releases/download/v0.1.0/big-lama.pt"


def _init_ocr():
    import paddleocr

    if hasattr(paddleocr, "TextDetection"):
        try:
            return "v3", paddleocr.TextDetection(model_name="PP-OCRv5_mobile_det", enable_mkldnn=False)
        except Exception:
            return "v3", paddleocr.TextDetection(enable_mkldnn=False)
    return "v2", paddleocr.PaddleOCR(
        use_angle_cls=False, det=True, rec=False, show_log=False, use_gpu=False
    )


def _ocr_polys(mode, det, img_bgr):
    polys_found = []
    if mode == "v3":
        for item in det.predict(img_bgr) or []:
            polys = item.get("dt_polys") if hasattr(item, "get") else getattr(item, "dt_polys", None)
            if polys is not None and len(polys) > 0:
                polys_found.extend(polys)
    else:
        res = det.ocr(img_bgr, rec=False, cls=False)
        boxes = res[0] if res and isinstance(res[0], list) else []
        polys_found.extend(boxes)
    return polys_found


def _parse_roi_norm(raw: str):
    raw = (raw or "").strip()
    if not raw:
        return None
    try:
        parts = [float(p.strip()) for p in raw.split(",")]
        if len(parts) != 4:
            return None
        rx, ry, rw, rh = parts
        rx = max(0.0, min(1.0, rx))
        ry = max(0.0, min(1.0, ry))
        rw = max(0.01, min(1.0 - rx, rw))
        rh = max(0.01, min(1.0 - ry, rh))
        return (rx, ry, rw, rh)
    except Exception:
        return None


def _roi_to_box(roi_norm, h, w):
    rx, ry, rw, rh = roi_norm
    x0 = max(0, min(w - 1, int(round(rx * w))))
    y0 = max(0, min(h - 1, int(round(ry * h))))
    x1 = max(x0 + 16, min(w, int(round((rx + rw) * w))))
    y1 = max(y0 + 16, min(h, int(round((ry + rh) * h))))
    return (y0, y1, x0, x1)


def detect_subtitles(video_path: str, sample_count: int = 20, min_hits: int = 2, roi_norm=None):
    mode, det = _init_ocr()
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
            ocr_frame = frame
            if roi_norm is not None:
                ry0, ry1, rx0, rx1 = _roi_to_box(roi_norm, h, w)
                ocr_frame = frame[ry0:ry1, rx0:rx1]
                if ocr_frame.size == 0:
                    ocr_frame = frame
            polys_found = _ocr_polys(mode, det, ocr_frame)
            if len(polys_found) > 0:
                hits += 1
                seen_zones = set()
                for poly in polys_found:
                    ys = [int(pt[1]) + (ry0 if roi_norm is not None else 0) for pt in poly]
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
        if roi_norm is not None and frame_h > 0 and frame_w > 0:
            user_box = _roi_to_box(roi_norm, frame_h, frame_w)
            return True, max(hits, 1), sampled, mid_ts, [user_box]
        sub_areas = []
        if frame_h > 0 and frame_w > 0:
            pad_y = max(64, int(frame_h * 0.10))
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


def scan_subtitle_boxes(video_path: str, sub_areas, has_user_roi: bool = False):
    mode, det = _init_ocr()
    cap = cv2.VideoCapture(video_path)
    if not cap.isOpened():
        raise RuntimeError(f"failed to open video: {video_path}")
    try:
        total = int(cap.get(cv2.CAP_PROP_FRAME_COUNT) or 0)
        fps = float(cap.get(cv2.CAP_PROP_FPS) or 24.0)
        w = int(cap.get(cv2.CAP_PROP_FRAME_WIDTH) or 0)
        h = int(cap.get(cv2.CAP_PROP_FRAME_HEIGHT) or 0)
        stride = max(1, min(3, int(round(fps / 10.0)))) if has_user_roi else max(2, min(5, int(round(fps / 6.0))))
        sampled_boxes = {}

        idx = 0
        last_pct = -1
        while True:
            ok, frame = cap.read()
            if not ok or frame is None:
                break
            if idx % stride == 0:
                boxes = []
                areas = sub_areas if sub_areas else [(0, h, 0, w)]
                for (y0, y1, x0, x1) in areas:
                    crop = frame[y0:y1, x0:x1]
                    if crop.size == 0:
                        continue
                    ch, cw = crop.shape[:2]
                    scale = 1.0
                    ocr_in = crop
                    max_dim = 1280.0 if has_user_roi else 960.0
                    if max(ch, cw) > max_dim:
                        scale = max_dim / float(max(ch, cw))
                        ocr_in = cv2.resize(crop, (max(16, int(round(cw * scale))), max(16, int(round(ch * scale)))), interpolation=cv2.INTER_AREA)
                    inv = 1.0 / scale
                    for poly in _ocr_polys(mode, det, ocr_in):
                        xs = [int(round(pt[0] * inv)) + x0 for pt in poly]
                        ys = [int(round(pt[1] * inv)) + y0 for pt in poly]
                        bx0, bx1 = max(0, min(xs)), min(w, max(xs))
                        by0, by1 = max(0, min(ys)), min(h, max(ys))
                        if (bx1 - bx0) >= 10 and (by1 - by0) >= 8:
                            boxes.append((bx0, by0, bx1, by1))
                sampled_boxes[idx] = boxes
                if total > 0:
                    pct = int((idx / total) * 100)
                    if pct != last_pct and pct % 2 == 0:
                        last_pct = pct
                        print(f"[vsr-prog] {min(99.0, float(pct)):.2f}", flush=True)
            idx += 1

        actual_total = idx
        # Temporally interpolate across stride gaps and stabilize adjacent boxes.
        per_frame_boxes = [None] * actual_total
        sample_indices = sorted(sampled_boxes.keys())
        for f in range(actual_total):
            prev_s = (f // stride) * stride
            next_s = min(prev_s + stride, sample_indices[-1]) if sample_indices else prev_s
            b_prev = sampled_boxes.get(prev_s) or []
            b_next = sampled_boxes.get(next_s) or []
            if f == prev_s:
                merged = list(b_prev)
            elif b_prev and b_next:
                merged = list(b_prev) + list(b_next)
            elif b_prev and (f - prev_s) <= max(1, stride // 2):
                merged = list(b_prev)
            elif b_next and (next_s - f) <= max(1, stride // 2):
                merged = list(b_next)
            else:
                merged = []

            if merged:
                # Stabilize against 2-3px OCR jitter by unioning overlapping boxes from +/- stride.
                for neighbor_s in (prev_s - stride, prev_s + stride, next_s + stride):
                    for nb in sampled_boxes.get(neighbor_s) or []:
                        for mb in list(merged):
                            if not (nb[2] < mb[0] or nb[0] > mb[2] or nb[3] < mb[1] or nb[1] > mb[3]):
                                merged.append(nb)
                                break
                per_frame_boxes[f] = merged

        print("[vsr-prog] 100.00", flush=True)
        masked_count = sum(1 for b in per_frame_boxes if b)
        print(f"[vsr] Scanned {actual_total} frames (stride={stride}, subtitle_frames={masked_count})", flush=True)
        return actual_total, fps, w, h, per_frame_boxes
    finally:
        cap.release()
        del det
        gc.collect()


def _warp_with_flow(img_src, flow_dst_to_src):
    # img_src: [1, C, H, W], flow_dst_to_src: [1, 2, H, W] (dx, dy in pixels)
    _, _, h, w = img_src.shape
    ys, xs = torch.meshgrid(
        torch.arange(h, device=img_src.device, dtype=img_src.dtype),
        torch.arange(w, device=img_src.device, dtype=img_src.dtype),
        indexing="ij",
    )
    grid_x = 2.0 * (xs.unsqueeze(0) + flow_dst_to_src[:, 0]) / max(1, w - 1) - 1.0
    grid_y = 2.0 * (ys.unsqueeze(0) + flow_dst_to_src[:, 1]) / max(1, h - 1) - 1.0
    grid = torch.stack((grid_x, grid_y), dim=-1)
    return F.grid_sample(img_src, grid, mode="bilinear", padding_mode="border", align_corners=True)


def _load_models(device):
    from torchvision.models.optical_flow import Raft_Small_Weights, raft_small

    raft = raft_small(weights=Raft_Small_Weights.DEFAULT).to(device).eval()

    lama_path = os.environ.get("LAMA_MODEL_PATH", "")
    if not lama_path:
        lama_path = os.path.join(os.path.dirname(__file__), "models", "big-lama.pt")
    if not os.path.exists(lama_path):
        os.makedirs(os.path.dirname(lama_path), exist_ok=True)
        print(f"[vsr] Downloading big-lama.pt to {lama_path}...", flush=True)
        urllib.request.urlretrieve(BIG_LAMA_URL, lama_path)
    lama = torch.jit.load(lama_path, map_location=device).eval()
    return raft, lama


def _snap_crop(y0, y1, x0, x1, h, w, pad_y, pad_x):
    cy0 = max(0, y0 - pad_y)
    cy1 = min(h, y1 + pad_y)
    cx0 = max(0, x0 - pad_x)
    cx1 = min(w, x1 + pad_x)

    ch = ((cy1 - cy0 + 7) // 8) * 8
    cw = ((cx1 - cx0 + 7) // 8) * 8
    ch = min(ch, (h // 8) * 8)
    cw = min(cw, (w // 8) * 8)

    if cy0 + ch > h:
        cy0 = max(0, h - ch)
    cy1 = cy0 + ch
    if cx0 + cw > w:
        cx0 = max(0, w - cw)
    cx1 = cx0 + cw
    return cy0, cy1, cx0, cx1


def _extract_text_mask(frame_bgr, bx0, by0, bx1, by1, pad_px):
    h, w = frame_bgr.shape[:2]
    px0 = max(0, bx0 - pad_px)
    py0 = max(0, by0 - pad_px)
    px1 = min(w, bx1 + pad_px)
    py1 = min(h, by1 + pad_px)
    roi = frame_bgr[py0:py1, px0:px1]
    if roi.size == 0:
        return None, (px0, py0, px1, py1)
    gray = cv2.cvtColor(roi, cv2.COLOR_BGR2GRAY)
    k = max(9, min(21, ((min(roi.shape[:2]) // 3) | 1)))
    kernel_th = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (k, k))
    tophat = cv2.morphologyEx(gray, cv2.MORPH_TOPHAT, kernel_th)
    blackhat = cv2.morphologyEx(gray, cv2.MORPH_BLACKHAT, kernel_th)
    bright = (gray >= 175).astype(np.uint8) * 255
    contrast = ((tophat >= 24) | (blackhat >= 28)).astype(np.uint8) * 255
    bright = (gray >= 170).astype(np.uint8) * 255
    contrast = ((tophat >= 18) | (blackhat >= 22)).astype(np.uint8) * 255
    stroke = cv2.bitwise_or(bright, contrast)
    stroke = cv2.morphologyEx(stroke, cv2.MORPH_OPEN, np.ones((2, 2), np.uint8))
    stroke = cv2.morphologyEx(stroke, cv2.MORPH_CLOSE, np.ones((3, 5), np.uint8))
    dil_k = max(11, min(17, pad_px * 2 + 3))
    if dil_k % 2 == 0:
        dil_k += 1
    dil_kernel = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (dil_k, dil_k))
    mask_roi = cv2.dilate(stroke, dil_kernel, iterations=1)
    area = mask_roi.shape[0] * mask_roi.shape[1]
    if area > 0 and cv2.countNonZero(mask_roi) < max(16, int(area * 0.02)):
        mask_roi[:] = 255
    return mask_roi, (px0, py0, px1, py1)


def _inpaint_chunk(frames_bgr, boxes_chunk, h, w, raft, lama, device, prev_cleaned_bgr=None, prev_boxes=None):
    if not any(boxes_chunk):
        return frames_bgr

    pad_px = max(6, int(h * 0.008))
    masks_full = []
    ux0, uy0, ux1, uy1 = w, h, 0, 0
    for fi, boxes in enumerate(boxes_chunk):
        if not boxes:
            masks_full.append(None)
            continue
        m = np.zeros((h, w), dtype=np.uint8)
        for (bx0, by0, bx1, by1) in boxes:
            mask_roi, (px0, py0, px1, py1) = _extract_text_mask(frames_bgr[fi], bx0, by0, bx1, by1, pad_px)
            if mask_roi is not None and px1 > px0 and py1 > py0:
                m[py0:py1, px0:px1] = np.maximum(m[py0:py1, px0:px1], mask_roi)
            ux0 = min(ux0, px0)
            uy0 = min(uy0, py0)
            ux1 = max(ux1, px1)
            uy1 = max(uy1, py1)
        if cv2.countNonZero(m) == 0:
            masks_full.append(None)
        else:
            masks_full.append(m)

    if ux1 <= ux0 or uy1 <= uy0:
        return frames_bgr

    pad_y = max(64, int((uy1 - uy0) * 0.6))
    pad_x = max(64, int(w * 0.05))
    cy0, cy1, cx0, cx1 = _snap_crop(uy0, uy1, ux0, ux1, h, w, pad_y, pad_x)
    ch, cw = cy1 - cy0, cx1 - cx0
    if ch < 16 or cw < 16:
        return frames_bgr

    # Keep crop tensors on CPU and move only active frames to GPU to minimize VRAM usage.
    t_len = len(frames_bgr)
    crop_imgs = []
    crop_masks = []
    for i in range(t_len):
        rgb = cv2.cvtColor(frames_bgr[i][cy0:cy1, cx0:cx1], cv2.COLOR_BGR2RGB)
        t_img = torch.from_numpy(rgb).permute(2, 0, 1).float().div_(255.0).unsqueeze(0)
        crop_imgs.append(t_img)
        if masks_full[i] is not None:
            mc = (masks_full[i][cy0:cy1, cx0:cx1] > 0).astype(np.float32)
            t_m = torch.from_numpy(mc).unsqueeze(0).unsqueeze(0)
        else:
            t_m = torch.zeros((1, 1, ch, cw), dtype=torch.float32)
        crop_masks.append(t_m)

    cur_imgs = list(crop_imgs)
    rem_masks = list(crop_masks)

    with torch.no_grad():
        # Stage A: RAFT optical-flow pixel propagation from neighboring frames that actually uncover masked pixels.
        if device.type == "cuda" or t_len >= 3:
            r_scale = 0.5 if max(ch, cw) > 384 else 1.0
            rh = max(128, ((int(round(ch * r_scale)) + 7) // 8) * 8)
            rw = max(128, ((int(round(cw * r_scale)) + 7) // 8) * 8)
            for i in range(t_len):
                if masks_full[i] is None or rem_masks[i].sum() < 1.0:
                    continue
                cur_img = cur_imgs[i].to(device)
                rem_mask = rem_masks[i].to(device)
                try:
                    cur_raft = cur_img * 2.0 - 1.0
                    if rh != ch or rw != cw:
                        cur_raft = F.interpolate(cur_raft, size=(rh, rw), mode="bilinear", align_corners=False)

                    # Check immediate neighbors first, then nearest unmasked frame before/after in the chunk.
                    cand_indices = []
                    for delta in (-1, 1, -3, 3, -6, 6):
                        j = i + delta
                        if 0 <= j < t_len and j not in cand_indices:
                            cand_indices.append(j)
                    for step in range(7, min(17, t_len)):
                        if i - step >= 0 and (masks_full[i - step] is None):
                            cand_indices.append(i - step)
                            break
                    for step in range(7, min(17, t_len)):
                        if i + step < t_len and (masks_full[i + step] is None):
                            cand_indices.append(i + step)
                            break

                    for j in cand_indices:
                        if rem_mask.sum() < 1.0:
                            break
                        ref_valid = 1.0 - crop_masks[j].to(device)
                        if ((rem_mask > 0.5) & (ref_valid > 0.5)).sum() < 16:
                            continue
                        ref_img = crop_imgs[j].to(device)
                        ref_raft = ref_img * 2.0 - 1.0
                        if rh != ch or rw != cw:
                            ref_raft = F.interpolate(ref_raft, size=(rh, rw), mode="bilinear", align_corners=False)
                        pair_a = torch.cat([cur_raft, ref_raft], dim=0)
                        pair_b = torch.cat([ref_raft, cur_raft], dim=0)
                        if device.type == "cuda":
                            with torch.amp.autocast("cuda", dtype=torch.float16):
                                flows = raft(pair_a, pair_b)[-1].float()
                        else:
                            flows = raft(pair_a, pair_b)[-1]
                        flow_f, flow_b = flows[0:1], flows[1:2]
                        if rh != ch or rw != cw:
                            flow_f = F.interpolate(flow_f, size=(ch, cw), mode="bilinear", align_corners=False)
                            flow_f[:, 0] *= float(cw) / float(rw)
                            flow_f[:, 1] *= float(ch) / float(rh)
                            flow_b = F.interpolate(flow_b, size=(ch, cw), mode="bilinear", align_corners=False)
                            flow_b[:, 0] *= float(cw) / float(rw)
                            flow_b[:, 1] *= float(ch) / float(rh)
                        warped_flow_b = _warp_with_flow(flow_b, flow_f)
                        fb_err = torch.linalg.norm(flow_f + warped_flow_b, dim=1, keepdim=True)
                        warped_ref = _warp_with_flow(ref_img, flow_f)
                        warped_valid = _warp_with_flow(ref_valid, flow_f)
                        accept = (rem_mask > 0.5) & (warped_valid > 0.95) & (fb_err < 2.0)
                        if accept.any():
                            cur_img = torch.where(accept.expand_as(cur_img), warped_ref, cur_img)
                            rem_mask = torch.where(accept, torch.zeros_like(rem_mask), rem_mask)
                    cur_imgs[i] = cur_img.cpu()
                    rem_masks[i] = rem_mask.cpu()
                except torch.OutOfMemoryError:
                    if device.type == "cuda":
                        torch.cuda.empty_cache()

        # Stage B: Batched LaMa high-res inpainting for any remaining occluded pixels.
        lama_indices = [i for i in range(t_len) if masks_full[i] is not None and rem_masks[i].sum() >= 1.0]
        if lama_indices:
            batch_size = 1
            if device.type == "cuda":
                batch_size = 8 if (ch * cw) <= (512 * 1024) else 4
            pos = 0
            while pos < len(lama_indices):
                batch_ids = lama_indices[pos:pos + batch_size]
                try:
                    b_img = torch.cat([cur_imgs[k] for k in batch_ids], dim=0).to(device)
                    b_mask = torch.cat([rem_masks[k] for k in batch_ids], dim=0).to(device)
                    b_out = lama(b_img, b_mask)
                    b_filled = torch.where((b_mask > 0.5).expand_as(b_img), b_out, b_img).cpu()
                    for bi, k in enumerate(batch_ids):
                        cur_imgs[k] = b_filled[bi:bi + 1]
                    pos += len(batch_ids)
                except torch.OutOfMemoryError:
                    if device.type == "cuda":
                        torch.cuda.empty_cache()
                    if batch_size > 1:
                        batch_size = 1
                    else:
                        raise

        # Stage C: Flow-guided temporal stabilization across consecutive inpainted frames to eliminate flicker.
        if device.type == "cuda" or t_len >= 2:
            r_scale = 0.5 if max(ch, cw) > 384 else 1.0
            rh = max(128, ((int(round(ch * r_scale)) + 7) // 8) * 8)
            rw = max(128, ((int(round(cw * r_scale)) + 7) // 8) * 8)

            prev_img_cpu = None
            prev_mask_cpu = None
            if prev_cleaned_bgr is not None and prev_boxes:
                pm = np.zeros((ch, cw), dtype=np.float32)
                for (bx0, by0, bx1, by1) in prev_boxes:
                    px0 = max(0, max(0, bx0 - pad_px) - cx0)
                    py0 = max(0, max(0, by0 - pad_px) - cy0)
                    px1 = min(cw, min(w, bx1 + pad_px) - cx0)
                    py1 = min(ch, min(h, by1 + pad_px) - cy0)
                    if px1 > px0 and py1 > py0:
                        pm[py0:py1, px0:px1] = 1.0
                if pm.sum() >= 16:
                    prgb = cv2.cvtColor(prev_cleaned_bgr[cy0:cy1, cx0:cx1], cv2.COLOR_BGR2RGB)
                    prev_img_cpu = torch.from_numpy(prgb).permute(2, 0, 1).float().div_(255.0).unsqueeze(0)
                    prev_mask_cpu = torch.from_numpy(pm).unsqueeze(0).unsqueeze(0)

            for i in range(t_len):
                if masks_full[i] is None:
                    prev_img_cpu = None
                    prev_mask_cpu = None
                    continue
                if prev_img_cpu is not None and prev_mask_cpu is not None:
                    if ((crop_masks[i] > 0.5) & (prev_mask_cpu > 0.5)).sum() >= 16:
                        try:
                            cur_img = cur_imgs[i].to(device)
                            ref_img = prev_img_cpu.to(device)
                            cur_raft = cur_img * 2.0 - 1.0
                            ref_raft = ref_img * 2.0 - 1.0
                            if rh != ch or rw != cw:
                                cur_raft = F.interpolate(cur_raft, size=(rh, rw), mode="bilinear", align_corners=False)
                                ref_raft = F.interpolate(ref_raft, size=(rh, rw), mode="bilinear", align_corners=False)
                            pair_a = torch.cat([cur_raft, ref_raft], dim=0)
                            pair_b = torch.cat([ref_raft, cur_raft], dim=0)
                            if device.type == "cuda":
                                with torch.amp.autocast("cuda", dtype=torch.float16):
                                    flows = raft(pair_a, pair_b)[-1].float()
                            else:
                                flows = raft(pair_a, pair_b)[-1]
                            flow_f, flow_b = flows[0:1], flows[1:2]
                            if rh != ch or rw != cw:
                                flow_f = F.interpolate(flow_f, size=(ch, cw), mode="bilinear", align_corners=False)
                                flow_f[:, 0] *= float(cw) / float(rw)
                                flow_f[:, 1] *= float(ch) / float(rh)
                                flow_b = F.interpolate(flow_b, size=(ch, cw), mode="bilinear", align_corners=False)
                                flow_b[:, 0] *= float(cw) / float(rw)
                                flow_b[:, 1] *= float(ch) / float(rh)
                            warped_flow_b = _warp_with_flow(flow_b, flow_f)
                            fb_err = torch.linalg.norm(flow_f + warped_flow_b, dim=1, keepdim=True)
                            warped_ref = _warp_with_flow(ref_img, flow_f)
                            warped_ref_mask = _warp_with_flow(prev_mask_cpu.to(device), flow_f)
                            color_diff = (cur_img - warped_ref).abs().mean(dim=1, keepdim=True)
                            blend_mask = (crop_masks[i].to(device) > 0.5) & (warped_ref_mask > 0.85) & (fb_err < 0.8) & (color_diff < 0.12)
                            if blend_mask.any():
                                stabilized = 0.35 * warped_ref + 0.65 * cur_img
                                cur_imgs[i] = torch.where(blend_mask.expand_as(cur_img), stabilized, cur_img).cpu()
                        except torch.OutOfMemoryError:
                            if device.type == "cuda":
                                torch.cuda.empty_cache()
                prev_img_cpu = cur_imgs[i]
                prev_mask_cpu = crop_masks[i]

        # Soft-feathered composite back into the original full frames.
        for i in range(t_len):
            if masks_full[i] is None:
                continue
            filled_rgb = (cur_imgs[i][0].permute(1, 2, 0).clamp(0.0, 1.0).numpy() * 255.0).astype(np.uint8)
            filled_bgr = cv2.cvtColor(filled_rgb, cv2.COLOR_RGB2BGR)
            alpha_crop = (masks_full[i][cy0:cy1, cx0:cx1] > 0).astype(np.float32)
            alpha_crop = cv2.GaussianBlur(alpha_crop, (5, 5), 0)[..., None]

            orig_crop = frames_bgr[i][cy0:cy1, cx0:cx1].astype(np.float32)
            comp = orig_crop * (1.0 - alpha_crop) + filled_bgr.astype(np.float32) * alpha_crop
            frames_bgr[i][cy0:cy1, cx0:cx1] = np.clip(comp, 0, 255).astype(np.uint8)

    return frames_bgr


def main():
    if len(sys.argv) < 4:
        print("usage: vsr_runner.py <input> <output> <ffmpeg>", flush=True)
        sys.exit(2)
    input_path, output_path, ffmpeg_bin = sys.argv[1], sys.argv[2], sys.argv[3]

    roi_norm = _parse_roi_norm(os.environ.get("SQUISHARR_VSR_ROI", ""))
    if roi_norm is not None:
        print(f"[vsr] using user-drawn subtitle region: {roi_norm}", flush=True)

    print("[vsr-stage] Detecting subtitles (PaddleOCR)", flush=True)
    detected, hits, sampled, hit_ts, sub_areas = detect_subtitles(input_path, roi_norm=roi_norm)
    if not detected:
        print(f"[vsr] no burned-in subtitles detected ({hits}/{sampled} sampled frames)", flush=True)
        sys.exit(3)
    if hit_ts > 0:
        print(f"[vsr-hit-ts] {hit_ts:.3f}", flush=True)
    if sub_areas:
        print(f"[vsr] detected subtitle area(s): {sub_areas}", flush=True)

    print("[vsr-stage] Scanning subtitle masks (PaddleOCR)", flush=True)
    print("[vsr-prog] 0.00", flush=True)
    total_frames, fps, w, h, per_frame_boxes = scan_subtitle_boxes(input_path, sub_areas, has_user_roi=(roi_norm is not None))

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(f"[vsr-stage] Inpainting subtitles (RAFT + LaMa on {device.type})", flush=True)
    print("[vsr-prog] 0.00", flush=True)
    raft, lama = _load_models(device)

    ff_cmd = [
        ffmpeg_bin,
        "-y",
        "-hide_banner",
        "-f",
        "rawvideo",
        "-vcodec",
        "rawvideo",
        "-pix_fmt",
        "bgr24",
        "-s",
        f"{w}x{h}",
        "-r",
        f"{fps:.6f}",
        "-i",
        "-",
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
        "libx264",
        "-crf",
        "15",
        "-preset",
        "fast",
        "-pix_fmt",
        "yuv420p",
        "-c:a",
        "copy",
        "-c:s",
        "copy",
        output_path,
    ]
    ff_proc = subprocess.Popen(ff_cmd, stdin=subprocess.PIPE, stderr=subprocess.PIPE)
    stderr_lines = []

    def _drain_stderr():
        for raw in iter(ff_proc.stderr.readline, b""):
            stderr_lines.append(raw.decode("utf-8", errors="replace"))

    t_err = threading.Thread(target=_drain_stderr, daemon=True)
    t_err.start()

    cap = cv2.VideoCapture(input_path)
    if not cap.isOpened():
        raise RuntimeError(f"failed to reopen video: {input_path}")

    chunk_size = 24 if h > 1080 else 32
    processed = 0
    prev_cleaned_bgr = None
    prev_boxes = None
    try:
        while processed < total_frames:
            chunk_frames = []
            chunk_boxes = []
            for _ in range(chunk_size):
                ok, frame = cap.read()
                if not ok or frame is None:
                    break
                idx = processed + len(chunk_frames)
                chunk_frames.append(frame)
                chunk_boxes.append(per_frame_boxes[idx] if idx < len(per_frame_boxes) else None)
            if not chunk_frames:
                break

            cleaned = _inpaint_chunk(chunk_frames, chunk_boxes, h, w, raft, lama, device, prev_cleaned_bgr=prev_cleaned_bgr, prev_boxes=prev_boxes)
            prev_cleaned_bgr = cleaned[-1].copy() if chunk_boxes[-1] else None
            prev_boxes = chunk_boxes[-1]
            for frm in cleaned:
                ff_proc.stdin.write(frm.tobytes())

            processed += len(cleaned)
            pct = (processed / max(1, total_frames)) * 100.0
            print(f"[vsr-prog] {min(99.5, pct):.2f}", flush=True)
    finally:
        cap.release()
        if ff_proc.stdin:
            ff_proc.stdin.close()

    rc = ff_proc.wait()
    t_err.join(timeout=5.0)
    if rc != 0 or not os.path.exists(output_path):
        tail = "".join(stderr_lines)[-1000:]
        raise RuntimeError(f"ffmpeg encode/mux failed ({rc}): {tail}")
    print("[vsr-prog] 100.00", flush=True)


if __name__ == "__main__":
    main()
`
