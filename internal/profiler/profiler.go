package profiler

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
)

// Result summarizes disk & network bottleneck measurements and derived optimizations.
type Result struct {
	LibraryReadMBps      float64            `json:"library_read_mbps"`
	LibraryWriteMBps     float64            `json:"library_write_mbps"`
	CacheReadMBps        float64            `json:"cache_read_mbps"`
	CacheWriteMBps       float64            `json:"cache_write_mbps"`
	RecommendedIOWorkers int                `json:"recommended_io_workers"`
	UseLocalCacheCopy    bool               `json:"use_local_cache_copy"`
	NodeNetworkMBps      map[string]float64 `json:"node_network_mbps,omitempty"`
	MeasuredAt           time.Time          `json:"measured_at"`
}

// BenchmarkDiskIO measures sequential write and read throughput (MB/s) in dir
// using a synthetic payload of size payloadBytes (e.g., 256 MB in production).
func BenchmarkDiskIO(dir string, payloadBytes int64) (readMBps, writeMBps float64, err error) {
	if payloadBytes <= 0 {
		payloadBytes = 256 * 1024 * 1024
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, 0, fmt.Errorf("create benchmark dir: %w", err)
	}

	probeFile := filepath.Join(dir, ".squisharr.io.bench")
	defer func() { _ = os.Remove(probeFile) }()

	chunk := bytes.Repeat([]byte("S"), 1024*1024) // 1 MiB chunk
	writeStart := time.Now()
	f, err := os.OpenFile(probeFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, 0, err
	}
	var written int64
	for written < payloadBytes {
		toWrite := int64(len(chunk))
		if payloadBytes-written < toWrite {
			toWrite = payloadBytes - written
		}
		n, wErr := f.Write(chunk[:toWrite])
		if wErr != nil {
			_ = f.Close()
			return 0, 0, wErr
		}
		written += int64(n)
	}
	_ = f.Sync()
	_ = f.Close()
	writeDur := time.Since(writeStart).Seconds()
	if writeDur < 0.0001 {
		writeDur = 0.0001
	}
	writeMBps = (float64(payloadBytes) / (1024 * 1024)) / writeDur

	readStart := time.Now()
	rf, err := os.Open(probeFile)
	if err != nil {
		return 0, writeMBps, err
	}
	buf := make([]byte, 1024*1024)
	for {
		_, rErr := rf.Read(buf)
		if rErr != nil {
			break
		}
	}
	_ = rf.Close()
	readDur := time.Since(readStart).Seconds()
	if readDur < 0.0001 {
		readDur = 0.0001
	}
	readMBps = (float64(payloadBytes) / (1024 * 1024)) / readDur

	return readMBps, writeMBps, nil
}

// RunProfile benchmarks libraryDir and cacheDir and derives automatic worker/cache optimizations.
func RunProfile(libraryDir, cacheDir string, payloadBytes int64) (Result, error) {
	libR, libW, err := BenchmarkDiskIO(libraryDir, payloadBytes)
	if err != nil {
		return Result{}, fmt.Errorf("benchmark library %q: %w", libraryDir, err)
	}
	cacheR, cacheW, err := BenchmarkDiskIO(cacheDir, payloadBytes)
	if err != nil {
		return Result{}, fmt.Errorf("benchmark cache %q: %w", cacheDir, err)
	}

	// Cap concurrent I/O workers so remuxes don't thrash spinning HDDs.
	ioWorkers := 1
	if libR >= 400 {
		ioWorkers = 4
	} else if libR >= 200 {
		ioWorkers = 2
	}

	// Copy source to cache before transcoding only if Cache I/O > 2x Library I/O.
	useCacheCopy := cacheR > (libR * 2.0)

	return Result{
		LibraryReadMBps:      libR,
		LibraryWriteMBps:     libW,
		CacheReadMBps:        cacheR,
		CacheWriteMBps:       cacheW,
		RecommendedIOWorkers: ioWorkers,
		UseLocalCacheCopy:    useCacheCopy,
		NodeNetworkMBps:      make(map[string]float64),
		MeasuredAt:           time.Now().UTC(),
	}, nil
}

// ShouldRouteRemote implements cost-aware routing (TransferTime vs ComputeTime).
// Fast I/O remuxes stay local; heavy GPU/CPU encodes are dispatched remotely when compute
// savings outweigh round-trip gRPC transfer overhead.
func ShouldRouteRemote(fileSizeBytes int64, workerType db.WorkerType, networkMBps float64, estimatedComputeSec float64) bool {
	if workerType == db.WorkerIO || networkMBps <= 0 || fileSizeBytes <= 0 {
		return false
	}
	fileMB := float64(fileSizeBytes) / (1024 * 1024)
	// Round-trip transfer estimate (source to node + smaller output back ~1.5x).
	transferSec := (fileMB * 1.5) / networkMBps
	return estimatedComputeSec > transferSec
}
