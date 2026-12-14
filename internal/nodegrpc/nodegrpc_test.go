package nodegrpc

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/version"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestAutoRegistrationVersionCheckAndDirectMount(t *testing.T) {
	cacheDir := t.TempDir()
	var timedOutNodes []string
	hub := NewHub(cacheDir, func(nodeID string) {
		timedOutNodes = append(timedOutNodes, nodeID)
	})

	// Empty NodeID rejected.
	badResp, err := hub.RegisterNode(context.Background(), &RegisterRequest{NodeID: ""})
	if err != nil || badResp.Accepted {
		t.Fatalf("expected empty node_id rejection, got %+v err=%v", badResp, err)
	}

	// Automatic registration without token succeeds; incompatible version is flagged.
	oldResp, err := hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID:   "node-old",
		Version:  "0.0.1",
		OS:       "linux",
		Arch:     "amd64",
		CPUCores: 8,
		HasNVENC: true,
	})
	if err != nil || !oldResp.Accepted || oldResp.Compatible || oldResp.ServerVersion != version.Version {
		t.Fatalf("expected accepted=true compatible=false, got %+v err=%v", oldResp, err)
	}
	nodes := hub.ListNodes()
	if len(nodes) != 1 || !nodes[0].Incompatible {
		t.Fatalf("expected node-old marked incompatible, got %+v", nodes)
	}

	// Compatible version clears incompatibility.
	okResp, err := hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID:   "node-1",
		Version:  version.Version,
		OS:       "linux",
		Arch:     "amd64",
		CPUCores: 8,
		HasNVENC: true,
	})
	if err != nil || !okResp.Accepted || !okResp.Compatible {
		t.Fatalf("expected compatible registration, got %+v err=%v", okResp, err)
	}

	// Simulate missed heartbeat past 60s timeout.
	timedOut := hub.CheckHeartbeats(time.Now().Add(90*time.Second), 60*time.Second)
	if len(timedOut) != 2 || len(timedOutNodes) != 2 {
		t.Fatalf("expected both nodes timeout recovery, got %v / %v", timedOut, timedOutNodes)
	}

	// Direct-mount check.
	mediaFile := filepath.Join(t.TempDir(), "movie.mkv")
	_ = os.WriteFile(mediaFile, []byte("123456"), 0o644)
	if !DirectMountAccessible(mediaFile, 6) {
		t.Fatal("expected direct mount accessible with matching size")
	}
	if DirectMountAccessible(mediaFile, 999) {
		t.Fatal("expected direct mount false on size mismatch")
	}
}

func TestGRPCChunkedStreaming(t *testing.T) {
	cacheDir := t.TempDir()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "source.bin")
	payload := bytes.Repeat([]byte("SQUISHARR"), 40*1024) // ~360 KiB (> 1 chunk)
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	hub := NewHub(cacheDir, nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	RegisterGRPC(gs, hub)
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	conn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(JSONCodec{})),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Register via gRPC.
	var regResp RegisterResponse
	if err := conn.Invoke(ctx, "/"+ServiceName+"/RegisterNode", &RegisterRequest{NodeID: "remote-1", Version: version.Version}, &regResp); err != nil {
		t.Fatalf("RegisterNode RPC: %v", err)
	}
	if !regResp.Accepted {
		t.Fatalf("expected accepted=true, got %+v", regResp)
	}

	// Stream file from server to node.
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: "StreamFile", ServerStreams: true, ClientStreams: true}, "/"+ServiceName+"/StreamFile")
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	if err := stream.SendMsg(&FileChunk{JobID: "job-stream-1", Direction: "to_node", FilePath: srcFile}); err != nil {
		t.Fatalf("SendMsg: %v", err)
	}

	var received bytes.Buffer
	for {
		var chunk FileChunk
		if err := stream.RecvMsg(&chunk); err != nil {
			t.Fatalf("RecvMsg: %v", err)
		}
		received.Write(chunk.Data)
		if chunk.EOF {
			break
		}
	}
	_ = stream.CloseSend()

	if !bytes.Equal(received.Bytes(), payload) {
		t.Fatalf("streamed payload mismatch: got %d bytes, want %d bytes", received.Len(), len(payload))
	}
}

func TestNodeTimeoutDisappearsReappearsRenameAndDelete(t *testing.T) {
	hub := NewHub(t.TempDir(), nil)
	resp, err := hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID:   "node-alpha",
		Hostname: "AlphaOriginal",
		Version:  version.Version,
		CPUCores: 4,
	})
	if err != nil || !resp.Accepted {
		t.Fatalf("RegisterNode failed: %+v err=%v", resp, err)
	}
	if len(hub.ListNodes()) != 1 {
		t.Fatalf("expected 1 online node, got %d", len(hub.ListNodes()))
	}

	// Rename and set cache dir.
	if err := hub.RenameNode("node-alpha", "Anuhea GPU"); err != nil {
		t.Fatalf("RenameNode: %v", err)
	}
	if err := hub.SetNodeCacheDir("node-alpha", "/mnt/fastcache"); err != nil {
		t.Fatalf("SetNodeCacheDir: %v", err)
	}

	// Timeout after 20s -> disappears from ListNodes().
	timedOut := hub.CheckHeartbeats(time.Now().Add(25*time.Second), 20*time.Second)
	if len(timedOut) != 1 || timedOut[0] != "node-alpha" {
		t.Fatalf("expected node-alpha to time out, got %v", timedOut)
	}
	if got := hub.ListNodes(); len(got) != 0 {
		t.Fatalf("expected timed-out node to disappear from ListNodes, got %+v", got)
	}

	// Heartbeat brings it back online with custom name & cache dir intact.
	if _, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{NodeID: "node-alpha"}); err != nil {
		t.Fatalf("Heartbeat reconnect: %v", err)
	}
	got := hub.ListNodes()
	if len(got) != 1 || got[0].Hostname != "Anuhea GPU" || got[0].CacheDir != "/mnt/fastcache" {
		t.Fatalf("expected node to reappear with preserved name & cache, got %+v", got)
	}

	// Delete removes it completely.
	if err := hub.DeleteNode("node-alpha"); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	if len(hub.ListNodes()) != 0 {
		t.Fatalf("expected 0 nodes after delete")
	}
}

func TestStreamTokenLifecycle(t *testing.T) {
	hub := NewHub(t.TempDir(), nil)
	tok, err := hub.IssueStreamToken("job-1", "/media/test.mkv", time.Minute)
	if err != nil || tok == "" {
		t.Fatalf("IssueStreamToken: %v", err)
	}
	if gotPath, ok := hub.ValidateStreamToken("job-1", tok); !ok || gotPath != "/media/test.mkv" {
		t.Fatalf("ValidateStreamToken valid failed: ok=%v path=%q", ok, gotPath)
	}
	if _, ok := hub.ValidateStreamToken("job-1", "wrong"); ok {
		t.Fatal("expected wrong token to fail")
	}
	hub.RevokeStreamToken("job-1")
	if _, ok := hub.ValidateStreamToken("job-1", tok); ok {
		t.Fatal("expected revoked token to fail")
	}
}

func TestStreamTokenSurvivesHubRestart(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("test", "{}")
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{"/media/Movies"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	mf := &db.MediaFile{
		LibraryID: lib.ID,
		Path:      "/media/Movies/test.mkv",
		SizeBytes: 1024,
		Status:    db.FileStatusRunning,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}
	if err := store.CreateJob(&db.Job{
		ID:             "job-restart-1",
		FileID:         mf.ID,
		LibraryID:      lib.ID,
		WorkerType:     db.WorkerGPU,
		ProfileVersion: 1,
		Status:         db.JobStatusRunning,
		NodeID:         "node-1",
		QueuedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	hub1 := NewHub(t.TempDir(), nil)
	hub1.SetStore(store)
	tok, err := hub1.IssueStreamToken("job-restart-1", "/media/Movies/test.mkv", time.Hour)
	if err != nil || tok == "" {
		t.Fatalf("IssueStreamToken: %v", err)
	}

	// Simulate server restart: brand new Hub attached to the same DB.
	hub2 := NewHub(t.TempDir(), nil)
	hub2.SetStore(store)
	if gotPath, ok := hub2.ValidateStreamToken("job-restart-1", tok); !ok || gotPath != "/media/Movies/test.mkv" {
		t.Fatalf("expected token to survive Hub restart, got ok=%v path=%q", ok, gotPath)
	}

	// Once job is no longer running, token must fail validation.
	_ = store.MarkJobCancelled("job-restart-1")
	hub3 := NewHub(t.TempDir(), nil)
	hub3.SetStore(store)
	if _, ok := hub3.ValidateStreamToken("job-restart-1", tok); ok {
		t.Fatal("expected token to be rejected when job is no longer running")
	}
}

func TestRemoteJobCancellationPropagation(t *testing.T) {
	hub := NewHub(t.TempDir(), nil)
	hub.SetJobCallbacks(nil, func(_ context.Context, req *CompleteJobRequest) (*CompleteJobResponse, error) {
		return &CompleteJobResponse{OK: true}, nil
	})
	hub.SetProgressCallback(func(_ context.Context, req *JobProgressRequest) (*JobProgressResponse, error) {
		return &JobProgressResponse{OK: true}, nil
	})

	_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{NodeID: "node-1", Version: version.Version, CPUCores: 4})
	hub.RequestCancelJob("remote-job-1")

	hbResp, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{
		NodeID:       "node-1",
		ActiveJobIDs: []string{"remote-job-1", "other-job"},
	})
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if len(hbResp.CancelledJobIDs) != 1 || hbResp.CancelledJobIDs[0] != "remote-job-1" {
		t.Fatalf("expected CancelledJobIDs=[remote-job-1], got %v", hbResp.CancelledJobIDs)
	}

	progResp, err := hub.ReportJobProgress(context.Background(), &JobProgressRequest{
		JobID:  "remote-job-1",
		NodeID: "node-1",
		Stage:  "Transcoding",
	})
	if err != nil || !progResp.Cancelled {
		t.Fatalf("expected ReportJobProgress Cancelled=true, got %+v err=%v", progResp, err)
	}

	_, _ = hub.CompleteJob(context.Background(), &CompleteJobRequest{JobID: "remote-job-1", NodeID: "node-1"})
	if hub.IsJobCancelled("remote-job-1") {
		t.Fatal("expected cancelled state to clear on CompleteJob")
	}
}

func TestIncompatibleNodeBlocksClaimAndReceivesUpdate(t *testing.T) {
	hub := NewHub(t.TempDir(), nil)
	hub.SetHTTPPort(8484)
	claimed := false
	hub.SetJobCallbacks(func(_ context.Context, _ *ClaimJobRequest) (*ClaimJobResponse, error) {
		claimed = true
		return &ClaimJobResponse{HasJob: true, JobID: "j-1"}, nil
	}, nil)

	_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID:   "node-old",
		Version:  "0.1.0",
		OS:       "linux",
		Arch:     "amd64",
		CPUCores: 4,
	})
	_ = hub.SetNodePaused("node-old", false)

	// Incompatible node must not claim jobs.
	claimResp, err := hub.ClaimJob(context.Background(), &ClaimJobRequest{NodeID: "node-old"})
	if err != nil || claimResp.HasJob || claimed {
		t.Fatalf("expected incompatible node blocked from claiming jobs, got %+v claimed=%v err=%v", claimResp, claimed, err)
	}

	// Request update and verify HeartbeatResponse delivers update metadata.
	if err := hub.RequestNodeUpdate("node-old", "squisharr-node-linux-amd64"); err != nil {
		t.Fatalf("RequestNodeUpdate: %v", err)
	}
	hbResp, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{NodeID: "node-old", Version: "0.1.0"})
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if !hbResp.UpdateAvailable || hbResp.UpdatePath != "/api/node-update/squisharr-node-linux-amd64" || hbResp.HTTPPort != 8484 || hbResp.UpdateVersion != version.Version {
		t.Fatalf("expected update metadata in heartbeat response, got %+v", hbResp)
	}
}

func TestAutomaticNodeUpdateAndDisable(t *testing.T) {
	downloadsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(downloadsDir, "squisharr-node-linux-amd64"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	hub := NewHub(t.TempDir(), nil)
	hub.SetHTTPPort(8484)
	hub.SetDownloadsDir(downloadsDir)

	// Incompatible node with default auto_update=true automatically queues update.
	_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID: "node-auto", Version: "0.0.1", OS: "linux", Arch: "amd64", CPUCores: 4,
	})
	hbAuto, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{NodeID: "node-auto", Version: "0.0.1"})
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if !hbAuto.UpdateAvailable || hbAuto.UpdateFilename != "squisharr-node-linux-amd64" {
		t.Fatalf("expected automatic update queued for incompatible node, got %+v", hbAuto)
	}

	// Disable auto_update on a node: incompatible heartbeat should NOT auto-queue update.
	_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID: "node-manual", Version: version.Version, OS: "linux", Arch: "amd64", CPUCores: 4,
	})
	if err := hub.SetNodeAutoUpdate("node-manual", false); err != nil {
		t.Fatalf("SetNodeAutoUpdate: %v", err)
	}
	hbManual, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{NodeID: "node-manual", Version: "0.0.1"})
	if err != nil {
		t.Fatalf("Heartbeat manual: %v", err)
	}
	if hbManual.UpdateAvailable {
		t.Fatalf("expected no automatic update when auto_update=false, got %+v", hbManual)
	}
}

func TestListNodesDeterministicOrder(t *testing.T) {
	hub := NewHub(t.TempDir(), nil)
	for _, id := range []string{"z-node", "a-node", "m-node"} {
		_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{
			NodeID: id, Hostname: id, Version: version.Version, CPUCores: 4,
		})
	}
	for iter := 0; iter < 20; iter++ {
		nodes := hub.ListNodes()
		if len(nodes) != 3 || nodes[0].NodeID != "a-node" || nodes[1].NodeID != "m-node" || nodes[2].NodeID != "z-node" {
			t.Fatalf("expected deterministic order [a-node m-node z-node], got %+v", nodes)
		}
	}
}

func TestRemoteBrowseFSOverGRPC(t *testing.T) {
	targetDir := t.TempDir()
	_ = os.Mkdir(filepath.Join(targetDir, "Movies"), 0o755)
	_ = os.Mkdir(filepath.Join(targetDir, "TV"), 0o755)

	hub := NewHub(t.TempDir(), nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	RegisterGRPC(gs, hub)
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	conn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(JSONCodec{})),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: "BrowseFS", ServerStreams: true, ClientStreams: true}, "/"+ServiceName+"/BrowseFS")
	if err != nil {
		t.Fatalf("NewStream BrowseFS: %v", err)
	}
	if err := stream.SendMsg(&BrowseMessage{NodeID: "remote-1"}); err != nil {
		t.Fatalf("SendMsg hello: %v", err)
	}
	go func() {
		var req BrowseMessage
		if err := stream.RecvMsg(&req); err == nil {
			res, _ := fsbrowse.Browse(req.Path)
			_ = stream.SendMsg(&BrowseMessage{RequestID: req.RequestID, Result: &res})
		}
	}()

	// Wait briefly for server to register browse stream.
	var got fsbrowse.BrowseResult
	var bErr error
	for i := 0; i < 20; i++ {
		got, bErr = hub.BrowseRemoteNode(ctx, "remote-1", targetDir)
		if bErr == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if bErr != nil {
		t.Fatalf("BrowseRemoteNode: %v", bErr)
	}
	if len(got.Entries) != 2 || got.Entries[0].Name != "Movies" || got.Entries[1].Name != "TV" {
		t.Fatalf("expected [Movies, TV], got %+v", got.Entries)
	}
}

func TestHeartbeatCancelsOrphanedJobInDB(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("Lib", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/a.mkv", SizeBytes: 100, MtimeNS: 1, Status: db.FileStatusFailed}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "job-orphan", FileID: mf.ID, LibraryID: lib.ID, NodeID: "cachyos",
		WorkerType: db.WorkerCPU, ProfileVersion: 1, Status: db.JobStatusFailed, QueuedAt: time.Now().UTC(),
	})

	hub := NewHub(t.TempDir(), nil)
	hub.SetStore(store)
	_, _ = hub.RegisterNode(context.Background(), &RegisterRequest{
		NodeID: "cachyos", Version: version.Version, CPUCores: 8,
	})

	hbResp, err := hub.Heartbeat(context.Background(), &HeartbeatRequest{
		NodeID:       "cachyos",
		Version:      version.Version,
		ActiveJobIDs: []string{"job-orphan"},
	})
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if len(hbResp.CancelledJobIDs) != 1 || hbResp.CancelledJobIDs[0] != "job-orphan" {
		t.Fatalf("expected job-orphan in CancelledJobIDs, got %+v", hbResp.CancelledJobIDs)
	}
}
