package nodegrpc

import (
	"encoding/json"
	"os"

	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"google.golang.org/grpc/encoding"
)

const CodecName = "json"

func init() {
	encoding.RegisterCodec(JSONCodec{})
}

// JSONCodec implements gRPC's encoding.Codec using encoding/json.
type JSONCodec struct{}

func (JSONCodec) Name() string { return CodecName }

func (JSONCodec) Marshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

func (JSONCodec) Unmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// RegisterRequest is sent by a remote node when connecting to the central server.
type RegisterRequest struct {
	NodeID         string   `json:"node_id"`
	Hostname       string   `json:"hostname"`
	Version        string   `json:"version,omitempty"`
	OS             string   `json:"os,omitempty"`
	Arch           string   `json:"arch,omitempty"`
	CPUCores       int      `json:"cpu_cores"`
	HasNVENC         bool     `json:"has_nvenc"`
	NVENCCodecs      []string `json:"nvenc_codecs,omitempty"`
	HasOpenCLTonemap bool     `json:"has_opencl_tonemap,omitempty"`
	CacheDir         string   `json:"cache_dir,omitempty"`
	CacheFreeBytes   int64    `json:"cache_free_bytes"`
	VSRStatus        string   `json:"vsr_status,omitempty"`
	VSRError         string   `json:"vsr_error,omitempty"`
	VSRStage         string   `json:"vsr_stage,omitempty"`
	VSRProgress      float64  `json:"vsr_progress,omitempty"`
}

// RegisterResponse acknowledges node registration.
type RegisterResponse struct {
	Accepted             bool         `json:"accepted"`
	Reason               string       `json:"reason,omitempty"`
	ServerVersion        string       `json:"server_version,omitempty"`
	Compatible           bool         `json:"compatible"`
	HeartbeatIntervalSec int          `json:"heartbeat_interval_sec"`
	Workers              *NodeWorkers `json:"workers,omitempty"`
	RunOnStartup         *bool        `json:"run_on_startup,omitempty"`
	RunAsService         *bool        `json:"run_as_service,omitempty"`
	VSREnabled           *bool        `json:"vsr_enabled,omitempty"`
	RunMode              string       `json:"run_mode,omitempty"`
}

// HeartbeatRequest is sent periodically by each remote node.
type HeartbeatRequest struct {
	NodeID         string   `json:"node_id"`
	Version        string   `json:"version,omitempty"`
	OS             string   `json:"os,omitempty"`
	Arch           string   `json:"arch,omitempty"`
	ActiveJobIDs   []string `json:"active_job_ids,omitempty"`
	CacheFreeBytes int64    `json:"cache_free_bytes"`
	CPUPercent     float64  `json:"cpu_percent"`
	GPUPercent     float64  `json:"gpu_percent"`
	EncoderPercent float64  `json:"encoder_percent"`
	DecoderPercent float64  `json:"decoder_percent"`
	IOWaitPercent  float64  `json:"iowait_percent"`
	VSRStatus      string   `json:"vsr_status,omitempty"`
	VSRError       string   `json:"vsr_error,omitempty"`
	VSRStage       string   `json:"vsr_stage,omitempty"`
	VSRProgress    float64  `json:"vsr_progress,omitempty"`
}

// HeartbeatResponse is returned by the central server.
type HeartbeatResponse struct {
	OK              bool         `json:"ok"`
	CacheDir        string       `json:"cache_dir,omitempty"`
	Workers         *NodeWorkers `json:"workers,omitempty"`
	CancelledJobIDs []string     `json:"cancelled_job_ids,omitempty"`
	UpdateAvailable bool         `json:"update_available,omitempty"`
	UpdateVersion   string       `json:"update_version,omitempty"`
	UpdateFilename  string       `json:"update_filename,omitempty"`
	UpdatePath      string       `json:"update_path,omitempty"`
	HTTPPort        int          `json:"http_port,omitempty"`
	RunOnStartup    *bool        `json:"run_on_startup,omitempty"`
	RunAsService    *bool        `json:"run_as_service,omitempty"`
	VSREnabled      *bool        `json:"vsr_enabled,omitempty"`
	RunMode         string       `json:"run_mode,omitempty"`
}

// ClaimJobRequest is sent by a remote node polling for queued work.
type ClaimJobRequest struct {
	NodeID           string       `json:"node_id"`
	HasNVENC         bool         `json:"has_nvenc"`
	ActiveWorkers    NodeWorkers  `json:"active_workers"`
	MaxWorkers       *NodeWorkers `json:"max_workers,omitempty"`
	AllowCPUForGPU   bool         `json:"allow_cpu_for_gpu,omitempty"`
	AllowGPUForCPU   bool         `json:"allow_gpu_for_cpu,omitempty"`
	AutoWorkers      bool         `json:"auto_workers,omitempty"`
	CPUPercent       float64      `json:"cpu_percent,omitempty"`
	GPUPercent       float64      `json:"gpu_percent,omitempty"`
	EncoderPercent   float64      `json:"encoder_percent,omitempty"`
	DecoderPercent   float64      `json:"decoder_percent,omitempty"`
	IOWaitPercent     float64      `json:"iowait_percent,omitempty"`
	OtherNVENCOnline  bool         `json:"other_nvenc_online,omitempty"`
	PendingDeliveries int          `json:"pending_deliveries,omitempty"`
	HasOpenCLTonemap  bool         `json:"has_opencl_tonemap,omitempty"`
	VSRInstalled      bool         `json:"vsr_installed,omitempty"`
}

// ClaimJobResponse returns a claimed job and FFmpeg arguments with {{INPUT}}/{{OUTPUT}} placeholders.
type ClaimJobResponse struct {
	HasJob         bool     `json:"has_job"`
	JobKind        string   `json:"job_kind,omitempty"`
	JobID          string   `json:"job_id,omitempty"`
	WorkerType     string   `json:"worker_type,omitempty"`
	InputPath      string   `json:"input_path,omitempty"`
	InputSizeBytes int64    `json:"input_size_bytes,omitempty"`
	DurationSec    float64  `json:"duration_sec,omitempty"`
	OutputExt      string   `json:"output_ext,omitempty"`
	FFmpegArgs     []string `json:"ffmpeg_args,omitempty"`
	FFmpegCommand  string   `json:"ffmpeg_command,omitempty"`
	StreamPath        string   `json:"stream_path,omitempty"`
	HTTPPort          int      `json:"http_port,omitempty"`
	HasVideoTranscode bool     `json:"has_video_transcode,omitempty"`
	SubtitleRegion    string   `json:"subtitle_region,omitempty"`
}

// CompleteJobRequest is sent by a remote node after executing a claimed job.
type CompleteJobRequest struct {
	JobID               string  `json:"job_id"`
	NodeID              string  `json:"node_id"`
	ExitCode            int     `json:"exit_code"`
	ErrorSummary        string  `json:"error_summary,omitempty"`
	LogText             string  `json:"log_text,omitempty"`
	DurationMS          int64   `json:"duration_ms"`
	BeforePreviewJPEG   []byte  `json:"before_preview_jpeg,omitempty"`
	AfterPreviewJPEG    []byte  `json:"after_preview_jpeg,omitempty"`
	PreviewTimestampSec float64 `json:"preview_timestamp_sec,omitempty"`
}

// CompleteJobResponse acknowledges job completion on the server.
type CompleteJobResponse struct {
	OK bool `json:"ok"`
}

// JobProgressRequest streams live FFmpeg progress and log output from a remote node.
type JobProgressRequest struct {
	JobID      string  `json:"job_id"`
	NodeID     string  `json:"node_id"`
	Percent    float64 `json:"percent"`
	FPS        float64 `json:"fps"`
	Speed      string  `json:"speed"`
	OutTimeSec         float64 `json:"out_time_sec"`
	ETASec             float64 `json:"eta_sec"`
	CurrentSizeBytes   int64   `json:"current_size_bytes,omitempty"`
	ProjectedSizeBytes int64   `json:"projected_size_bytes,omitempty"`
	Stage              string  `json:"stage,omitempty"`
	Bottleneck string  `json:"bottleneck,omitempty"`
	LogText    string  `json:"log_text,omitempty"`
}

// JobProgressResponse acknowledges live progress receipt.
type JobProgressResponse struct {
	OK        bool `json:"ok"`
	Cancelled bool `json:"cancelled,omitempty"`
}

// FileChunk carries a chunk of a media file over gRPC streaming.
type FileChunk struct {
	JobID     string `json:"job_id"`
	Direction string `json:"direction"` // "to_node" or "to_server"
	FilePath  string `json:"file_path,omitempty"`
	Offset    int64  `json:"offset"`
	Data      []byte `json:"data,omitempty"`
	EOF       bool   `json:"eof"`
}

// BrowseMessage carries a filesystem browse or node-log request/response over BrowseFS.
type BrowseMessage struct {
	NodeID    string                 `json:"node_id,omitempty"`
	RequestID string                 `json:"request_id,omitempty"`
	Action    string                 `json:"action,omitempty"` // "" = browse, "logs" = fetch buffered node logs
	Path      string                 `json:"path,omitempty"`
	Result    *fsbrowse.BrowseResult `json:"result,omitempty"`
	LogsText  string                 `json:"logs_text,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// DirectMountAccessible checks if a shared NAS path is directly readable on this host
// with the expected file size, allowing the node to bypass gRPC file streaming.
func DirectMountAccessible(path string, expectedSizeBytes int64) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if expectedSizeBytes > 0 && info.Size() != expectedSizeBytes {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
