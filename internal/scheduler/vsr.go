package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/google/uuid"
)

func (s *Scheduler) dispatchSubtitleRemovalIfIdle(ctx context.Context, queued []db.Job) {
	if s.vsrActive.Load() {
		return
	}
	s.mu.RLock()
	hasRemoteVSR := s.hasOnlineVSRNodeFn
	s.mu.RUnlock()
	if hasRemoteVSR != nil && hasRemoteVSR() {
		return
	}
	for _, j := range queued {
		if !profile.IsSubtitleRemovalTaskJSON(j.TaskDiffJSON) {
			continue
		}
		if !s.vsrActive.CompareAndSwap(false, true) {
			return
		}
		s.activeWG.Add(1)
		go func(job db.Job) {
			defer s.activeWG.Done()
			defer s.vsrActive.Store(false)
			s.runSubtitleRemovalJob(ctx, job)
		}(j)
		return
	}
}

func (s *Scheduler) runSubtitleRemovalJob(ctx context.Context, job db.Job) {
	start := time.Now().UTC()
	if err := s.store.MarkJobStartedWithWorker(job.ID, start, db.WorkerGPU); err != nil {
		return
	}
	jobCtx, cancel := context.WithCancel(ctx)
	s.cancelMu.Lock()
	s.activeCancels[job.ID] = cancel
	s.cancelMu.Unlock()
	defer func() {
		cancel()
		s.cancelMu.Lock()
		delete(s.activeCancels, job.ID)
		s.cancelMu.Unlock()
		if s.Tracker != nil {
			s.Tracker.Delete(job.ID)
		}
		s.liveLogMu.Lock()
		delete(s.liveLogs, job.ID)
		s.liveLogMu.Unlock()
	}()

	var logBuf bytes.Buffer
	appendLog := func(line string) {
		logBuf.WriteString(line)
		if !strings.HasSuffix(line, "\n") {
			logBuf.WriteByte('\n')
		}
		s.setLiveLog(job.ID, logBuf.String())
	}

	finishFailed := func(mf *db.MediaFile, summary string) {
		fin := time.Now().UTC()
		job.FinishedAt = &fin
		job.DurationMS = fin.Sub(start).Milliseconds()
		job.Status = db.JobStatusFailed
		job.ErrorSummary = summary
		appendLog("[vsr] failed: " + summary)
		if s.logStore != nil {
			if rel, sz, err := s.logStore.WriteJobLog(job.ID, logBuf.String()); err == nil {
				job.LogPath = rel
				job.LogSizeBytes = sz
			}
		}
		_ = s.store.UpdateJobCompletion(&job)
		if mf != nil {
			_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusFailed, "")
		}
	}

	mf, err := s.store.GetMediaFile(job.FileID)
	if err != nil {
		finishFailed(nil, fmt.Sprintf("load media file: %v", err))
		return
	}
	lib, err := s.store.GetLibrary(job.LibraryID)
	if err != nil {
		finishFailed(mf, fmt.Sprintf("load library: %v", err))
		return
	}

	vsrURL, _ := s.store.GetAppSetting("vsr_sidecar_url")
	vsrURL = strings.TrimRight(strings.TrimSpace(vsrURL), "/")
	if vsrURL == "" {
		finishFailed(mf, "vsr_sidecar_url is not configured")
		return
	}

	if s.Tracker != nil {
		s.Tracker.SetStage(job.ID, "Detecting subtitles (PaddleOCR)")
	}
	appendLog(fmt.Sprintf("[vsr] sidecar=%s file=%s", vsrURL, mf.Path))
	appendLog("[vsr] step 1: scanning sampled frames for burned-in subtitles via PaddleOCR...")

	payload := map[string]any{
		"job_id":     job.ID,
		"input_path": mf.Path,
	}
	s.mu.RLock()
	streamFn := s.vsrStreamURLFn
	s.mu.RUnlock()
	if streamFn != nil {
		if streamURL := streamFn(job.ID, mf.Path); streamURL != "" {
			payload["stream_url"] = streamURL
		}
	}
	reqBody, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(jobCtx, http.MethodPost, vsrURL+"/process", bytes.NewReader(reqBody))
	if err != nil {
		finishFailed(mf, fmt.Sprintf("build sidecar request: %v", err))
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")

	pollDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		pollClient := &http.Client{Timeout: 3 * time.Second}
		lastDetail := ""
		stageStart := time.Now()
		lastStage := ""
		for {
			select {
			case <-pollDone:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				req, rErr := http.NewRequestWithContext(jobCtx, http.MethodGet, vsrURL+"/status/"+job.ID, nil)
				if rErr != nil {
					continue
				}
				r, dErr := pollClient.Do(req)
				if dErr != nil {
					continue
				}
				var st struct {
					Stage   string  `json:"stage"`
					Percent float64 `json:"percent"`
					Detail  string  `json:"detail"`
				}
				_ = json.NewDecoder(r.Body).Decode(&st)
				_ = r.Body.Close()
				if st.Stage == "" {
					continue
				}
				if st.Stage != lastStage {
					lastStage = st.Stage
					stageStart = time.Now()
				}
				var eta float64
				if st.Percent > 0.5 && st.Percent < 100 {
					eta = time.Since(stageStart).Seconds() * (100 - st.Percent) / st.Percent
				}
				if s.Tracker != nil {
					s.Tracker.SetStageProgress(job.ID, st.Stage, st.Percent, eta)
				}
				if st.Detail != "" && st.Detail != lastDetail {
					lastDetail = st.Detail
					appendLog(fmt.Sprintf("[vsr] %s: %s (%.1f%%)", st.Stage, st.Detail, st.Percent))
				}
			}
		}
	}()

	client := &http.Client{Timeout: 0}
	resp, err := client.Do(httpReq)
	close(pollDone)
	if err != nil {
		if jobCtx.Err() != nil {
			finishFailed(mf, "cancelled by user")
			return
		}
		finishFailed(mf, fmt.Sprintf("sidecar request failed: %v", err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnprocessableEntity {
		var errResp struct {
			Error           string `json:"error"`
			DetectedFrames  int    `json:"detected_frames"`
			SampledFrames   int    `json:"sampled_frames"`
			SubtitlesDetect bool   `json:"subtitles_detected"`
		}
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = json.Unmarshal(rawErr, &errResp)
		msg := strings.TrimSpace(errResp.Error)
		if msg == "" {
			msg = "no burned-in subtitles detected"
		}
		appendLog(fmt.Sprintf("[vsr] subtitle check negative (%d/%d frames): skipping STTN inpainting", errResp.DetectedFrames, errResp.SampledFrames))
		finishFailed(mf, msg)
		return
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		finishFailed(mf, fmt.Sprintf("sidecar returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr))))
		return
	}

	if s.Tracker != nil {
		s.Tracker.SetStage(job.ID, "Inpainting subtitles (STTN)")
	}
	appendLog("[vsr] subtitles detected; receiving STTN-inpainted video from sidecar...")

	cacheDir := s.cfg.CacheDir
	if strings.TrimSpace(lib.CacheDir) != "" {
		cacheDir = lib.CacheDir
	}
	_ = os.MkdirAll(cacheDir, 0755)
	tempOut := filepath.Join(cacheDir, job.ID+".mkv")
	outFile, err := os.Create(tempOut)
	if err != nil {
		finishFailed(mf, fmt.Sprintf("create cache output: %v", err))
		return
	}
	written, copyErr := io.Copy(outFile, resp.Body)
	closeErr := outFile.Close()
	if copyErr != nil || closeErr != nil || written == 0 {
		_ = os.Remove(tempOut)
		finishFailed(mf, fmt.Sprintf("read sidecar output failed (bytes=%d): %v", written, copyErr))
		return
	}
	appendLog(fmt.Sprintf("[vsr] received %d bytes; finalizing into library...", written))

	var stageFn func(string)
	var copyBackFn func(int64, int64, float64)
	if s.Tracker != nil {
		stageFn = func(stage string) { s.Tracker.SetStage(job.ID, stage) }
		copyBackFn = func(copied, total int64, rate float64) {
			if total <= 0 {
				return
			}
			pct := float64(copied) / float64(total) * 100
			var eta float64
			if rate > 0 {
				eta = float64(total-copied) / rate
			}
			s.Tracker.SetStageProgress(job.ID, "Move to library", pct, eta)
		}
	}

	finalPath, ver, verErr := s.finalizeTranscode(
		jobCtx, &job, *mf, *lib, false, 0, tempOut, ".mkv", stageFn, copyBackFn,
	)
	_ = os.Remove(tempOut)
	if verErr != nil {
		appendLog("[vsr] finalize error: " + verErr.Error())
	} else {
		appendLog(fmt.Sprintf("[vsr] replaced=%s original=%d output=%d", finalPath, ver.OriginalSize, ver.OutputSize))
	}

	fin := time.Now().UTC()
	job.FinishedAt = &fin
	job.DurationMS = fin.Sub(start).Milliseconds()
	if s.logStore != nil {
		if rel, sz, err := s.logStore.WriteJobLog(job.ID, logBuf.String()); err == nil {
			job.LogPath = rel
			job.LogSizeBytes = sz
		}
	}
	_ = s.store.UpdateJobCompletion(&job)
	if verErr == nil && job.Status == db.JobStatusSuccess {
		s.requeueAfterSubtitleRemoval(jobCtx, *mf, *lib, finalPath)
	}
}

func (s *Scheduler) requeueAfterSubtitleRemoval(ctx context.Context, mf db.MediaFile, lib db.Library, finalPath string) {
	if s.store == nil || !lib.Enabled {
		return
	}
	if active, err := s.store.HasActiveJobForFile(mf.ID); err != nil || active {
		return
	}
	prof, err := s.store.GetProfile(lib.ProfileID)
	if err != nil {
		return
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		return
	}
	if strings.TrimSpace(finalPath) == "" {
		finalPath = mf.Path
	}

	var probe scanner.ProbeResult
	var rawJSON string
	if probed, raw, perr := scanner.Probe(ctx, s.ffprobePath, finalPath); perr == nil && probed != nil && strings.TrimSpace(raw) != "" {
		probe = *probed
		rawJSON = raw
	} else if strings.TrimSpace(mf.FFprobeJSON) != "" {
		_ = json.Unmarshal([]byte(mf.FFprobeJSON), &probe)
	} else {
		return
	}

	mf.Path = finalPath
	if rawJSON != "" {
		mf.FFprobeJSON = rawJSON
	}
	if st, serr := os.Stat(finalPath); serr == nil {
		mf.SizeBytes = st.Size()
		mf.MtimeNS = st.ModTime().UnixNano()
	}

	diff := profile.Evaluate(spec, &probe, finalPath)
	if len(diff.Tasks) == 0 {
		mf.Status = db.FileStatusCompliant
		_ = s.store.UpsertMediaFile(&mf)
		return
	}

	mf.Status = db.FileStatusQueued
	if err := s.store.UpsertMediaFile(&mf); err != nil {
		return
	}
	taskBytes, err := json.Marshal(diff.Tasks)
	if err != nil {
		return
	}
	compiled := compiler.Compile(diff, spec, &probe, s.encoder, "{{INPUT}}", "{{OUTPUT}}")
	_ = s.store.CreateJob(&db.Job{
		ID:                uuid.NewString(),
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		WorkerType:        diff.WorkerType,
		ProfileVersion:    prof.Version,
		TaskDiffJSON:      string(taskBytes),
		FFmpegCommand:     "ffmpeg " + strings.Join(compiled.Args, " "),
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	})
}
