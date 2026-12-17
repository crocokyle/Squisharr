package nodegrpc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/version"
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
	NodeID                string      `json:"node_id"`
	Hostname              string      `json:"hostname"`
	Version               string      `json:"version"`
	OS                    string      `json:"os,omitempty"`
	Arch                  string      `json:"arch,omitempty"`
	Incompatible          bool        `json:"incompatible"`
	AutoUpdate            bool        `json:"auto_update"`
	RunOnStartup          bool        `json:"run_on_startup"`
	RunAsService          bool        `json:"run_as_service"`
	VSREnabled            bool        `json:"vsr_enabled"`
	VSRStatus             string      `json:"vsr_status,omitempty"`
	VSRError              string      `json:"vsr_error,omitempty"`
	VSRStage              string      `json:"vsr_stage,omitempty"`
	VSRProgress           float64     `json:"vsr_progress,omitempty"`
	RunMode               string      `json:"run_mode"`
	AllowCPUForGPU        bool         `json:"allow_cpu_for_gpu"`
	AllowGPUForCPU        bool         `json:"allow_gpu_for_cpu"`
	AutoWorkers           bool         `json:"auto_workers"`
	EffectiveAutoWorkers  bool         `json:"effective_auto_workers"`
	EffectiveWorkers      *NodeWorkers     `json:"effective_workers,omitempty"`
	Schedule              *db.NodeSchedule `json:"schedule,omitempty"`
	ScheduleState         string           `json:"schedule_state,omitempty"`
	StatusReason          string           `json:"status_reason,omitempty"`
	UpdatePending         bool        `json:"update_pending,omitempty"`
	pendingUpdateFilename string
	IsLocal               bool        `json:"is_local"`
	CPUCores              int         `json:"cpu_cores"`
	HasNVENC              bool        `json:"has_nvenc"`
	NVENCCodecs           []string    `json:"nvenc_codecs,omitempty"`
	HasOpenCLTonemap      bool        `json:"has_opencl_tonemap,omitempty"`
	Capabilities          []string    `json:"capabilities"`
	CacheDir              string      `json:"cache_dir"`
	CacheInput            bool        `json:"cache_input"`
	CacheFreeBytes        int64       `json:"cache_free_bytes"`
	CPUPercent            float64     `json:"cpu_percent"`
	GPUPercent            float64     `json:"gpu_percent"`
	EncoderPercent        float64     `json:"encoder_percent"`
	DecoderPercent        float64     `json:"decoder_percent"`
	IOWaitPercent         float64     `json:"iowait_percent"`
	Online                bool        `json:"online"`
	Paused                bool        `json:"paused"`
	Workers               NodeWorkers `json:"workers"`
	MaxWorkers            NodeWorkers `json:"max_workers"`
	LastHeartbeat         time.Time   `json:"last_heartbeat"`
	NetworkMBps           float64     `json:"network_mbps"`
}

// NodeServiceServer defines the gRPC server methods for remote nodes.
type NodeServiceServer interface {
	RegisterNode(context.Context, *RegisterRequest) (*RegisterResponse, error)
	Heartbeat(context.Context, *HeartbeatRequest) (*HeartbeatResponse, error)
	ClaimJob(context.Context, *ClaimJobRequest) (*ClaimJobResponse, error)
	CompleteJob(context.Context, *CompleteJobRequest) (*CompleteJobResponse, error)
	ReportJobProgress(context.Context, *JobProgressRequest) (*JobProgressResponse, error)
	StreamFile(grpc.BidiStreamingServer[FileChunk, FileChunk]) error
	BrowseFS(grpc.BidiStreamingServer[BrowseMessage, BrowseMessage]) error
}

type browseSession struct {
	stream  grpc.BidiStreamingServer[BrowseMessage, BrowseMessage]
	sendMu  sync.Mutex
	pendMu  sync.Mutex
	pending map[string]chan BrowseMessage
}

// Hub manages registered remote nodes, heartbeat timeouts, version compatibility, and chunked gRPC transfers.
type Hub struct {
	mu            sync.RWMutex
	store         *db.DB
	nodes         map[string]*RemoteNode
	cacheDir      string
	downloadsDir  string
	httpPort      int
	streamSecret  []byte
	streamMu      sync.RWMutex
	streamTokens  map[string]streamTokenEntry
	cancelMu       sync.RWMutex
	cancelledJobs  map[string]bool
	jobStatusCache sync.Map
	browseMu      sync.Mutex
	browseStreams map[string]*browseSession
	onNodeTimeout func(nodeID string)
	onClaimJob    func(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error)
	onCompleteJob func(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error)
	onProgress        func(ctx context.Context, req *JobProgressRequest) (*JobProgressResponse, error)
	onHeartbeat       func(nodeID string, activeJobIDs []string)
	isSmartQueuingFn  func() bool
	bootTime          time.Time
	startupGrace      time.Duration
	startupChecked    bool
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

// SetHeartbeatCallback configures an optional handler invoked on node heartbeats.
func (h *Hub) SetHeartbeatCallback(onHeartbeat func(nodeID string, activeJobIDs []string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onHeartbeat = onHeartbeat
}

// SetStore attaches a SQLite DB for persisting pairing tokens and remote node configurations.
func (h *Hub) SetStore(store *db.DB) {
	if store == nil {
		return
	}
	h.mu.Lock()
	h.store = store
	if rawSecret, err := store.GetAppSetting("stream_token_secret"); err == nil && rawSecret != "" {
		if decoded, derr := hex.DecodeString(rawSecret); derr == nil && len(decoded) >= 16 {
			h.streamSecret = decoded
		}
	}
	if len(h.streamSecret) == 0 {
		secret := make([]byte, 32)
		if _, rerr := rand.Read(secret); rerr == nil {
			h.streamSecret = secret
			_ = store.SetAppSetting("stream_token_secret", hex.EncodeToString(secret))
		}
	}
	if recs, err := store.ListRemoteNodes(); err == nil {
		for _, r := range recs {
			h.nodes[r.NodeID] = &RemoteNode{
				NodeID:        r.NodeID,
				Hostname:      r.Hostname,
				CPUCores:      r.CPUCores,
				HasNVENC:      r.HasNVENC,
				NVENCCodecs:   r.NVENCCodecs,
				Capabilities:  NodeCapabilities(r.HasNVENC),
				CacheDir:      r.CacheDir,
				AutoUpdate:    r.AutoUpdate,
				RunOnStartup:   r.RunOnStartup,
				RunAsService:   r.RunAsService,
				VSREnabled:     r.VSREnabled,
				RunMode:        r.RunMode,
				AllowCPUForGPU: r.AllowCPUForGPU,
				AllowGPUForCPU: r.AllowGPUForCPU,
				AutoWorkers:    r.AutoWorkers,
				Online:         false,
				Paused:         r.Paused,
				Workers:        NodeWorkers{GPU: r.GPUWorkers, CPU: r.CPUWorkers, IO: r.IOWorkers},
				MaxWorkers:     NodeWorkers{GPU: r.MaxGPUWorkers, CPU: r.MaxCPUWorkers, IO: r.MaxIOWorkers},
				LastHeartbeat:  r.LastHeartbeat,
			}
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
func NewHub(cacheDir string, onNodeTimeout func(nodeID string)) *Hub {
	return &Hub{
		nodes:         make(map[string]*RemoteNode),
		cacheDir:      cacheDir,
		streamTokens:  make(map[string]streamTokenEntry),
		cancelledJobs: make(map[string]bool),
		browseStreams: make(map[string]*browseSession),
		onNodeTimeout: onNodeTimeout,
		bootTime:      time.Now(),
		startupGrace:  3 * time.Minute,
	}
}

// CacheDir returns the server-side cache directory used for remote node outputs.
func (h *Hub) CacheDir() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cacheDir
}

// SetHTTPPort configures the server's HTTP port advertised to remote nodes for Range streaming.
func (h *Hub) SetHTTPPort(port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.httpPort = port
}

// SetDownloadsDir configures the directory containing prebuilt squisharr-node binaries for automatic updates.
func (h *Hub) SetDownloadsDir(dir string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.downloadsDir = dir
}

func (h *Hub) resolveNodeBinaryLocked(osName, arch string) (string, bool) {
	if h.downloadsDir == "" {
		return "", false
	}
	if osName == "" {
		osName = "linux"
	}
	if arch == "" {
		arch = "amd64"
	}
	var filename string
	switch {
	case osName == "windows" && arch == "amd64":
		filename = "squisharr-node-windows-amd64.exe"
	case osName == "linux" && arch == "amd64":
		filename = "squisharr-node-linux-amd64"
	default:
		return "", false
	}
	if info, err := os.Stat(filepath.Join(h.downloadsDir, filename)); err == nil && !info.IsDir() {
		return filename, true
	}
	return "", false
}

// SetNodeAutoUpdate updates and persists whether a remote node should automatically update when incompatible.
func (h *Hub) SetNodeAutoUpdate(nodeID string, autoUpdate bool) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.AutoUpdate = autoUpdate
	if autoUpdate && n.Incompatible && !n.UpdatePending {
		if fn, found := h.resolveNodeBinaryLocked(n.OS, n.Arch); found {
			n.UpdatePending = true
			n.pendingUpdateFilename = fn
		}
	}
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeAutoUpdate(nodeID, autoUpdate)
	}
	return nil
}

// SetSmartQueuingFn registers a callback returning whether intelligent hardware queuing is enabled.
func (h *Hub) SetSmartQueuingFn(fn func() bool) {
	h.mu.Lock()
	h.isSmartQueuingFn = fn
	h.mu.Unlock()
}

func (h *Hub) isSmartQueuingLocked() bool {
	return h.isSmartQueuingFn != nil && h.isSmartQueuingFn()
}

// SetNodeMaxWorkers updates and persists a remote node's intelligent-queuing max worker caps.
func (h *Hub) SetNodeMaxWorkers(nodeID string, w NodeWorkers) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	if w.GPU < 0 {
		w.GPU = 0
	}
	if w.CPU < 0 {
		w.CPU = 0
	}
	if w.IO < 0 {
		w.IO = 0
	}
	if !n.HasNVENC {
		w.GPU = 0
	}
	n.MaxWorkers = w
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeMaxWorkers(nodeID, w.GPU, w.CPU, w.IO)
	}
	return nil
}

// SetNodeVSR updates and persists whether VSR subtitle removal is enabled on a remote node.
func (h *Hub) SetNodeVSR(nodeID string, enabled bool) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.VSREnabled = enabled
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeVSR(nodeID, enabled)
	}
	return nil
}

// HasOnlineVSRNode returns true if any online non-local node has VSR installed.
func (h *Hub) HasOnlineVSRNode() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, n := range h.nodes {
		if !n.IsLocal && n.Online && n.VSRStatus == "installed" {
			return true
		}
	}
	return false
}

// HasAnyVSRNode returns true if any non-local node has VSR enabled or installed.
func (h *Hub) HasAnyVSRNode() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, n := range h.nodes {
		if !n.IsLocal && (n.VSREnabled || n.VSRStatus == "installed" || n.VSRStatus == "installing") {
			return true
		}
	}
	return false
}

// SetNodeLaunchSettings updates and persists a remote node's startup, service, and tray/windowed preferences.
func (h *Hub) SetNodeLaunchSettings(nodeID string, runOnStartup, runAsService bool, runMode string) error {
	if runAsService {
		runOnStartup = false
	}
	if runMode != "tray" {
		runMode = "windowed"
	}
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.RunOnStartup = runOnStartup
	n.RunAsService = runAsService
	n.RunMode = runMode
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeLaunchSettings(nodeID, runOnStartup, runAsService, runMode)
	}
	return nil
}

// SetNodeOverflow updates and persists a remote node's CPU/GPU worker overflow preferences.
func (h *Hub) SetNodeOverflow(nodeID string, allowCPUForGPU, allowGPUForCPU bool) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	if !n.HasNVENC {
		allowGPUForCPU = false
	}
	n.AllowCPUForGPU = allowCPUForGPU
	n.AllowGPUForCPU = allowGPUForCPU
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeOverflow(nodeID, allowCPUForGPU, allowGPUForCPU)
	}
	return nil
}

// SetNodeAutoWorkers updates and persists whether a remote node uses automatic worker scaling.
func (h *Hub) SetNodeAutoWorkers(nodeID string, autoWorkers bool) error {
	h.mu.Lock()
	n, ok := h.nodes[nodeID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("node %q not found", nodeID)
	}
	n.AutoWorkers = autoWorkers
	store := h.store
	h.mu.Unlock()
	if store != nil {
		_ = store.UpdateRemoteNodeAutoWorkers(nodeID, autoWorkers)
	}
	return nil
}

func signStreamToken(secret []byte, jobID string, expUnix int64) string {
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "%s:%d", jobID, expUnix)
	return fmt.Sprintf("%s.%d", hex.EncodeToString(mac.Sum(nil)), expUnix)
}

func verifyStreamToken(secret []byte, jobID, token string, nowUnix int64) (int64, bool) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot >= len(token)-1 {
		return 0, false
	}
	gotMAC, err := hex.DecodeString(token[:dot])
	if err != nil {
		return 0, false
	}
	expUnix, err := strconv.ParseInt(token[dot+1:], 10, 64)
	if err != nil || nowUnix > expUnix {
		return 0, false
	}
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "%s:%d", jobID, expUnix)
	return expUnix, hmac.Equal(gotMAC, mac.Sum(nil))
}

// IssueStreamToken generates a short-lived token granting Range-read access to filePath for jobID.
func (h *Hub) IssueStreamToken(jobID, filePath string, ttl time.Duration) (string, error) {
	h.mu.RLock()
	secret := h.streamSecret
	h.mu.RUnlock()

	expAt := time.Now().Add(ttl)
	var tok string
	if len(secret) > 0 {
		tok = signStreamToken(secret, jobID, expAt.Unix())
	} else {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		tok = hex.EncodeToString(b)
	}
	h.streamMu.Lock()
	if h.streamTokens == nil {
		h.streamTokens = make(map[string]streamTokenEntry)
	}
	h.streamTokens[jobID] = streamTokenEntry{
		token:     tok,
		filePath:  filePath,
		expiresAt: expAt,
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
	if ok {
		if entry.token != token || time.Now().After(entry.expiresAt) {
			return "", false
		}
		return entry.filePath, true
	}

	// Fallback after server restart: verify stateless HMAC token and confirm job is still running.
	h.cancelMu.RLock()
	cancelled := h.cancelledJobs[jobID]
	h.cancelMu.RUnlock()
	if cancelled {
		return "", false
	}
	h.mu.RLock()
	secret := h.streamSecret
	store := h.store
	h.mu.RUnlock()
	if len(secret) == 0 || store == nil {
		return "", false
	}
	expUnix, valid := verifyStreamToken(secret, jobID, token, time.Now().Unix())
	if !valid {
		return "", false
	}
	st, found, err := store.GetJobStatus(jobID)
	if err != nil || !found || st != db.JobStatusRunning {
		return "", false
	}
	_, filePath, _, err := store.GetJobSourceFile(jobID)
	if err != nil || filePath == "" {
		return "", false
	}
	h.streamMu.Lock()
	if h.streamTokens == nil {
		h.streamTokens = make(map[string]streamTokenEntry)
	}
	h.streamTokens[jobID] = streamTokenEntry{
		token:     token,
		filePath:  filePath,
		expiresAt: time.Unix(expUnix, 0),
	}
	h.streamMu.Unlock()
	return filePath, true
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

// HasOpenCLTonemap reports whether the registered node supports OpenCL HDR->SDR tone-mapping.
func (h *Hub) HasOpenCLTonemap(nodeID string) bool {
	if h == nil || nodeID == "" {
		return false
	}
	h.mu.RLock()
	n, ok := h.nodes[nodeID]
	has := ok && n.HasOpenCLTonemap
	h.mu.RUnlock()
	return has
}

// NodeCapabilities returns the list of worker capabilities supported by a node.
func NodeCapabilities(hasNVENC bool) []string {
	if hasNVENC {
		return []string{"cpu", "gpu"}
	}
	return []string{"cpu"}
}

// ListNodes returns a snapshot of all currently online remote nodes.
func (h *Hub) ListNodes() []RemoteNode {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]RemoteNode, 0, len(h.nodes))
	for _, n := range h.nodes {
		if n.Online {
			cp := *n
			cp.Incompatible = !version.IsCompatible(cp.Version)
			cp.Capabilities = NodeCapabilities(cp.HasNVENC)
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ni := out[i].Hostname
		if ni == "" {
			ni = out[i].NodeID
		}
		nj := out[j].Hostname
		if nj == "" {
			nj = out[j].NodeID
		}
		li, lj := strings.ToLower(ni), strings.ToLower(nj)
		if li != lj {
			return li < lj
		}
		return out[i].NodeID < out[j].NodeID
	})
	return out
}

// GetNode returns a snapshot of a registered node by ID.
func (h *Hub) GetNode(nodeID string) (RemoteNode, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return RemoteNode{}, false
	}
	cp := *n
	cp.Incompatible = !version.IsCompatible(cp.Version)
	cp.Capabilities = NodeCapabilities(cp.HasNVENC)
	return cp, true
}

// RequestNodeUpdate marks an online remote node to download and apply filename on its next heartbeat.
func (h *Hub) RequestNodeUpdate(nodeID, filename string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}
	if !n.Online {
		return fmt.Errorf("node %q is offline", nodeID)
	}
	n.UpdatePending = true
	n.pendingUpdateFilename = filename
	return nil
}

// CheckHeartbeats marks nodes whose LastHeartbeat is older than timeout as offline and invokes onNodeTimeout.
// After startupGrace elapses, any persisted node that never reconnected since boot is also timed out.
func (h *Hub) CheckHeartbeats(now time.Time, timeout time.Duration) []string {
	h.mu.Lock()
	var timedOut []string
	checkStartupOrphans := !h.startupChecked && h.startupGrace > 0 && !h.bootTime.IsZero() && now.Sub(h.bootTime) >= h.startupGrace
	if checkStartupOrphans {
		h.startupChecked = true
	}
	for id, n := range h.nodes {
		if n.Online && now.Sub(n.LastHeartbeat) > timeout {
			n.Online = false
			timedOut = append(timedOut, id)
		} else if checkStartupOrphans && !n.Online {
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
	if req.NodeID == "" {
		return &RegisterResponse{Accepted: false, Reason: "node_id is required"}, nil
	}
	gpuDefault := 0
	if req.HasNVENC {
		gpuDefault = 1
	}
	h.mu.Lock()
	existing := h.nodes[req.NodeID]
	paused := true
	autoUpdate := true
	runOnStartup := false
	runAsService := false
	vsrEnabled := false
	runMode := "windowed"
	allowCPUForGPU := false
	allowGPUForCPU := false
	autoWorkers := true
	workers := NodeWorkers{GPU: gpuDefault, CPU: 1, IO: 1}
	maxWorkers := workers
	cacheDir := req.CacheDir
	hostname := req.Hostname
	if existing != nil {
		paused = existing.Paused
		autoUpdate = existing.AutoUpdate
		runOnStartup = existing.RunOnStartup
		runAsService = existing.RunAsService
		vsrEnabled = existing.VSREnabled
		if existing.RunMode == "tray" {
			runMode = "tray"
		}
		allowCPUForGPU = existing.AllowCPUForGPU
		allowGPUForCPU = existing.AllowGPUForCPU
		autoWorkers = existing.AutoWorkers
		workers = existing.Workers
		maxWorkers = existing.MaxWorkers
		if existing.Hostname != "" {
			hostname = existing.Hostname
		}
		if existing.CacheDir != "" {
			cacheDir = existing.CacheDir
		}
	}
	compatible := version.IsCompatible(req.Version)
	updatePending := false
	pendingFilename := ""
	if !compatible && autoUpdate {
		if fn, found := h.resolveNodeBinaryLocked(req.OS, req.Arch); found {
			updatePending = true
			pendingFilename = fn
		}
	}
	node := &RemoteNode{
		NodeID:                req.NodeID,
		Hostname:              hostname,
		Version:               req.Version,
		OS:                    req.OS,
		Arch:                  req.Arch,
		Incompatible:          !compatible,
		AutoUpdate:            autoUpdate,
		RunOnStartup:          runOnStartup,
		RunAsService:          runAsService,
		VSREnabled:            vsrEnabled,
		VSRStatus:             req.VSRStatus,
		VSRError:              req.VSRError,
		VSRStage:              req.VSRStage,
		VSRProgress:           req.VSRProgress,
		RunMode:               runMode,
		AllowCPUForGPU:        allowCPUForGPU,
		AllowGPUForCPU:        allowGPUForCPU,
		AutoWorkers:           autoWorkers,
		UpdatePending:         updatePending,
		pendingUpdateFilename: pendingFilename,
		CPUCores:              req.CPUCores,
		HasNVENC:              req.HasNVENC,
		NVENCCodecs:           req.NVENCCodecs,
		HasOpenCLTonemap:      req.HasOpenCLTonemap,
		Capabilities:          NodeCapabilities(req.HasNVENC),
		CacheDir:              cacheDir,
		CacheFreeBytes:        req.CacheFreeBytes,
		Online:                true,
		Paused:                paused,
		Workers:               workers,
		MaxWorkers:            maxWorkers,
		LastHeartbeat:         time.Now(),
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
			MaxGPUWorkers: node.MaxWorkers.GPU,
			MaxCPUWorkers: node.MaxWorkers.CPU,
			MaxIOWorkers:  node.MaxWorkers.IO,
			AutoUpdate:    node.AutoUpdate,
			RunOnStartup:   node.RunOnStartup,
			RunAsService:   node.RunAsService,
			VSREnabled:     node.VSREnabled,
			RunMode:        node.RunMode,
			AllowCPUForGPU: node.AllowCPUForGPU,
			AllowGPUForCPU: node.AllowGPUForCPU,
			AutoWorkers:    node.AutoWorkers,
			LastHeartbeat:  node.LastHeartbeat,
		})
	}
	wCopy := node.Workers
	if h.isSmartQueuingFn != nil && h.isSmartQueuingFn() {
		wCopy = node.MaxWorkers
	}
	startupCopy := node.RunOnStartup
	serviceCopy := node.RunAsService
	vsrCopy := node.VSREnabled
	log.Printf("Remote node registered: id=%q hostname=%q v%s os=%s/%s cpu=%d nvenc=%v compatible=%v",
		node.NodeID, node.Hostname, req.Version, req.OS, req.Arch, node.CPUCores, node.HasNVENC, compatible)
	return &RegisterResponse{
		Accepted:             true,
		ServerVersion:        version.Version,
		Compatible:           compatible,
		HeartbeatIntervalSec: 5,
		Workers:              &wCopy,
		RunOnStartup:         &startupCopy,
		RunAsService:         &serviceCopy,
		VSREnabled:           &vsrCopy,
		RunMode:              node.RunMode,
	}, nil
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
	if !n.HasNVENC {
		w.GPU = 0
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
	var updateFilename string
	var httpPort int
	var runOnStartup bool
	var runAsService bool
	var vsrEnabled bool
	var runMode string
	var onHeartbeat func(nodeID string, activeJobIDs []string)
	store := h.store
	if ok {
		n.Online = true
		n.LastHeartbeat = time.Now()
		if req.Version != "" {
			n.Version = req.Version
		}
		if req.OS != "" {
			n.OS = req.OS
		}
		if req.Arch != "" {
			n.Arch = req.Arch
		}
		n.Incompatible = !version.IsCompatible(n.Version)
		if !n.Incompatible && n.Version == version.Version {
			n.UpdatePending = false
			n.pendingUpdateFilename = ""
		}
		if n.Incompatible && n.AutoUpdate && !n.UpdatePending {
			if fn, found := h.resolveNodeBinaryLocked(n.OS, n.Arch); found {
				n.UpdatePending = true
				n.pendingUpdateFilename = fn
			}
		}
		n.CacheFreeBytes = req.CacheFreeBytes
		n.CPUPercent = req.CPUPercent
		n.GPUPercent = req.GPUPercent
		n.EncoderPercent = req.EncoderPercent
		n.DecoderPercent = req.DecoderPercent
		n.IOWaitPercent = req.IOWaitPercent
		if req.VSRStatus != "" {
			n.VSRStatus = req.VSRStatus
			n.VSRError = req.VSRError
			n.VSRStage = req.VSRStage
			n.VSRProgress = req.VSRProgress
		}
		cacheDir = n.CacheDir
		wCopy = n.Workers
		if h.isSmartQueuingLocked() {
			wCopy = n.MaxWorkers
		}
		runOnStartup = n.RunOnStartup
		runAsService = n.RunAsService
		vsrEnabled = n.VSREnabled
		runMode = n.RunMode
		if runMode != "tray" {
			runMode = "windowed"
		}
		if n.UpdatePending && n.pendingUpdateFilename != "" {
			updateFilename = n.pendingUpdateFilename
			httpPort = h.httpPort
		}
		onHeartbeat = h.onHeartbeat
	}
	h.mu.Unlock()
	if !ok {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	if onHeartbeat != nil {
		activeCopy := append([]string(nil), req.ActiveJobIDs...)
		go onHeartbeat(req.NodeID, activeCopy)
	}
	var cancelledIDs []string
	if len(req.ActiveJobIDs) > 0 {
		h.cancelMu.RLock()
		for _, id := range req.ActiveJobIDs {
			cancelled := h.cancelledJobs[id]
			if !cancelled && store != nil {
				now := time.Now()
				useCached := false
				if v, ok := h.jobStatusCache.Load(id); ok {
					if entry, ok2 := v.(struct {
						cancelled bool
						checkedAt time.Time
					}); ok2 && now.Sub(entry.checkedAt) < 5*time.Second {
						cancelled = entry.cancelled
						useCached = true
					}
				}
				if !useCached {
					if st, found, err := store.GetJobStatus(id); err == nil {
						cancelled = !found || st != db.JobStatusRunning
						h.jobStatusCache.Store(id, struct {
							cancelled bool
							checkedAt time.Time
						}{cancelled: cancelled, checkedAt: now})
					}
				}
			}
			if cancelled {
				cancelledIDs = append(cancelledIDs, id)
			}
		}
		h.cancelMu.RUnlock()
	}
	resp := &HeartbeatResponse{
		OK:              true,
		CacheDir:        cacheDir,
		Workers:         &wCopy,
		CancelledJobIDs: cancelledIDs,
		RunOnStartup:    &runOnStartup,
		RunAsService:    &runAsService,
		VSREnabled:      &vsrEnabled,
		RunMode:         runMode,
	}
	if updateFilename != "" {
		resp.UpdateAvailable = true
		resp.UpdateVersion = version.Version
		resp.UpdateFilename = updateFilename
		resp.UpdatePath = "/api/node-update/" + updateFilename
		resp.HTTPPort = httpPort
	}
	return resp, nil
}

func (h *Hub) ClaimJob(ctx context.Context, req *ClaimJobRequest) (*ClaimJobResponse, error) {
	h.mu.RLock()
	cb := h.onClaimJob
	n, registered := h.nodes[req.NodeID]
	paused := registered && n.Paused
	incompatible := registered && (!version.IsCompatible(n.Version) || n.UpdatePending)
	var wCopy NodeWorkers
	var allowCPUForGPU, allowGPUForCPU, autoWorkers, hasOpenCLTonemap bool
	var cpuPct, gpuPct, encPct, decPct, ioWaitPct float64
	if registered {
		wCopy = n.Workers
		if h.isSmartQueuingLocked() {
			wCopy = n.MaxWorkers
		}
		allowCPUForGPU = n.AllowCPUForGPU
		allowGPUForCPU = n.AllowGPUForCPU
		autoWorkers = n.AutoWorkers
		hasOpenCLTonemap = n.HasOpenCLTonemap
		cpuPct = n.CPUPercent
		gpuPct = n.GPUPercent
		encPct = n.EncoderPercent
		decPct = n.DecoderPercent
		ioWaitPct = n.IOWaitPercent
	}
	otherNVENCOnline := false
	for id, other := range h.nodes {
		if id != req.NodeID && other.Online && !other.Paused && other.HasNVENC && other.Workers.GPU > 0 {
			otherNVENCOnline = true
			break
		}
	}
	hasWorkers := registered && (wCopy.GPU > 0 || wCopy.CPU > 0 || wCopy.IO > 0)
	h.mu.RUnlock()
	if !registered {
		return nil, status.Errorf(codes.NotFound, "node %q not registered", req.NodeID)
	}
	if paused || incompatible || !hasWorkers || cb == nil {
		return &ClaimJobResponse{HasJob: false}, nil
	}
	reqCopy := *req
	reqCopy.MaxWorkers = &wCopy
	reqCopy.AllowCPUForGPU = allowCPUForGPU
	reqCopy.AllowGPUForCPU = allowGPUForCPU
	reqCopy.AutoWorkers = autoWorkers
	reqCopy.CPUPercent = cpuPct
	reqCopy.GPUPercent = gpuPct
	reqCopy.EncoderPercent = encPct
	reqCopy.DecoderPercent = decPct
	reqCopy.IOWaitPercent = ioWaitPct
	reqCopy.OtherNVENCOnline = otherNVENCOnline
	reqCopy.HasOpenCLTonemap = hasOpenCLTonemap || req.HasOpenCLTonemap
	resp, err := cb(ctx, &reqCopy)
	if err != nil || resp == nil || !resp.HasJob {
		return resp, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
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
	log.Printf("Remote node %q claimed job %s (worker=%s, file=%s)", req.NodeID, resp.JobID, resp.WorkerType, filepath.Base(resp.InputPath))
	return resp, nil
}

func (h *Hub) CompleteJob(ctx context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error) {
	log.Printf("Remote node %q completed job %s (exit=%d, err=%q)", req.NodeID, req.JobID, req.ExitCode, req.ErrorSummary)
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
			{
				StreamName:    "BrowseFS",
				ServerStreams: true,
				ClientStreams: true,
				Handler: func(srv any, stream grpc.ServerStream) error {
					return srv.(NodeServiceServer).BrowseFS(&browseStreamWrapper{stream})
				},
			},
		},
		Metadata: "squisharr_node.proto",
	}, srv)
}

// BrowseFS maintains a reverse-RPC stream from each remote node for interactive filesystem browsing.
func (h *Hub) BrowseFS(stream grpc.BidiStreamingServer[BrowseMessage, BrowseMessage]) error {
	hello, err := stream.Recv()
	if err != nil {
		return err
	}
	if hello.NodeID == "" {
		return status.Error(codes.InvalidArgument, "node_id required")
	}
	sess := &browseSession{
		stream:  stream,
		pending: make(map[string]chan BrowseMessage),
	}
	h.browseMu.Lock()
	if h.browseStreams == nil {
		h.browseStreams = make(map[string]*browseSession)
	}
	h.browseStreams[hello.NodeID] = sess
	h.browseMu.Unlock()

	defer func() {
		h.browseMu.Lock()
		if h.browseStreams[hello.NodeID] == sess {
			delete(h.browseStreams, hello.NodeID)
		}
		h.browseMu.Unlock()
		sess.pendMu.Lock()
		for id, ch := range sess.pending {
			close(ch)
			delete(sess.pending, id)
		}
		sess.pendMu.Unlock()
	}()

	for {
		msg, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if msg.RequestID == "" {
			continue
		}
		sess.pendMu.Lock()
		ch, ok := sess.pending[msg.RequestID]
		if ok {
			delete(sess.pending, msg.RequestID)
		}
		sess.pendMu.Unlock()
		if ok {
			ch <- *msg
		}
	}
}

func (h *Hub) sendBrowseStreamRequest(ctx context.Context, nodeID string, msg BrowseMessage) (BrowseMessage, error) {
	h.browseMu.Lock()
	sess := h.browseStreams[nodeID]
	h.browseMu.Unlock()
	if sess == nil {
		return BrowseMessage{}, fmt.Errorf("remote node %q does not have an active stream connection", nodeID)
	}

	b := make([]byte, 8)
	_, _ = rand.Read(b)
	reqID := hex.EncodeToString(b)
	msg.RequestID = reqID

	ch := make(chan BrowseMessage, 1)
	sess.pendMu.Lock()
	sess.pending[reqID] = ch
	sess.pendMu.Unlock()

	cleanup := func() {
		sess.pendMu.Lock()
		delete(sess.pending, reqID)
		sess.pendMu.Unlock()
	}

	sess.sendMu.Lock()
	sendErr := sess.stream.Send(&msg)
	sess.sendMu.Unlock()
	if sendErr != nil {
		cleanup()
		return BrowseMessage{}, sendErr
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-waitCtx.Done():
		cleanup()
		return BrowseMessage{}, waitCtx.Err()
	case resp, ok := <-ch:
		if !ok {
			return BrowseMessage{}, fmt.Errorf("remote node %q disconnected during request", nodeID)
		}
		if resp.Error != "" {
			return BrowseMessage{}, fmt.Errorf("%s", resp.Error)
		}
		return resp, nil
	}
}

// BrowseRemoteNode lists subdirectories at path on a connected remote node.
func (h *Hub) BrowseRemoteNode(ctx context.Context, nodeID, path string) (fsbrowse.BrowseResult, error) {
	resp, err := h.sendBrowseStreamRequest(ctx, nodeID, BrowseMessage{Path: path})
	if err != nil {
		return fsbrowse.BrowseResult{}, err
	}
	if resp.Result == nil {
		return fsbrowse.BrowseResult{}, fmt.Errorf("empty browse response from %q", nodeID)
	}
	return *resp.Result, nil
}

// FetchRemoteNodeLogs retrieves recent buffered log output from a connected remote node.
func (h *Hub) FetchRemoteNodeLogs(ctx context.Context, nodeID string) (string, error) {
	resp, err := h.sendBrowseStreamRequest(ctx, nodeID, BrowseMessage{Action: "logs"})
	if err != nil {
		return "", err
	}
	return resp.LogsText, nil
}

type browseStreamWrapper struct {
	grpc.ServerStream
}

func (w *browseStreamWrapper) Send(m *BrowseMessage) error {
	return w.ServerStream.SendMsg(m)
}

func (w *browseStreamWrapper) Recv() (*BrowseMessage, error) {
	m := new(BrowseMessage)
	if err := w.ServerStream.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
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
