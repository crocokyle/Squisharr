package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/google/uuid"
)

func (s *Server) handleSearchLibraryFiles(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 50
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	fetchLimit := limit * 3
	if fetchLimit > 500 {
		fetchLimit = 500
	}
	files, err := s.store.SearchMediaFiles(q, fetchLimit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	libs, _ := s.store.ListLibraries()
	libNames := make(map[int64]string, len(libs))
	for _, l := range libs {
		libNames[l.ID] = l.Name
	}

	type fileItem struct {
		ID          int64  `json:"id"`
		LibraryID   int64  `json:"library_id"`
		LibraryName string `json:"library_name"`
		Filename    string `json:"filename"`
		Path        string `json:"path"`
		SizeBytes   int64  `json:"size_bytes"`
		Status      string `json:"status"`
	}
	out := make([]fileItem, 0, len(files))
	for _, f := range files {
		if info, err := os.Stat(f.Path); err != nil || info.IsDir() {
			continue
		}
		out = append(out, fileItem{
			ID:          f.ID,
			LibraryID:   f.LibraryID,
			LibraryName: libNames[f.LibraryID],
			Filename:    filepath.Base(f.Path),
			Path:        f.Path,
			SizeBytes:   f.SizeBytes,
			Status:      string(f.Status),
		})
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleVSRHealth(w http.ResponseWriter, r *http.Request) {
	_, _, localVSREnabled := s.sched.LocalVSRStatus()
	nodeVSRReady := (s.hub != nil && s.hub.HasOnlineVSRNode()) || s.sched.HasLocalVSRInstalled()
	nodeVSREnabled := (s.hub != nil && s.hub.HasAnyVSRNode()) || localVSREnabled
	vsrURL, _ := s.store.GetAppSetting("vsr_sidecar_url")
	vsrURL = strings.TrimRight(strings.TrimSpace(vsrURL), "/")
	if vsrURL == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"configured":       false,
			"reachable":        false,
			"node_vsr_ready":   nodeVSRReady,
			"node_vsr_enabled": nodeVSREnabled,
			"url":              "",
		})
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(vsrURL + "/health")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"configured":       true,
			"reachable":        false,
			"node_vsr_ready":   nodeVSRReady,
			"node_vsr_enabled": nodeVSREnabled,
			"url":              vsrURL,
			"error":            err.Error(),
		})
		return
	}
	defer resp.Body.Close()
	var payload map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&payload)
	writeJSON(w, http.StatusOK, map[string]any{
		"configured":       true,
		"reachable":        resp.StatusCode >= 200 && resp.StatusCode < 300,
		"node_vsr_ready":   nodeVSRReady,
		"node_vsr_enabled": nodeVSREnabled,
		"url":              vsrURL,
		"status":           resp.StatusCode,
		"details":          payload,
	})
}

func (s *Server) handleVSREnqueue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileID         int64  `json:"file_id"`
		SubtitleRegion string `json:"subtitle_region,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.FileID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid file_id is required"})
		return
	}
	vsrURL, _ := s.store.GetAppSetting("vsr_sidecar_url")
	_, _, localVSREnabled := s.sched.LocalVSRStatus()
	hasNodeVSR := (s.hub != nil && s.hub.HasAnyVSRNode()) || localVSREnabled
	if strings.TrimSpace(vsrURL) == "" && !hasNodeVSR {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "configure a VSR sidecar URL or install VSR on the server or a remote node before queuing subtitle removal"})
		return
	}
	if r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		_ = s.store.SetAppSetting("server_public_url", scheme+"://"+r.Host)
	}
	mf, err := s.store.GetMediaFile(req.FileID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media file not found"})
		return
	}
	lib, err := s.store.GetLibrary(mf.LibraryID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	tasksBytes, _ := json.Marshal([]profile.Task{{
		Type:           profile.TaskSubtitleRemoval,
		TargetFormat:   "sttn",
		SubtitleRegion: strings.TrimSpace(req.SubtitleRegion),
	}})
	job := &db.Job{
		ID:                uuid.NewString(),
		FileID:            mf.ID,
		LibraryID:         lib.ID,
		WorkerType:        db.WorkerGPU,
		ProfileVersion:    1,
		TaskDiffJSON:      string(tasksBytes),
		Status:            db.JobStatusQueued,
		OriginalSizeBytes: mf.SizeBytes,
		QueuedAt:          time.Now().UTC(),
	}
	if err := s.store.CreateJob(job); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: jobs.file_id") {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "this file already has a queued or active job — cancel it or wait for it to finish first",
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_ = s.store.BumpJobsPriority([]string{job.ID})
	_ = s.store.UpdateMediaFileStatus(mf.ID, db.FileStatusQueued, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"job_id":   job.ID,
		"file_id":  mf.ID,
		"filename": filepath.Base(mf.Path),
	})
}
