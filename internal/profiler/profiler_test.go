package profiler

import (
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
)

func TestRunProfileAndCostAwareRouting(t *testing.T) {
	libDir := t.TempDir()
	cacheDir := t.TempDir()

	// Use 2 MiB synthetic payload for fast unit test.
	res, err := RunProfile(libDir, cacheDir, 2*1024*1024)
	if err != nil {
		t.Fatalf("RunProfile: %v", err)
	}
	if res.LibraryReadMBps <= 0 || res.CacheReadMBps <= 0 || res.RecommendedIOWorkers < 1 {
		t.Fatalf("unexpected profile result: %+v", res)
	}

	// Fast I/O remux should always stay local.
	if ShouldRouteRemote(2_000_000_000, db.WorkerIO, 100, 10) {
		t.Fatal("expected WorkerIO remux to stay local")
	}
	// 1 GB file over 100 MB/s network (~15s transfer) with 120s compute -> route remote.
	if !ShouldRouteRemote(1024*1024*1024, db.WorkerGPU, 100, 120) {
		t.Fatal("expected heavy GPU encode to route remote")
	}
	// 1 GB file over slow 10 MB/s network (~153s transfer) with 30s compute -> stay local.
	if ShouldRouteRemote(1024*1024*1024, db.WorkerGPU, 10, 30) {
		t.Fatal("expected slow-network job to stay local")
	}
}
