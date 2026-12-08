package db

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Valid manual queue sort keys.
const (
	QueueSortNone           = "none"
	QueueSortScannedAsc     = "scanned_asc"
	QueueSortScannedDesc    = "scanned_desc"
	QueueSortModifiedAsc    = "modified_asc"
	QueueSortModifiedDesc   = "modified_desc"
	QueueSortSizeAsc        = "size_asc"
	QueueSortSizeDesc       = "size_desc"
	QueueSortVideoCodecAsc  = "video_codec_asc"
	QueueSortVideoCodecDesc = "video_codec_desc"
	QueueSortAudioCodecAsc  = "audio_codec_asc"
	QueueSortAudioCodecDesc = "audio_codec_desc"
	QueueSortContainerAsc   = "container_asc"
	QueueSortContainerDesc  = "container_desc"
	QueueSortFilenameAsc    = "filename_asc"
	QueueSortFilenameDesc   = "filename_desc"
	QueueSortPathAsc        = "path_asc"
	QueueSortPathDesc       = "path_desc"
	QueueSortBitrateAsc     = "bitrate_asc"
	QueueSortBitrateDesc    = "bitrate_desc"
	QueueSortResolutionAsc  = "resolution_asc"
	QueueSortResolutionDesc = "resolution_desc"
	QueueSortDurationAsc    = "duration_asc"
	QueueSortDurationDesc   = "duration_desc"
)

var validQueueSorts = map[string]bool{
	QueueSortNone:           true,
	QueueSortScannedAsc:     true,
	QueueSortScannedDesc:    true,
	QueueSortModifiedAsc:    true,
	QueueSortModifiedDesc:   true,
	QueueSortSizeAsc:        true,
	QueueSortSizeDesc:       true,
	QueueSortVideoCodecAsc:  true,
	QueueSortVideoCodecDesc: true,
	QueueSortAudioCodecAsc:  true,
	QueueSortAudioCodecDesc: true,
	QueueSortContainerAsc:   true,
	QueueSortContainerDesc:  true,
	QueueSortFilenameAsc:    true,
	QueueSortFilenameDesc:   true,
	QueueSortPathAsc:        true,
	QueueSortPathDesc:       true,
	QueueSortBitrateAsc:     true,
	QueueSortBitrateDesc:    true,
	QueueSortResolutionAsc:  true,
	QueueSortResolutionDesc: true,
	QueueSortDurationAsc:    true,
	QueueSortDurationDesc:   true,
}

// IsValidQueueSort reports whether sortKey is a supported queue sort strategy.
func IsValidQueueSort(sortKey string) bool {
	return validQueueSorts[sortKey]
}

type queueSortItem struct {
	path        string
	filename    string
	container   string
	mtimeNS     int64
	scannedAt   time.Time
	sizeBytes   int64
	videoCodec  string
	audioCodec  string
	bitrate     int64
	resolution  int64
	durationSec float64
}

type probeSortFields struct {
	Format struct {
		BitRate  string `json:"bit_rate"`
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
}

func buildQueueSortItem(path string, mtimeNS int64, lastCheckedAt *time.Time, queuedAt time.Time, sizeBytes int64, ffprobeJSON string, needsProbe bool) queueSortItem {
	scanned := queuedAt
	if lastCheckedAt != nil && !lastCheckedAt.IsZero() {
		scanned = *lastCheckedAt
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	item := queueSortItem{
		path:      strings.ToLower(path),
		filename:  strings.ToLower(filepath.Base(path)),
		container: ext,
		mtimeNS:   mtimeNS,
		scannedAt: scanned,
		sizeBytes: sizeBytes,
	}
	if !needsProbe || ffprobeJSON == "" {
		return item
	}
	var p probeSortFields
	if err := json.Unmarshal([]byte(ffprobeJSON), &p); err != nil {
		return item
	}
	if p.Format.BitRate != "" {
		item.bitrate, _ = strconv.ParseInt(p.Format.BitRate, 10, 64)
	}
	if p.Format.Duration != "" {
		item.durationSec, _ = strconv.ParseFloat(p.Format.Duration, 64)
	}
	for _, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if item.videoCodec == "" {
				item.videoCodec = strings.ToLower(s.CodecName)
				item.resolution = int64(s.Width) * int64(s.Height)
			}
		case "audio":
			if item.audioCodec == "" {
				item.audioCodec = strings.ToLower(s.CodecName)
			}
		}
	}
	return item
}

func sortKeyNeedsProbe(sortKey string) bool {
	switch sortKey {
	case QueueSortVideoCodecAsc, QueueSortVideoCodecDesc,
		QueueSortAudioCodecAsc, QueueSortAudioCodecDesc,
		QueueSortBitrateAsc, QueueSortBitrateDesc,
		QueueSortResolutionAsc, QueueSortResolutionDesc,
		QueueSortDurationAsc, QueueSortDurationDesc:
		return true
	default:
		return false
	}
}

func compareQueueSortItems(a, b queueSortItem, sortKey string) int {
	switch sortKey {
	case QueueSortScannedAsc:
		return a.scannedAt.Compare(b.scannedAt)
	case QueueSortScannedDesc:
		return b.scannedAt.Compare(a.scannedAt)
	case QueueSortModifiedAsc:
		return cmpInt64(a.mtimeNS, b.mtimeNS)
	case QueueSortModifiedDesc:
		return cmpInt64(b.mtimeNS, a.mtimeNS)
	case QueueSortSizeAsc:
		return cmpInt64(a.sizeBytes, b.sizeBytes)
	case QueueSortSizeDesc:
		return cmpInt64(b.sizeBytes, a.sizeBytes)
	case QueueSortVideoCodecAsc:
		return strings.Compare(a.videoCodec, b.videoCodec)
	case QueueSortVideoCodecDesc:
		return strings.Compare(b.videoCodec, a.videoCodec)
	case QueueSortAudioCodecAsc:
		return strings.Compare(a.audioCodec, b.audioCodec)
	case QueueSortAudioCodecDesc:
		return strings.Compare(b.audioCodec, a.audioCodec)
	case QueueSortContainerAsc:
		return strings.Compare(a.container, b.container)
	case QueueSortContainerDesc:
		return strings.Compare(b.container, a.container)
	case QueueSortFilenameAsc:
		return strings.Compare(a.filename, b.filename)
	case QueueSortFilenameDesc:
		return strings.Compare(b.filename, a.filename)
	case QueueSortPathAsc:
		return strings.Compare(a.path, b.path)
	case QueueSortPathDesc:
		return strings.Compare(b.path, a.path)
	case QueueSortBitrateAsc:
		return cmpInt64(a.bitrate, b.bitrate)
	case QueueSortBitrateDesc:
		return cmpInt64(b.bitrate, a.bitrate)
	case QueueSortResolutionAsc:
		return cmpInt64(a.resolution, b.resolution)
	case QueueSortResolutionDesc:
		return cmpInt64(b.resolution, a.resolution)
	case QueueSortDurationAsc:
		return cmpFloat64(a.durationSec, b.durationSec)
	case QueueSortDurationDesc:
		return cmpFloat64(b.durationSec, a.durationSec)
	default:
		return 0
	}
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpFloat64(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func (d *DB) loadQueueSortItems(fileIDs []int64, queuedAtByFile map[int64]time.Time, sizeByFile map[int64]int64, needsProbe bool) (map[int64]queueSortItem, error) {
	items := make(map[int64]queueSortItem, len(fileIDs))
	if len(fileIDs) == 0 {
		return items, nil
	}
	rows, err := d.sql.Query(`SELECT id, path, mtime_ns, last_checked_at, CASE WHEN ? = 1 THEN ffprobe_json ELSE '' END FROM media_files`, boolToInt(needsProbe))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	wanted := make(map[int64]bool, len(fileIDs))
	for _, id := range fileIDs {
		wanted[id] = true
	}
	for rows.Next() {
		var id, mtimeNS int64
		var path, ffprobeJSON string
		var lastCheckedAt *time.Time
		if err := rows.Scan(&id, &path, &mtimeNS, &lastCheckedAt, &ffprobeJSON); err != nil {
			return nil, err
		}
		if !wanted[id] {
			continue
		}
		items[id] = buildQueueSortItem(path, mtimeNS, lastCheckedAt, queuedAtByFile[id], sizeByFile[id], ffprobeJSON, needsProbe)
	}
	return items, rows.Err()
}

// ListEnabledQueuedJobsSorted returns enabled queued jobs ordered by sortKey before applying limit.
func (d *DB) ListEnabledQueuedJobsSorted(limit int, sortKey string) ([]Job, error) {
	if sortKey == "" || sortKey == QueueSortNone {
		return d.ListEnabledQueuedJobs(limit)
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.Query(
		`SELECT j.id, j.file_id, j.library_id, j.is_test, j.node_id, j.worker_type, j.profile_version,
			j.task_diff_json, j.ffmpeg_command, j.status, j.exit_code, j.error_summary,
			j.original_size_bytes, j.output_size_bytes, j.verification_json, j.log_path, j.log_size_bytes,
			j.queued_at, j.started_at, j.finished_at, j.duration_ms, j.priority
		FROM jobs j
		JOIN libraries l ON l.id = j.library_id
		WHERE j.status = ? AND j.is_test = 0 AND l.enabled = 1
		ORDER BY j.priority DESC, j.queued_at DESC, j.rowid DESC`,
		string(JobStatusQueued),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs, err := scanJobs(rows)
	if err != nil {
		return nil, err
	}
	if len(jobs) <= 1 {
		return jobs, nil
	}

	fileIDs := make([]int64, 0, len(jobs))
	queuedAt := make(map[int64]time.Time, len(jobs))
	sizeByFile := make(map[int64]int64, len(jobs))
	for _, j := range jobs {
		fileIDs = append(fileIDs, j.FileID)
		queuedAt[j.FileID] = j.QueuedAt
		sizeByFile[j.FileID] = j.OriginalSizeBytes
	}
	items, err := d.loadQueueSortItems(fileIDs, queuedAt, sizeByFile, sortKeyNeedsProbe(sortKey))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].Priority != jobs[j].Priority {
			return jobs[i].Priority > jobs[j].Priority
		}
		return compareQueueSortItems(items[jobs[i].FileID], items[jobs[j].FileID], sortKey) < 0
	})
	if len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return jobs, nil
}

// ListEnrichedQueuedJobsSorted returns queued EnrichedJobs ordered by sortKey before applying limit.
func (d *DB) ListEnrichedQueuedJobsSorted(isTest bool, limit int, sortKey string) ([]EnrichedJob, error) {
	return d.ListEnrichedQueuedJobsSortedFiltered(isTest, limit, sortKey, "")
}

// ListEnrichedQueuedJobsSortedFiltered returns queued EnrichedJobs filtered by search and ordered by priority then sortKey.
func (d *DB) ListEnrichedQueuedJobsSortedFiltered(isTest bool, limit int, sortKey, search string) ([]EnrichedJob, error) {
	if sortKey == "" || sortKey == QueueSortNone {
		return d.ListEnrichedJobsByStatusFiltered(JobStatusQueued, isTest, limit, search)
	}
	if limit <= 0 {
		limit = 10000
	}
	jobs, err := d.ListEnrichedJobsByStatusFiltered(JobStatusQueued, isTest, 100000, search)
	if err != nil || len(jobs) <= 1 {
		return jobs, err
	}
	fileIDs := make([]int64, 0, len(jobs))
	queuedAt := make(map[int64]time.Time, len(jobs))
	sizeByFile := make(map[int64]int64, len(jobs))
	for _, j := range jobs {
		fileIDs = append(fileIDs, j.FileID)
		queuedAt[j.FileID] = j.QueuedAt
		sizeByFile[j.FileID] = j.OriginalSizeBytes
	}
	items, err := d.loadQueueSortItems(fileIDs, queuedAt, sizeByFile, sortKeyNeedsProbe(sortKey))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].Priority != jobs[j].Priority {
			return jobs[i].Priority > jobs[j].Priority
		}
		return compareQueueSortItems(items[jobs[i].FileID], items[jobs[j].FileID], sortKey) < 0
	})
	if len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return jobs, nil
}
