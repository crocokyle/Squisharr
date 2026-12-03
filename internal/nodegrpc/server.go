package nodegrpc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const ServiceName = "squisharr.NodeService"

// NodeWorkers configures concurrent worker counts for a node.
type NodeWorkers struct {
	GPU int `json:"gpu"`
	CPU int `json:"cpu"`
	IO  int `json:"io"`
}

// RemoteNode represents a registered worker node (host or remote).
type RemoteNode struct {
	NodeID         string      `json:"node_id"`
	Hostname       string      `json:"hostname"`
	IsLocal        bool        `json:"is_local"`
	CPUCores       int         `json:"cpu_cores"`
	HasNVENC       bool        `json:"has_nvenc"`
	NVENCCodecs    []string    `json:"nvenc_codecs,omitempty"`
	CacheDir       string      `json:"cache_dir"`
	CacheFreeBytes int64       `json:"cache_free_bytes"`
	Online         bool        `json:"online"`
	Paused         bool        `json:"paused"`
	Workers        NodeWorkers `json:"workers"`
	LastHeartbeat  time.Time   `json:"last_heartbeat"`
	NetworkMBps    float64     `json:"network_mbps"`
}

// NodeServiceServer defines the gRPC server methods for remote nodes.
type NodeServiceServer interface {
	RegisterNode(context.Context, *RegisterRequest) (*RegisterResponse, error)
	Heartbeat(context.Context, *HeartbeatRequest) (*HeartbeatResponse, error)
	ClaimJob(context.Context, *ClaimJobRequest) (*ClaimJobResponse, error)
	CompleteJob(context.Context, *CompleteJobRequest) (*CompleteJobResponse, error)
	StreamFile(grpc.BidiStreamingServer[FileChunk, FileChunk]) error
}

// Hub manages pairing tokens, registered remote nodes, heartbeat timeouts, and chunked gRPC transfers.
type Hub struct {
	mu            sync.RWMutex
	staticToken   string
	pairingTokens map[string]time.Time
	nodes         map[string]*RemoteNode
	cacheDir      string
	onNodeTimeout func(nodeID string)
	onClaimJob    func(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error)
	onCompleteJob func(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error)
}

// SetJobCallbacks configures server-side handlers for remote job claiming and completion.
func (h *Hub) SetJobCallbacks(
	onClaim func(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error),
	onComplete func(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error),
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onClaimJob = onClaim
	h.onCompleteJob = onComplete
}

// NewHub creates a Hub for managing remote nodes.
func NewHub(staticToken, cacheDir string, onNodeTimeout func(nodeID string)) *Hub {
	return &Hub{
		staticToken:   staticToken,
		pairingTokens: make(map[string]time.Time),
		nodes:         make(map[string]*RemoteNode),
		cacheDir:      cacheDir,
		onNodeTimeout: onNodeTimeout,
	}
}

// GeneratePairingToken creates a one-time pairing token valid for ttl.
func (h *Hub) GeneratePairingToken(ttl time.Duration) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	h.mu.Lock()
	h.pairingTokens[tok] = time.Now().Add(ttl)
	h.mu.Unlock()
	return tok, nil
}

func (h *Hub) validateAndConsumeToken(tok string) bool {
	if tok == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.staticToken != "" && tok == h.staticToken {
		return true
	}
	exp, ok := h.pairingTokens[tok]
	if !ok {
		return false
	}
	delete(h.pairingTokens, tok)
	return time.Now().Before(exp)
}

// ListNodes returns a snapshot of all registered remote nodes.
func (h *Hub) ListNodes() []RemoteNode {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]RemoteNode, 0, len(h.nodes))
	for _, n := range h.nodes {
		out = append(out, *n)
	}
	return out
}

// CheckHeartbeats marks nodes whose LastHeartbeat is older than timeout as offline and invokes onNodeTimeout.
func (h *Hub) CheckHeartbeats(now time.Time, timeout time.Duration) []string {
	h.mu.Lock()
	var timedOut []string
	for id, n := range h.nodes {
		if n.Online && now.Sub(n.LastHeartbeat) > timeout {
			n.Online = false
			timedOut = append(timedOut, id)
		}
	}
	h.mu.Unlock()

	for _, id := range timedOut {
		if h.onNodeTimeout != nil {
			h.onNodeTimeout(id)
		}
	}
	return timedOut
}

// MonitorHeartbeats runs a periodic heartbeat timeout watcher until ctx is canceled.
func (h *Hub) MonitorHeartbeats(ctx context.Context, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ticker := time.NewTicker(timeout / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			h.CheckHeartbeats(now, timeout)
		}
	}
}

func (h *Hub) RegisterNode(_ context.Context, req *RegisterRequest) (*RegisterResponse, error) {
	if req.NodeID == "" || !h.validateAndConsumeToken(req.Token) {
		return &RegisterResponse{Accepted: false, Reason: "invalid pairing token"}, nil
	}
	gpuDefault := 0
	if req.HasNVENC {
		gpuDefault = 1
	}
	h.mu.Lock()
	h.nodes[req.NodeID] = &RemoteNode{
		NodeID:         req.NodeID,
		Hostname:       req.Hostname,
		CPUCores:       req.CPUCores,
		HasNVENC:       req.HasNVENC,
		NVENCCodecs:    req.NVENCCodecs,
		CacheDir:       req.CacheDir,
		CacheFreeBytes: req.CacheFreeBytes,
		Online:         true,
		Paused:         true,
		Workers:        NodeWorkers{GPU: gpuDefault, CPU: 1, IO: 1},
		LastHeartbeat:  time.Now(),
	}
	h.mu.Unlock()
	return &RegisterResponse{Accepted: true, HeartbeatIntervalSec: 15}, nil
}

// SetNodePaused pauses or resumes a remote node.
func (h *Hub) SetNodePaused(nodeID string, paused bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.Paused = paused
	return nil
}

// SetNodeWorkers updates worker concurrency limits for a remote node.
func (h *Hub) SetNodeWorkers(nodeID string, w NodeWorkers) error {
	if w.GPU < 0 {
		w.GPU = 0
	}
	if w.CPU < 0 {
		w.CPU = 0
	}
	if w.IO < 0 {
		w.IO = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.Workers = w
	return nil
}

// SetNodeCacheDir updates the cache directory for a remote node.
func (h *Hub) SetNodeCacheDir(nodeID, cacheDir string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.CacheDir = cacheDir
	return nil
}

func (h *Hub) Heartbeat(_ context.Context, req *HeartbeatRequest) (*HeartbeatResponse, error) {
	h.mu.Lock()
	n, ok := h.nodes[req.NodeID]
	var cacheDir string
	if ok {
		n.Online = true
		n.LastHeartbeat = time.Now()
		n.CacheFreeBytes = req.CacheFreeBytes
		cacheDir = n.CacheDir
	}
	h.mu.Unlock()
	if !ok {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	return &HeartbeatResponse{OK: true, CacheDir: cacheDir}, nil
}

func (h *Hub) ClaimJob(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error) {
	h.mu.RLock()
	cb := h.onClaimJob
	n, registered := h.nodes[req.NodeID]
	paused := registered && n.Paused
	h.mu.RUnlock()
	if !registered {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	if paused || cb == nil {
		return &ClaimJobResponse{HasJob: false}, nil
	}
	return cb(ctx, req)
}

func (h *Hub) CompleteJob(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error) {
	h.mu.RLock()
	cb := h.onCompleteJob
	h.mu.RUnlock()
	if cb == nil {
		return &CompleteJobResponse{OK: false}, nil
	}
	return cb(ctx, req)
}

// StreamFile handles bidirectional chunked file streaming between server and remote node.
func (h *Hub) StreamFile(stream grpc.BidiStreamingServer[FileChunk, FileChunk]) error {
	var outFile *os.File
	defer func() {
		if outFile != nil {
			_ = outFile.Close()
		}
	}()

	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		switch chunk.Direction {
		case "to_node":
			// Server streams requested source file in 256 KiB chunks.
			if err := streamFileToNode(chunk.JobID, chunk.FilePath, stream); err != nil {
				return err
			}
		case "to_server":
			// Node streams completed output back to server cache.
			if outFile == nil {
				dst := filepath.Join(h.cacheDir, fmt.Sprintf("%s.remote.out", chunk.JobID))
				outFile, err = os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
				if err != nil {
					return err
				}
			}
			if len(chunk.Data) > 0 {
				if _, err := outFile.Write(chunk.Data); err != nil {
					return err
				}
			}
			if chunk.EOF {
				_ = outFile.Close()
				outFile = nil
				if err := stream.Send(&FileChunk{JobID: chunk.JobID, Direction: "to_server", EOF: true}); err != nil {
					return err
				}
			}
		}
	}
}

func streamFileToNode(jobID, srcPath string, stream grpc.BidiStreamingServer[FileChunk, FileChunk]) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return status.Errorf(codes.NotFound, "open source %q: %v", srcPath, err)
	}
	defer f.Close()

	buf := make([]byte, 256*1024)
	var offset int64
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			if err := stream.Send(&FileChunk{
				JobID:     jobID,
				Direction: "to_node",
				Offset:    offset,
				Data:      buf[:n],
				EOF:       readErr == io.EOF,
			}); err != nil {
				return err
			}
			offset += int64(n)
		}
		if readErr == io.EOF {
			if n == 0 {
				return stream.Send(&FileChunk{JobID: jobID, Direction: "to_node", Offset: offset, EOF: true})
			}
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// RegisterGRPC registers Hub on a *grpc.Server using the JSON codec.
func RegisterGRPC(s *grpc.Server, srv NodeServiceServer) {
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceName,
		HandlerType: (*NodeServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "RegisterNode",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(RegisterRequest)
					if err := dec(in); err != nil {
						return nil, err
					}
					return srv.(NodeServiceServer).RegisterNode(ctx, in)
				},
			},
			{
				MethodName: "Heartbeat",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(HeartbeatRequest)
					if err := dec(in); err != nil {
						return nil, err
					}
					return srv.(NodeServiceServer).Heartbeat(ctx, in)
				},
			},
			{
				MethodName: "ClaimJob",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(ClaimJobRequest)
					if err := dec(in); err != nil {
						return nil, err
					}
					return srv.(NodeServiceServer).ClaimJob(ctx, in)
				},
			},
			{
				MethodName: "CompleteJob",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(CompleteJobRequest)
					if err := dec(in); err != nil {
						return nil, err
					}
					return srv.(NodeServiceServer).CompleteJob(ctx, in)
				},
			},
		},
		Streams: []grpc.StreamDesc{
			{
				StreamName:    "StreamFile",
				ServerStreams: true,
				ClientStreams: true,
				Handler: func(srv any, stream grpc.ServerStream) error {
					return srv.(NodeServiceServer).StreamFile(&bidiStreamWrapper{stream})
				},
			},
		},
		Metadata: "squisharr_node.proto",
	}, srv)
}

type bidiStreamWrapper struct {
	grpc.ServerStream
}

func (w *bidiStreamWrapper) Send(m *FileChunk) error {
	return w.ServerStream.SendMsg(m)
}

func (w *bidiStreamWrapper) Recv() (*FileChunk, error) {
	m := new(FileChunk)
	if err := w.ServerStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}
