package db

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ThroughputPoint represents one time bucket on the Dashboard Throughput Graph.
type ThroughputPoint struct {
	Bucket      string  `json:"bucket"`
	Count       int     `json:"count"`
	FailedCount int     `json:"failed_count"`
	SavedBytes  int64   `json:"saved_bytes"`
	SavedGB     float64 `json:"saved_gb"`
	WorkUnits   float64 `json:"work_units"`
}

// GetJobStatusCounts returns counts of jobs grouped by status for the given mode.
func (d *DB) GetJobStatusCounts(isTest bool) (map[string]int, error) {
	counts := map[string]int{
		"queue":    0,
		"active":   0,
		"success":  0,
		"failures": 0,
		"complete": 0,
	}
	rows, err := d.reader().Query(
		`SELECT j.status,
			CASE WHEN j.status = 'success' THEN COUNT(DISTINCT j.file_id) ELSE COUNT(*) END
		 FROM jobs j
		 LEFT JOIN libraries l ON l.id = j.library_id
		 WHERE j.is_test = ? AND (? = 1 OR j.status != 'queued' OR l.enabled = 1)
		 GROUP BY j.status`,
		boolToInt(isTest), boolToInt(isTest),
	)
	if err != nil {
		return counts, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var cnt int
		if err := rows.Scan(&st, &cnt); err != nil {
			return counts, err
		}
		switch JobStatus(st) {
		case JobStatusQueued:
			counts["queue"] = cnt
		case JobStatusRunning:
			counts["active"] = cnt
		case JobStatusSuccess:
			counts["success"] = cnt
		case JobStatusFailed:
			counts["failures"] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return counts, err
	}
	counts["complete"] = counts["success"]
	if !isTest {
		var compliantOnly int
		if err := d.reader().QueryRow(
			`SELECT COUNT(*)
			 FROM media_files m
			 WHERE m.status IN (?, ?)
			   AND NOT EXISTS (
			     SELECT 1 FROM jobs j WHERE j.file_id = m.id AND j.status = ? AND j.is_test = 0
			   )`,
			string(FileStatusCompliant), string(FileStatusSuccess), string(JobStatusSuccess),
		).Scan(&compliantOnly); err == nil {
			counts["complete"] += compliantOnly
		}
	}
	return counts, nil
}

// GetTotalSpaceSaved returns the net total bytes saved across completed jobs for the given mode
// (files that grew after transcoding decrease this value) and the completed job count.
func (d *DB) GetTotalSpaceSaved(isTest bool) (savedBytes int64, completedCount int, err error) {
	err = d.reader().QueryRow(
		`SELECT COALESCE(SUM(original_size_bytes - COALESCE(output_size_bytes, original_size_bytes)), 0),
			COUNT(*)
		 FROM jobs WHERE status = 'success' AND is_test = ?`,
		boolToInt(isTest),
	).Scan(&savedBytes, &completedCount)
	return savedBytes, completedCount, err
}

// GetLibraryProgress returns the number of completed files (compliant, success, ignored)
// and total tracked files across enabled libraries (or completed vs total test jobs in test mode).
func (d *DB) GetLibraryProgress(isTest bool) (completed int64, total int64, err error) {
	if isTest {
		err = d.reader().QueryRow(
			`SELECT COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0),
				COUNT(*)
			 FROM jobs WHERE is_test = 1`,
		).Scan(&completed, &total)
		return completed, total, err
	}
	err = d.reader().QueryRow(
		`SELECT COALESCE(SUM(CASE WHEN m.status IN ('compliant', 'success', 'ignored') THEN 1 ELSE 0 END), 0),
			COUNT(*)
		 FROM media_files m
		 JOIN libraries l ON l.id = m.library_id
		 WHERE l.enabled = 1`,
	).Scan(&completed, &total)
	return completed, total, err
}

// LibraryProgressItem holds per-library completion counts for dashboard progress bars.
type LibraryProgressItem struct {
	LibraryID int64  `json:"library_id"`
	Name      string `json:"name"`
	Completed int64  `json:"completed"`
	Total     int64  `json:"total"`
}

// GetPerLibraryProgress returns completion counts for each enabled library.
func (d *DB) GetPerLibraryProgress() ([]LibraryProgressItem, error) {
	rows, err := d.reader().Query(
		`SELECT l.id, l.name,
			COALESCE(SUM(CASE WHEN m.status IN ('compliant', 'success', 'ignored') THEN 1 ELSE 0 END), 0),
			COUNT(m.id)
		 FROM libraries l
		 LEFT JOIN media_files m ON m.library_id = l.id
		 WHERE l.enabled = 1
		 GROUP BY l.id, l.name
		 ORDER BY l.id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryProgressItem
	for rows.Next() {
		var item LibraryProgressItem
		if err := rows.Scan(&item.LibraryID, &item.Name, &item.Completed, &item.Total); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

type cachedProbeDims struct {
	durSec float64
	width  int
	height int
}

type cachedThroughputResult struct {
	points    []ThroughputPoint
	cachedAt  time.Time
}

const throughputCacheTTL = 15 * time.Second

func (d *DB) getFileProbeDims(fileID int64) (float64, int, int) {
	if fileID <= 0 {
		return 0, 0, 0
	}
	if v, ok := d.probeDimsCache.Load(fileID); ok {
		if c, ok2 := v.(cachedProbeDims); ok2 {
			return c.durSec, c.width, c.height
		}
	}
	var raw string
	if err := d.reader().QueryRow(`SELECT COALESCE(ffprobe_json, '') FROM media_files WHERE id = ?`, fileID).Scan(&raw); err != nil || raw == "" {
		d.probeDimsCache.Store(fileID, cachedProbeDims{})
		return 0, 0, 0
	}
	var parsed struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		} `json:"streams"`
	}
	var dims cachedProbeDims
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		if dur, err := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64); err == nil && dur > 0 {
			dims.durSec = dur
		}
		if len(parsed.Streams) > 0 {
			dims.width = parsed.Streams[0].Width
			dims.height = parsed.Streams[0].Height
		}
	}
	d.probeDimsCache.Store(fileID, dims)
	return dims.durSec, dims.width, dims.height
}

// GetThroughputStats aggregates completed transcodes by minute, 10m, hour, day, or week for the given mode,
// shifting UTC finished_at timestamps by tzOffsetMinutes into the client's local timezone.
func (d *DB) GetThroughputStats(granularity string, isTest bool, tzOffsetMinutes ...int) ([]ThroughputPoint, error) {
	offset := 0
	if len(tzOffsetMinutes) > 0 {
		offset = tzOffsetMinutes[0]
		if offset < -840 {
			offset = -840
		} else if offset > 840 {
			offset = 840
		}
	}
	cacheKey := fmt.Sprintf("%s|%t|%d", granularity, isTest, offset)
	if v, ok := d.throughputCache.Load(cacheKey); ok {
		if entry, ok2 := v.(cachedThroughputResult); ok2 && time.Since(entry.cachedAt) < throughputCacheTTL {
			cp := make([]ThroughputPoint, len(entry.points))
			copy(cp, entry.points)
			return cp, nil
		}
	}

	offsetExpr := fmt.Sprintf("%+d minutes", offset)
	bucketExpr := `strftime(?, datetime(substr(j.finished_at, 1, 19), ?))`
	var args []any
	if granularity == "10m" {
		bucketExpr = `strftime('%Y-%m-%d %H:', datetime(substr(j.finished_at, 1, 19), ?)) || printf('%02d', (CAST(strftime('%M', datetime(substr(j.finished_at, 1, 19), ?)) AS INTEGER) / 10) * 10)`
		args = []any{offsetExpr, offsetExpr, boolToInt(isTest)}
	} else {
		fmtStr := "%Y-%m-%d"
		switch granularity {
		case "minute":
			fmtStr = "%Y-%m-%d %H:%M"
		case "hourly":
			fmtStr = "%Y-%m-%d %H:00"
		case "weekly":
			fmtStr = "%Y-W%W"
		}
		args = []any{fmtStr, offsetExpr, boolToInt(isTest)}
	}
	rows, err := d.reader().Query(
		`SELECT COALESCE(`+bucketExpr+`, substr(j.finished_at, 1, 10)) AS bucket,
			j.status,
			j.file_id,
			j.original_size_bytes,
			COALESCE(j.output_size_bytes, j.original_size_bytes),
			COALESCE(j.task_diff_json, '')
		 FROM jobs j
		 WHERE j.status IN ('success', 'failed', 'skipped') AND j.is_test = ? AND j.finished_at IS NOT NULL
		 ORDER BY j.finished_at DESC`, args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ThroughputPoint
	bucketIdx := make(map[string]int, 60)
	for rows.Next() {
		var bucket, st, taskDiffJSON string
		var fileID, origBytes, outBytes int64
		if err := rows.Scan(&bucket, &st, &fileID, &origBytes, &outBytes, &taskDiffJSON); err != nil {
			return nil, err
		}
		idx, exists := bucketIdx[bucket]
		if !exists {
			if len(out) >= 60 {
				break
			}
			idx = len(out)
			bucketIdx[bucket] = idx
			out = append(out, ThroughputPoint{Bucket: bucket})
		}
		if st == string(JobStatusSuccess) {
			out[idx].Count++
			out[idx].SavedBytes += origBytes - outBytes
			durSec, width, height := d.getFileProbeDims(fileID)
			out[idx].WorkUnits += estimateJobWorkUnits(origBytes, durSec, width, height, taskDiffJSON)
		} else {
			out[idx].FailedCount++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].SavedGB = float64(out[i].SavedBytes) / (1024 * 1024 * 1024)
		out[i].WorkUnits = math.Round(out[i].WorkUnits*10) / 10
	}
	// Reverse so the most recent 60 buckets are returned in chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	cp := make([]ThroughputPoint, len(out))
	copy(cp, out)
	d.throughputCache.Store(cacheKey, cachedThroughputResult{points: cp, cachedAt: time.Now()})
	return out, nil
}

func estimateJobWorkUnits(origBytes int64, durSec float64, width, height int, taskDiffJSON string) float64 {
	sizeGB := float64(origBytes) / (1024 * 1024 * 1024)
	mp := float64(width*height) / 1_000_000.0
	if mp <= 0 {
		mp = 2.07
	}
	if durSec <= 0 {
		durSec = 1200
	}
	var hasVideo, hasTonemap bool
	var audioCount float64
	if strings.TrimSpace(taskDiffJSON) != "" {
		var tasks []struct {
			Type       string `json:"type"`
			TonemapSDR bool   `json:"tonemap_sdr"`
		}
		if json.Unmarshal([]byte(taskDiffJSON), &tasks) == nil {
			for _, t := range tasks {
				switch t.Type {
				case "video_transcode":
					hasVideo = true
					if t.TonemapSDR {
						hasTonemap = true
					}
				case "audio_filter":
					audioCount++
				}
			}
		}
	}
	var wu float64
	switch {
	case hasTonemap:
		scale := math.Max(0.25, mp/10.0)
		wu = durSec*scale + audioCount*durSec*0.03 + sizeGB*0.7
	case hasVideo:
		scale := math.Max(0.12, mp/22.0)
		wu = durSec*scale + audioCount*durSec*0.03 + sizeGB*0.7
	case audioCount > 0:
		wu = audioCount*durSec*0.05 + sizeGB*0.8 + 4.0
	default:
		wu = sizeGB*1.2 + 3.0
	}
	if wu < 2.0 {
		wu = 2.0
	}
	return wu
}

// QueueBucketStats holds remaining bytes and rolling average throughput per worker type for ETA calculation.
type QueueBucketStats struct {
	WorkerType      WorkerType `json:"worker_type"`
	QueuedCount     int        `json:"queued_count"`
	QueuedBytes     int64      `json:"queued_bytes"`
	AvgBytesPerSec  float64    `json:"avg_bytes_per_sec"`
	EstimatedSecETA float64    `json:"estimated_sec_eta"`
}

// NodeWorkerCapacity describes an online node's assigned worker counts for ETA calculation.
type NodeWorkerCapacity struct {
	NodeID         string
	GPU            int
	CPU            int
	IO             int
	Paused         bool
	AllowCPUForGPU bool
	AllowGPUForCPU bool
}

// GetQueueETA computes dynamic per-worker-type backlog ETA from rolling average throughput.
func (d *DB) GetQueueETA(isTest bool) ([]QueueBucketStats, float64, error) {
	return d.GetQueueETAWithNodesAndRunning(isTest, nil, nil)
}

// GetQueueETAWithNodes computes backlog ETA using each online node's historical throughput
// scaled by its assigned worker counts.
func (d *DB) GetQueueETAWithNodes(isTest bool, nodes []NodeWorkerCapacity) ([]QueueBucketStats, float64, error) {
	return d.GetQueueETAWithNodesAndRunning(isTest, nodes, nil)
}

// GetQueueETAWithNodesAndRunning simulates queue drain across all online nodes' assigned worker slots,
// using per-node realtime speed (media_duration / job_duration) for video transcodes, bytes/sec for
// non-video/I/O jobs, and remaining ETA of currently running jobs.
func (d *DB) GetQueueETAWithNodesAndRunning(isTest bool, nodes []NodeWorkerCapacity, runningETAs map[string]float64) ([]QueueBucketStats, float64, error) {
	type speedKey struct {
		nodeID     string
		workerType WorkerType
		isVideo    bool
	}
	type speedAcc struct {
		bpsSum   float64
		bpsCount int
		spdSum   float64
		spdCount int
	}
	nodeAcc := map[speedKey]*speedAcc{}
	globalAcc := map[speedKey]*speedAcc{}
	addSample := func(m map[speedKey]*speedAcc, k speedKey, bps, spd float64) {
		a := m[k]
		if a == nil {
			a = &speedAcc{}
			m[k] = a
		}
		if bps > 0 && a.bpsCount < 25 {
			a.bpsSum += bps
			a.bpsCount++
		}
		if spd > 0 && a.spdCount < 25 {
			a.spdSum += spd
			a.spdCount++
		}
	}

	histRows, err := d.reader().Query(
		`SELECT j.node_id, j.worker_type, j.task_diff_json, j.original_size_bytes, j.duration_ms,
			COALESCE(m.duration_sec, 0.0)
		 FROM jobs j
		 LEFT JOIN media_files m ON m.id = j.file_id
		 WHERE j.status = 'success' AND j.is_test = ? AND j.duration_ms > 0
		 ORDER BY j.finished_at DESC
		 LIMIT 200`,
		boolToInt(isTest),
	)
	if err == nil {
		for histRows.Next() {
			var nodeID, wtStr, taskDiff string
			var origSize, durMS int64
			var mediaDur float64
			if err := histRows.Scan(&nodeID, &wtStr, &taskDiff, &origSize, &durMS, &mediaDur); err != nil {
				continue
			}
			if nodeID == "" {
				nodeID = "local"
			}
			wt := WorkerType(wtStr)
			isVideo := strings.Contains(taskDiff, `"video_transcode"`)
			durSec := float64(durMS) / 1000.0
			if durSec <= 0 {
				continue
			}
			bps := float64(origSize) / durSec
			var spd float64
			if isVideo && mediaDur > 0 {
				spd = mediaDur / durSec
			}
			addSample(nodeAcc, speedKey{nodeID: nodeID, workerType: wt, isVideo: isVideo}, bps, spd)
			addSample(globalAcc, speedKey{workerType: wt, isVideo: isVideo}, bps, spd)
		}
		_ = histRows.Close()
	}

	defaultBps := func(wt WorkerType, isVideo bool) float64 {
		if !isVideo {
			if wt == WorkerCPU {
				return 40 * 1024 * 1024
			}
			return 80 * 1024 * 1024
		}
		switch wt {
		case WorkerGPU:
			return 25 * 1024 * 1024
		case WorkerCPU:
			return 5 * 1024 * 1024
		default:
			return 80 * 1024 * 1024
		}
	}
	defaultVideoSpeed := func(wt WorkerType) float64 {
		switch wt {
		case WorkerGPU:
			return 4.0
		case WorkerCPU:
			return 0.75
		default:
			return 20.0
		}
	}
	lookupBps := func(nodeID string, wt WorkerType, isVideo bool) float64 {
		if nodeID != "" {
			if a := nodeAcc[speedKey{nodeID: nodeID, workerType: wt, isVideo: isVideo}]; a != nil && a.bpsCount > 0 {
				return a.bpsSum / float64(a.bpsCount)
			}
		}
		if a := globalAcc[speedKey{workerType: wt, isVideo: isVideo}]; a != nil && a.bpsCount > 0 {
			return a.bpsSum / float64(a.bpsCount)
		}
		return defaultBps(wt, isVideo)
	}
	lookupVideoSpeed := func(nodeID string, wt WorkerType) float64 {
		if nodeID != "" {
			if a := nodeAcc[speedKey{nodeID: nodeID, workerType: wt, isVideo: true}]; a != nil && a.spdCount > 0 {
				return a.spdSum / float64(a.spdCount)
			}
		}
		if a := globalAcc[speedKey{workerType: wt, isVideo: true}]; a != nil && a.spdCount > 0 {
			return a.spdSum / float64(a.spdCount)
		}
		return defaultVideoSpeed(wt)
	}

	// Build worker slots across active nodes (fall back to paused nodes if all nodes are paused).
	type simSlot struct {
		nodeID         string
		workerType     WorkerType
		allowCPUForGPU bool
		allowGPUForCPU bool
		freeAt         float64
	}
	var slots []*simSlot
	if len(nodes) == 0 {
		for _, wt := range []WorkerType{WorkerGPU, WorkerCPU, WorkerIO} {
			slots = append(slots, &simSlot{workerType: wt})
		}
	} else {
		hasUnpaused := false
		for _, n := range nodes {
			if !n.Paused {
				hasUnpaused = true
				break
			}
		}
		for _, n := range nodes {
			if hasUnpaused && n.Paused {
				continue
			}
			for i := 0; i < n.GPU; i++ {
				slots = append(slots, &simSlot{nodeID: n.NodeID, workerType: WorkerGPU, allowCPUForGPU: n.AllowCPUForGPU, allowGPUForCPU: n.AllowGPUForCPU})
			}
			for i := 0; i < n.CPU; i++ {
				slots = append(slots, &simSlot{nodeID: n.NodeID, workerType: WorkerCPU, allowCPUForGPU: n.AllowCPUForGPU, allowGPUForCPU: n.AllowGPUForCPU})
			}
			for i := 0; i < n.IO; i++ {
				slots = append(slots, &simSlot{nodeID: n.NodeID, workerType: WorkerIO, allowCPUForGPU: n.AllowCPUForGPU, allowGPUForCPU: n.AllowGPUForCPU})
			}
		}
	}

	// Seed currently running jobs into their node's earliest-free matching slot.
	var maxRunningETA float64
	runRows, err := d.reader().Query(
		`SELECT id, node_id, worker_type FROM jobs WHERE status = 'running' AND is_test = ?`,
		boolToInt(isTest),
	)
	if err == nil {
		for runRows.Next() {
			var jid, nodeID, wtStr string
			if err := runRows.Scan(&jid, &nodeID, &wtStr); err != nil {
				continue
			}
			eta := runningETAs[jid]
			if eta <= 0 {
				continue
			}
			if eta > maxRunningETA {
				maxRunningETA = eta
			}
			if nodeID == "" {
				nodeID = "local"
			}
			wt := WorkerType(wtStr)
			var best *simSlot
			for _, sl := range slots {
				if (sl.nodeID == "" || sl.nodeID == nodeID) && sl.workerType == wt {
					if best == nil || sl.freeAt < best.freeAt {
						best = sl
					}
				}
			}
			if best != nil && eta > best.freeAt {
				best.freeAt = eta
			}
		}
		_ = runRows.Close()
	}

	// Load queued jobs (from enabled libraries in live mode) and simulate greedy dispatch.
	bucketCounts := map[WorkerType]int{}
	bucketBytes := map[WorkerType]int64{}

	qRows, err := d.reader().Query(
		`SELECT j.worker_type, j.task_diff_json, j.original_size_bytes,
			COALESCE(m.duration_sec, 0.0)
		 FROM jobs j
		 LEFT JOIN libraries l ON l.id = j.library_id
		 LEFT JOIN media_files m ON m.id = j.file_id
		 WHERE j.status = 'queued' AND j.is_test = ? AND (? = 1 OR l.enabled = 1)
		 ORDER BY j.queued_at ASC, j.rowid ASC`,
		boolToInt(isTest), boolToInt(isTest),
	)
	if err == nil {
		for qRows.Next() {
			var wtStr, taskDiff string
			var origSize int64
			var mediaDur float64
			if err := qRows.Scan(&wtStr, &taskDiff, &origSize, &mediaDur); err != nil {
				continue
			}
			wt := WorkerType(wtStr)
			bucketCounts[wt]++
			bucketBytes[wt] += origSize

			isVideo := strings.Contains(taskDiff, `"video_transcode"`)
			if !isVideo {
				mediaDur = 0
			}

			var bestSlot *simSlot
			bestFinish := -1.0
			for _, sl := range slots {
				compatible := sl.workerType == wt ||
					(wt == WorkerGPU && sl.allowCPUForGPU && sl.workerType == WorkerCPU) ||
					(wt == WorkerCPU && sl.allowGPUForCPU && sl.workerType == WorkerGPU)
				if !compatible {
					continue
				}
				var jobSec float64
				if isVideo && mediaDur > 0 {
					spd := lookupVideoSpeed(sl.nodeID, sl.workerType)
					jobSec = mediaDur / spd
				} else {
					bps := lookupBps(sl.nodeID, sl.workerType, isVideo)
					if origSize > 0 && bps > 0 {
						jobSec = float64(origSize) / bps
					}
				}
				finish := sl.freeAt + jobSec
				if bestSlot == nil || finish < bestFinish {
					bestSlot = sl
					bestFinish = finish
				}
			}
			if bestSlot != nil {
				bestSlot.freeAt = bestFinish
			}
		}
		_ = qRows.Close()
	}

	buckets := []WorkerType{WorkerGPU, WorkerCPU, WorkerIO}
	out := make([]QueueBucketStats, 0, len(buckets))
	maxETA := maxRunningETA
	for _, wt := range buckets {
		var bucketETA float64
		var totalBps float64
		for _, sl := range slots {
			if sl.workerType == wt {
				if sl.freeAt > bucketETA {
					bucketETA = sl.freeAt
				}
				totalBps += lookupBps(sl.nodeID, wt, wt != WorkerIO)
			}
		}
		if bucketETA > maxETA {
			maxETA = bucketETA
		}
		out = append(out, QueueBucketStats{
			WorkerType:      wt,
			QueuedCount:     bucketCounts[wt],
			QueuedBytes:     bucketBytes[wt],
			AvgBytesPerSec:  totalBps,
			EstimatedSecETA: bucketETA,
		})
	}
	return out, maxETA, nil
}

func parseProbeDurationSec(ffprobeJSON string) float64 {
	if ffprobeJSON == "" {
		return 0
	}
	var slim struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal([]byte(ffprobeJSON), &slim); err != nil || slim.Format.Duration == "" {
		return 0
	}
	d, err := strconv.ParseFloat(slim.Format.Duration, 64)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}
