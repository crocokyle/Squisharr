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

	"github.com/crocokyle/Squisharr/internal/db"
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
	CacheInput     bool        `json:"cache_input"`
	CacheFreeBytes int64       `json:"cache_free_bytes"`
	CPUPercent     float64     `json:"cpu_percent"`
	GPUPercent     float64     `json:"gpu_percent"`
	EncoderPercent float64     `json:"encoder_percent"`
	DecoderPercent float64     `json:"decoder_percent"`
	IOWaitPercent  float64     `json:"iowait_percent"`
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
	ReportJobProgress(context.Context, *JobProgressRequest) (*JobProgressResponse, error)
	StreamFile(grpc.BidiStreamingServer[FileChunk, FileChunk]) error
}

// Hub manages pairing tokens, registered remote nodes, heartbeat timeouts, and chunked gRPC transfers.
type Hub struct {
	mu            sync.RWMutex
	store         *db.DB
	staticToken   string
	pairingTokens map[string]time.Time
	nodes         map[string]*RemoteNode
	cacheDir      string
	httpPort      int
	streamMu      sync.RWMutex
	streamTokens  map[string]streamTokenEntry
	cancelMu      sync.RWMutex
	cancelledJobs map[string]bool
	onNodeTimeout func(nodeID string)
	onClaimJob    func(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error)
	onCompleteJob func(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error)
	onProgress    func(ctx context.Context, req *JobProgressRequest) (*JobProgressResponse, error)
}

type streamTokenEntry struct {
	token     string
	filePath  string
	expiresAt time.Time
}

// SetProgressCallback configures the server-side handler for live remote job progress and logs.
func (h *Hub) SetProgressCallback(onProgress func(ctx context.Context, req *JobProgressRequest) (*JobProgressResponse, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onProgress = onProgress
}

// SetStore attaches a SQLite DB for persisting pairing tokens and remote node configurations.
func (h *Hub) SetStore(store *db.DB) {
	if store == nil {
		return
	}
	h.mu.Lock()
	h.store = store
	if recs, err := store.ListRemoteNodes(); err == nil {
		for _, r := range recs {
			h.nodes[r.NodeID] = &RemoteNode{
				NodeID:        r.NodeID,
				Hostname:      r.Hostname,
				CPUCores:      r.CPUCores,
				HasNVENC:      r.HasNVENC,
				NVENCCodecs:   r.NVENCCodecs,
				CacheDir:      r.CacheDir,
				Online:        false,
				Paused:        true,
				Workers:       NodeWorkers{GPU: r.GPUWorkers, CPU: r.CPUWorkers, IO: r.IOWorkers},
				LastHeartbeat: r.LastHeartbeat,
			}
			_ = store.UpdateRemoteNodeSettings(r.NodeID, true, r.GPUWorkers, r.CPUWorkers, r.IOWorkers, r.CacheDir)
		}
	}
	h.mu.Unlock()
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
		streamTokens:  make(map[string]streamTokenEntry),
		cancelledJobs: make(map[string]bool),
		onNodeTimeout: onNodeTimeout,
	}
}

// SetHTTPPort configures the server's HTTP port advertised to remote nodes for Range streaming.
func (h *Hub) SetHTTPPort(port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.httpPort = port
}

// IssueStreamToken generates a short-lived token granting Range-read access to filePath for jobID.
func (h *Hub) IssueStreamToken(jobID, filePath string, ttl time.Duration) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	h.streamMu.Lock()
	if h.streamTokens == nil {
		h.streamTokens = make(map[string]streamTokenEntry)
	}
	h.streamTokens[jobID] = streamTokenEntry{
		token:     tok,
		filePath:  filePath,
		expiresAt: time.Now().Add(ttl),
	}
	h.streamMu.Unlock()
	return tok, nil
}

// ValidateStreamToken checks a remote node stream token and returns the authorized file path.
func (h *Hub) ValidateStreamToken(jobID, token string) (string, bool) {
	if jobID == "" || token == "" {
		return "", false
	}
	h.streamMu.RLock()
	entry, ok := h.streamTokens[jobID]
	h.streamMu.RUnlock()
	if !ok || entry.token != token || time.Now().After(entry.expiresAt) {
		return "", false
	}
	return entry.filePath, true
}

// RevokeStreamToken invalidates the HTTP stream token for jobID once the job completes.
func (h *Hub) RevokeStreamToken(jobID string) {
	h.streamMu.Lock()
	delete(h.streamTokens, jobID)
	h.streamMu.Unlock()
}

// RequestCancelJob marks a remote job ID as cancelled so the node kills it on the next progress/heartbeat.
func (h *Hub) RequestCancelJob(jobID string) {
	if jobID == "" {
		return
	}
	h.RevokeStreamToken(jobID)
	h.cancelMu.Lock()
	if h.cancelledJobs == nil {
		h.cancelledJobs = make(map[string]bool)
	}
	h.cancelledJobs[jobID] = true
	h.cancelMu.Unlock()
}

// IsJobCancelled reports whether jobID has been cancelled by the user.
func (h *Hub) IsJobCancelled(jobID string) bool {
	if jobID == "" {
		return false
	}
	h.cancelMu.RLock()
	cancelled := h.cancelledJobs[jobID]
	h.cancelMu.RUnlock()
	return cancelled
}

// GeneratePairingToken creates a pairing token valid for ttl and persists it when a store is configured.
func (h *Hub) GeneratePairingToken(ttl time.Duration) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	exp := time.Now().Add(ttl)
	h.mu.Lock()
	h.pairingTokens[tok] = exp
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.SaveNodeToken(tok, exp)
	}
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
	if h.store != nil && h.store.ValidateNodeToken(tok) {
		return true
	}
	exp, ok := h.pairingTokens[tok]
	if !ok {
		return false
	}
	delete(h.pairingTokens, tok)
	return time.Now().Before(exp)
}

// ListNodes returns a snapshot of all currently online remote nodes.
func (h *Hub) ListNodes() []RemoteNode {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]RemoteNode, 0, len(h.nodes))
	for _, n := range h.nodes {
		if n.Online {
			out = append(out, *n)
		}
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
		timeout = 20 * time.Second
	}
	interval := timeout / 3
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	if interval < time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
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
	existing := h.nodes[req.NodeID]
	paused := true
	workers := NodeWorkers{GPU: gpuDefault, CPU: 1, IO: 1}
	cacheDir := req.CacheDir
	hostname := req.Hostname
	if existing != nil {
		paused = existing.Paused
		workers = existing.Workers
		if existing.Hostname != "" {
			hostname = existing.Hostname
		}
		if existing.CacheDir != "" {
			cacheDir = existing.CacheDir
		}
	}
	node := &RemoteNode{
		NodeID:         req.NodeID,
		Hostname:       hostname,
		CPUCores:       req.CPUCores,
		HasNVENC:       req.HasNVENC,
		NVENCCodecs:    req.NVENCCodecs,
		CacheDir:       cacheDir,
		CacheFreeBytes: req.CacheFreeBytes,
		Online:         true,
		Paused:         paused,
		Workers:        workers,
		LastHeartbeat:  time.Now(),
	}
	h.nodes[req.NodeID] = node
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpsertRemoteNode(db.RemoteNodeRecord{
			NodeID:        node.NodeID,
			Hostname:      node.Hostname,
			CPUCores:      node.CPUCores,
			HasNVENC:      node.HasNVENC,
			NVENCCodecs:   node.NVENCCodecs,
			CacheDir:      node.CacheDir,
			Paused:        node.Paused,
			GPUWorkers:    node.Workers.GPU,
			CPUWorkers:    node.Workers.CPU,
			IOWorkers:     node.Workers.IO,
			LastHeartbeat: node.LastHeartbeat,
		})
	}
	wCopy := node.Workers
	return &RegisterResponse{Accepted: true, HeartbeatIntervalSec: 5, Workers: &wCopy}, nil
}

// SetNodePaused pauses or resumes a remote node.
func (h *Hub) SetNodePaused(nodeID string, paused bool) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.Paused = paused
	store := h.store
	w := n.Workers
	cd := n.CacheDir
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeSettings(nodeID, paused, w.GPU, w.CPU, w.IO, cd)
	}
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
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.Workers = w
	store := h.store
	paused := n.Paused
	cd := n.CacheDir
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeSettings(nodeID, paused, w.GPU, w.CPU, w.IO, cd)
	}
	return nil
}

// SetNodeCacheDir updates the cache directory for a remote node.
func (h *Hub) SetNodeCacheDir(nodeID, cacheDir string) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.CacheDir = cacheDir
	store := h.store
	paused := n.Paused
	w := n.Workers
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeSettings(nodeID, paused, w.GPU, w.CPU, w.IO, cacheDir)
	}
	return nil
}

// RenameNode updates the display name (Hostname) for a remote node and persists it.
func (h *Hub) RenameNode(nodeID, name string) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.Hostname = name
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeHostname(nodeID, name)
	}
	return nil
}

// DeleteNode removes a remote node from memory and SQLite.
func (h *Hub) DeleteNode(nodeID string) error {
	h.mu.Lock()
	_, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	delete(h.nodes, nodeID)
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.DeleteRemoteNode(nodeID)
	}
	return nil
}

// AnyNodeRunning returns true if at least one online remote node is not paused.
func (h *Hub) AnyNodeRunning() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, n := range h.nodes {
		if n.Online && !n.Paused {
			return true
		}
	}
	return false
}

// SetAllNodesPaused sets paused on all registered remote nodes and persists the state.
func (h *Hub) SetAllNodesPaused(paused bool) {
	h.mu.Lock()
	store := h.store
	type item struct {
		id  string
		w   NodeWorkers
		dir string
	}
	var updates []item
	for id, n := range h.nodes {
		n.Paused = paused
		updates = append(updates, item{id: id, w: n.Workers, dir: n.CacheDir})
	}
	h.mu.Unlock()
	if store != nil {
		for _, u := range updates {
			_ = store.UpdateRemoteNodeSettings(u.id, paused, u.w.GPU, u.w.CPU, u.w.IO, u.dir)
		}
	}
}

func (h *Hub) Heartbeat(_ context.Context, req *HeartbeatRequest) (*HeartbeatResponse, error) {
	h.mu.Lock()
	n, ok := h.nodes[req.NodeID]
	var cacheDir string
	var wCopy NodeWorkers
	if ok {
		n.Online = true
		n.LastHeartbeat = time.Now()
		n.CacheFreeBytes = req.CacheFreeBytes
		n.CPUPercent = req.CPUPercent
		n.GPUPercent = req.GPUPercent
		n.EncoderPercent = req.EncoderPercent
		n.DecoderPercent = req.DecoderPercent
		n.IOWaitPercent = req.IOWaitPercent
		cacheDir = n.CacheDir
		wCopy = n.Workers
	}
	h.mu.Unlock()
	if !ok {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	var cancelledIDs []string
	if len(req.ActiveJobIDs) > 0 {
		h.cancelMu.RLock()
		for _, id := range req.ActiveJobIDs {
			if h.cancelledJobs[id] {
				cancelledIDs = append(cancelledIDs, id)
			}
		}
		h.cancelMu.RUnlock()
	}
	return &HeartbeatResponse{OK: true, CacheDir: cacheDir, Workers: &wCopy, CancelledJobIDs: cancelledIDs}, nil
}

func (h *Hub) ClaimJob(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error) {
	h.mu.RLock()
	cb := h.onClaimJob
	n, registered := h.nodes[req.NodeID]
	paused := registered && n.Paused
	var wCopy NodeWorkers
	if registered {
		wCopy = n.Workers
	}
	hasWorkers := registered && (wCopy.GPU > 0 || wCopy.CPU > 0 || wCopy.IO > 0)
	h.mu.RUnlock()
	if !registered {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	if paused || !hasWorkers || cb == nil {
		return &ClaimJobResponse{HasJob: false}, nil
	}
	reqCopy := *req
	reqCopy.MaxWorkers = &wCopy
	resp, err := cb(ctx, &reqCopy)
	if err != nil || resp == nil || !resp.HasJob {
		return resp, err
	}
	h.mu.RLock()
	port := h.httpPort
	h.mu.RUnlock()
	if port > 0 && resp.InputPath != "" {
		if tok, tokErr := h.IssueStreamToken(resp.JobID, resp.InputPath, 6*time.Hour); tokErr == nil {
			resp.StreamPath = fmt.Sprintf("/api/node-stream/%s?token=%s", resp.JobID, tok)
			resp.HTTPPort = port
		}
	}
	return resp, nil
}

func (h *Hub) CompleteJob(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error) {
	h.RevokeStreamToken(req.JobID)
	h.cancelMu.Lock()
	delete(h.cancelledJobs, req.JobID)
	h.cancelMu.Unlock()
	h.mu.RLock()
	cb := h.onCompleteJob
	h.mu.RUnlock()
	if cb == nil {
		return &CompleteJobResponse{OK: false}, nil
	}
	return cb(ctx, req)
}

func (h *Hub) ReportJobProgress(ctx context.Context, req *JobProgressRequest) (*JobProgressResponse, error) {
	cancelled := h.IsJobCancelled(req.JobID)
	h.mu.RLock()
	cb := h.onProgress
	h.mu.RUnlock()
	if cb == nil {
		return &JobProgressResponse{OK: false, Cancelled: cancelled}, nil
	}
	resp, err := cb(ctx, req)
	if err == nil && resp != nil {
		resp.Cancelled = cancelled
	}
	return resp, err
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
			{
				MethodName: "ReportJobProgress",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(JobProgressRequest)
					if err := dec(in); err != nil {
						return nil, err
					}
					return srv.(NodeServiceServer).ReportJobProgress(ctx, in)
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
