package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/preview"
	"github.com/google/uuid"
)

func (s *Server) handleJobsByStatus(status db.JobStatus, isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		var jobs []db.EnrichedJob
		var err error
		if status == db.JobStatusQueued && s.sched != nil && !s.sched.GetIntelligentQueuing() {
			jobs, err = s.store.ListEnrichedQueuedJobsSortedFiltered(isTest, 10000, s.sched.GetQueueSort(), q)
		} else {
			jobs, err = s.store.ListEnrichedJobsByStatusFiltered(status, isTest, 10000, q)
			if err == nil && status == db.JobStatusQueued && s.sched != nil && s.sched.GetIntelligentQueuing() {
				jobs = s.sched.PrioritizeEnrichedJobs(jobs)
			}
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if jobs == nil {
			jobs = []db.EnrichedJob{}
		}
		if status == db.JobStatusRunning {
			s.applyLiveProgress(jobs)
		}
		writeJSON(w, http.StatusOK, jobs)
	}
}

func isServerDeliveryStage(stage string) bool {
	st := strings.ToLower(strings.TrimSpace(stage))
	return st == "queued for server" || strings.HasPrefix(st, "verifying output") || st == "move to library"
}

func (s *Server) applyLiveProgress(jobs []db.EnrichedJob) {
	if s.sched == nil || s.sched.Tracker == nil {
		return
	}
	for i := range jobs {
		if info, ok := s.sched.Tracker.Get(jobs[i].ID); ok {
			jobs[i].ProgressPercent = info.Percent
			jobs[i].FPS = info.FPS
			jobs[i].Speed = info.Speed
			jobs[i].ETASec = info.ETASec
			jobs[i].CurrentSizeBytes = info.CurrentSizeBytes
			jobs[i].ProjectedSizeBytes = info.ProjectedSizeBytes
			if jobs[i].OriginalSizeBytes > 0 && info.ProjectedSizeBytes > 0 {
				jobs[i].CompressionRatio = float64(info.ProjectedSizeBytes) / float64(jobs[i].OriginalSizeBytes)
			}
			jobs[i].Stage = info.Stage
			jobs[i].Bottleneck = info.Bottleneck
			if isServerDeliveryStage(info.Stage) {
				jobs[i].NodeID = "local"
			}
		}
	}
}

func (s *Server) handleCompleteEntries(isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		jobs, err := s.store.ListCompleteEntries(isTest, 10000, q)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if jobs == nil {
			jobs = []db.EnrichedJob{}
		}
		writeJSON(w, http.StatusOK, jobs)
	}
}

func (s *Server) handlePrioritizeJobs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JobIDs []string `json:"job_ids"`
		Reset  bool     `json:"reset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(req.JobIDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": 0})
		return
	}
	var err error
	if req.Reset {
		err = s.store.ResetJobsPriority(req.JobIDs)
	} else {
		err = s.store.BumpJobsPriority(req.JobIDs)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": len(req.JobIDs)})
}

func (s *Server) handleRequeueJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	newID := uuid.NewString()
	isTest, err := s.store.RequeueJob(id, newID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if isTest {
		go s.runQueuedTestJobs([]string{newID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "requeued", "job_id": newID})
}

func (s *Server) handleRequeueAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsTest bool `json:"is_test"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	created, err := s.store.RequeueAllFailed(req.IsTest, uuid.NewString)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.IsTest && len(created) > 0 {
		go s.runQueuedTestJobs(created)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "requeued", "count": len(created)})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cancelled := s.sched.CancelJob(id)
	if !cancelled {
		s.testMu.Lock()
		if cancel, ok := s.testJobCancels[id]; ok && cancel != nil {
			cancel()
			cancelled = true
		}
		s.testMu.Unlock()
	}
	if s.hub != nil {
		s.hub.RequestCancelJob(id)
	}
	if err := s.store.MarkJobCancelled(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "job_id": id})
}

func (s *Server) handleIgnoreJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.IgnoreJobFile(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
}

func (s *Server) handleDeleteJobSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	fileID, filePath, isTest, err := s.store.GetJobSourceFile(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	if isTest {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete source files from Test Mode"})
		return
	}
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.store.DeleteMediaFile(fileID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "path": filePath})
}

func (s *Server) handleIgnoreAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsTest bool `json:"is_test"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	count, err := s.store.IgnoreAllFailed(req.IsTest)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ignored", "count": count})
}

func (s *Server) handleGetJobLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.sched != nil {
		if live, ok := s.sched.GetLiveLog(id); ok {
			writeJSON(w, http.StatusOK, map[string]string{"job_id": id, "log": live})
			return
		}
	}
	if s.logStore == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "log store unavailable"})
		return
	}
	content, err := s.logStore.ReadJobLog(fmt.Sprintf("%s.log.gz", id))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "log not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"job_id": id, "log": content})
}

func (s *Server) handleFileHistory(w http.ResponseWriter, r *http.Request) {
	fileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file id"})
		return
	}
	isTest := r.URL.Query().Get("is_test") == "true"
	jobs, err := s.store.ListJobsForFileByMode(fileID, isTest)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if jobs == nil {
		jobs = []db.Job{}
	}
	if s.sched != nil {
		if keep := s.sched.GetMaxLogsPerFile(); keep > 0 && len(jobs) > keep {
			jobs = jobs[:keep]
		}
	}
	for i := range jobs {
		if jobs[i].Status != db.JobStatusSuccess {
			continue
		}
		beforePath, afterPath := preview.PreviewPaths(s.cfg.ConfigDir, jobs[i].ID)
		if _, err1 := os.Stat(beforePath); err1 == nil {
			if _, err2 := os.Stat(afterPath); err2 == nil {
				jobs[i].HasPreview = true
				if ts, tsErr := s.store.GetJobPreviewTimestamp(jobs[i].ID); tsErr == nil && ts > 0 {
					jobs[i].PreviewTSSec = ts
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, jobs)
}

func (s *Server) handleStreamFile(w http.ResponseWriter, r *http.Request) {
	fileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || fileID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file id"})
		return
	}
	mf, err := s.store.GetMediaFile(fileID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found"})
		return
	}
	info, err := os.Stat(mf.Path)
	if err != nil || info.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media file missing on disk"})
		return
	}
	if r.URL.Query().Get("compat") == "1" {
		s.serveCompatMP4(w, r, mf, info)
		return
	}
	switch strings.ToLower(filepath.Ext(mf.Path)) {
	case ".mp4", ".m4v":
		w.Header().Set("Content-Type", "video/mp4")
	case ".webm":
		w.Header().Set("Content-Type", "video/webm")
	case ".mkv":
		w.Header().Set("Content-Type", "video/x-matroska")
	case ".mov":
		w.Header().Set("Content-Type", "video/quicktime")
	}
	http.ServeFile(w, r, mf.Path)
}

func (s *Server) serveCompatMP4(w http.ResponseWriter, r *http.Request, mf *db.MediaFile, info os.FileInfo) {
	cacheDir := filepath.Join(s.cfg.CacheDir, "preview-streams")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	allowHEVC := r.URL.Query().Get("hevc") == "1"
	cacheKey := fmt.Sprintf("%d-%d-hevc%t", mf.ID, info.ModTime().UnixNano(), allowHEVC)
	cachePath := filepath.Join(cacheDir, cacheKey+".mp4")

	muVal, _ := s.previewStreamLocks.LoadOrStore(cacheKey, &sync.Mutex{})
	mu := muVal.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	if _, err := os.Stat(cachePath); err != nil {
		vCodec, vPixFmt, aCodec := parseStreamCodecs(mf.FFprobeJSON)
		videoArgs := []string{"-c:v", "libx264", "-preset", "ultrafast", "-crf", "23", "-pix_fmt", "yuv420p"}
		if vCodec == "h264" && !strings.Contains(vPixFmt, "10") && !strings.Contains(vPixFmt, "12") {
			videoArgs = []string{"-c:v", "copy"}
		} else if allowHEVC && vCodec == "hevc" {
			videoArgs = []string{"-c:v", "copy", "-tag:v", "hvc1"}
		}
		audioArgs := []string{"-c:a", "aac", "-ac", "2"}
		if aCodec == "aac" || aCodec == "mp3" {
			audioArgs = []string{"-c:a", "copy"}
		}

		tmpPath := cachePath + ".tmp.mp4"
		_ = os.Remove(tmpPath)
		args := []string{"-y", "-hide_banner", "-loglevel", "error", "-i", mf.Path, "-map", "0:v:0", "-map", "0:a:0?"}
		args = append(args, videoArgs...)
		args = append(args, audioArgs...)
		args = append(args, "-sn", "-movflags", "+faststart", tmpPath)

		cmd := exec.CommandContext(r.Context(), "ffmpeg", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Remove(tmpPath)
			writeJSON(w, http.StatusInternalServerError, map[string]string{
				"error": fmt.Sprintf("compat stream failed: %v (%s)", err, strings.TrimSpace(string(out))),
			})
			return
		}
		if err := os.Rename(tmpPath, cachePath); err != nil {
			_ = os.Remove(tmpPath)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	w.Header().Set("Content-Type", "video/mp4")
	http.ServeFile(w, r, cachePath)
}

func parseStreamCodecs(ffprobeJSON string) (videoCodec, videoPixFmt, audioCodec string) {
	if strings.TrimSpace(ffprobeJSON) == "" {
		return "", "", ""
	}
	var parsed struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			PixFmt    string `json:"pix_fmt"`
		} `json:"streams"`
	}
	if err := json.Unmarshal([]byte(ffprobeJSON), &parsed); err != nil {
		return "", "", ""
	}
	for _, st := range parsed.Streams {
		switch st.CodecType {
		case "video":
			if videoCodec == "" {
				videoCodec = strings.ToLower(st.CodecName)
				videoPixFmt = strings.ToLower(st.PixFmt)
			}
		case "audio":
			if audioCodec == "" {
				audioCodec = strings.ToLower(st.CodecName)
			}
		}
	}
	return videoCodec, videoPixFmt, audioCodec
}

func (s *Server) handleGetJobPreview(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	kind := strings.TrimSpace(r.PathValue("kind"))
	if id == "" || strings.Contains(id, "/") || strings.Contains(id, `\`) || strings.Contains(id, "..") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid job id"})
		return
	}
	beforePath, afterPath := preview.PreviewPaths(s.cfg.ConfigDir, id)
	var target string
	switch kind {
	case "before":
		target = beforePath
	case "after":
		target = afterPath
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "preview kind must be before or after"})
		return
	}
	if _, err := os.Stat(target); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "preview not found"})
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, target)
}

func (s *Server) handleGetLoggingSettings(w http.ResponseWriter, _ *http.Request) {
	maxPerFile := 3
	if s.sched != nil {
		maxPerFile = s.sched.GetMaxLogsPerFile()
	}
	count, totalBytes, _ := s.store.GetLogStorageStats()
	previewCount, previewBytes := preview.GetPreviewStorageStats(s.cfg.ConfigDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"max_logs_per_file": maxPerFile,
		"log_count":         count,
		"preview_count":     previewCount,
		"log_total_bytes":   totalBytes + previewBytes,
	})
}

func (s *Server) handleUpdateLoggingSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxLogsPerFile int `json:"max_logs_per_file"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.MaxLogsPerFile < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "max_logs_per_file must be 0 or greater"})
		return
	}
	pruned := 0
	if s.sched != nil {
		s.sched.SetMaxLogsPerFile(req.MaxLogsPerFile)
		var err error
		pruned, err = s.sched.PruneAllLogs()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	count, totalBytes, _ := s.store.GetLogStorageStats()
	previewCount, previewBytes := preview.GetPreviewStorageStats(s.cfg.ConfigDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"max_logs_per_file": req.MaxLogsPerFile,
		"pruned":            pruned,
		"log_count":         count,
		"preview_count":     previewCount,
		"log_total_bytes":   totalBytes + previewBytes,
	})
}

func (s *Server) handleExportServerLogs(w http.ResponseWriter, _ *http.Request) {
	text := ""
	if s.serverLogBuf != nil {
		text = s.serverLogBuf.String()
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="squisharr-server-logs.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}

func (s *Server) handleExportNodeLogs(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	if nodeID == "" || nodeID == "local" {
		s.handleExportServerLogs(w, r)
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "remote node hub unavailable"})
		return
	}
	text, err := s.hub.FetchRemoteNodeLogs(r.Context(), nodeID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	safeName := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, nodeID)
	if safeName == "" {
		safeName = "remote"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="squisharr-node-%s-logs.txt"`, safeName))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}
