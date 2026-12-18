package server

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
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

type utilSample struct {
	ts   time.Time
	vals map[string]float64
}

type utilMinuteAgg struct {
	minute time.Time
	sums   map[string]float64
	counts map[string]int
}

func formatUtilPoint(label string, sums map[string]float64, counts map[string]int) map[string]any {
	pt := map[string]any{"bucket": label}
	for k, sum := range sums {
		c := counts[k]
		if c <= 0 {
			continue
		}
		avg := sum / float64(c)
		if strings.HasSuffix(k, "_work_units") {
			pt[k] = math.Round(avg*100) / 100
		} else {
			pt[k] = math.Round(avg*10) / 10
		}
	}
	return pt
}

func (s *Server) sampleUtilizationLoop() {
	record := func() {
		now := time.Now()
		cpuPct, ioWaitPct := s.cpuSampler.SampleBreakdown()
		gpu := metrics.SampleGPU()
		var nodeWork map[string]float64
		if s.sched != nil {
			nodeWork = s.sched.ActiveBurnRateByNode()
		}
		vals := map[string]float64{
			"local_cpu":        cpuPct,
			"local_enc":        gpu.Encoder,
			"local_gpu":        gpu.GPU,
			"local_dec":        gpu.Decoder,
			"local_iowait":     ioWaitPct,
			"local_work_units": nodeWork["local"],
		}
		if s.hub != nil {
			for _, n := range s.hub.ListNodes() {
				if n.Online {
					vals[n.NodeID+"_cpu"] = n.CPUPercent
					vals[n.NodeID+"_enc"] = n.EncoderPercent
					vals[n.NodeID+"_gpu"] = n.GPUPercent
					vals[n.NodeID+"_dec"] = n.DecoderPercent
					vals[n.NodeID+"_iowait"] = n.IOWaitPercent
					vals[n.NodeID+"_work_units"] = nodeWork[n.NodeID]
				}
			}
		}

		minuteKey := now.Truncate(time.Minute)
		s.utilMu.Lock()
		s.utilRaw = append(s.utilRaw, utilSample{ts: now, vals: vals})
		if len(s.utilRaw) > 180 {
			s.utilRaw = s.utilRaw[len(s.utilRaw)-180:]
		}
		if n := len(s.utilMinute); n > 0 && s.utilMinute[n-1].minute.Equal(minuteKey) {
			agg := &s.utilMinute[n-1]
			for k, v := range vals {
				agg.sums[k] += v
				agg.counts[k]++
			}
		} else {
			sums := make(map[string]float64, len(vals))
			counts := make(map[string]int, len(vals))
			for k, v := range vals {
				sums[k] = v
				counts[k] = 1
			}
			s.utilMinute = append(s.utilMinute, utilMinuteAgg{
				minute: minuteKey,
				sums:   sums,
				counts: counts,
			})
			if len(s.utilMinute) > 1440 {
				s.utilMinute = s.utilMinute[len(s.utilMinute)-1440:]
			}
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

	window := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("window")))
	now := time.Now()
	var series []map[string]any

	s.utilMu.RLock()
	switch window {
	case "15m":
		cutoff := now.Add(-15 * time.Minute)
		var curBucket time.Time
		var sums map[string]float64
		var counts map[string]int
		for _, sample := range s.utilRaw {
			if sample.ts.Before(cutoff) {
				continue
			}
			b := sample.ts.Truncate(15 * time.Second)
			if !b.Equal(curBucket) {
				if sums != nil {
					series = append(series, formatUtilPoint(curBucket.Format("15:04:05"), sums, counts))
				}
				curBucket = b
				sums = make(map[string]float64, len(sample.vals))
				counts = make(map[string]int, len(sample.vals))
			}
			for k, v := range sample.vals {
				sums[k] += v
				counts[k]++
			}
		}
		if sums != nil {
			series = append(series, formatUtilPoint(curBucket.Format("15:04:05"), sums, counts))
		}
	case "1h":
		cutoff := now.Add(-1 * time.Hour).Truncate(time.Minute)
		for _, m := range s.utilMinute {
			if m.minute.Before(cutoff) {
				continue
			}
			series = append(series, formatUtilPoint(m.minute.Format("15:04"), m.sums, m.counts))
		}
	case "3h":
		cutoff := now.Add(-3 * time.Hour).Truncate(time.Minute)
		var curBucket time.Time
		var sums map[string]float64
		var counts map[string]int
		for _, m := range s.utilMinute {
			if m.minute.Before(cutoff) {
				continue
			}
			b := m.minute.Truncate(3 * time.Minute)
			if !b.Equal(curBucket) {
				if sums != nil {
					series = append(series, formatUtilPoint(curBucket.Format("15:04"), sums, counts))
				}
				curBucket = b
				sums = make(map[string]float64, len(m.sums))
				counts = make(map[string]int, len(m.counts))
			}
			for k, sum := range m.sums {
				sums[k] += sum
				counts[k] += m.counts[k]
			}
		}
		if sums != nil {
			series = append(series, formatUtilPoint(curBucket.Format("15:04"), sums, counts))
		}
	case "1d":
		cutoff := now.Add(-24 * time.Hour).Truncate(time.Minute)
		var curBucket time.Time
		var sums map[string]float64
		var counts map[string]int
		for _, m := range s.utilMinute {
			if m.minute.Before(cutoff) {
				continue
			}
			b := m.minute.Truncate(20 * time.Minute)
			if !b.Equal(curBucket) {
				if sums != nil {
					series = append(series, formatUtilPoint(curBucket.Format("15:04"), sums, counts))
				}
				curBucket = b
				sums = make(map[string]float64, len(m.sums))
				counts = make(map[string]int, len(m.counts))
			}
			for k, sum := range m.sums {
				sums[k] += sum
				counts[k] += m.counts[k]
			}
		}
		if sums != nil {
			series = append(series, formatUtilPoint(curBucket.Format("15:04"), sums, counts))
		}
	default: // "5m"
		cutoff := now.Add(-5 * time.Minute)
		for _, sample := range s.utilRaw {
			if sample.ts.Before(cutoff) {
				continue
			}
			pt := map[string]any{"bucket": sample.ts.Format("15:04:05")}
			for k, v := range sample.vals {
				if strings.HasSuffix(k, "_work_units") {
					pt[k] = math.Round(v*100) / 100
				} else {
					pt[k] = math.Round(v*10) / 10
				}
			}
			series = append(series, pt)
		}
	}
	s.utilMu.RUnlock()

	if series == nil {
		series = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":  nodes,
		"series": series,
	})
}
