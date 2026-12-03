package nodegrpc

import (
	"encoding/json"
	"os"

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
	Token          string   `json:"token"`
	Hostname       string   `json:"hostname"`
	CPUCores       int      `json:"cpu_cores"`
	HasNVENC       bool     `json:"has_nvenc"`
	NVENCCodecs    []string `json:"nvenc_codecs,omitempty"`
	CacheFreeBytes int64    `json:"cache_free_bytes"`
}

// RegisterResponse acknowledges node registration.
type RegisterResponse struct {
	Accepted             bool   `json:"accepted"`
	Reason               string `json:"reason,omitempty"`
	HeartbeatIntervalSec int    `json:"heartbeat_interval_sec"`
}

// HeartbeatRequest is sent periodically by each remote node.
type HeartbeatRequest struct {
	NodeID         string   `json:"node_id"`
	ActiveJobIDs   []string `json:"active_job_ids,omitempty"`
	CacheFreeBytes int64    `json:"cache_free_bytes"`
}

// HeartbeatResponse is returned by the central server.
type HeartbeatResponse struct {
	OK bool `json:"ok"`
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
