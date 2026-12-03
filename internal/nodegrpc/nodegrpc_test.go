package nodegrpc

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestPairingHeartbeatTimeoutAndDirectMount(t *testing.T) {
	cacheDir := t.TempDir()
	var timedOutNodes []string
	hub := NewHub("", cacheDir, func(nodeID string) {
		timedOutNodes = append(timedOutNodes, nodeID)
	})

	tok, err := hub.GeneratePairingToken(time.Minute)
	if err != nil {
		t.Fatalf("GeneratePairingToken: %v", err)
	}

	// Bad token rejected.
	badResp, err := hub.RegisterNode(context.Background(), &RegisterRequest{NodeID: "node-1", Token: "wrong"})
	if err != nil || badResp.Accepted {
		t.Fatalf("expected invalid token rejection, got %+v err=%v", badResp, err)
	}

	// Valid one-time token accepted, then consumed.
	okResp, err := hub.RegisterNode(context.Background(), &RegisterRequest{NodeID: "node-1", Token: tok, CPUCores: 8, HasNVENC: true})
	if err != nil || !okResp.Accepted {
		t.Fatalf("expected valid token acceptance, got %+v err=%v", okResp, err)
	}
	reuseResp, _ := hub.RegisterNode(context.Background(), &RegisterRequest{NodeID: "node-2", Token: tok})
	if reuseResp.Accepted {
		t.Fatal("expected one-time token to be consumed")
	}

	// Simulate missed heartbeat past 60s timeout.
	timedOut := hub.CheckHeartbeats(time.Now().Add(90*time.Second), 60*time.Second)
	if len(timedOut) != 1 || timedOut[0] != "node-1" || len(timedOutNodes) != 1 {
		t.Fatalf("expected node-1 timeout recovery, got %v / %v", timedOut, timedOutNodes)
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

	hub := NewHub("static-secret", cacheDir, nil)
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
	if err := conn.Invoke(ctx, "/"+ServiceName+"/RegisterNode", &RegisterRequest{NodeID: "remote-1", Token: "static-secret"}, &regResp); err != nil {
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
