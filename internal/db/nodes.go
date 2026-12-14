package db

import (
	"database/sql"
	"encoding/json"
	"time"
)

// ScheduleSlotMode controls how a node operates during a specific 1-hour slot.
type ScheduleSlotMode string

const (
	ScheduleFull   ScheduleSlotMode = "full"
	ScheduleOff    ScheduleSlotMode = "off"
	ScheduleCustom ScheduleSlotMode = "custom"
)

// NodeScheduleSlot represents one hour in a 7x24 weekly schedule.
type NodeScheduleSlot struct {
	Mode ScheduleSlotMode `json:"mode"`
	GPU  int              `json:"gpu,omitempty"`
	CPU  int              `json:"cpu,omitempty"`
	IO   int              `json:"io,omitempty"`
}

// NodeSchedule stores a 7-day x 24-hour weekly schedule for a node.
// Days[0] = Sunday .. Days[6] = Saturday (matching Go's time.Weekday).
type NodeSchedule struct {
	Enabled     bool                    `json:"enabled"`
	TZOffsetMin *int                    `json:"tz_offset_min,omitempty"`
	Days        [7][24]NodeScheduleSlot `json:"days"`
}

// NormalizeNodeSchedule ensures all 7x24 slots have a valid mode and non-negative worker counts.
func NormalizeNodeSchedule(s NodeSchedule) NodeSchedule {
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			slot := &s.Days[d][h]
			switch slot.Mode {
			case ScheduleOff:
				slot.GPU, slot.CPU, slot.IO = 0, 0, 0
			case ScheduleCustom:
				if slot.GPU < 0 {
					slot.GPU = 0
				}
				if slot.CPU < 0 {
					slot.CPU = 0
				}
				if slot.IO < 0 {
					slot.IO = 0
				}
			default:
				slot.Mode = ScheduleFull
				slot.GPU, slot.CPU, slot.IO = 0, 0, 0
			}
		}
	}
	return s
}

// ParseNodeSchedule parses JSON into a normalized NodeSchedule.
func ParseNodeSchedule(raw string) NodeSchedule {
	var s NodeSchedule
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &s)
	}
	return NormalizeNodeSchedule(s)
}

// RemoteNodeRecord represents a persisted remote node and its live worker/pause configuration.
type RemoteNodeRecord struct {
	NodeID         string
	Hostname       string
	CPUCores       int
	HasNVENC       bool
	NVENCCodecs    []string
	CacheDir       string
	Paused         bool
	GPUWorkers     int
	CPUWorkers     int
	IOWorkers      int
	MaxGPUWorkers  int
	MaxCPUWorkers  int
	MaxIOWorkers   int
	AutoUpdate     bool
	RunOnStartup   bool
	RunAsService   bool
	VSREnabled     bool
	RunMode        string
	AllowCPUForGPU bool
	AllowGPUForCPU bool
	AutoWorkers    bool
	ScheduleJSON   string
	LastHeartbeat  time.Time
}

// SaveNodeToken persists a remote node pairing token in SQLite.
func (d *DB) SaveNodeToken(token string, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := d.sql.Exec(
		`INSERT OR REPLACE INTO node_tokens (token, expires_at, created_at) VALUES (?, ?, ?)`,
		token, expiresAt.UTC(), now,
	)
	return err
}

// ValidateNodeToken returns true if token exists in SQLite and has not expired.
func (d *DB) ValidateNodeToken(token string) bool {
	if token == "" {
		return false
	}
	var expiresAt time.Time
	err := d.sql.QueryRow(`SELECT expires_at FROM node_tokens WHERE token = ?`, token).Scan(&expiresAt)
	if err != nil {
		return false
	}
	if time.Now().UTC().After(expiresAt) {
		_, _ = d.sql.Exec(`DELETE FROM node_tokens WHERE token = ?`, token)
		return false
	}
	return true
}

// UpsertRemoteNode inserts or updates a remote node's hardware metadata while preserving existing settings on reconnect.
func (d *DB) UpsertRemoteNode(n RemoteNodeRecord) error {
	codecsJSON, _ := json.Marshal(n.NVENCCodecs)
	runMode := n.RunMode
	if runMode != "tray" {
		runMode = "windowed"
	}
	maxGPU, maxCPU, maxIO := n.MaxGPUWorkers, n.MaxCPUWorkers, n.MaxIOWorkers
	if maxGPU == 0 && maxCPU == 0 && maxIO == 0 {
		maxGPU, maxCPU, maxIO = -1, -1, -1
	}
	_, err := d.sql.Exec(
		`INSERT INTO remote_nodes (node_id, hostname, cpu_cores, has_nvenc, nvenc_codecs_json, cache_dir, paused, gpu_workers, cpu_workers, io_workers, max_gpu_workers, max_cpu_workers, max_io_workers, auto_update, run_on_startup, run_as_service, vsr_enabled, run_mode, allow_cpu_for_gpu, allow_gpu_for_cpu, auto_workers, last_heartbeat)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(node_id) DO UPDATE SET
		   hostname=CASE WHEN remote_nodes.hostname != '' THEN remote_nodes.hostname ELSE excluded.hostname END,
		   cpu_cores=excluded.cpu_cores,
		   has_nvenc=excluded.has_nvenc,
		   nvenc_codecs_json=excluded.nvenc_codecs_json,
		   cache_dir=CASE WHEN remote_nodes.cache_dir != '' THEN remote_nodes.cache_dir ELSE excluded.cache_dir END,
		   last_heartbeat=excluded.last_heartbeat`,
		n.NodeID, n.Hostname, n.CPUCores, boolToInt(n.HasNVENC), string(codecsJSON),
		n.CacheDir, boolToInt(n.Paused), n.GPUWorkers, n.CPUWorkers, n.IOWorkers, maxGPU, maxCPU, maxIO, boolToInt(n.AutoUpdate), boolToInt(n.RunOnStartup), boolToInt(n.RunAsService), boolToInt(n.VSREnabled), runMode, boolToInt(n.AllowCPUForGPU), boolToInt(n.AllowGPUForCPU), boolToInt(n.AutoWorkers), n.LastHeartbeat.UTC(),
	)
	return err
}

// UpdateRemoteNodeOverflow persists a remote node's CPU/GPU worker overflow preferences.
func (d *DB) UpdateRemoteNodeOverflow(nodeID string, allowCPUForGPU, allowGPUForCPU bool) error {
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET allow_cpu_for_gpu = ?, allow_gpu_for_cpu = ? WHERE node_id = ?`,
		boolToInt(allowCPUForGPU), boolToInt(allowGPUForCPU), nodeID,
	)
	return err
}

// UpdateRemoteNodeAutoUpdate persists a remote node's automatic update preference.
func (d *DB) UpdateRemoteNodeAutoUpdate(nodeID string, autoUpdate bool) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET auto_update = ? WHERE node_id = ?`, boolToInt(autoUpdate), nodeID)
	return err
}

// UpdateRemoteNodeAutoWorkers persists whether a remote node uses automatic worker scaling.
func (d *DB) UpdateRemoteNodeAutoWorkers(nodeID string, autoWorkers bool) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET auto_workers = ? WHERE node_id = ?`, boolToInt(autoWorkers), nodeID)
	return err
}

// UpdateRemoteNodeVSR persists whether VSR subtitle removal is enabled on a remote node.
func (d *DB) UpdateRemoteNodeVSR(nodeID string, enabled bool) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET vsr_enabled = ? WHERE node_id = ?`, boolToInt(enabled), nodeID)
	return err
}

// UpdateRemoteNodeLaunchSettings persists a remote node's startup, service, and tray/windowed preferences.
func (d *DB) UpdateRemoteNodeLaunchSettings(nodeID string, runOnStartup, runAsService bool, runMode string) error {
	if runMode != "tray" {
		runMode = "windowed"
	}
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET run_on_startup = ?, run_as_service = ?, run_mode = ? WHERE node_id = ?`,
		boolToInt(runOnStartup), boolToInt(runAsService), runMode, nodeID,
	)
	return err
}

// UpdateRemoteNodeSettings persists a remote node's paused state, worker counts, and cache directory.
func (d *DB) UpdateRemoteNodeSettings(nodeID string, paused bool, gpu, cpu, io int, cacheDir string) error {
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET paused = ?, gpu_workers = ?, cpu_workers = ?, io_workers = ?, cache_dir = ? WHERE node_id = ?`,
		boolToInt(paused), gpu, cpu, io, cacheDir, nodeID,
	)
	return err
}

// UpdateRemoteNodeMaxWorkers persists a remote node's separate intelligent-queuing max worker caps.
func (d *DB) UpdateRemoteNodeMaxWorkers(nodeID string, gpu, cpu, io int) error {
	_, err := d.sql.Exec(
		`UPDATE remote_nodes SET max_gpu_workers = ?, max_cpu_workers = ?, max_io_workers = ? WHERE node_id = ?`,
		max(0, gpu), max(0, cpu), max(0, io), nodeID,
	)
	return err
}

// UpdateRemoteNodeHostname updates a remote node's display name (hostname).
func (d *DB) UpdateRemoteNodeHostname(nodeID, hostname string) error {
	_, err := d.sql.Exec(`UPDATE remote_nodes SET hostname = ? WHERE node_id = ?`, hostname, nodeID)
	return err
}

// DeleteRemoteNode removes a persisted remote node record by ID.
func (d *DB) DeleteRemoteNode(nodeID string) error {
	_, err := d.sql.Exec(`DELETE FROM remote_nodes WHERE node_id = ?`, nodeID)
	return err
}

// GetAppSetting reads a string setting from app_settings, returning "" if unset.
func (d *DB) GetAppSetting(key string) (string, error) {
	var val string
	err := d.reader().QueryRow(`SELECT value FROM app_settings WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

// SetAppSetting stores a string setting in app_settings.
func (d *DB) SetAppSetting(key, value string) error {
	_, err := d.sql.Exec(
		`INSERT INTO app_settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

// GetNodeSchedule returns the normalized 7x24 schedule for "local" or a remote node.
func (d *DB) GetNodeSchedule(nodeID string) (NodeSchedule, error) {
	if nodeID == "" || nodeID == "local" {
		raw, err := d.GetAppSetting("local_node_schedule")
		if err != nil {
			return NormalizeNodeSchedule(NodeSchedule{}), nil
		}
		return ParseNodeSchedule(raw), nil
	}
	var raw string
	err := d.sql.QueryRow(`SELECT schedule_json FROM remote_nodes WHERE node_id = ?`, nodeID).Scan(&raw)
	if err != nil {
		return NormalizeNodeSchedule(NodeSchedule{}), err
	}
	return ParseNodeSchedule(raw), nil
}

// SetNodeSchedule persists the 7x24 schedule for "local" or a remote node.
func (d *DB) SetNodeSchedule(nodeID string, sched NodeSchedule) error {
	norm := NormalizeNodeSchedule(sched)
	data, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	if nodeID == "" || nodeID == "local" {
		return d.SetAppSetting("local_node_schedule", string(data))
	}
	res, err := d.sql.Exec(`UPDATE remote_nodes SET schedule_json = ? WHERE node_id = ?`, string(data), nodeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListRemoteNodes returns all persisted remote nodes.
func (d *DB) ListRemoteNodes() ([]RemoteNodeRecord, error) {
	rows, err := d.sql.Query(
		`SELECT node_id, hostname, cpu_cores, has_nvenc, nvenc_codecs_json, cache_dir, paused, gpu_workers, cpu_workers, io_workers, max_gpu_workers, max_cpu_workers, max_io_workers, auto_update, run_on_startup, run_as_service, vsr_enabled, run_mode, allow_cpu_for_gpu, allow_gpu_for_cpu, auto_workers, schedule_json, last_heartbeat
		 FROM remote_nodes ORDER BY node_id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteNodeRecord
	for rows.Next() {
		var r RemoteNodeRecord
		var hasNV, paused, autoUpd, runStartup, runService, vsrEnabled, allowCPU, allowGPU, autoWorkers int
		var codecsJSON string
		if err := rows.Scan(
			&r.NodeID, &r.Hostname, &r.CPUCores, &hasNV, &codecsJSON, &r.CacheDir,
			&paused, &r.GPUWorkers, &r.CPUWorkers, &r.IOWorkers, &r.MaxGPUWorkers, &r.MaxCPUWorkers, &r.MaxIOWorkers, &autoUpd, &runStartup, &runService, &vsrEnabled, &r.RunMode, &allowCPU, &allowGPU, &autoWorkers, &r.ScheduleJSON, &r.LastHeartbeat,
		); err != nil {
			return nil, err
		}
		if r.MaxGPUWorkers < 0 {
			r.MaxGPUWorkers = r.GPUWorkers
		}
		if r.MaxCPUWorkers < 0 {
			r.MaxCPUWorkers = r.CPUWorkers
		}
		if r.MaxIOWorkers < 0 {
			r.MaxIOWorkers = r.IOWorkers
		}
		r.HasNVENC = hasNV != 0
		r.Paused = paused != 0
		r.AutoUpdate = autoUpd != 0
		r.RunOnStartup = runStartup != 0
		r.RunAsService = runService != 0
		r.VSREnabled = vsrEnabled != 0
		r.AllowCPUForGPU = allowCPU != 0
		r.AllowGPUForCPU = allowGPU != 0
		r.AutoWorkers = autoWorkers != 0
		if r.RunMode != "tray" {
			r.RunMode = "windowed"
		}
		_ = json.Unmarshal([]byte(codecsJSON), &r.NVENCCodecs)
		out = append(out, r)
	}
	return out, rows.Err()
}
