package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/nodedefaults"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/version"
)

func (s *Server) localNodeDisplayName() string {
	if s.store != nil {
		if custom, err := s.store.GetAppSetting("local_node_name"); err == nil && strings.TrimSpace(custom) != "" {
			return strings.TrimSpace(custom)
		}
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "Host (Server)"
	} else {
		hostname = hostname + " (Server)"
	}
	return hostname
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	counts := s.sched.GetWorkerCounts()
	maxCounts := s.sched.GetMaxWorkerCounts()
	allowCPU, allowGPU := s.sched.GetLocalOverflow()
	hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
	smart := s.sched.GetIntelligentQueuing()
	localAuto := s.sched.GetLocalAutoWorkers()
	gpuWorkers := counts.GPU
	maxGPUWorkers := maxCounts.GPU
	if !hasNVENC {
		gpuWorkers = 0
		maxGPUWorkers = 0
		allowGPU = false
	}
	now := time.Now()
	localSched, _ := s.store.GetNodeSchedule("local")
	localBase := counts
	if smart {
		localBase = maxCounts
	}
	localSchedDec := s.sched.GetNodeScheduleDecision("local", localBase, now)
	effLocal := s.sched.GetEffectiveNodeWorkers("local", localSchedDec.Caps, localAuto, hasNVENC)
	localVSRStatus, localVSRErr, localVSREnabled := s.sched.LocalVSRStatus()
	localVSRStage, localVSRProg := s.sched.LocalVSRProgress()
	localNode := nodegrpc.RemoteNode{
		NodeID:               "local",
		Hostname:             s.localNodeDisplayName(),
		Version:              version.Version,
		OS:                   runtime.GOOS,
		Arch:                 runtime.GOARCH,
		Incompatible:         false,
		AllowCPUForGPU:       allowCPU,
		AllowGPUForCPU:       allowGPU,
		AutoWorkers:          smart,
		EffectiveAutoWorkers: smart,
		EffectiveWorkers: &nodegrpc.NodeWorkers{
			GPU: effLocal.GPU,
			CPU: effLocal.CPU,
			IO:  effLocal.IO,
		},
		Schedule:      &localSched,
		ScheduleState: localSchedDec.State,
		StatusReason:  s.sched.NodeStatusReason("local", false, s.sched.IsPaused(), localSchedDec.State, localSchedDec.Caps, now),
		IsLocal:      true,
		CPUCores:     runtime.NumCPU(),
		HasNVENC:     hasNVENC,
		Capabilities: nodegrpc.NodeCapabilities(hasNVENC),
		CacheDir:     s.sched.GetCacheDir(),
		VSREnabled:   localVSREnabled,
		VSRStatus:    localVSRStatus,
		VSRError:     localVSRErr,
		VSRStage:     localVSRStage,
		VSRProgress:  localVSRProg,
		CacheInput:   s.sched.GetCacheInput(),
		Online:       true,
		Paused:       s.sched.IsPaused(),
		Workers: nodegrpc.NodeWorkers{
			GPU: gpuWorkers,
			CPU: counts.CPU,
			IO:  counts.IO,
		},
		MaxWorkers: nodegrpc.NodeWorkers{
			GPU: maxGPUWorkers,
			CPU: maxCounts.CPU,
			IO:  maxCounts.IO,
		},
		LastHeartbeat: time.Now().UTC(),
	}
	nodes := []nodegrpc.RemoteNode{localNode}
	if s.hub != nil {
		for _, rn := range s.hub.ListNodes() {
			rBase := scheduler.WorkerCounts{
				GPU: rn.Workers.GPU,
				CPU: rn.Workers.CPU,
				IO:  rn.Workers.IO,
			}
			if smart {
				rBase = scheduler.WorkerCounts{
					GPU: rn.MaxWorkers.GPU,
					CPU: rn.MaxWorkers.CPU,
					IO:  rn.MaxWorkers.IO,
				}
			}
			rSched, _ := s.store.GetNodeSchedule(rn.NodeID)
			rSchedDec := s.sched.GetNodeScheduleDecision(rn.NodeID, rBase, now)
			effRemote := s.sched.GetEffectiveNodeWorkers(rn.NodeID, rSchedDec.Caps, rn.AutoWorkers, rn.HasNVENC)
			rn.AutoWorkers = smart
			rn.EffectiveAutoWorkers = smart
			rn.EffectiveWorkers = &nodegrpc.NodeWorkers{
				GPU: effRemote.GPU,
				CPU: effRemote.CPU,
				IO:  effRemote.IO,
			}
			rn.Schedule = &rSched
			rn.ScheduleState = rSchedDec.State
			if rn.UpdatePending || rn.Incompatible {
				rn.StatusReason = "Draining active jobs now · Pending update applies when finished"
			} else {
				rn.StatusReason = s.sched.NodeStatusReason(rn.NodeID, true, rn.Paused, rSchedDec.State, rSchedDec.Caps, now)
			}
			nodes = append(nodes, rn)
		}
	}
	writeJSON(w, http.StatusOK, nodes)
}

func (s *Server) handleSetNodeWorkers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req nodegrpc.NodeWorkers
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if s.encoder == nil || s.encoder.Name() != "nvenc" {
			req.GPU = 0
		}
		s.sched.SetWorkerCounts(scheduler.WorkerCounts{GPU: req.GPU, CPU: req.CPU, IO: req.IO})
		writeJSON(w, http.StatusOK, s.sched.GetWorkerCounts())
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeWorkers(id, req); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) handleSetNodeMaxWorkers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req nodegrpc.NodeWorkers
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if s.encoder == nil || s.encoder.Name() != "nvenc" {
			req.GPU = 0
		}
		s.sched.SetMaxWorkerCounts(scheduler.WorkerCounts{GPU: req.GPU, CPU: req.CPU, IO: req.IO})
		writeJSON(w, http.StatusOK, s.sched.GetMaxWorkerCounts())
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeMaxWorkers(id, req); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) handleSetNodePaused(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		s.sched.SetPaused(req.Paused)
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "paused": s.sched.IsPaused()})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodePaused(id, req.Paused); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "paused": req.Paused})
}

func (s *Server) handleSetNodeCacheDir(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		CacheDir string `json:"cache_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	dir := strings.TrimSpace(req.CacheDir)
	if id == "local" {
		s.sched.SetCacheDir(dir)
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "cache_dir": s.sched.GetCacheDir()})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeCacheDir(id, dir); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "cache_dir": dir})
}

func (s *Server) handleSetNodeCacheInput(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id != "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cache_input toggle is only supported on local host node"})
		return
	}
	var req struct {
		CacheInput bool `json:"cache_input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetCacheInput(req.CacheInput)
	if s.store != nil {
		val := "false"
		if req.CacheInput {
			val = "true"
		}
		_ = s.store.SetAppSetting("local_cache_input", val)
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "cache_input": s.sched.GetCacheInput()})
}

func (s *Server) handleNodeStream(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "node hub unavailable", http.StatusServiceUnavailable)
		return
	}
	jobID := r.PathValue("jobID")
	token := r.URL.Query().Get("token")
	filePath, ok := s.hub.ValidateStreamToken(jobID, token)
	if !ok {
		http.Error(w, "invalid or expired stream token", http.StatusUnauthorized)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		http.Error(w, "source file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "stat failed", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, filepath.Base(filePath), st.ModTime(), f)
}

func (s *Server) handleNodeUpload(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "node hub unavailable", http.StatusServiceUnavailable)
		return
	}
	jobID := r.PathValue("jobID")
	token := r.URL.Query().Get("token")
	if _, ok := s.hub.ValidateStreamToken(jobID, token); !ok {
		http.Error(w, "invalid or expired upload token", http.StatusUnauthorized)
		return
	}
	cacheDir := s.hub.CacheDir()
	if cacheDir == "" {
		http.Error(w, "server cache directory unavailable", http.StatusInternalServerError)
		return
	}
	_ = os.MkdirAll(cacheDir, 0o755)
	dst := filepath.Join(cacheDir, fmt.Sprintf("%s.remote.out", jobID))
	outFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "failed to open output file", http.StatusInternalServerError)
		return
	}
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(outFile, r.Body, buf); err != nil {
		_ = outFile.Close()
		_ = os.Remove(dst)
		http.Error(w, "upload stream failed", http.StatusBadRequest)
		return
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(dst)
		http.Error(w, "failed to finalize output file", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleRenameNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if id == "local" {
		if s.store != nil {
			if err := s.store.SetAppSetting("local_node_name", name); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"node_id": "local", "name": name})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.RenameNode(id, name); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "name": name})
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete local host node"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.DeleteNode(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleSetNodeAutoUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot configure auto-update on local node"})
		return
	}
	var req struct {
		AutoUpdate bool `json:"auto_update"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeAutoUpdate(id, req.AutoUpdate); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "auto_update": req.AutoUpdate})
}

func (s *Server) handleSetNodeAutoWorkers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		AutoWorkers bool `json:"auto_workers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	smart := s.sched != nil && s.sched.GetIntelligentQueuing()
	if !req.AutoWorkers && smart {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Automatic worker scaling cannot be disabled while Intelligent Hardware Queuing is enabled"})
		return
	}
	if id == "local" {
		s.sched.SetLocalAutoWorkers(req.AutoWorkers)
		if s.store != nil {
			val := "false"
			if req.AutoWorkers {
				val = "true"
			}
			_ = s.store.SetAppSetting("local_auto_workers", val)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":                "local",
			"auto_workers":           req.AutoWorkers,
			"effective_auto_workers": smart || req.AutoWorkers,
		})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeAutoWorkers(id, req.AutoWorkers); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":                id,
		"auto_workers":           req.AutoWorkers,
		"effective_auto_workers": smart || req.AutoWorkers,
	})
}

func (s *Server) handleSetNodeLaunchSettings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot configure launch settings on local node"})
		return
	}
	var req struct {
		RunOnStartup bool   `json:"run_on_startup"`
		RunAsService bool   `json:"run_as_service"`
		RunMode      string `json:"run_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.RunAsService {
		req.RunOnStartup = false
	}
	if req.RunMode != "tray" {
		req.RunMode = "windowed"
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeLaunchSettings(id, req.RunOnStartup, req.RunAsService, req.RunMode); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":        id,
		"run_on_startup": req.RunOnStartup,
		"run_as_service": req.RunAsService,
		"run_mode":       req.RunMode,
	})
}

func (s *Server) handleSetNodeVSR(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "node id is required"})
		return
	}
	var req struct {
		VSREnabled bool `json:"vsr_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if err := s.sched.SetLocalVSREnabled(req.VSREnabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":     id,
			"vsr_enabled": req.VSREnabled,
		})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeVSR(id, req.VSREnabled); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":     id,
		"vsr_enabled": req.VSREnabled,
	})
}

func (s *Server) handleSetNodeOverflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		AllowCPUForGPU bool `json:"allow_cpu_for_gpu"`
		AllowGPUForCPU bool `json:"allow_gpu_for_cpu"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if id == "local" {
		if s.encoder == nil || s.encoder.Name() != "nvenc" {
			req.AllowGPUForCPU = false
		}
		s.sched.SetLocalOverflow(req.AllowCPUForGPU, req.AllowGPUForCPU)
		if s.store != nil {
			bStr := func(b bool) string {
				if b {
					return "true"
				}
				return "false"
			}
			_ = s.store.SetAppSetting("local_allow_cpu_for_gpu", bStr(req.AllowCPUForGPU))
			_ = s.store.SetAppSetting("local_allow_gpu_for_cpu", bStr(req.AllowGPUForCPU))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node_id":           "local",
			"allow_cpu_for_gpu": req.AllowCPUForGPU,
			"allow_gpu_for_cpu": req.AllowGPUForCPU,
		})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	if err := s.hub.SetNodeOverflow(id, req.AllowCPUForGPU, req.AllowGPUForCPU); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":           id,
		"allow_cpu_for_gpu": req.AllowCPUForGPU,
		"allow_gpu_for_cpu": req.AllowGPUForCPU,
	})
}

func (s *Server) handleSetNodeSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req db.NodeSchedule
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	norm := db.NormalizeNodeSchedule(req)
	if id != "local" {
		if s.hub == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
			return
		}
		if _, ok := s.hub.GetNode(id); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "node not found"})
			return
		}
	}
	if err := s.store.SetNodeSchedule(id, norm); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"node_id":  id,
		"schedule": norm,
	})
}

func (s *Server) handlePushNodeUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || id == "local" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot push update to local node"})
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	node, ok := s.hub.GetNode(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "node not found"})
		return
	}
	if !node.Online {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "node is offline"})
		return
	}
	targetOS := node.OS
	if targetOS == "" {
		targetOS = "linux"
	}
	targetArch := node.Arch
	if targetArch == "" {
		targetArch = "amd64"
	}
	var filename string
	for _, b := range downloadableBinaries {
		if b.OS == targetOS && b.Arch == targetArch {
			filename = b.Filename
			break
		}
	}
	if filename == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("no prebuilt node binary for %s/%s", targetOS, targetArch)})
		return
	}
	if s.cfg.DownloadsDir == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "downloads directory not configured"})
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	if _, err := os.Stat(fullPath); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("binary %s is not available on server", filename)})
		return
	}
	if err := s.hub.RequestNodeUpdate(id, filename); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "update_queued",
		"node_id":        id,
		"target_version": version.Version,
		"filename":       filename,
	})
}

func (s *Server) handleNodeUpdateDownload(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	allowed := false
	for _, b := range downloadableBinaries {
		if b.Filename == filename {
			allowed = true
			break
		}
	}
	if !allowed || s.cfg.DownloadsDir == "" {
		http.Error(w, "binary not found", http.StatusNotFound)
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	if _, err := os.Stat(fullPath); err != nil {
		http.Error(w, "binary not built or unavailable", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, fullPath)
}

var downloadableBinaries = []struct {
	Filename string `json:"filename"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Label    string `json:"label"`
}{
	{Filename: "squisharr-node-windows-amd64.exe", OS: "windows", Arch: "amd64", Label: "Windows (64-bit)"},
	{Filename: "squisharr-node-linux-amd64", OS: "linux", Arch: "amd64", Label: "Linux (64-bit)"},
}

func (s *Server) handleListDownloads(w http.ResponseWriter, r *http.Request) {
	type item struct {
		Filename    string `json:"filename"`
		OS          string `json:"os"`
		Arch        string `json:"arch"`
		Label       string `json:"label"`
		Available   bool   `json:"available"`
		SizeBytes   int64  `json:"size_bytes"`
		DownloadURL string `json:"download_url"`
	}
	out := make([]item, 0, len(downloadableBinaries))
	for _, b := range downloadableBinaries {
		entry := item{
			Filename:    b.Filename,
			OS:          b.OS,
			Arch:        b.Arch,
			Label:       b.Label,
			DownloadURL: "/api/downloads/" + b.Filename,
		}
		if s.cfg.DownloadsDir != "" {
			if info, err := os.Stat(filepath.Join(s.cfg.DownloadsDir, b.Filename)); err == nil && !info.IsDir() {
				entry.Available = true
				entry.SizeBytes = info.Size()
			}
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"grpc_port":      s.cfg.GRPCPort,
		"server_version": version.Version,
		"binaries":       out,
	})
}

func requestDefaultServerAddr(r *http.Request, grpcPort int) string {
	rawHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if rawHost != "" {
		if idx := strings.IndexByte(rawHost, ','); idx >= 0 {
			rawHost = strings.TrimSpace(rawHost[:idx])
		}
	} else {
		rawHost = strings.TrimSpace(r.Host)
	}
	if rawHost == "" {
		return ""
	}
	host := rawHost
	if h, _, err := net.SplitHostPort(rawHost); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return ""
	}
	if grpcPort <= 0 {
		grpcPort = 9494
	}
	return net.JoinHostPort(host, strconv.Itoa(grpcPort))
}

func (s *Server) handleDownloadBinary(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	allowed := false
	for _, b := range downloadableBinaries {
		if b.Filename == filename {
			allowed = true
			break
		}
	}
	if !allowed || s.cfg.DownloadsDir == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "binary not found"})
		return
	}
	fullPath := filepath.Join(s.cfg.DownloadsDir, filename)
	f, err := os.Open(fullPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "binary not built or unavailable"})
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "binary not built or unavailable"})
		return
	}

	var trailer []byte
	if serverAddr := requestDefaultServerAddr(r, s.cfg.GRPCPort); serverAddr != "" {
		trailer, _ = nodedefaults.EncodeTrailer(nodedefaults.Config{ServerURL: serverAddr})
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size()+int64(len(trailer)), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
	if len(trailer) > 0 {
		_, _ = w.Write(trailer)
	}
}
