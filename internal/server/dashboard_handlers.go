package server

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/scheduler"
)

func (s *Server) handleGetWorkers(w http.ResponseWriter, r *http.Request) {
	c := s.sched.GetWorkerCounts()
	paused := s.sched.IsPaused()
	if paused && s.hub != nil && s.hub.AnyNodeRunning() {
		paused = false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"gpu":                   c.GPU,
		"cpu":                   c.CPU,
		"io":                    c.IO,
		"paused":                paused,
		"intelligent_queuing":   s.sched.GetIntelligentQueuing(),
		"queue_sort":            s.sched.GetQueueSort(),
		"cluster_status_reason": s.sched.ClusterStatusReason(paused),
	})
}

func (s *Server) handleSetWorkers(w http.ResponseWriter, r *http.Request) {
	var counts scheduler.WorkerCounts
	if err := json.NewDecoder(r.Body).Decode(&counts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetWorkerCounts(counts)
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetWorkersPaused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetPaused(req.Paused)
	if s.hub != nil {
		s.hub.SetAllNodesPaused(req.Paused)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetIntelligentQueuing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.sched.SetIntelligentQueuing(req.Enabled)
	if s.store != nil {
		val := "false"
		if req.Enabled {
			val = "true"
		}
		_ = s.store.SetAppSetting("intelligent_queuing", val)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleSetQueueSort(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sort string `json:"sort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if !db.IsValidQueueSort(req.Sort) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid queue sort"})
		return
	}
	s.sched.SetQueueSort(req.Sort)
	if s.store != nil {
		_ = s.store.SetAppSetting("queue_sort", req.Sort)
	}
	s.handleGetWorkers(w, r)
}

func (s *Server) handleDashboardStatsForMode(isTest bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		granularity := r.URL.Query().Get("granularity")
		if granularity == "" {
			if saved, gErr := s.store.GetAppSetting("job_history_granularity"); gErr == nil && saved != "" {
				granularity = saved
			} else {
				granularity = "minute"
			}
		}
		tzOffset, _ := strconv.Atoi(r.URL.Query().Get("tz_offset"))
		series, err := s.store.GetThroughputStats(granularity, isTest, tzOffset)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if series == nil {
			series = []db.ThroughputPoint{}
		}
		var nodeCaps []db.NodeWorkerCapacity
		var runningETAs map[string]float64
		if s.sched != nil {
			smart := s.sched.GetIntelligentQueuing()
			counts := s.sched.GetWorkerCounts()
			allowCPU, allowGPU := s.sched.GetLocalOverflow()
			hasNVENC := s.encoder != nil && s.encoder.Name() == "nvenc"
			effectiveAuto := smart
			if effectiveAuto {
				allowCPU = true
				if hasNVENC {
					allowGPU = true
				}
			}
			gpuW := counts.GPU
			if !hasNVENC {
				gpuW = 0
				allowGPU = false
			}
			if s.sched.Tracker != nil {
				snap := s.sched.Tracker.Snapshot()
				runningETAs = make(map[string]float64, len(snap))
				for id, info := range snap {
					if info.ETASec > 0 {
						runningETAs[id] = info.ETASec
					}
				}
			}
			cpuW, ioW := counts.CPU, counts.IO
			if effectiveAuto && len(runningETAs) > 0 {
				eff := s.sched.GetEffectiveNodeWorkers("local", counts, s.sched.GetLocalAutoWorkers(), hasNVENC)
				gpuW, cpuW, ioW = eff.GPU, eff.CPU, eff.IO
			}
			nodeCaps = append(nodeCaps, db.NodeWorkerCapacity{
				NodeID:         "local",
				GPU:            gpuW,
				CPU:            cpuW,
				IO:             ioW,
				Paused:         s.sched.IsPaused(),
				AllowCPUForGPU: allowCPU,
				AllowGPUForCPU: allowGPU,
			})
		}
		if s.hub != nil {
			smart := s.sched != nil && s.sched.GetIntelligentQueuing()
			for _, n := range s.hub.ListNodes() {
				if !n.Online {
					continue
				}
				effectiveAuto := smart
				gpuW := n.Workers.GPU
				cpuW, ioW := n.Workers.CPU, n.Workers.IO
				allowCPU := n.AllowCPUForGPU || effectiveAuto
				allowGPU := n.AllowGPUForCPU || effectiveAuto
				if !n.HasNVENC {
					gpuW = 0
					allowGPU = false
				}
				if effectiveAuto && len(runningETAs) > 0 && s.sched != nil {
					eff := s.sched.GetEffectiveNodeWorkers(n.NodeID, scheduler.WorkerCounts{
						GPU: n.Workers.GPU,
						CPU: n.Workers.CPU,
						IO:  n.Workers.IO,
					}, n.AutoWorkers, n.HasNVENC)
					gpuW, cpuW, ioW = eff.GPU, eff.CPU, eff.IO
				}
				nodeCaps = append(nodeCaps, db.NodeWorkerCapacity{
					NodeID:         n.NodeID,
					GPU:            gpuW,
					CPU:            cpuW,
					IO:             ioW,
					Paused:         n.Paused,
					AllowCPUForGPU: allowCPU,
					AllowGPUForCPU: allowGPU,
				})
			}
		}
		buckets, etaSec, err := s.store.GetQueueETAWithNodesAndRunning(isTest, nodeCaps, runningETAs)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		savedBytes, completedCount, err := s.store.GetTotalSpaceSaved(isTest)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		libCompleted, libTotal, _ := s.store.GetLibraryProgress(isTest)
		var libProgress []db.LibraryProgressItem
		if !isTest {
			libProgress, _ = s.store.GetPerLibraryProgress()
		}
		if libProgress == nil {
			libProgress = []db.LibraryProgressItem{}
		}
		type libraryDiskSpace struct {
			LibraryID  int64  `json:"library_id"`
			Name       string `json:"name"`
			Path       string `json:"path"`
			TotalBytes uint64 `json:"total_bytes"`
			FreeBytes  uint64 `json:"free_bytes"`
			UsedBytes  uint64 `json:"used_bytes"`
			Error      string `json:"error,omitempty"`
		}
		libDiskSpace := []libraryDiskSpace{}
		if !isTest {
			if libs, err := s.store.ListLibraries(); err == nil {
				driveIndex := make(map[string]int)
				for _, lib := range libs {
					rootPath := ""
					if len(lib.Paths) > 0 {
						rootPath = lib.Paths[0]
					}
					if rootPath == "" {
						libDiskSpace = append(libDiskSpace, libraryDiskSpace{
							LibraryID: lib.ID,
							Name:      lib.Name,
							Error:     "No root path configured",
						})
						continue
					}
					total, free, driveID, err := s.getDiskInfoCached(rootPath)
					if err != nil {
						libDiskSpace = append(libDiskSpace, libraryDiskSpace{
							LibraryID: lib.ID,
							Name:      lib.Name,
							Path:      rootPath,
							Error:     err.Error(),
						})
						continue
					}
					if idx, ok := driveIndex[driveID]; ok {
						libDiskSpace[idx].Name += ", " + lib.Name
						libDiskSpace[idx].Path += ", " + rootPath
						continue
					}
					var used uint64
					if total >= free {
						used = total - free
					}
					driveIndex[driveID] = len(libDiskSpace)
					libDiskSpace = append(libDiskSpace, libraryDiskSpace{
						LibraryID:  lib.ID,
						Name:       lib.Name,
						Path:       rootPath,
						TotalBytes: total,
						FreeBytes:  free,
						UsedBytes:  used,
					})
				}
			}
		}
		jobCounts, _ := s.store.GetJobStatusCounts(isTest)
		var workers any
		testRunning := false
		if isTest {
			s.testMu.RLock()
			workers = map[string]any{
				"gpu":    s.testWorkers.GPU,
				"cpu":    s.testWorkers.CPU,
				"io":     s.testWorkers.IO,
				"paused": s.testPaused,
			}
			testRunning = s.testRunning
			s.testMu.RUnlock()
		} else {
			c := s.sched.GetWorkerCounts()
			workers = map[string]any{
				"gpu":    c.GPU,
				"cpu":    c.CPU,
				"io":     c.IO,
				"paused": s.sched.IsPaused(),
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"throughput":              series,
			"queue_buckets":           buckets,
			"estimated_eta_sec":       etaSec,
			"total_saved_bytes":       savedBytes,
			"total_completed_count":   completedCount,
			"library_completed_count": libCompleted,
			"library_total_count":     libTotal,
			"library_progress":        libProgress,
			"library_disk_space":      libDiskSpace,
			"workers":                 workers,
			"test_running":            testRunning,
			"job_counts":              jobCounts,
		})
	}
}

func (s *Server) sampleUtilizationLoop() {
	round1 := func(v float64) float64 { return math.Round(v*10) / 10 }
	round2 := func(v float64) float64 { return math.Round(v*100) / 100 }
	record := func() {
		cpuPct, ioWaitPct := s.cpuSampler.SampleBreakdown()
		gpu := metrics.SampleGPU()
		var nodeWork map[string]float64
		if s.sched != nil {
			nodeWork = s.sched.ActiveBurnRateByNode()
		}
		point := map[string]any{
			"bucket":           time.Now().Format("15:04:05"),
			"local_cpu":        round1(cpuPct),
			"local_enc":        round1(gpu.Encoder),
			"local_gpu":        round1(gpu.GPU),
			"local_dec":        round1(gpu.Decoder),
			"local_iowait":     round1(ioWaitPct),
			"local_work_units": round2(nodeWork["local"]),
		}
		if s.hub != nil {
			for _, n := range s.hub.ListNodes() {
				if n.Online {
					point[n.NodeID+"_cpu"] = round1(n.CPUPercent)
					point[n.NodeID+"_enc"] = round1(n.EncoderPercent)
					point[n.NodeID+"_gpu"] = round1(n.GPUPercent)
					point[n.NodeID+"_dec"] = round1(n.DecoderPercent)
					point[n.NodeID+"_iowait"] = round1(n.IOWaitPercent)
					point[n.NodeID+"_work_units"] = round2(nodeWork[n.NodeID])
				}
			}
		}
		s.utilMu.Lock()
		s.utilHistory = append(s.utilHistory, point)
		if len(s.utilHistory) > 60 {
			s.utilHistory = s.utilHistory[len(s.utilHistory)-60:]
		}
		s.utilMu.Unlock()
	}

	record()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for range t.C {
		record()
	}
}

func (s *Server) handleNodesUtilization(w http.ResponseWriter, r *http.Request) {
	type nodeMeta struct {
		NodeID string `json:"node_id"`
		Label  string `json:"label"`
	}
	nodes := []nodeMeta{{NodeID: "local", Label: s.localNodeDisplayName()}}
	if s.hub != nil {
		for _, n := range s.hub.ListNodes() {
			label := n.Hostname
			if label == "" {
				label = n.NodeID
			}
			nodes = append(nodes, nodeMeta{NodeID: n.NodeID, Label: label})
		}
	}
	s.utilMu.RLock()
	series := make([]map[string]any, len(s.utilHistory))
	copy(series, s.utilHistory)
	s.utilMu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":  nodes,
		"series": series,
	})
}
