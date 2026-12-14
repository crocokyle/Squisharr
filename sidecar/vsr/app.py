import os
os.environ.setdefault("PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK", "True")
os.environ.setdefault("FLAGS_use_mkldnn", "0")

import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from typing import Callable, Optional

import cv2
import requests
import torch
from fastapi import FastAPI, HTTPException
from fastapi.responses import FileResponse, JSONResponse
from pydantic import BaseModel

VSR_DIR = os.environ.get("VSR_DIR", "/opt/vsr")
if os.path.isdir(VSR_DIR) and VSR_DIR not in sys.path:
    sys.path.insert(0, VSR_DIR)

app = FastAPI(title="Squisharr VSR Sidecar", version="1.1.0")

_ocr_detector = None
_status_lock = threading.Lock()
_job_status: dict[str, dict] = {}


def set_job_status(job_id: str, stage: str, percent: float, detail: str = "") -> None:
    with _status_lock:
        _job_status[job_id] = {
            "job_id": job_id,
            "stage": stage,
            "percent": round(max(0.0, min(100.0, percent)), 2),
            "detail": detail,
            "updated_at": time.time(),
        }


def get_detector():
    """Lazily initialize PaddleOCR DBNet text detector (Apache 2.0, script-agnostic)."""
    global _ocr_detector
    if _ocr_detector is None:
        import paddleocr

        if hasattr(paddleocr, "TextDetection"):
            _ocr_detector = ("v3", paddleocr.TextDetection(enable_mkldnn=False))
        else:
            _ocr_detector = (
                "v2",
                paddleocr.PaddleOCR(
                    use_angle_cls=False,
                    det=True,
                    rec=False,
                    show_log=False,
                    use_gpu=torch.cuda.is_available(),
                ),
            )
    return _ocr_detector


def _has_text_boxes(mode: str, detector, band) -> bool:
    if mode == "v3":
        results = detector.predict(band)
        for item in results or []:
            polys = None
            if isinstance(item, dict):
                polys = item.get("dt_polys")
            elif hasattr(item, "get"):
                polys = item.get("dt_polys")
            elif hasattr(item, "dt_polys"):
                polys = getattr(item, "dt_polys")
            if polys is not None and len(polys) > 0:
                return True
        return False
    result = detector.ocr(band, rec=False, cls=False)
    boxes = result[0] if result and isinstance(result[0], list) else []
    return len(boxes) > 0


def detect_burned_in_subtitles(
    video_path: str,
    sample_count: int = 20,
    min_hits: int = 2,
    on_progress: Optional[Callable[[int, int, int], None]] = None,
) -> tuple[bool, int, int]:
    """
    Sample evenly spaced frames across the middle 80% of the video and run
    PaddleOCR DBNet text-box detection on the bottom 25% subtitle band.
    Returns (detected, hit_frames, sampled_frames).
    """
    cap = cv2.VideoCapture(video_path)
    if not cap.isOpened():
        raise RuntimeError(f"failed to open video for subtitle detection: {video_path}")
    try:
        total_frames = int(cap.get(cv2.CAP_PROP_FRAME_COUNT) or 0)
        if total_frames <= 0:
            return False, 0, 0
        start_f = int(total_frames * 0.10)
        end_f = max(start_f + 1, int(total_frames * 0.90))
        step = max(1, (end_f - start_f) // max(1, sample_count))

        mode, detector = get_detector()
        hits = 0
        sampled = 0
        for f_idx in range(start_f, end_f, step):
            if sampled >= sample_count:
                break
            cap.set(cv2.CAP_PROP_POS_FRAMES, f_idx)
            ok, frame = cap.read()
            if not ok or frame is None:
                continue
            sampled += 1
            h, w = frame.shape[:2]
            band = frame[int(h * 0.72) : h, 0:w]
            if _has_text_boxes(mode, detector, band):
                hits += 1
            if on_progress is not None:
                on_progress(sampled, sample_count, hits)
        return hits >= min_hits, hits, sampled
    finally:
        cap.release()


_PROG_RE = re.compile(r"\[vsr-prog\]\s+([0-9]+(?:\.[0-9]+)?)")
_TQDM_RE = re.compile(r"Processing:\s*\d+\s*-\s*(\d+)\s*/\s*Total:\s*(\d+)")


def run_vsr_sttn(
    input_path: str,
    output_path: str,
    on_progress: Optional[Callable[[str, float, str], None]] = None,
) -> None:
    """
    Run YaoFANGUK/video-subtitle-remover (Apache 2.0) in STTN (MIT) mode,
    streaming progress updates, then remux audio/subtitles/chapters via FFmpeg.
    """
    vsr_script = Path(VSR_DIR) / "backend" / "main.py"
    if not vsr_script.exists():
        raise RuntimeError(f"video-subtitle-remover not found at {vsr_script}")

    with tempfile.TemporaryDirectory(prefix="vsr_work_") as tmp:
        raw_out = str(Path(tmp) / "inpainted.mp4")
        env = os.environ.copy()
        env["VSR_MODE"] = "STTN"
        env["QT_QPA_PLATFORM"] = "offscreen"
        env["PYTHONUNBUFFERED"] = "1"
        runner = "\n".join(
            [
                "import sys, threading, time",
                f"sys.path.insert(0, {VSR_DIR!r})",
                "from backend.main import SubtitleRemover",
                "import backend.config as cfg",
                "sttn_det = getattr(cfg.InpaintMode, 'STTN_DET', getattr(cfg.InpaintMode, 'STTN_AUTO', list(cfg.InpaintMode)[0]))",
                "if hasattr(cfg, 'config') and hasattr(cfg.config, 'inpaintMode'): cfg.config.inpaintMode.value = sttn_det",
                "cfg.MODE = sttn_det",
                f"sr = SubtitleRemover({input_path!r}, gui_mode=False)",
                "sr.sub_areas = [(int(sr.frame_height * 0.70), sr.frame_height, 0, sr.frame_width)]",
                f"sr.video_out_path = {raw_out!r}",
                "stop_ev = threading.Event()",
                "def _watch():",
                "    while not stop_ev.wait(1.0):",
                "        p = getattr(sr, 'progress_total', None)",
                "        if p is not None:",
                "            print(f'[vsr-prog] {float(p):.2f}', flush=True)",
                "t = threading.Thread(target=_watch, daemon=True)",
                "t.start()",
                "sr.run()",
                "stop_ev.set()",
            ]
        )
        proc = subprocess.Popen(
            [sys.executable, "-c", runner],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            bufsize=1,
        )
        tail_lines: list[str] = []
        last_pct = 0.0
        assert proc.stdout is not None
        for line in proc.stdout:
            s = line.strip()
            if not s:
                continue
            m_prog = _PROG_RE.search(s)
            if m_prog:
                last_pct = float(m_prog.group(1))
                if on_progress is not None:
                    on_progress("Inpainting subtitles (STTN)", last_pct, f"STTN {last_pct:.1f}%")
                continue
            m_tqdm = _TQDM_RE.search(s)
            if m_tqdm:
                cur_f, tot_f = int(m_tqdm.group(1)), max(1, int(m_tqdm.group(2)))
                last_pct = max(last_pct, min(99.0, (cur_f / tot_f) * 100.0))
                if on_progress is not None:
                    on_progress("Inpainting subtitles (STTN)", last_pct, f"frames {cur_f}/{tot_f}")
            tail_lines.append(s)
            if len(tail_lines) > 40:
                tail_lines.pop(0)
        rc = proc.wait()
        if rc != 0 or not os.path.exists(raw_out):
            raise RuntimeError(f"VSR STTN failed (exit={rc}): " + "\n".join(tail_lines[-20:]))

        if on_progress is not None:
            on_progress("Muxing cleaned video", 99.0, "remuxing audio & chapters")
        mux_cmd = [
            "ffmpeg",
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
            stderr_tail = (mux.stderr or "")[-1500:]
            raise RuntimeError(f"ffmpeg mux failed (exit={mux.returncode}): {stderr_tail}")


class ProcessRequest(BaseModel):
    job_id: str
    input_path: Optional[str] = None
    stream_url: Optional[str] = None


@app.get("/health")
def health():
    vsr_exists = (Path(VSR_DIR) / "backend" / "main.py").exists()
    return {
        "ok": True,
        "model": "sttn",
        "detector": "paddleocr",
        "device": "cuda" if torch.cuda.is_available() else "cpu",
        "vsr_ready": vsr_exists,
    }


@app.get("/status/{job_id}")
def job_status(job_id: str):
    with _status_lock:
        st = _job_status.get(job_id)
    if st is None:
        return {"job_id": job_id, "stage": "", "percent": 0.0, "detail": ""}
    return st


@app.post("/process")
def process_video(req: ProcessRequest):
    work_dir = tempfile.mkdtemp(prefix=f"squisharr_vsr_{req.job_id}_")
    local_in = None
    cleanup_in = False
    out_path = os.path.join(work_dir, f"{req.job_id}.mkv")

    try:
        set_job_status(req.job_id, "Preparing input", 0.0, "")
        if req.input_path and os.path.exists(req.input_path):
            local_in = req.input_path
        elif req.stream_url:
            set_job_status(req.job_id, "Downloading source", 0.0, "")
            local_in = os.path.join(work_dir, "input.mkv")
            cleanup_in = True
            with requests.get(req.stream_url, stream=True, timeout=60) as r:
                r.raise_for_status()
                with open(local_in, "wb") as f:
                    for chunk in r.iter_content(chunk_size=1024 * 1024):
                        if chunk:
                            f.write(chunk)
        else:
            raise HTTPException(status_code=400, detail="neither local input_path nor stream_url is accessible")

        detected, hits, sampled = detect_burned_in_subtitles(
            local_in,
            on_progress=lambda cur, tot, h: set_job_status(
                req.job_id,
                "Detecting subtitles (PaddleOCR)",
                (cur / max(1, tot)) * 100.0,
                f"sampled {cur}/{tot} frames (hits={h})",
            ),
        )
        if not detected:
            shutil.rmtree(work_dir, ignore_errors=True)
            return JSONResponse(
                status_code=422,
                content={
                    "ok": False,
                    "subtitles_detected": False,
                    "detected_frames": hits,
                    "sampled_frames": sampled,
                    "error": f"no burned-in subtitles detected ({hits}/{sampled} sampled frames had subtitle text)",
                },
            )

        set_job_status(req.job_id, "Inpainting subtitles (STTN)", 0.0, f"detected {hits}/{sampled} frames")
        run_vsr_sttn(
            local_in,
            out_path,
            on_progress=lambda stage, pct, detail: set_job_status(req.job_id, stage, pct, detail),
        )
        if cleanup_in and local_in and os.path.exists(local_in):
            os.remove(local_in)

        return FileResponse(
            out_path,
            media_type="video/x-matroska",
            filename=f"{req.job_id}.mkv",
        )
    except HTTPException:
        shutil.rmtree(work_dir, ignore_errors=True)
        raise
    except Exception as exc:
        shutil.rmtree(work_dir, ignore_errors=True)
        raise HTTPException(status_code=500, detail=str(exc))
    finally:
        with _status_lock:
            _job_status.pop(req.job_id, None)
