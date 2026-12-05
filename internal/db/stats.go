package db

import (
	"database/sql"
	"fmt"
)

// ThroughputPoint represents one time bucket on the Dashboard Throughput Graph.
type ThroughputPoint struct {
	Bucket      string  `json:"bucket"`
	Count       int     `json:"count"`
	FailedCount int     `json:"failed_count"`
	SavedBytes  int64   `json:"saved_bytes"`
	SavedGB     float64 `json:"saved_gb"`
}

// GetJobStatusCounts returns counts of jobs grouped by status for the given mode.
func (d *DB) GetJobStatusCounts(isTest bool) (map[string]int, error) {
	counts := map[string]int{
		"queue":    0,
		"active":   0,
		"success":  0,
		"failures": 0,
	}
	rows, err := d.sql.Query(
		`SELECT j.status, COUNT(*)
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
	return counts, rows.Err()
}

// GetTotalSpaceSaved returns the net total bytes saved across completed jobs for the given mode
// (files that grew after transcoding decrease this value) and the completed job count.
func (d *DB) GetTotalSpaceSaved(isTest bool) (savedBytes int64, completedCount int, err error) {
	err = d.sql.QueryRow(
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
		err = d.sql.QueryRow(
			`SELECT COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0),
				COUNT(*)
			 FROM jobs WHERE is_test = 1`,
		).Scan(&completed, &total)
		return completed, total, err
	}
	err = d.sql.QueryRow(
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
	rows, err := d.sql.Query(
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

// GetThroughputStats aggregates completed transcodes by minute, hour, day, or week for the given mode,
// shifting UTC finished_at timestamps by tzOffsetMinutes into the client's local timezone.
func (d *DB) GetThroughputStats(granularity string, isTest bool, tzOffsetMinutes ...int) ([]ThroughputPoint, error) {
	fmtStr := "%Y-%m-%d"
	switch granularity {
	case "minute":
		fmtStr = "%Y-%m-%d %H:%M"
	case "hourly":
		fmtStr = "%Y-%m-%d %H:00"
	case "weekly":
		fmtStr = "%Y-W%W"
	}
	offset := 0
	if len(tzOffsetMinutes) > 0 {
		offset = tzOffsetMinutes[0]
		if offset < -840 {
			offset = -840
		} else if offset > 840 {
			offset = 840
		}
	}
	offsetExpr := fmt.Sprintf("%+d minutes", offset)
	rows, err := d.sql.Query(
		`SELECT COALESCE(strftime(?, datetime(substr(finished_at, 1, 19), ?)), substr(finished_at, 1, 10)) AS bucket,
			COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS cnt,
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) AS failed_cnt,
			COALESCE(SUM(CASE WHEN status = 'success' THEN (original_size_bytes - COALESCE(output_size_bytes, original_size_bytes)) ELSE 0 END), 0) AS saved
		 FROM jobs
		 WHERE status IN ('success', 'failed') AND is_test = ? AND finished_at IS NOT NULL
		 GROUP BY bucket
		 ORDER BY bucket DESC
		 LIMIT 60`, fmtStr, offsetExpr, boolToInt(isTest),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ThroughputPoint
	for rows.Next() {
		var p ThroughputPoint
		if err := rows.Scan(&p.Bucket, &p.Count, &p.FailedCount, &p.SavedBytes); err != nil {
			return nil, err
		}
		p.SavedGB = float64(p.SavedBytes) / (1024 * 1024 * 1024)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse so the most recent 60 buckets are returned in chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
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
	NodeID string
	GPU    int
	CPU    int
	IO     int
}

// GetQueueETA computes dynamic per-worker-type backlog ETA from rolling average throughput.
func (d *DB) GetQueueETA(isTest bool) ([]QueueBucketStats, float64, error) {
	return d.GetQueueETAWithNodes(isTest, nil)
}

// GetQueueETAWithNodes computes per-worker-type backlog ETA using each online node's own
// successful job history (falling back to global/default baseline) scaled by its assigned workers.
func (d *DB) GetQueueETAWithNodes(isTest bool, nodes []NodeWorkerCapacity) ([]QueueBucketStats, float64, error) {
	buckets := []WorkerType{WorkerGPU, WorkerCPU, WorkerIO}
	out := make([]QueueBucketStats, 0, len(buckets))
	var maxETA float64

	for _, wt := range buckets {
		var qCount int
		var qBytes int64
		_ = d.sql.QueryRow(
			`SELECT COUNT(*), COALESCE(SUM(j.original_size_bytes), 0)
			 FROM jobs j
			 LEFT JOIN libraries l ON l.id = j.library_id
			 WHERE j.status = 'queued' AND j.is_test = ? AND j.worker_type = ? AND (? = 1 OR l.enabled = 1)`,
			boolToInt(isTest), string(wt), boolToInt(isTest),
		).Scan(&qCount, &qBytes)

		var avgBps sql.NullFloat64
		_ = d.sql.QueryRow(
			`SELECT AVG(CAST(original_size_bytes AS REAL) / (CAST(duration_ms AS REAL) / 1000.0))
			 FROM (SELECT original_size_bytes, duration_ms FROM jobs WHERE status = 'success' AND is_test = ? AND worker_type = ? AND duration_ms > 0 ORDER BY finished_at DESC LIMIT 25)`,
			boolToInt(isTest), string(wt),
		).Scan(&avgBps)

		globalBps := avgBps.Float64
		if globalBps <= 0 {
			// Sensible fallback baseline before first completed job.
			switch wt {
			case WorkerGPU:
				globalBps = 25 * 1024 * 1024
			case WorkerCPU:
				globalBps = 5 * 1024 * 1024
			default:
				globalBps = 80 * 1024 * 1024
			}
		}

		bps := 0.0
		if len(nodes) == 0 {
			bps = globalBps
		} else {
			for _, n := range nodes {
				var w int
				switch wt {
				case WorkerGPU:
					w = n.GPU
				case WorkerCPU:
					w = n.CPU
				default:
					w = n.IO
				}
				if w <= 0 {
					continue
				}
				nodeBps := globalBps
				if n.NodeID != "" {
					var nAvg sql.NullFloat64
					_ = d.sql.QueryRow(
						`SELECT AVG(CAST(original_size_bytes AS REAL) / (CAST(duration_ms AS REAL) / 1000.0))
						 FROM (SELECT original_size_bytes, duration_ms FROM jobs WHERE status = 'success' AND is_test = ? AND worker_type = ? AND node_id = ? AND duration_ms > 0 ORDER BY finished_at DESC LIMIT 25)`,
						boolToInt(isTest), string(wt), n.NodeID,
					).Scan(&nAvg)
					if nAvg.Valid && nAvg.Float64 > 0 {
						nodeBps = nAvg.Float64
					}
				}
				bps += float64(w) * nodeBps
			}
		}

		var eta float64
		if qBytes > 0 && bps > 0 {
			eta = float64(qBytes) / bps
		}
		if eta > maxETA {
			maxETA = eta
		}
		out = append(out, QueueBucketStats{
			WorkerType:      wt,
			QueuedCount:     qCount,
			QueuedBytes:     qBytes,
			AvgBytesPerSec:  bps,
			EstimatedSecETA: eta,
		})
	}
	return out, maxETA, nil
}
