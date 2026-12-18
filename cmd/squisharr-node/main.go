package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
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
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/metrics"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/preview"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/version"
	"github.com/crocokyle/Squisharr/internal/vsr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func main() {
	fs := flag.NewFlagSet("squisharr-node", flag.ContinueOnError)
	var (
		flagConfigDir        = fs.String("config-dir", "", "override config directory")
		flagInstallService   = fs.Bool("install-service", false, "install and start as a system service (SYSTEM on Windows, systemd on Linux)")
		flagUninstallService = fs.Bool("uninstall-service", false, "stop and remove the system service")
		flagUninstall        = fs.Bool("uninstall", false, "completely uninstall Squisharr Remote Node")
		flagServer           = fs.String("server", "", "central server gRPC address")
		flagNodeID           = fs.String("node-id", "", "node identifier")
		flagCacheDir         = fs.String("cache-dir", "", "node cache directory")
	)
	_ = fs.Parse(os.Args[1:])
	configDirOverride = strings.TrimSpace(*flagConfigDir)

	nodeLogBuf := logs.NewRingBuffer(2 << 20)
	log.SetOutput(io.MultiWriter(os.Stderr, nodeLogBuf))

	if exePath, err := os.Executable(); err == nil {
		_ = os.Remove(exePath + ".old")
	}

	if *flagUninstall {
		if err := uninstallNodeApp(); err != nil {
			log.Fatalf("uninstall failed: %v", err)
		}
		return
	}

	hostname, _ := os.Hostname()
	installDir := nodeInstallDir()
	if !*flagInstallService && !*flagUninstallService {
		if !isRunningAsService() && isServiceRunning() {
			log.Printf("Squisharr system service is already running; exiting duplicate user-session instance.")
			return
		}
		ensureLightweightInstall()
	}
	envServer := strings.TrimSpace(*flagServer)
	if envServer == "" {
		envServer = os.Getenv("SERVER_URL")
	}
	envNodeID := strings.TrimSpace(*flagNodeID)
	if envNodeID == "" {
		envNodeID = os.Getenv("NODE_ID")
	}
	envCacheDir := strings.TrimSpace(*flagCacheDir)
	if envCacheDir == "" {
		envCacheDir = os.Getenv("SQUISHARR_CACHE_DIR")
	}
	serverAddr, nodeID, cacheDir := resolveNodeRuntimeConfig(
		installDir,
		envServer,
		envNodeID,
		envCacheDir,
		hostname,
	)

	if *flagInstallService {
		if err := installSystemService(serverAddr, nodeID, cacheDir); err != nil {
			log.Fatalf("install system service failed: %v", err)
		}
		return
	}
	if *flagUninstallService {
		if err := uninstallSystemService(); err != nil {
			log.Fatalf("uninstall system service failed: %v", err)
		}
		return
	}

	_ = os.MkdirAll(cacheDir, 0o755)
	purgeNodeCacheDir(cacheDir)

	runNode := func(ctx context.Context) {
		runNodeLoop(ctx, nodeLogBuf, hostname, serverAddr, nodeID, cacheDir)
	}
	if handled, err := runAsServiceIfApplicable(runNode); handled {
		if err != nil {
			log.Fatalf("service run failed: %v", err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runNode(ctx)
}

func runNodeLoop(ctx context.Context, nodeLogBuf *logs.RingBuffer, hostname, serverAddr, nodeID, cacheDir string) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	ffmpegPath, ffErr := ensureFFmpeg(ctx)
	if ffErr != nil {
		log.Printf("ffmpeg setup warning: %v", ffErr)
	}

	nvCaps, nvErr := (compiler.NVENCProvider{}).Detect(ctx, ffmpegPath)
	hasNVENC := nvErr == nil && nvCaps.Available
	if !hasNVENC {
		log.Printf("NVENC unavailable (ffmpeg=%q): %v", ffmpegPath, nvErr)
	}
	hasOpenCL, openclReason := compiler.ProbeOpenCLTonemapWithReason(ctx, ffmpegPath)
	log.Printf("OpenCL HDR tonemap available=%v reason=%q (ffmpeg=%q)", hasOpenCL, openclReason, ffmpegPath)

	conn, err := grpc.NewClient(
		serverAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.ForceCodec(nodegrpc.JSONCodec{}),
			grpc.MaxCallRecvMsgSize(64*1024*1024),
			grpc.MaxCallSendMsgSize(64*1024*1024),
		),
	)
	if err != nil {
		log.Fatalf("connect to server %s: %v", serverAddr, err)
	}
	defer conn.Close()

	vsrMgr := vsr.NewManager(nodeInstallDir())

	register := func() (nodegrpc.RegisterResponse, error) {
		vsrStatus, vsrErr := vsrMgr.GetState()
		vsrStage, vsrProg := vsrMgr.GetProgress()
		var resp nodegrpc.RegisterResponse
		rerr := conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/RegisterNode", &nodegrpc.RegisterRequest{
			NodeID:           nodeID,
			Hostname:         hostname,
			Version:          version.Version,
			OS:               runtime.GOOS,
			Arch:             runtime.GOARCH,
			CPUCores:         runtime.NumCPU(),
			HasNVENC:         hasNVENC,
			NVENCCodecs:      nvCaps.Codecs,
			HasOpenCLTonemap: hasOpenCL,
			CacheDir:         cacheDir,
			VSRStatus:        vsrStatus,
			VSRError:         vsrErr,
			VSRStage:         vsrStage,
			VSRProgress:      vsrProg,
		}, &resp)
		return resp, rerr
	}

	regResp, err := register()
	if err != nil || !regResp.Accepted {
		log.Fatalf("node registration failed (err=%v, reason=%s)", err, regResp.Reason)
	}
	if !regResp.Compatible {
		log.Printf("WARNING: node version %s is incompatible with server version %s; waiting for update from server", version.Version, regResp.ServerVersion)
	}

	interval := time.Duration(regResp.HeartbeatIntervalSec) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	log.Printf("Squisharr node %q v%s registered with %s (cpu=%d, nvenc=%v, compatible=%v)", nodeID, version.Version, serverAddr, runtime.NumCPU(), hasNVENC, regResp.Compatible)

	var cpuSampler metrics.CPUSampler
	cpuSampler.Sample()

	var activeMu sync.Mutex
	activeJobIDs := map[string]string{}
	activeByType := map[string]int{}
	jobCancels := map[string]context.CancelFunc{}
	updating := false
	var appliedStartup *bool
	var appliedService *bool
	var appliedVSR *bool
	appliedRunMode := ""
	applyLaunch := func(startup, asService, vsrEnabled *bool, runMode string) {
		effectiveStartup := startup
		if asService != nil && *asService {
			disabled := false
			effectiveStartup = &disabled
		}
		if effectiveStartup != nil && (appliedStartup == nil || *appliedStartup != *effectiveStartup) {
			v := *effectiveStartup
			appliedStartup = &v
			if err := setStartupEnabled(v); err != nil {
				log.Printf("startup setting warning: %v", err)
			} else {
				log.Printf("Node run-on-startup set to %v", v)
			}
		}
		if asService != nil && (appliedService == nil || *appliedService != *asService) {
			v := *asService
			appliedService = &v
			if err := setServiceEnabled(v, serverAddr, nodeID, cacheDir); err != nil {
				log.Printf("system service setting warning: %v", err)
			} else {
				log.Printf("Node system service set to %v", v)
			}
		}
		if vsrEnabled != nil && (appliedVSR == nil || *appliedVSR != *vsrEnabled) {
			v := *vsrEnabled
			appliedVSR = &v
			vsrMgr.SyncDesired(ctx, v, hasNVENC)
		}
		if runMode != "" && runMode != appliedRunMode {
			appliedRunMode = runMode
			if !isRunningAsService() {
				applyRunMode(runMode, nodeID, stop)
			}
			log.Printf("Node run mode set to %s", runMode)
		}
	}
	applyLaunch(regResp.RunOnStartup, regResp.RunAsService, regResp.VSREnabled, regResp.RunMode)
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

	// 1 dedicated reserved delivery I/O worker per node (uncounted in configured workers.IO)
	// so finished GPU/CPU transcodes never starve behind queued I/O jobs.
	deliverySem := make(chan struct{}, 1)
	pendingDeliveries := 0

	go runBrowseStreamLoop(ctx, conn, nodeID, nodeLogBuf)

	// Dedicated heartbeat goroutine so ClaimJob loops or slow polls never delay heartbeats.
	go func() {
		for {
			select {
			case <-ctx.Done():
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
				vsrStatus, vsrErr := vsrMgr.GetState()
				vsrStage, vsrProg := vsrMgr.GetProgress()
				var hbResp nodegrpc.HeartbeatResponse
				hbCtx, hbCancel := context.WithTimeout(ctx, 10*time.Second)
				hbErr := conn.Invoke(hbCtx, "/"+nodegrpc.ServiceName+"/Heartbeat", &nodegrpc.HeartbeatRequest{
					NodeID:         nodeID,
					Version:        version.Version,
					OS:             runtime.GOOS,
					Arch:           runtime.GOARCH,
					ActiveJobIDs:   ids,
					CPUPercent:     cpuPct,
					GPUPercent:     gpu.GPU,
					EncoderPercent: gpu.Encoder,
					DecoderPercent: gpu.Decoder,
					IOWaitPercent:  ioWaitPct,
					VSRStatus:      vsrStatus,
					VSRError:       vsrErr,
					VSRStage:       vsrStage,
					VSRProgress:    vsrProg,
				}, &hbResp)
				hbCancel()
				if err := hbErr; err != nil {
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
					continue
				}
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
				applyLaunch(hbResp.RunOnStartup, hbResp.RunAsService, hbResp.VSREnabled, hbResp.RunMode)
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
				if hbResp.UpdateAvailable && hbResp.UpdatePath != "" && hbResp.HTTPPort > 0 && hbResp.UpdateVersion != version.Version {
					activeMu.Lock()
					updating = true
					activeCount := len(activeJobIDs)
					activeMu.Unlock()
					if activeCount == 0 {
						updateURL := buildHTTPStreamURL(serverAddr, hbResp.UpdatePath, hbResp.HTTPPort)
						log.Printf("Applying node update to v%s from %s", hbResp.UpdateVersion, updateURL)
						if err := applySelfUpdateAndRestart(ctx, updateURL); err != nil {
							log.Printf("node self-update failed: %v", err)
							activeMu.Lock()
							updating = false
							activeMu.Unlock()
						}
					} else {
						log.Printf("Node update to v%s queued; waiting for %d active job(s) to finish", hbResp.UpdateVersion, activeCount)
					}
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			log.Println("Shutting down remote node...")
			return
		case <-pollTicker.C:
			for {
				activeMu.Lock()
				wCopy := workers
				aGPU := activeByType["gpu"]
				aCPU := activeByType["cpu"]
				aIO := activeByType["io"]
				pendingDel := pendingDeliveries
				isUpdating := updating
				hasSlot := !isUpdating && (aIO < wCopy.IO || (pendingDel < 1 && (aGPU < wCopy.GPU || aCPU < wCopy.CPU)))
				activeMu.Unlock()
				if !hasSlot {
					break
				}
				var claimResp nodegrpc.ClaimJobResponse
				claimCtx, claimCancel := context.WithTimeout(ctx, 15*time.Second)
				claimErr := conn.Invoke(claimCtx, "/"+nodegrpc.ServiceName+"/ClaimJob", &nodegrpc.ClaimJobRequest{
					NodeID:            nodeID,
					HasNVENC:          hasNVENC,
					HasOpenCLTonemap:  hasOpenCL,
					VSRInstalled:      vsrMgr.IsInstalled(),
					ActiveWorkers:     nodegrpc.NodeWorkers{GPU: aGPU, CPU: aCPU, IO: aIO},
					PendingDeliveries: pendingDel,
				}, &claimResp)
				claimCancel()
				if claimErr != nil || !claimResp.HasJob {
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
					heldDelivery := false
					inDeliveryQueue := false
					defer func() {
						jCancel()
						slotMu.Lock()
						ht := heldType
						hd := heldDelivery
						idq := inDeliveryQueue
						slotMu.Unlock()
						if hd {
							select {
							case <-deliverySem:
							default:
							}
						}
						activeMu.Lock()
						delete(activeJobIDs, job.JobID)
						delete(jobCancels, job.JobID)
						if ht != "" && activeByType[ht] > 0 {
							activeByType[ht]--
						}
						if idq && pendingDeliveries > 0 {
							pendingDeliveries--
						}
						activeMu.Unlock()
					}()
					onTranscodeDone := func() {
						if workerType == "io" {
							return
						}
						// Release GPU/CPU slot immediately so another transcode can start,
						// then acquire this node's reserved delivery I/O worker to upload the output.
						activeMu.Lock()
						if activeByType[workerType] > 0 {
							activeByType[workerType]--
						}
						pendingDeliveries++
						activeMu.Unlock()
						slotMu.Lock()
						heldType = ""
						inDeliveryQueue = true
						slotMu.Unlock()

						var progResp nodegrpc.JobProgressResponse
						_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
							JobID:  job.JobID,
							NodeID: nodeID,
							Stage:  "Waiting for I/O",
						}, &progResp)

						select {
						case deliverySem <- struct{}{}:
							slotMu.Lock()
							heldDelivery = true
							inDeliveryQueue = false
							slotMu.Unlock()
							activeMu.Lock()
							if pendingDeliveries > 0 {
								pendingDeliveries--
							}
							activeJobIDs[job.JobID] = "delivery"
							activeMu.Unlock()
						case <-jCtx.Done():
							return
						case <-ctx.Done():
							return
						}
					}
					runRemoteJob(jCtx, ctx, jCancel, conn, serverAddr, nodeID, cacheDir, ffmpegPath, vsrMgr, job, onTranscodeDone)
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

func runBrowseStreamLoop(ctx context.Context, conn *grpc.ClientConn, nodeID string, nodeLogBuf *logs.RingBuffer) {
	for {
		if ctx.Err() != nil {
			return
		}
		stream, err := conn.NewStream(ctx, &grpc.StreamDesc{
			StreamName:    "BrowseFS",
			ServerStreams: true,
			ClientStreams: true,
		}, "/"+nodegrpc.ServiceName+"/BrowseFS")
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}
		if err := stream.SendMsg(&nodegrpc.BrowseMessage{NodeID: nodeID}); err != nil {
			_ = stream.CloseSend()
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}
		for {
			var msg nodegrpc.BrowseMessage
			if err := stream.RecvMsg(&msg); err != nil {
				break
			}
			reply := &nodegrpc.BrowseMessage{RequestID: msg.RequestID}
			if msg.Action == "logs" {
				if nodeLogBuf != nil {
					reply.LogsText = nodeLogBuf.String()
				}
			} else {
				res, bErr := fsbrowse.Browse(msg.Path)
				if bErr != nil {
					reply.Error = bErr.Error()
				} else {
					reply.Result = &res
				}
			}
			if err := stream.SendMsg(reply); err != nil {
				break
			}
		}
		_ = stream.CloseSend()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func applySelfUpdateAndRestart(ctx context.Context, updateURL string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, updateURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}

	tmpPath := exePath + ".new"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if n == 0 {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("downloaded binary is empty")
	}

	if runtime.GOOS == "windows" {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("stage old binary: %w", err)
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Rename(oldPath, exePath)
			return fmt.Errorf("install new binary: %w", err)
		}
	} else {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("replace binary: %w", err)
		}
	}

	if isRunningAsService() {
		log.Printf("Updated binary installed; exiting so service manager restarts squisharr-node")
		if runtime.GOOS == "windows" {
			// Non-zero exit triggers SCM failure recovery restart action.
			os.Exit(1)
		}
		os.Exit(0)
	}

	cmd := exec.Command(exePath, os.Args[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("restart updated binary: %w", err)
	}
	log.Printf("Updated binary installed; restarting squisharr-node (pid=%d)", cmd.Process.Pid)
	os.Exit(0)
	return nil
}

func runRemoteJob(jobCtx, rootCtx context.Context, jobCancel context.CancelFunc, conn *grpc.ClientConn, serverAddr, nodeID, cacheDir, ffmpegPath string, vsrMgr *vsr.Manager, job nodegrpc.ClaimJobResponse, onTranscodeDone func()) {
	ctx := jobCtx
	log.Printf("Claimed job %s (%s): %s", job.JobID, job.WorkerType, job.InputPath)
	start := time.Now()
	var logBuf bytes.Buffer
	fmt.Fprintf(&logBuf, "[orchestration] remote_node=%s job_id=%s\n", nodeID, job.JobID)

	inputPath := job.InputPath
	stagedInput := ""
	var netRate float64
	if !nodegrpc.DirectMountAccessible(job.InputPath, job.InputSizeBytes) {
		if job.JobKind != "subtitle_removal" && job.StreamPath != "" && job.HTTPPort > 0 {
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
				reportCompletion(ctx, conn, nodeID, job.JobID, -1, fmt.Sprintf("gRPC download failed: %v", dlErr), logBuf.String(), time.Since(start), nil)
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

	if job.JobKind == "subtitle_removal" {
		if vsrMgr == nil || !vsrMgr.IsInstalled() {
			reportCompletion(ctx, conn, nodeID, job.JobID, -1, "VSR runtime not installed on node", logBuf.String(), time.Since(start), nil)
			return
		}
		var logMu sync.Mutex
		stageStart := time.Now()
		lastStage := "Detecting subtitles (PaddleOCR)"
		var lastPct, lastETA float64
		var lastReport time.Time
		sendVSRProgress := func(force bool) {
			logMu.Lock()
			if !force && time.Since(lastReport) < time.Second {
				logMu.Unlock()
				return
			}
			lastReport = time.Now()
			st, pct, eta := lastStage, lastPct, lastETA
			rawLog := logBuf.String()
			logMu.Unlock()

			collapsed := logs.CollapseProgress(rawLog, 20)
			const maxLiveLogBytes = 64 * 1024
			if len(collapsed) > maxLiveLogBytes {
				collapsed = "... (truncated live log; full log sent on completion)\n" + collapsed[len(collapsed)-maxLiveLogBytes:]
			}
			pCtx, pCancel := context.WithTimeout(rootCtx, 5*time.Second)
			var r nodegrpc.JobProgressResponse
			_ = conn.Invoke(pCtx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
				JobID:   job.JobID,
				NodeID:  nodeID,
				Percent: pct,
				ETASec:  eta,
				Stage:   st,
				LogText: collapsed,
			}, &r)
			pCancel()
		}
		hitTS, vsrErr := vsrMgr.RunJob(ctx, ffmpegPath, inputPath, tempOut, job.SubtitleRegion,
			func(line string) {
				logMu.Lock()
				fmt.Fprintln(&logBuf, line)
				logMu.Unlock()
				sendVSRProgress(false)
			},
			func(stage string, pct float64) {
				logMu.Lock()
				stageChanged := stage != lastStage
				if stageChanged {
					lastStage = stage
					stageStart = time.Now()
				}
				var eta float64
				if pct > 0.5 && pct < 100 {
					elapsed := time.Since(stageStart).Seconds()
					eta = elapsed * (100.0 - pct) / pct
				}
				lastPct = pct
				lastETA = eta
				logMu.Unlock()
				sendVSRProgress(stageChanged)
			},
		)
		if jobCtx.Err() != nil && rootCtx.Err() == nil {
			reportCompletion(rootCtx, conn, nodeID, job.JobID, -1, "cancelled by user", logBuf.String(), time.Since(start), nil)
			return
		}
		if vsrErr != nil {
			reportCompletion(ctx, conn, nodeID, job.JobID, 1, fmt.Sprintf("VSR failed: %v", vsrErr), logBuf.String(), time.Since(start), nil)
			return
		}
		onTranscodeDone()
		var prevCap *previewCapture
		if _, err := os.Stat(tempOut); err == nil {
			bp := filepath.Join(cacheDir, job.JobID+".before.jpg")
			ap := filepath.Join(cacheDir, job.JobID+".after.jpg")
			var ts float64
			var prevErr error
			if hitTS > 0 {
				ts, prevErr = preview.CaptureComparisonPairAt(ctx, ffmpegPath, inputPath, tempOut, hitTS, bp, ap)
			} else {
				ts, prevErr = preview.CaptureComparisonPair(ctx, ffmpegPath, deriveFFprobePath(ffmpegPath), inputPath, tempOut, job.DurationSec, bp, ap)
			}
			if prevErr != nil {
				log.Printf("Job %s VSR preview capture warning: %v", job.JobID, prevErr)
			} else if bData, err1 := os.ReadFile(bp); err1 == nil {
				if aData, err2 := os.ReadFile(ap); err2 == nil {
					prevCap = &previewCapture{before: bData, after: aData, ts: ts}
				}
			}
			_ = os.Remove(bp)
			_ = os.Remove(ap)
		}
		var prodErr error
		if _, err := os.Stat(tempOut); err == nil {
			if outInfo, serr := os.Stat(tempOut); serr == nil && outInfo.Size() > 0 {
				var r nodegrpc.JobProgressResponse
				_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
					JobID:   job.JobID,
					NodeID:  nodeID,
					Stage:   "Sending to server",
					LogText: logBuf.String(),
				}, &r)
				if err := retryWhileServerDown(ctx, "upload "+job.JobID, func() error {
					return sendFileToServer(ctx, conn, job.JobID, tempOut, func(copied, total int64, rate float64) {
						if total <= 0 {
							return
						}
						pct := float64(copied) / float64(total) * 100
						var eta float64
						if rate > 0 {
							eta = float64(total-copied) / rate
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
					})
				}); err != nil {
					prodErr = err
				}
			}
		}
		if prodErr != nil {
			reportCompletion(ctx, conn, nodeID, job.JobID, 1, fmt.Sprintf("upload failed: %v", prodErr), logBuf.String(), time.Since(start), nil)
			return
		}
		reportCompletion(ctx, conn, nodeID, job.JobID, 0, "", logBuf.String(), time.Since(start), prevCap)
		return
	}

	isHTTPInput := strings.HasPrefix(inputPath, "http://") || strings.HasPrefix(inputPath, "https://")
	args := make([]string, 0, len(job.FFmpegArgs)+6)
	for i, a := range job.FFmpegArgs {
		if a == "-i" && isHTTPInput && i+1 < len(job.FFmpegArgs) && job.FFmpegArgs[i+1] == "{{INPUT}}" {
			args = append(args, "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_on_network_error", "1")
		}
		switch a {
		case "{{INPUT}}":
			args = append(args, inputPath)
		case "{{OUTPUT}}":
			args = append(args, tempOut)
		default:
			args = append(args, a)
		}
	}

	fmt.Fprintf(&logBuf, "[orchestration] command=%s %s\n", ffmpegPath, strings.Join(args, " "))
	var stdout, stderr syncBuffer
	var procSampler metrics.ProcCPUSampler
	bnTracker := metrics.NewBottleneckTracker()

	runAttempt := func(ffmpegArgs []string) (*exec.Cmd, error) {
		stdout.mu.Lock()
		stdout.buf.Reset()
		stdout.mu.Unlock()
		stderr.mu.Lock()
		stderr.buf.Reset()
		stderr.mu.Unlock()

		c := exec.CommandContext(ctx, ffmpegPath, ffmpegArgs...)
		tr := progress.NewTracker()
		if netRate > 0 && job.InputSizeBytes > 0 {
			tr.SetExtraETA(job.JobID, (float64(job.InputSizeBytes)*0.5)/netRate+2.0)
		} else {
			tr.SetExtraETA(job.JobID, 2.0)
		}
		c.Stdout = &stdout
		c.Stderr = io.MultiWriter(&stderr, progress.NewStderrWriter(tr, job.JobID, job.DurationSec, nil))

		startErr := c.Start()
		if startErr == nil && c.Process != nil {
			procSampler.Sample(c.Process.Pid)
		}
		progDone := make(chan struct{})
		go func() {
			reportTick := func() {
				info, _ := tr.Get(job.JobID)
				bn := ""
				if c.Process != nil {
					procCPU, inIOWait := procSampler.Sample(c.Process.Pid)
					bn = bnTracker.Update("Transcoding", procCPU, inIOWait, metrics.SampleGPU())
				}
				var resp nodegrpc.JobProgressResponse
				pCtx, pCancel := context.WithTimeout(rootCtx, 5*time.Second)
				err := conn.Invoke(pCtx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
					JobID:              job.JobID,
					NodeID:             nodeID,
					Percent:            info.Percent,
					FPS:                info.FPS,
					Speed:              info.Speed,
					OutTimeSec:         info.OutTimeSec,
					ETASec:             info.ETASec,
					CurrentSizeBytes:   info.CurrentSizeBytes,
					ProjectedSizeBytes: info.ProjectedSizeBytes,
					Stage:              "Transcoding",
					Bottleneck:         bn,
					LogText:            formatLiveLogText(logBuf.String(), stderr.String()),
				}, &resp)
				pCancel()
				if err == nil && resp.Cancelled {
					log.Printf("Job %s cancelled by server; terminating ffmpeg", job.JobID)
					jobCancel()
				}
			}
			reportTick()
			t := time.NewTicker(1 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-progDone:
					return
				case <-ctx.Done():
					return
				case <-t.C:
					reportTick()
				}
			}
		}()

		waitErr := startErr
		if waitErr == nil {
			waitErr = c.Wait()
		}
		close(progDone)
		return c, waitErr
	}

	cmd, err := runAttempt(args)
	if err != nil && jobCtx.Err() == nil {
		if fallbackArgs, ok := compiler.StripCUDAOutputFormatFallback(args, stderr.String()); ok {
			_ = os.Remove(tempOut)
			fmt.Fprintf(&logBuf, "\n--- FFMPEG FILTER REINIT FAILURE (RETRYING WITHOUT -hwaccel_output_format cuda) ---\n%s\n", stderr.String())
			fmt.Fprintf(&logBuf, "[orchestration] fallback_command=%s %s\n", ffmpegPath, strings.Join(fallbackArgs, " "))
			cmd, err = runAttempt(fallbackArgs)
		} else if !compiler.IsNVENCConcurrencyLimitError(stderr.String()) {
			if fallbackArgs, ok := compiler.StripOpenCLToCPUTonemap(args); ok {
				_ = os.Remove(tempOut)
				fmt.Fprintf(&logBuf, "\n--- FFMPEG OPENCL TONEMAP FAILURE (RETRYING ON CPU ZSCALE+TONEMAP) ---\n%s\n", stderr.String())
				fmt.Fprintf(&logBuf, "[orchestration] fallback_command=%s %s\n", ffmpegPath, strings.Join(fallbackArgs, " "))
				cmd, err = runAttempt(fallbackArgs)
			}
		}
	}
	fmt.Fprintf(&logBuf, "--- FFMPEG STDOUT ---\n%s\n--- FFMPEG STDERR ---\n%s\n", stdout.String(), stderr.String())

	if jobCtx.Err() != nil && rootCtx.Err() == nil {
		log.Printf("Job %s cancelled by user", job.JobID)
		cCtx, cCancel := context.WithTimeout(rootCtx, 15*time.Second)
		reportCompletion(cCtx, conn, nodeID, job.JobID, -1, "cancelled by user", logBuf.String(), time.Since(start), nil)
		cCancel()
		return
	}
	if err != nil {
		exitCode := 1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		log.Printf("Job %s failed (exit=%d): %v", job.JobID, exitCode, err)
		reportCompletion(ctx, conn, nodeID, job.JobID, exitCode, fmt.Sprintf("ffmpeg failed: %v", err), logBuf.String(), time.Since(start), nil)
		return
	}

	if onTranscodeDone != nil {
		onTranscodeDone()
	}

	var prevCap *previewCapture
	if job.HasVideoTranscode {
		bp := filepath.Join(cacheDir, job.JobID+".before.jpg")
		ap := filepath.Join(cacheDir, job.JobID+".after.jpg")
		ts, prevErr := preview.CaptureComparisonPair(ctx, ffmpegPath, deriveFFprobePath(ffmpegPath), inputPath, tempOut, job.DurationSec, bp, ap)
		if prevErr != nil {
			log.Printf("Job %s preview capture warning: %v", job.JobID, prevErr)
		} else if bData, err1 := os.ReadFile(bp); err1 == nil {
			if aData, err2 := os.ReadFile(ap); err2 == nil {
				prevCap = &previewCapture{before: bData, after: aData, ts: ts}
			}
		}
		_ = os.Remove(bp)
		_ = os.Remove(ap)
	}

	var upProgResp nodegrpc.JobProgressResponse
	_ = conn.Invoke(ctx, "/"+nodegrpc.ServiceName+"/ReportJobProgress", &nodegrpc.JobProgressRequest{
		JobID:   job.JobID,
		NodeID:  nodeID,
		Percent: 100,
		Stage:   "Sending to server",
		LogText: logBuf.String(),
	}, &upProgResp)
	progressFn := func(sent, total int64, rate float64) {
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
	}
	upErr := retryWhileServerDown(ctx, "upload "+job.JobID, func() error {
		if job.HTTPPort > 0 && job.StreamPath != "" {
			uploadPath := strings.Replace(job.StreamPath, "/api/node-stream/", "/api/node-upload/", 1)
			uploadURL := buildHTTPStreamURL(serverAddr, uploadPath, job.HTTPPort)
			fmt.Fprintf(&logBuf, "[orchestration] streaming output via HTTP binary upload: %s\n", uploadURL)
			return sendFileHTTP(ctx, uploadURL, tempOut, progressFn)
		}
		fmt.Fprintf(&logBuf, "[orchestration] streaming output via gRPC back to server\n")
		return sendFileToServer(ctx, conn, job.JobID, tempOut, progressFn)
	})
	if upErr != nil {
		log.Printf("Job %s upload failed: %v", job.JobID, upErr)
		reportCompletion(ctx, conn, nodeID, job.JobID, -1, fmt.Sprintf("upload failed: %v", upErr), logBuf.String(), time.Since(start), nil)
		return
	}
	log.Printf("Completed job %s in %s", job.JobID, time.Since(start).Round(time.Millisecond))
	reportCompletion(ctx, conn, nodeID, job.JobID, 0, "", logBuf.String(), time.Since(start), prevCap)
}

func purgeNodeCacheDir(cacheDir string) int {
	if cacheDir == "" {
		return 0
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.Contains(name, ".src.") || strings.Contains(name, ".out.") {
			if err := os.Remove(filepath.Join(cacheDir, name)); err == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		log.Printf("Purged %d orphaned node cache file(s) from %s", removed, cacheDir)
	}
	return removed
}

func formatLiveLogText(orchLog, stderrLog string) string {
	const maxLiveLogBytes = 64 * 1024
	collapsedErr := logs.CollapseProgress(stderrLog, 20)
	if len(collapsedErr) > maxLiveLogBytes {
		collapsedErr = "... (truncated live log; full log sent on completion)\n" + collapsedErr[len(collapsedErr)-maxLiveLogBytes:]
	}
	if collapsedErr == "" {
		return orchLog
	}
	return orchLog + "\n--- FFMPEG STDERR (LIVE) ---\n" + collapsedErr
}

type previewCapture struct {
	before []byte
	after  []byte
	ts     float64
}

func deriveFFprobePath(ffmpegPath string) string {
	dir := filepath.Dir(ffmpegPath)
	ext := filepath.Ext(filepath.Base(ffmpegPath))
	candidate := filepath.Join(dir, "ffprobe"+ext)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return "ffprobe"
}

func retryWhileServerDown(ctx context.Context, label string, fn func() error) error {
	const maxHold = 30 * time.Minute
	deadline := time.Now().Add(maxHold)
	backoff := 5 * time.Second
	for {
		err := fn()
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return err
		}
		if st, ok := status.FromError(err); ok {
			if st.Code() == codes.InvalidArgument || st.Code() == codes.NotFound || st.Code() == codes.PermissionDenied {
				return err
			}
		}
		if hs, ok := err.(httpStatusError); ok {
			if hs.code == http.StatusUnauthorized || hs.code == http.StatusForbidden || hs.code == http.StatusNotFound {
				return err
			}
		}
		log.Printf("%s failed (%v); holding output and retrying in %s", label, err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func reportCompletion(ctx context.Context, conn *grpc.ClientConn, nodeID, jobID string, exitCode int, errSummary, logText string, dur time.Duration, prevCap *previewCapture) {
	collapsedLog := logs.CollapseProgress(logText, 20)
	req := &nodegrpc.CompleteJobRequest{
		JobID:        jobID,
		NodeID:       nodeID,
		ExitCode:     exitCode,
		ErrorSummary: errSummary,
		LogText:      collapsedLog,
		DurationMS:   dur.Milliseconds(),
	}
	if prevCap != nil {
		req.BeforePreviewJPEG = prevCap.before
		req.AfterPreviewJPEG = prevCap.after
		req.PreviewTimestampSec = prevCap.ts
	}
	if err := retryWhileServerDown(ctx, "CompleteJob "+jobID, func() error {
		var resp nodegrpc.CompleteJobResponse
		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return conn.Invoke(callCtx, "/"+nodegrpc.ServiceName+"/CompleteJob", req, &resp)
	}); err != nil {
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

type httpProgressReader struct {
	r          io.Reader
	total      int64
	sent       int64
	started    time.Time
	lastReport time.Time
	onProgress func(sent, total int64, rate float64)
}

func (pr *httpProgressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.sent += int64(n)
		if pr.onProgress != nil && time.Since(pr.lastReport) >= 500*time.Millisecond {
			elapsed := time.Since(pr.started).Seconds()
			var rate float64
			if elapsed > 0 {
				rate = float64(pr.sent) / elapsed
			}
			pr.onProgress(pr.sent, pr.total, rate)
			pr.lastReport = time.Now()
		}
	}
	return n, err
}

type httpStatusError struct {
	code int
	msg  string
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.code, e.msg)
}

func sendFileHTTP(ctx context.Context, uploadURL, localSrc string, onProgress func(sent, total int64, rate float64)) error {
	f, err := os.Open(localSrc)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	now := time.Now()
	pr := &httpProgressReader{
		r:          f,
		total:      st.Size(),
		started:    now,
		lastReport: now,
		onProgress: onProgress,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, pr)
	if err != nil {
		return err
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return httpStatusError{code: resp.StatusCode, msg: strings.TrimSpace(string(body))}
	}
	if onProgress != nil {
		elapsed := time.Since(now).Seconds()
		var rate float64
		if elapsed > 0 {
			rate = float64(st.Size()) / elapsed
		}
		onProgress(st.Size(), st.Size(), rate)
	}
	return nil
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
