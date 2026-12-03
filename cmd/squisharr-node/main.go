package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	serverAddr := os.Getenv("SERVER_URL")
	if serverAddr == "" {
		serverAddr = "localhost:9494"
	}
	token := os.Getenv("NODE_TOKEN")
	cacheDir := os.Getenv("SQUISHARR_CACHE_DIR")
	if cacheDir == "" {
		cacheDir = "./node-cache"
	}
	_ = os.MkdirAll(cacheDir, 0o755)

	hostname, _ := os.Hostname()
	nodeID := os.Getenv("NODE_ID")
	if nodeID == "" {
		nodeID = hostname
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nvCaps, nvErr := (compiler.NVENCProvider{}).Detect(ctx, "ffmpeg")
	hasNVENC := nvErr == nil && nvCaps.Available

	conn, err := grpc.NewClient(
		serverAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(nodegrpc.JSONCodec{})),
	)
	if err != nil {
		log.Fatalf("connect to server %s: %v", serverAddr, err)
	}
	defer conn.Close()

	var regResp nodegrpc.RegisterResponse
	err = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/RegisterNode", &nodegrpc.RegisterRequest{
		NodeID:      nodeID,
		Token:       token,
		Hostname:    hostname,
		CPUCores:    runtime.NumCPU(),
		HasNVENC:    hasNVENC,
		NVENCCodecs: nvCaps.Codecs,
	}, &regResp)
	if err != nil || !regResp.Accepted {
		log.Fatalf("node registration failed (err=%v, reason=%s)", err, regResp.Reason)
	}

	interval := time.Duration(regResp.HeartbeatIntervalSec) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	log.Printf("Squisharr node %q registered with %s (cpu=%d, nvenc=%v)", nodeID, serverAddr, runtime.NumCPU(), hasNVENC)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("Shutting down remote node...")
			return
		case <-ticker.C:
			var hbResp nodegrpc.HeartbeatResponse
			if err := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/Heartbeat", &nodegrpc.HeartbeatRequest{
				NodeID: nodeID,
			}, &hbResp); err != nil {
				log.Printf("heartbeat warning: %v", err)
			}
		}
	}
}
