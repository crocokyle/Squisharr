package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/progress"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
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

	ffmpegPath := os.Getenv("FFMPEG_PATH")
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}

	hostname, _ := os.Hostname()
	nodeID := os.Getenv("NODE_ID")
	if nodeID == "" {
		nodeID = hostname
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nvCaps, nvErr := (compiler.NVENCProvider{}).Detect(ctx, ffmpegPath)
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

	register := func() (nodegrpc.RegisterResponse, error) {
		var resp nodegrpc.RegisterResponse
		rerr := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/RegisterNode", &nodegrpc.RegisterRequest{
			NodeID:      nodeID,
			Token:       token,
			Hostname:    hostname,
			CPUCores:    runtime.NumCPU(),
			HasNVENC:    hasNVENC,
			NVENCCodecs: nvCaps.Codecs,
			CacheDir:    cacheDir,
		}, &resp)
		return resp, rerr
	}

	regResp, err := register()
	if err != nil || !regResp.Accepted {
		log.Fatalf("node registration failed (err=%v, reason=%s)", err, regResp.Reason)
	}

	interval := time.Duration(regResp.HeartbeatIntervalSec) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	log.Printf("Squisharr node %q registered with %s (cpu=%d, nvenc=%v)", nodeID, serverAddr, runtime.NumCPU(), hasNVENC)

	var cpuSampler metrics.CPUSampler
	cpuSampler.Sample()

	var activeMu sync.Mutex
	activeJobIDs := map[string]string{}
	activeByType := map[string]int{}
	jobCancels := map[string]context.CancelFunc{}
	workers := nodegrpc.NodeWorkers{CPU: 1, IO: 1}
	if hasNVENC {
		workers.GPU = 1
	}
	if regResp.Workers != nil {
		workers = *regResp.Workers
	}

	hbTicker := time.NewTicker(interval)
	defer hbTicker.Stop()
	pollTicker := time.NewTicker(2 * time.Second)
	defer pollTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("Shutting down remote node...")
			return
		case <-hbTicker.C:
			activeMu.Lock()
			ids := make([]string, 0, len(activeJobIDs))
			for id := range activeJobIDs {
				ids = append(ids, id)
			}
			activeMu.Unlock()
			cpuPct, ioWaitPct := cpuSampler.SampleBreakdown()
			gpu := metrics.SampleGPU()
			var hbResp nodegrpc.HeartbeatResponse
			if err := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/Heartbeat", &nodegrpc.HeartbeatRequest{
				NodeID:         nodeID,
				ActiveJobIDs:   ids,
				CPUPercent:     cpuPct,
				GPUPercent:     gpu.GPU,
				EncoderPercent: gpu.Encoder,
				DecoderPercent: gpu.Decoder,
				IOWaitPercent:  ioWaitPct,
			}, &hbResp); err != nil {
				log.Printf("heartbeat warning: %v", err)
				if status.Code(err) == codes.NotFound {
					if rresp, rerr := register(); rerr == nil && rresp.Accepted {
						log.Printf("Re-registered node %q with %s", nodeID, serverAddr)
						if rresp.Workers != nil {
							activeMu.Lock()
							workers = *rresp.Workers
							activeMu.Unlock()
						}
					}
				}
			} else {
				if hbResp.CacheDir != "" && hbResp.CacheDir != cacheDir {
					if err := os.MkdirAll(hbResp.CacheDir, 0o755); err == nil {
						cacheDir = hbResp.CacheDir
						log.Printf("Updated node cache directory to %s", cacheDir)
					}
				}
				if hbResp.Workers != nil {
					activeMu.Lock()
					workers = *hbResp.Workers
					activeMu.Unlock()
				}
				if len(hbResp.CancelledJobIDs) > 0 {
					activeMu.Lock()
					for _, cid := range hbResp.CancelledJobIDs {
						if cancel, ok := jobCancels[cid]; ok && cancel != nil {
							log.Printf("Cancelling active job %s per server heartbeat", cid)
							cancel()
						}
					}
					activeMu.Unlock()
				}
			}
		case <-pollTicker.C:
			for {
				activeMu.Lock()
				wCopy := workers
				aGPU := activeByType["gpu"]
				aCPU := activeByType["cpu"]
				aIO := activeByType["io"]
				hasSlot := aGPU < wCopy.GPU || aCPU < wCopy.CPU || aIO < wCopy.IO
				activeMu.Unlock()
				if !hasSlot {
					break
				}
				var claimResp nodegrpc.ClaimJobResponse
				if err := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ClaimJob", &nodegrpc.ClaimJobRequest{
					NodeID:        nodeID,
					HasNVENC:      hasNVENC,
					ActiveWorkers: nodegrpc.NodeWorkers{GPU: aGPU, CPU: aCPU, IO: aIO},
				}, &claimResp); err != nil || !claimResp.HasJob {
					break
				}

				wt := claimResp.WorkerType
				if wt == "" {
					wt = "cpu"
				}
				jobCtx, jobCancel := context.WithCancel(ctx)
				activeMu.Lock()
				activeJobIDs[claimResp.JobID] = wt
				activeByType[wt]++
				jobCancels[claimResp.JobID] = jobCancel
				activeMu.Unlock()

				go func(job nodegrpc.ClaimJobResponse, workerType string, jCtx context.Context, jCancel context.CancelFunc) {
					var slotMu sync.Mutex
					heldType := workerType
					defer func() {
						jCancel()
						slotMu.Lock()
						ht := heldType
						slotMu.Unlock()
						activeMu.Lock()
						delete(activeJobIDs, job.JobID)
						delete(jobCancels, job.JobID)
						if ht != "" && activeByType[ht] > 0 {
							activeByType[ht]--
						}
						activeMu.Unlock()
					}()
					onTranscodeDone := func() {
						if workerType == "io" {
							return
						}
						// Release GPU/CPU slot immediately so another transcode can start,
						// then acquire an I/O slot for uploading the finished file to the server.
						activeMu.Lock()
						if activeByType[workerType] > 0 {
							activeByType[workerType]--
						}
						activeMu.Unlock()
						slotMu.Lock()
						heldType = ""
						slotMu.Unlock()

						var progResp nodegrpc.JobProgressResponse
						_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
							JobID:  job.JobID,
							NodeID: nodeID,
							Stage:  "Waiting for I/O",
						}, &progResp)

						for {
							activeMu.Lock()
							ioLimit := workers.IO
							if ioLimit < 1 {
								ioLimit = 1
							}
							if activeByType["io"] < ioLimit {
								activeByType["io"]++
								activeJobIDs[job.JobID] = "io"
								activeMu.Unlock()
								slotMu.Lock()
								heldType = "io"
								slotMu.Unlock()
								return
							}
							activeMu.Unlock()

							select {
							case <-ctx.Done():
								return
							case <-time.After(100 * time.Millisecond):
							}
						}
					}
					runRemoteJob(jCtx, ctx, jCancel, conn, serverAddr, nodeID, cacheDir, ffmpegPath, job, onTranscodeDone)
				}(claimResp, wt, jobCtx, jobCancel)
			}
		}
	}
}

func buildHTTPStreamURL(serverAddr, streamPath string, httpPort int) string {
	host, _, err := net.SplitHostPort(serverAddr)
	if err != nil || host == "" {
		host = strings.Split(serverAddr, ":")[0]
	}
	if host == "" {
		host = "localhost"
	}
	return fmt.Sprintf("http://%s:%d%s", host, httpPort, streamPath)
}

func runRemoteJob(jobCtx, rootCtx context.Context, jobCancel context.CancelFunc, conn *grpc.ClientConn, serverAddr, nodeID, cacheDir, ffmpegPath string, job nodegrpc.ClaimJobResponse, onTranscodeDone func()) {
	ctx := jobCtx
	log.Printf("Claimed job %s (%s): %s", job.JobID, job.WorkerType, job.InputPath)
	start := time.Now()
	var logBuf bytes.Buffer
	fmt.Fprintf(&logBuf, "[orchestration] remote_node=%s job_id=%s\n", nodeID, job.JobID)

	inputPath := job.InputPath
	stagedInput := ""
	var netRate float64
	if !nodegrpc.DirectMountAccessible(job.InputPath, job.InputSizeBytes) {
		if job.StreamPath != "" && job.HTTPPort > 0 {
			inputPath = buildHTTPStreamURL(serverAddr, job.StreamPath, job.HTTPPort)
			fmt.Fprintf(&logBuf, "[orchestration] streaming source via HTTP Range: %s\n", inputPath)
		} else {
			stagedInput = filepath.Join(cacheDir, fmt.Sprintf("%s.src%s", job.JobID, filepath.Ext(job.InputPath)))
			defer os.Remove(stagedInput)
			var progResp nodegrpc.JobProgressResponse
			_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
				JobID:   job.JobID,
				NodeID:  nodeID,
				Stage:   "Sending to node",
				LogText: logBuf.String(),
			}, &progResp)
			fmt.Fprintf(&logBuf, "[orchestration] streaming source via gRPC to %s\n", stagedInput)
			var dlErr error
			netRate, dlErr = receiveFileFromServer(ctx, conn, job.JobID, job.InputPath, stagedInput, job.InputSizeBytes, func(copied, total int64, rate float64) {
				if total <= 0 {
					return
				}
				pct := float64(copied) / float64(total) * 100
				var eta float64
				if rate > 0 {
					eta = float64(total-copied)/rate + (float64(total)*0.5)/rate + 2.0
				}
				var r nodegrpc.JobProgressResponse
				_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
					JobID:   job.JobID,
					NodeID:  nodeID,
					Percent: pct,
					ETASec:  eta,
					Stage:   "Sending to node",
					LogText: logBuf.String(),
				}, &r)
			})
			if dlErr != nil {
				reportCompletion(ctx, conn, nodeID, job.JobID, -1, fmt.Sprintf("gRPC download failed: %v", dlErr), logBuf.String(), time.Since(start))
				return
			}
			inputPath = stagedInput
		}
	} else {
		fmt.Fprintf(&logBuf, "[orchestration] direct-mount access verified for %s\n", job.InputPath)
	}

	outExt := job.OutputExt
	if outExt == "" {
		outExt = strings.TrimPrefix(filepath.Ext(job.InputPath), ".")
	}
	tempOut := filepath.Join(cacheDir, fmt.Sprintf("%s.out.%s", job.JobID, outExt))
	defer os.Remove(tempOut)

	args := make([]string, len(job.FFmpegArgs))
	for i, a := range job.FFmpegArgs {
		switch a {
		case "{{INPUT}}":
			args[i] = inputPath
		case "{{OUTPUT}}":
			args[i] = tempOut
		default:
			args[i] = a
		}
	}

	fmt.Fprintf(&logBuf, "[orchestration] command=%s %s\n", ffmpegPath, strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	var stdout, stderr syncBuffer
	tracker := progress.NewTracker()
	if netRate > 0 && job.InputSizeBytes > 0 {
		tracker.SetExtraETA(job.JobID, (float64(job.InputSizeBytes)*0.5)/netRate+2.0)
	} else {
		tracker.SetExtraETA(job.JobID, 2.0)
	}
	cmd.Stdout = &stdout
	cmd.Stderr = progress.NewStderrWriter(tracker, job.JobID, job.DurationSec, nil)
	stderrWriter := io.MultiWriter(&stderr, cmd.Stderr)
	cmd.Stderr = stderrWriter

	var procSampler metrics.ProcCPUSampler
	bnTracker := metrics.NewBottleneckTracker()
	var err error
	if startErr := cmd.Start(); startErr != nil {
		err = startErr
	} else if cmd.Process != nil {
		procSampler.Sample(cmd.Process.Pid)
	}
	progDone := make(chan struct{})
	go func() {
		t := time.NewTicker(1 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-progDone:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				info, _ := tracker.Get(job.JobID)
				bn := ""
				if cmd.Process != nil {
					procCPU, inIOWait := procSampler.Sample(cmd.Process.Pid)
					bn = bnTracker.Update("Transcoding", procCPU, inIOWait, metrics.SampleGPU())
				}
				var resp nodegrpc.JobProgressResponse
				if err := conn.Invoke(rootCtx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
					JobID:      job.JobID,
					NodeID:     nodeID,
					Percent:    info.Percent,
					FPS:        info.FPS,
					Speed:      info.Speed,
					OutTimeSec: info.OutTimeSec,
					ETASec:     info.ETASec,
					Stage:      "Transcoding",
					Bottleneck: bn,
					LogText:    logBuf.String() + "\n--- FFMPEG STDERR (LIVE) ---\n" + stderr.String(),
				}, &resp); err == nil && resp.Cancelled {
					log.Printf("Job %s cancelled by server; terminating ffmpeg", job.JobID)
					jobCancel()
				}
			}
		}
	}()

	if err == nil {
		err = cmd.Wait()
	}
	close(progDone)
	fmt.Fprintf(&logBuf, "--- FFMPEG STDOUT ---\n%s\n--- FFMPEG STDERR ---\n%s\n", stdout.String(), stderr.String())

	if jobCtx.Err() != nil && rootCtx.Err() == nil {
		log.Printf("Job %s cancelled by user", job.JobID)
		reportCompletion(rootCtx, conn, nodeID, job.JobID, -1, "cancelled by user", logBuf.String(), time.Since(start))
		return
	}
	if err != nil {
		exitCode := 1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		log.Printf("Job %s failed (exit=%d): %v", job.JobID, exitCode, err)
		reportCompletion(ctx, conn, nodeID, job.JobID, exitCode, fmt.Sprintf("ffmpeg failed: %v", err), logBuf.String(), time.Since(start))
		return
	}

	if onTranscodeDone != nil {
		onTranscodeDone()
	}

	var upProgResp nodegrpc.JobProgressResponse
	_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
		JobID:   job.JobID,
		NodeID:  nodeID,
		Percent: 100,
		Stage:   "Sending to server",
		LogText: logBuf.String(),
	}, &upProgResp)
	fmt.Fprintf(&logBuf, "[orchestration] streaming output via gRPC back to server\n")
	if err := sendFileToServer(ctx, conn, job.JobID, tempOut, func(sent, total int64, rate float64) {
		if total <= 0 {
			return
		}
		pct := float64(sent) / float64(total) * 100
		var eta float64 = 1.5
		if rate > 0 {
			eta += float64(total-sent) / rate
		}
		var r nodegrpc.JobProgressResponse
		_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
			JobID:   job.JobID,
			NodeID:  nodeID,
			Percent: pct,
			ETASec:  eta,
			Stage:   "Sending to server",
			LogText: logBuf.String(),
		}, &r)
	}); err != nil {
		log.Printf("Job %s upload failed: %v", job.JobID, err)
		reportCompletion(ctx, conn, nodeID, job.JobID, -1, fmt.Sprintf("gRPC upload failed: %v", err), logBuf.String(), time.Since(start))
		return
	}
	log.Printf("Completed job %s in %s", job.JobID, time.Since(start).Round(time.Millisecond))
	reportCompletion(ctx, conn, nodeID, job.JobID, 0, "", logBuf.String(), time.Since(start))
}

func reportCompletion(ctx context.Context, conn *grpc.ClientConn, nodeID, jobID string, exitCode int, errSummary, logText string, dur time.Duration) {
	var resp nodegrpc.CompleteJobResponse
	if err := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/CompleteJob", &nodegrpc.CompleteJobRequest{
		JobID:        jobID,
		NodeID:       nodeID,
		ExitCode:     exitCode,
		ErrorSummary: errSummary,
		LogText:      logText,
		DurationMS:   dur.Milliseconds(),
	}, &resp); err != nil {
		log.Printf("CompleteJob %s warning: %v", jobID, err)
	}
}

func receiveFileFromServer(ctx context.Context, conn *grpc.ClientConn, jobID, remotePath, localDst string, expectedTotal int64, onProgress func(copied, total int64, rate float64)) (float64, error) {
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{
		StreamName:    "StreamFile",
		ServerStreams: true,
		ClientStreams: true,
	}, "/"+nodegrpc.ServiceName+"/StreamFile")
	if err != nil {
		return 0, err
	}
	if err := stream.SendMsg(&nodegrpc.FileChunk{
		JobID:     jobID,
		Direction: "to_node",
		FilePath:  remotePath,
	}); err != nil {
		return 0, err
	}
	_ = stream.CloseSend()

	f, err := os.OpenFile(localDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	dlStart := time.Now()
	lastReport := dlStart
	var received int64
	for {
		chunk := new(nodegrpc.FileChunk)
		err := stream.RecvMsg(chunk)
		if err == io.EOF {
			elapsed := time.Since(dlStart).Seconds()
			if elapsed > 0 {
				return float64(received) / elapsed, nil
			}
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if len(chunk.Data) > 0 {
			if _, werr := f.Write(chunk.Data); werr != nil {
				return 0, werr
			}
			received += int64(len(chunk.Data))
			if onProgress != nil && time.Since(lastReport) >= 500*time.Millisecond {
				elapsed := time.Since(dlStart).Seconds()
				var rate float64
				if elapsed > 0 {
					rate = float64(received) / elapsed
				}
				onProgress(received, expectedTotal, rate)
				lastReport = time.Now()
			}
		}
		if chunk.EOF {
			elapsed := time.Since(dlStart).Seconds()
			if elapsed > 0 {
				return float64(received) / elapsed, nil
			}
			return 0, nil
		}
	}
}

func sendFileToServer(ctx context.Context, conn *grpc.ClientConn, jobID, localSrc string, onProgress func(sent, total int64, rate float64)) error {
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{
		StreamName:    "StreamFile",
		ServerStreams: true,
		ClientStreams: true,
	}, "/"+nodegrpc.ServiceName+"/StreamFile")
	if err != nil {
		return err
	}
	f, err := os.Open(localSrc)
	if err != nil {
		return err
	}
	defer f.Close()

	var totalSize int64
	if info, serr := f.Stat(); serr == nil {
		totalSize = info.Size()
	}

	ulStart := time.Now()
	lastReport := ulStart
	buf := make([]byte, 256*1024)
	var offset int64
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			if err := stream.SendMsg(&nodegrpc.FileChunk{
				JobID:     jobID,
				Direction: "to_server",
				Offset:    offset,
				Data:      buf[:n],
				EOF:       readErr == io.EOF,
			}); err != nil {
				return err
			}
			offset += int64(n)
			if onProgress != nil && (time.Since(lastReport) >= 500*time.Millisecond || offset >= totalSize) {
				elapsed := time.Since(ulStart).Seconds()
				var rate float64
				if elapsed > 0 {
					rate = float64(offset) / elapsed
				}
				onProgress(offset, totalSize, rate)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			if n == 0 {
				if err := stream.SendMsg(&nodegrpc.FileChunk{
					JobID:     jobID,
					Direction: "to_server",
					Offset:    offset,
					EOF:       true,
				}); err != nil {
					return err
				}
			}
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_ = stream.CloseSend()
	ack := new(nodegrpc.FileChunk)
	_ = stream.RecvMsg(ack)
	return nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
