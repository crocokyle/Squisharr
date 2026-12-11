package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/config"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/logs"
	"github.com/crocokyle/Squisharr/internal/nodegrpc"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/version"
)

func TestOptionalAuthAndFailuresStatusColumn(t *testing.T) {
	cfg := config.Config{
		Port:         8484,
		ConfigDir:    t.TempDir(),
		CacheDir:     t.TempDir(),
		LogsDir:      t.TempDir(),
		AuthEnabled:  true,
		AuthUsername: "admin",
		AuthPassword: "secret",
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "", "")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	// Unauthenticated API request should be rejected when AuthEnabled=true.
	req := httptest.NewRequest(http.MethodGet, "/api/jobs/failures", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unauthenticated, got %d", rec.Code)
	}

	// Login to obtain session cookie.
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "secret"})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on login, got %d", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie on login")
	}

	// Seed a failed guardrail job and verify FailureStatus is returned.
	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/big.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusFailed}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{
		ID: "fail-1", FileID: mf.ID, LibraryID: lib.ID,
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusFailed,
		ErrorSummary: "rejected by size guardrail: 1.00 GB -> 1.15 GB (ratio 115.0%, max 98.0%)", OriginalSizeBytes: 1000,
	})

	failReq := httptest.NewRequest(http.MethodGet, "/api/jobs/failures", nil)
	failReq.AddCookie(cookies[0])
	failRec := httptest.NewRecorder()
	handler.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on failures, got %d", failRec.Code)
	}

	var failures []db.EnrichedJob
	if err := json.Unmarshal(failRec.Body.Bytes(), &failures); err != nil {
		t.Fatalf("unmarshal failures: %v", err)
	}
	if len(failures) != 1 || failures[0].FailureStatus != "Rejected: exceeded max size ratio — 1.00 GB -> 1.15 GB (ratio 115.0%, max 98.0%)" {
		t.Fatalf("unexpected failure status: %+v", failures)
	}

	// Seed a running test job and verify POST /api/jobs/{id}/cancel moves it out of active into failures.
	_ = store.CreateJob(&db.Job{
		ID: "run-1", FileID: mf.ID, LibraryID: lib.ID, IsTest: true,
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusRunning,
		OriginalSizeBytes: 1000,
	})
	cancelReq := httptest.NewRequest(http.MethodPost, "/api/jobs/run-1/cancel", nil)
	cancelReq.AddCookie(cookies[0])
	cancelRec := httptest.NewRecorder()
	handler.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on cancel, got %d: %s", cancelRec.Code, cancelRec.Body.String())
	}
	active, err := store.ListEnrichedJobsByStatus(db.JobStatusRunning, true, 10)
	if err != nil {
		t.Fatalf("ListEnrichedJobsByStatus: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("expected 0 active test jobs after cancel, got %+v", active)
	}

	// Verify /api/files/{id}/history silos live vs test jobs via is_test query param.
	liveHistReq := httptest.NewRequest(http.MethodGet, "/api/files/1/history?is_test=false", nil)
	liveHistReq.AddCookie(cookies[0])
	liveHistRec := httptest.NewRecorder()
	handler.ServeHTTP(liveHistRec, liveHistReq)
	if liveHistRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on live history, got %d", liveHistRec.Code)
	}
	var liveHist []db.Job
	_ = json.Unmarshal(liveHistRec.Body.Bytes(), &liveHist)
	if len(liveHist) != 1 || liveHist[0].ID != "fail-1" {
		t.Fatalf("expected only live job fail-1 in live history, got %+v", liveHist)
	}

	testHistReq := httptest.NewRequest(http.MethodGet, "/api/files/1/history?is_test=true", nil)
	testHistReq.AddCookie(cookies[0])
	testHistRec := httptest.NewRecorder()
	handler.ServeHTTP(testHistRec, testHistReq)
	var testHist []db.Job
	_ = json.Unmarshal(testHistRec.Body.Bytes(), &testHist)
	if len(testHist) != 1 || testHist[0].ID != "run-1" {
		t.Fatalf("expected only test job run-1 in test history, got %+v", testHist)
	}

	// Verify PUT /api/workers and PUT /api/test-mode/workers persist across Server/Scheduler restarts.
	setLiveReq := httptest.NewRequest(http.MethodPut, "/api/workers", bytes.NewBufferString(`{"gpu":3,"cpu":5,"io":2}`))
	setLiveReq.AddCookie(cookies[0])
	setLiveRec := httptest.NewRecorder()
	handler.ServeHTTP(setLiveRec, setLiveReq)
	if setLiveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/workers, got %d", setLiveRec.Code)
	}

	setTestReq := httptest.NewRequest(http.MethodPut, "/api/test-mode/workers", bytes.NewBufferString(`{"gpu":4,"cpu":4,"io":3}`))
	setTestReq.AddCookie(cookies[0])
	setTestRec := httptest.NewRecorder()
	handler.ServeHTTP(setTestRec, setTestReq)
	if setTestRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/test-mode/workers, got %d", setTestRec.Code)
	}

	sched2 := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "", "")
	srv2 := New(cfg, store, logStore, sched2, compiler.CPUProvider{})
	if c := sched2.GetWorkerCounts(); c.GPU != 3 || c.CPU != 5 || c.IO != 2 {
		t.Fatalf("expected persisted live workers (3,5,2), got %+v", c)
	}
	if srv2.testWorkers.GPU != 4 || srv2.testWorkers.CPU != 4 || srv2.testWorkers.IO != 3 {
		t.Fatalf("expected persisted test workers (4,4,3), got %+v", srv2.testWorkers)
	}
}

func TestToggleLibraryEnabledAPIAndScanSkip(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	prof, err := store.CreateProfile("Default", `{}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	mediaDir := t.TempDir()

	// Create enabled library via API.
	createBody, _ := json.Marshal(map[string]any{
		"name":       "Shows",
		"paths":      []string{mediaDir},
		"enabled":    true,
		"profile_id": prof.ID,
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/libraries", bytes.NewReader(createBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating library, got %d: %s", rec.Code, rec.Body.String())
	}
	var created db.Library
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created library: %v", err)
	}
	if !created.Enabled {
		t.Fatalf("expected created library to be enabled")
	}

	// Toggle off via PUT /api/libraries/{id}.
	created.Enabled = false
	disableBody, _ := json.Marshal(created)
	recDisable := httptest.NewRecorder()
	handler.ServeHTTP(recDisable, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/libraries/%d", created.ID), bytes.NewReader(disableBody)))
	if recDisable.Code != http.StatusOK {
		t.Fatalf("expected 200 disabling library, got %d: %s", recDisable.Code, recDisable.Body.String())
	}

	gotDisabled, err := store.GetLibrary(created.ID)
	if err != nil {
		t.Fatalf("GetLibrary: %v", err)
	}
	if gotDisabled.Enabled {
		t.Fatalf("expected library to be disabled in DB")
	}

	// Scanning a disabled library via API must scan 0 and queue 0.
	recScan := httptest.NewRecorder()
	handler.ServeHTTP(recScan, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/libraries/%d/scan", created.ID), nil))
	if recScan.Code != http.StatusOK {
		t.Fatalf("expected 200 on scan of disabled library, got %d: %s", recScan.Code, recScan.Body.String())
	}
	var scanResp struct {
		Scan struct {
			Scanned int `json:"Scanned"`
		} `json:"scan"`
		Queued int `json:"queued"`
	}
	if err := json.Unmarshal(recScan.Body.Bytes(), &scanResp); err != nil {
		t.Fatalf("unmarshal scan response: %v", err)
	}
	if scanResp.Scan.Scanned != 0 || scanResp.Queued != 0 {
		t.Fatalf("expected 0 scanned and 0 queued for disabled library, got %+v", scanResp)
	}

	// Toggle back on via PUT /api/libraries/{id}.
	created.Enabled = true
	enableBody, _ := json.Marshal(created)
	recEnable := httptest.NewRecorder()
	handler.ServeHTTP(recEnable, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/libraries/%d", created.ID), bytes.NewReader(enableBody)))
	if recEnable.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling library, got %d: %s", recEnable.Code, recEnable.Body.String())
	}
	gotEnabled, _ := store.GetLibrary(created.ID)
	if !gotEnabled.Enabled {
		t.Fatalf("expected library to be enabled in DB after toggle on")
	}
}

func TestGenerateSampleLibraryAPIValidationAndStatus(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	// Empty dir should return 400.
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/api/test-mode/sample-library", bytes.NewReader([]byte(`{"dir":"   "}`))))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty dir, got %d: %s", recBad.Code, recBad.Body.String())
	}

	// GET status when idle should return 200 with running=false.
	recStatus := httptest.NewRecorder()
	handler.ServeHTTP(recStatus, httptest.NewRequest(http.MethodGet, "/api/test-mode/sample-library", nil))
	if recStatus.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET sample-library status, got %d", recStatus.Code)
	}
	var st struct {
		Running bool `json:"running"`
	}
	if err := json.Unmarshal(recStatus.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if st.Running {
		t.Fatalf("expected running=false initially")
	}
}

func TestNodeRenameCacheAndDeleteAPI(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	hub := nodegrpc.NewHub(cfg.CacheDir, nil)
	hub.SetStore(store)
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{}, hub)
	handler := srv.Handler()

	// Rename local node.
	recRenameLocal := httptest.NewRecorder()
	handler.ServeHTTP(recRenameLocal, httptest.NewRequest(http.MethodPut, "/api/nodes/local/name", bytes.NewReader([]byte(`{"name":"Main Rig"}`))))
	if recRenameLocal.Code != http.StatusOK {
		t.Fatalf("expected 200 renaming local node, got %d: %s", recRenameLocal.Code, recRenameLocal.Body.String())
	}

	// Register a remote node.
	_, _ = hub.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{
		NodeID: "worker-2", Hostname: "worker-2", Version: version.Version, CPUCores: 8,
	})

	// Rename remote node.
	recRenameRemote := httptest.NewRecorder()
	handler.ServeHTTP(recRenameRemote, httptest.NewRequest(http.MethodPut, "/api/nodes/worker-2/name", bytes.NewReader([]byte(`{"name":"Render Box"}`))))
	if recRenameRemote.Code != http.StatusOK {
		t.Fatalf("expected 200 renaming remote node, got %d: %s", recRenameRemote.Code, recRenameRemote.Body.String())
	}

	// List nodes should show custom names for both.
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	var nodes []nodegrpc.RemoteNode
	if err := json.Unmarshal(recList.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("unmarshal nodes: %v", err)
	}
	if len(nodes) != 2 || nodes[0].Hostname != "Main Rig" || nodes[1].Hostname != "Render Box" {
		t.Fatalf("unexpected nodes after rename: %+v", nodes)
	}

	// Timeout remote node -> disappears from /api/nodes.
	hub.CheckHeartbeats(time.Now().Add(25*time.Second), 20*time.Second)
	recListAfterTimeout := httptest.NewRecorder()
	handler.ServeHTTP(recListAfterTimeout, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	var nodesAfterTimeout []nodegrpc.RemoteNode
	_ = json.Unmarshal(recListAfterTimeout.Body.Bytes(), &nodesAfterTimeout)
	if len(nodesAfterTimeout) != 1 || nodesAfterTimeout[0].NodeID != "local" {
		t.Fatalf("expected only local node after remote timeout, got %+v", nodesAfterTimeout)
	}

	// Local node cannot be deleted.
	recDelLocal := httptest.NewRecorder()
	handler.ServeHTTP(recDelLocal, httptest.NewRequest(http.MethodDelete, "/api/nodes/local", nil))
	if recDelLocal.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting local node, got %d", recDelLocal.Code)
	}

	// Remote node can be deleted.
	recDelRemote := httptest.NewRecorder()
	handler.ServeHTTP(recDelRemote, httptest.NewRequest(http.MethodDelete, "/api/nodes/worker-2", nil))
	if recDelRemote.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting remote node, got %d: %s", recDelRemote.Code, recDelRemote.Body.String())
	}
}

func TestNodeStreamRangeAndCacheInputAPI(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: true,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	hub := nodegrpc.NewHub(cfg.CacheDir, nil)
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{}, hub)
	handler := srv.Handler()

	// Default cache_input is false.
	if sched.GetCacheInput() {
		t.Fatal("expected cache_input false by default")
	}

	// Create sample source file and issue stream token.
	srcPath := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(srcPath, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	tok, err := hub.IssueStreamToken("job-range-1", srcPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// Bad token -> 401.
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/node-stream/job-range-1?token=bad", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad stream token, got %d", recUnauth.Code)
	}

	// Range request with valid token -> 206 Partial Content even with AuthEnabled=true.
	reqRange := httptest.NewRequest(http.MethodGet, "/api/node-stream/job-range-1?token="+tok, nil)
	reqRange.Header.Set("Range", "bytes=2-5")
	recRange := httptest.NewRecorder()
	handler.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d: %s", recRange.Code, recRange.Body.String())
	}
	if recRange.Body.String() != "2345" {
		t.Fatalf("expected range body '2345', got %q", recRange.Body.String())
	}
}

func TestDeleteJobSourceFileAPI(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, err := logs.NewStore(cfg.LogsDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{t.TempDir()}, prof.ID, true, false)

	liveFile := filepath.Join(t.TempDir(), "broken.mkv")
	testFile := filepath.Join(t.TempDir(), "orig.mkv")
	_ = os.WriteFile(liveFile, []byte("bad"), 0o644)
	_ = os.WriteFile(testFile, []byte("keep"), 0o644)

	mfLive := &db.MediaFile{LibraryID: lib.ID, Path: liveFile, SizeBytes: 3, MtimeNS: 1, Status: db.FileStatusFailed}
	mfTest := &db.MediaFile{LibraryID: lib.ID, Path: testFile, SizeBytes: 4, MtimeNS: 2, Status: db.FileStatusFailed}
	_ = store.UpsertMediaFile(mfLive)
	_ = store.UpsertMediaFile(mfTest)

	_ = store.CreateJob(&db.Job{ID: "fail-live", FileID: mfLive.ID, LibraryID: lib.ID, IsTest: false, WorkerType: db.WorkerCPU, ProfileVersion: 1, Status: db.JobStatusFailed, QueuedAt: time.Now().UTC()})
	_ = store.CreateJob(&db.Job{ID: "fail-test", FileID: mfTest.ID, LibraryID: lib.ID, IsTest: true, WorkerType: db.WorkerCPU, ProfileVersion: 1, Status: db.JobStatusFailed, QueuedAt: time.Now().UTC()})

	// Test Mode source cannot be deleted.
	recTest := httptest.NewRecorder()
	handler.ServeHTTP(recTest, httptest.NewRequest(http.MethodDelete, "/api/jobs/fail-test/source", nil))
	if recTest.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting test mode source, got %d", recTest.Code)
	}
	if _, err := os.Stat(testFile); err != nil {
		t.Fatalf("expected testFile to remain untouched: %v", err)
	}

	// Live failed job source is deleted from disk and DB.
	recLive := httptest.NewRecorder()
	handler.ServeHTTP(recLive, httptest.NewRequest(http.MethodDelete, "/api/jobs/fail-live/source", nil))
	if recLive.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting live failed source, got %d: %s", recLive.Code, recLive.Body.String())
	}
	if _, err := os.Stat(liveFile); !os.IsNotExist(err) {
		t.Fatalf("expected liveFile to be deleted, got err=%v", err)
	}
	remaining, _ := store.ListEnrichedJobsByStatus(db.JobStatusFailed, false, 10)
	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining live failures, got %+v", remaining)
	}
}

func TestLibraryChangesTriggerWatcherSyncCallback(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	syncCount := 0
	srv.SetOnLibrariesChanged(func() { syncCount++ })
	handler := srv.Handler()

	prof, _ := store.CreateProfile("P", `{}`)
	mediaDir := t.TempDir()

	// Create (disabled so background ffprobe doesn't run in unit test).
	body, _ := json.Marshal(map[string]any{
		"name":       "SyncedLib",
		"paths":      []string{mediaDir},
		"enabled":    false,
		"profile_id": prof.ID,
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/libraries", bytes.NewReader(body)))
	if rec.Code != http.StatusCreated || syncCount != 1 {
		t.Fatalf("expected 201 and syncCount=1, got code=%d syncCount=%d", rec.Code, syncCount)
	}
	var lib db.Library
	_ = json.Unmarshal(rec.Body.Bytes(), &lib)

	// Update
	updBody, _ := json.Marshal(lib)
	recUpd := httptest.NewRecorder()
	handler.ServeHTTP(recUpd, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/libraries/%d", lib.ID), bytes.NewReader(updBody)))
	if recUpd.Code != http.StatusOK || syncCount != 2 {
		t.Fatalf("expected 200 and syncCount=2, got code=%d syncCount=%d", recUpd.Code, syncCount)
	}

	// Delete
	recDel := httptest.NewRecorder()
	handler.ServeHTTP(recDel, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/libraries/%d", lib.ID), nil))
	if recDel.Code != http.StatusOK || syncCount != 3 {
		t.Fatalf("expected 200 and syncCount=3, got code=%d syncCount=%d", recDel.Code, syncCount)
	}
}

func TestIntelligentQueuingAPI(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	// Default should be enabled.
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/workers", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/workers status=%d", recGet.Code)
	}
	var got struct {
		IntelligentQueuing bool `json:"intelligent_queuing"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET /api/workers: %v", err)
	}
	if !got.IntelligentQueuing {
		t.Fatal("expected intelligent_queuing=true by default")
	}

	// Disable via POST /api/workers/intelligent-queuing and verify persistence in app_settings.
	body, _ := json.Marshal(map[string]bool{"enabled": false})
	recPost := httptest.NewRecorder()
	handler.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, "/api/workers/intelligent-queuing", bytes.NewReader(body)))
	if recPost.Code != http.StatusOK {
		t.Fatalf("POST /api/workers/intelligent-queuing status=%d", recPost.Code)
	}
	_ = json.Unmarshal(recPost.Body.Bytes(), &got)
	if got.IntelligentQueuing || sched.GetIntelligentQueuing() {
		t.Fatal("expected intelligent_queuing=false after toggle")
	}
	if val, err := store.GetAppSetting("intelligent_queuing"); err != nil || val != "false" {
		t.Fatalf("expected persisted app_setting 'false', got %q (err=%v)", val, err)
	}

	// New server instance should restore persisted false state.
	sched2 := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	_ = New(cfg, store, logStore, sched2, compiler.CPUProvider{})
	if sched2.GetIntelligentQueuing() {
		t.Fatal("expected new Server to load persisted intelligent_queuing=false")
	}
}

func TestNodeVersioningAndPushUpdateAPI(t *testing.T) {
	downloadsDir := t.TempDir()
	binBytes := []byte("fake-linux-node-binary")
	if err := os.WriteFile(filepath.Join(downloadsDir, "squisharr-node-linux-amd64"), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Port:         8484,
		ConfigDir:    t.TempDir(),
		CacheDir:     t.TempDir(),
		LogsDir:      t.TempDir(),
		DownloadsDir: downloadsDir,
		AuthEnabled:  false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	hub := nodegrpc.NewHub(cfg.CacheDir, nil)
	hub.SetHTTPPort(cfg.Port)
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{}, hub)
	handler := srv.Handler()

	// Health reports server version.
	recHealth := httptest.NewRecorder()
	handler.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recHealth.Code != http.StatusOK || !bytes.Contains(recHealth.Body.Bytes(), []byte(version.Version)) {
		t.Fatalf("expected health to include version %s, got %d: %s", version.Version, recHealth.Code, recHealth.Body.String())
	}

	// Register an outdated remote node without any token.
	_, _ = hub.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{
		NodeID: "old-node", Hostname: "old-node", Version: "0.0.1", OS: "linux", Arch: "amd64", CPUCores: 4,
	})

	recNodes := httptest.NewRecorder()
	handler.ServeHTTP(recNodes, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	var nodes []nodegrpc.RemoteNode
	if err := json.Unmarshal(recNodes.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodes) != 2 || nodes[0].Incompatible || !nodes[1].Incompatible || nodes[1].Version != "0.0.1" {
		t.Fatalf("expected local compatible and old-node incompatible, got %+v", nodes)
	}

	// Push update to old-node.
	recPush := httptest.NewRecorder()
	handler.ServeHTTP(recPush, httptest.NewRequest(http.MethodPost, "/api/nodes/old-node/update", nil))
	if recPush.Code != http.StatusOK {
		t.Fatalf("expected 200 pushing update, got %d: %s", recPush.Code, recPush.Body.String())
	}

	// Toggle automatic updates off via PUT /api/nodes/{id}/auto-update.
	autoBody, _ := json.Marshal(map[string]bool{"auto_update": false})
	recAuto := httptest.NewRecorder()
	handler.ServeHTTP(recAuto, httptest.NewRequest(http.MethodPut, "/api/nodes/old-node/auto-update", bytes.NewReader(autoBody)))
	if recAuto.Code != http.StatusOK {
		t.Fatalf("expected 200 toggling auto_update, got %d: %s", recAuto.Code, recAuto.Body.String())
	}
	nodeSnap, ok := hub.GetNode("old-node")
	if !ok || nodeSnap.AutoUpdate {
		t.Fatalf("expected old-node AutoUpdate=false, got %+v (ok=%v)", nodeSnap, ok)
	}

	// Update launch settings (enable on startup + run in tray) via PUT /api/nodes/{id}/launch-settings.
	launchBody, _ := json.Marshal(map[string]any{"run_on_startup": true, "run_mode": "tray"})
	recLaunch := httptest.NewRecorder()
	handler.ServeHTTP(recLaunch, httptest.NewRequest(http.MethodPut, "/api/nodes/old-node/launch-settings", bytes.NewReader(launchBody)))
	if recLaunch.Code != http.StatusOK {
		t.Fatalf("expected 200 updating launch settings, got %d: %s", recLaunch.Code, recLaunch.Body.String())
	}
	nodeSnap, ok = hub.GetNode("old-node")
	if !ok || !nodeSnap.RunOnStartup || nodeSnap.RunMode != "tray" {
		t.Fatalf("expected old-node RunOnStartup=true RunMode=tray, got %+v (ok=%v)", nodeSnap, ok)
	}

	// Update overflow settings for local and remote node via PUT /api/nodes/{id}/overflow.
	ovLocalBody, _ := json.Marshal(map[string]bool{"allow_cpu_for_gpu": true, "allow_gpu_for_cpu": false})
	recOvLocal := httptest.NewRecorder()
	handler.ServeHTTP(recOvLocal, httptest.NewRequest(http.MethodPut, "/api/nodes/local/overflow", bytes.NewReader(ovLocalBody)))
	if recOvLocal.Code != http.StatusOK {
		t.Fatalf("expected 200 updating local overflow, got %d: %s", recOvLocal.Code, recOvLocal.Body.String())
	}
	if cpuOv, gpuOv := sched.GetLocalOverflow(); !cpuOv || gpuOv {
		t.Fatalf("expected local overflow (true, false), got (%v, %v)", cpuOv, gpuOv)
	}
	ovRemoteBody, _ := json.Marshal(map[string]bool{"allow_cpu_for_gpu": true, "allow_gpu_for_cpu": true})
	recOvRemote := httptest.NewRecorder()
	handler.ServeHTTP(recOvRemote, httptest.NewRequest(http.MethodPut, "/api/nodes/old-node/overflow", bytes.NewReader(ovRemoteBody)))
	if recOvRemote.Code != http.StatusOK {
		t.Fatalf("expected 200 updating remote overflow, got %d: %s", recOvRemote.Code, recOvRemote.Body.String())
	}
	nodeSnap, _ = hub.GetNode("old-node")
	if !nodeSnap.AllowCPUForGPU || nodeSnap.AllowGPUForCPU {
		t.Fatalf("expected old-node overflow (true, false for CPU-only node), got %+v", nodeSnap)
	}
	if len(nodeSnap.Capabilities) != 1 || nodeSnap.Capabilities[0] != "cpu" {
		t.Fatalf("expected CPU-only capabilities [cpu], got %+v", nodeSnap.Capabilities)
	}
	// Attempting to set GPU workers on a CPU-only node should clamp GPU to 0.
	recW := httptest.NewRecorder()
	handler.ServeHTTP(recW, httptest.NewRequest(http.MethodPut, "/api/nodes/old-node/workers", bytes.NewReader([]byte(`{"gpu":2,"cpu":3,"io":1}`))))
	if recW.Code != http.StatusOK {
		t.Fatalf("expected 200 setting workers, got %d", recW.Code)
	}
	nodeSnap, _ = hub.GetNode("old-node")
	if nodeSnap.Workers.GPU != 0 || nodeSnap.Workers.CPU != 3 {
		t.Fatalf("expected CPU-only node GPU workers clamped to 0, got %+v", nodeSnap.Workers)
	}

	// Download update binary from public node-update endpoint.
	recDL := httptest.NewRecorder()
	handler.ServeHTTP(recDL, httptest.NewRequest(http.MethodGet, "/api/node-update/squisharr-node-linux-amd64", nil))
	if recDL.Code != http.StatusOK || !bytes.Equal(recDL.Body.Bytes(), binBytes) {
		t.Fatalf("expected 200 and binary bytes from /api/node-update, got %d (%q)", recDL.Code, recDL.Body.String())
	}
}

func TestPersistentNodePausedStateAcrossRestart(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched1 := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	hub1 := nodegrpc.NewHub(cfg.CacheDir, nil)
	hub1.SetStore(store)

	// Fresh startup: local starts paused.
	if !sched1.IsPaused() {
		t.Fatal("expected fresh local node to start paused")
	}
	_, _ = hub1.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{NodeID: "node-1", Version: version.Version, CPUCores: 4})
	_, _ = hub1.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{NodeID: "node-2", Version: version.Version, CPUCores: 4})

	// Unpause local and node-1; leave node-2 paused.
	sched1.SetPaused(false)
	_ = hub1.SetNodePaused("node-1", false)

	// Simulate reboot: new Scheduler + new Hub loading from same SQLite DB.
	sched2 := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	if sched2.IsPaused() {
		t.Fatal("expected local node to remain unpaused after restart")
	}
	hub2 := nodegrpc.NewHub(cfg.CacheDir, nil)
	hub2.SetStore(store)
	_, _ = hub2.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{NodeID: "node-1", Version: version.Version, CPUCores: 4})
	_, _ = hub2.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{NodeID: "node-2", Version: version.Version, CPUCores: 4})

	n1, ok1 := hub2.GetNode("node-1")
	n2, ok2 := hub2.GetNode("node-2")
	if !ok1 || n1.Paused {
		t.Fatalf("expected node-1 to remain unpaused after restart, got %+v (ok=%v)", n1, ok1)
	}
	if !ok2 || !n2.Paused {
		t.Fatalf("expected node-2 to remain paused after restart, got %+v (ok=%v)", n2, ok2)
	}
}

func TestLibraryScanStatusAPI(t *testing.T) {
	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	prof, _ := store.CreateProfile("P", `{}`)
	libDir := t.TempDir()
	lib, _ := store.CreateLibrary("Movies", []string{libDir}, prof.ID, true, false)

	recScan := httptest.NewRecorder()
	handler.ServeHTTP(recScan, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/libraries/%d/scan", lib.ID), nil))
	if recScan.Code != http.StatusOK {
		t.Fatalf("POST scan status=%d: %s", recScan.Code, recScan.Body.String())
	}

	// Poll scan-status until background scan finishes.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		recSt := httptest.NewRecorder()
		handler.ServeHTTP(recSt, httptest.NewRequest(http.MethodGet, "/api/libraries/scan-status", nil))
		if recSt.Code != http.StatusOK {
			t.Fatalf("GET scan-status code=%d", recSt.Code)
		}
		var st ScanState
		if err := json.Unmarshal(recSt.Body.Bytes(), &st); err != nil {
			t.Fatalf("decode scan-status: %v", err)
		}
		if st.Done && st.LibraryID == lib.ID && st.LibraryName == "Movies" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("expected background scan-status to reach Done=true")
}

func TestBrowseFSAPI(t *testing.T) {
	root := t.TempDir()
	_ = os.Mkdir(filepath.Join(root, "Anime"), 0o755)
	_ = os.Mkdir(filepath.Join(root, "Shows"), 0o755)

	cfg := config.Config{
		Port:        8484,
		ConfigDir:   t.TempDir(),
		CacheDir:    t.TempDir(),
		LogsDir:     t.TempDir(),
		AuthEnabled: false,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/fs/browse?node_id=local&path="+root, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/fs/browse status=%d: %s", rec.Code, rec.Body.String())
	}
	var res fsbrowse.BrowseResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode browse result: %v", err)
	}
	if len(res.Entries) != 2 || res.Entries[0].Name != "Anime" || res.Entries[1].Name != "Shows" {
		t.Fatalf("expected [Anime, Shows], got %+v", res.Entries)
	}
}

func TestStartStartupScansResumesPendingFiles(t *testing.T) {
	cfg := config.Config{
		Port:      8484,
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
		LogsDir:   t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	mediaDir := t.TempDir()
	mediaFile := filepath.Join(mediaDir, "movie.mkv")
	if err := os.WriteFile(mediaFile, []byte("not-a-real-mkv-but-cached"), 0o644); err != nil {
		t.Fatalf("write media file: %v", err)
	}
	info, err := os.Stat(mediaFile)
	if err != nil {
		t.Fatalf("stat media file: %v", err)
	}

	prof, err := store.CreateProfile("HEVC", `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"},"audio":{"mode":"any_of","codecs":["aac"],"max_channels":2},"subtitles":{"mode":"keep_all"}}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	lib, err := store.CreateLibrary("Movies", []string{mediaDir}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	// Simulate an interrupted scan: file was probed and saved as pending, but not yet queued.
	probeJSON := `{"format":{"format_name":"matroska,webm","duration":"10.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`
	if err := store.UpsertMediaFile(&db.MediaFile{
		LibraryID:   lib.ID,
		Path:        mediaFile,
		SizeBytes:   info.Size(),
		MtimeNS:     info.ModTime().UnixNano(),
		FFprobeJSON: probeJSON,
		Status:      db.FileStatusPending,
	}); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	srv.StartStartupScans(context.Background())

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jobs, jErr := store.ListJobsByStatus(db.JobStatusQueued, 10)
		srv.scanMu.RLock()
		done := srv.scanState.Done
		queuedCount := srv.scanState.Queued
		srv.scanMu.RUnlock()
		if jErr == nil && len(jobs) == 1 && done && queuedCount == 1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	jobs, _ := store.ListJobsByStatus(db.JobStatusQueued, 10)
	srv.scanMu.RLock()
	state := srv.scanState
	srv.scanMu.RUnlock()
	t.Fatalf("expected startup scan to resume pending file into queue; jobs=%d scanState=%+v", len(jobs), state)
}

func TestUpdateLibraryPathClearsQueueAndOutOfScopeFiles(t *testing.T) {
	cfg := config.Config{
		Port:      8484,
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
		LogsDir:   t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	root := t.TempDir()
	tvDir := filepath.Join(root, "tv")
	moviesDir := filepath.Join(root, "movies")
	_ = os.MkdirAll(tvDir, 0o755)
	_ = os.MkdirAll(moviesDir, 0o755)

	prof, _ := store.CreateProfile("HEVC", `{}`)
	lib, err := store.CreateLibrary("TV", []string{root}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	tvFile := &db.MediaFile{LibraryID: lib.ID, Path: filepath.Join(tvDir, "ep1.mkv"), SizeBytes: 100, MtimeNS: 1, Status: db.FileStatusQueued}
	movieFile := &db.MediaFile{LibraryID: lib.ID, Path: filepath.Join(moviesDir, "predator.mkv"), SizeBytes: 200, MtimeNS: 1, Status: db.FileStatusQueued}
	_ = store.UpsertMediaFile(tvFile)
	_ = store.UpsertMediaFile(movieFile)
	_ = store.CreateJob(&db.Job{ID: "job-tv", FileID: tvFile.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, Status: db.JobStatusQueued, OriginalSizeBytes: 100})
	_ = store.CreateJob(&db.Job{ID: "job-movie", FileID: movieFile.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, Status: db.JobStatusQueued, OriginalSizeBytes: 200})

	logStore, _ := logs.NewStore(cfg.LogsDir)
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	handler := srv.Handler()

	updBody, _ := json.Marshal(map[string]any{
		"name":       "TV",
		"paths":      []string{tvDir},
		"enabled":    true,
		"profile_id": prof.ID,
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/libraries/%d", lib.ID), bytes.NewReader(updBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/libraries/%d status=%d: %s", lib.ID, rec.Code, rec.Body.String())
	}

	queuedJobs, _ := store.ListJobsByStatus(db.JobStatusQueued, 10)
	if len(queuedJobs) != 0 {
		t.Fatalf("expected queued jobs to be cleared on path change, got %d", len(queuedJobs))
	}
	files, _ := store.ListMediaFilesByLibrary(lib.ID)
	if len(files) != 1 || files[0].Path != tvFile.Path {
		t.Fatalf("expected only %s to remain after path change, got %+v", tvFile.Path, files)
	}
}

func TestDashboardStatsLibraryDiskSpaceDeduplicatesSameDrive(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	base := t.TempDir()
	tvDir := filepath.Join(base, "TV")
	moviesDir := filepath.Join(base, "Movies")
	_ = os.MkdirAll(tvDir, 0o755)
	_ = os.MkdirAll(moviesDir, 0o755)

	prof, _ := store.CreateProfile("HEVC", `{}`)
	_, _ = store.CreateLibrary("TV", []string{tvDir}, prof.ID, true, false)
	_, _ = store.CreateLibrary("Movies", []string{moviesDir}, prof.ID, true, false)

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dashboard/stats?granularity=minute", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard/stats status=%d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		LibraryDiskSpace []struct {
			Name       string `json:"name"`
			TotalBytes uint64 `json:"total_bytes"`
			FreeBytes  uint64 `json:"free_bytes"`
		} `json:"library_disk_space"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(payload.LibraryDiskSpace) != 1 {
		t.Fatalf("expected 1 deduplicated drive entry, got %+v", payload.LibraryDiskSpace)
	}
	if payload.LibraryDiskSpace[0].Name != "TV, Movies" || payload.LibraryDiskSpace[0].TotalBytes == 0 {
		t.Fatalf("unexpected deduplicated drive entry: %+v", payload.LibraryDiskSpace[0])
	}
}

func TestForceRescanEndpointClearsQueueAndTriggersScan(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	dir := t.TempDir()
	prof, _ := store.CreateProfile("HEVC", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{dir}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: filepath.Join(dir, "old.mkv"), SizeBytes: 100, MtimeNS: 1, Status: db.FileStatusQueued}
	_ = store.UpsertMediaFile(mf)
	_ = store.CreateJob(&db.Job{ID: "q-old", FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusQueued, QueuedAt: time.Now().UTC()})

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/libraries/%d/scan?force=true", lib.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/libraries/%d/scan?force=true status=%d: %s", lib.ID, rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		queued, _ := store.ListJobsByStatus(db.JobStatusQueued, 10)
		if len(queued) == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("expected force rescan to clear deleted file's queued job")
}

func TestDevExportLibrarySignaturesAndFailureLogs(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("HEVC", `{}`)
	lib, _ := store.CreateLibrary("Movies", []string{"/media/Movies"}, prof.ID, true, false)

	probeA := `{"format":{"format_name":"matroska,webm"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"pix_fmt":"yuv420p"},{"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"tags":{"language":"eng"}}]}`
	probeB := `{"format":{"format_name":"matroska,webm"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"pix_fmt":"yuv420p10le","color_transfer":"smpte2084","side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":5}]},{"index":1,"codec_type":"audio","codec_name":"truehd","channels":8,"tags":{"language":"eng"}}]}`

	mf1 := &db.MediaFile{LibraryID: lib.ID, Path: "/media/Movies/Ep1.mkv", SizeBytes: 1000, MtimeNS: 1, FFprobeJSON: probeA, Status: db.FileStatusQueued}
	mf2 := &db.MediaFile{LibraryID: lib.ID, Path: "/media/Movies/Ep2.mkv", SizeBytes: 1100, MtimeNS: 1, FFprobeJSON: probeA, Status: db.FileStatusQueued}
	mf3 := &db.MediaFile{LibraryID: lib.ID, Path: "/media/Movies/DV5.mkv", SizeBytes: 2000, MtimeNS: 1, FFprobeJSON: probeB, Status: db.FileStatusFailed}
	for _, mf := range []*db.MediaFile{mf1, mf2, mf3} {
		_ = store.UpsertMediaFile(mf)
	}

	logStore, _ := logs.NewStore(t.TempDir())
	relLog, logSize, err := logStore.WriteJobLog("fail-dev-1", "ffmpeg stderr: invalid dv profile")
	if err != nil {
		t.Fatalf("WriteJobLog: %v", err)
	}
	now := time.Now().UTC()
	_ = store.CreateJob(&db.Job{
		ID: "fail-dev-1", FileID: mf3.ID, LibraryID: lib.ID, NodeID: "local",
		WorkerType: db.WorkerGPU, ProfileVersion: 1, Status: db.JobStatusFailed,
		ErrorSummary: "ffmpeg exited with code 1", FFmpegCommand: "ffmpeg -i /media/Movies/DV5.mkv out.mkv",
		LogPath: relLog, LogSizeBytes: logSize, QueuedAt: now, FinishedAt: &now,
	})

	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	// 1. Export unique library signatures: 404 before generate, then generate -> poll status -> download cached file
	preRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(preRec, httptest.NewRequest(http.MethodGet, "/api/dev/library-signatures", nil))
	if preRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 before generating signatures, got %d", preRec.Code)
	}

	genRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(genRec, httptest.NewRequest(http.MethodPost, "/api/dev/library-signatures/generate", nil))
	if genRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/dev/library-signatures/generate status=%d: %s", genRec.Code, genRec.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/dev/library-signatures/status", nil))
		var st DevSignatureStatus
		if json.Unmarshal(stRec.Body.Bytes(), &st) == nil && !st.Active && st.Available {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dev/library-signatures", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dev/library-signatures status=%d: %s", rec.Code, rec.Body.String())
	}
	var sigResp struct {
		TotalFiles  int `json:"total_files"`
		UniqueCount int `json:"unique_count"`
		Signatures  []struct {
			Signature  string `json:"signature"`
			Count      int    `json:"count"`
			SamplePath string `json:"sample_path"`
		} `json:"signatures"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sigResp); err != nil {
		t.Fatalf("unmarshal signatures: %v", err)
	}
	if sigResp.TotalFiles != 3 || sigResp.UniqueCount != 2 {
		t.Fatalf("expected total=3 unique=2, got total=%d unique=%d", sigResp.TotalFiles, sigResp.UniqueCount)
	}
	if sigResp.Signatures[0].Count != 2 || sigResp.Signatures[0].SamplePath != "/media/Movies/Ep1.mkv" {
		t.Fatalf("expected Ep1/Ep2 deduplicated with count=2 and un-obfuscated path, got %+v", sigResp.Signatures[0])
	}

	// 2. Export all failure logs into a single file
	logRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(logRec, httptest.NewRequest(http.MethodGet, "/api/dev/failure-logs?download=1", nil))
	if logRec.Code != http.StatusOK {
		t.Fatalf("GET /api/dev/failure-logs status=%d: %s", logRec.Code, logRec.Body.String())
	}
	body := logRec.Body.String()
	for _, want := range []string{"# Total Failures: 1", "Job ID: fail-dev-1", "/media/Movies/DV5.mkv", "ffmpeg -i /media/Movies/DV5.mkv out.mkv", "invalid dv profile"} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected failure logs export to contain %q, got:\n%s", want, body)
		}
	}
}

func TestAutoWorkersEndpointRespectsIntelligentQueuingLock(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	hub := nodegrpc.NewHub(cfg.CacheDir, nil)
	hub.SetStore(store)
	_, _ = hub.RegisterNode(context.Background(), &nodegrpc.RegisterRequest{
		NodeID:   "win-node",
		Hostname: "Anuhea",
		CPUCores: 16,
		HasNVENC: true,
		Version:  version.Version,
	})

	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{}, hub)

	// Intelligent queuing starts enabled: turning auto_workers off must return 409 Conflict.
	reqLock := httptest.NewRequest(http.MethodPut, "/api/nodes/local/auto-workers", strings.NewReader(`{"auto_workers":false}`))
	recLock := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recLock, reqLock)
	if recLock.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict while intelligent queuing enabled, got %d: %s", recLock.Code, recLock.Body.String())
	}

	// Disable intelligent queuing via API, then disabling auto_workers on local and remote succeeds.
	reqIQ := httptest.NewRequest(http.MethodPost, "/api/workers/intelligent-queuing", strings.NewReader(`{"enabled":false}`))
	recIQ := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recIQ, reqIQ)
	if recIQ.Code != http.StatusOK {
		t.Fatalf("disable intelligent queuing status=%d: %s", recIQ.Code, recIQ.Body.String())
	}

	for _, id := range []string{"local", "win-node"} {
		req := httptest.NewRequest(http.MethodPut, "/api/nodes/"+id+"/auto-workers", strings.NewReader(`{"auto_workers":false}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT /api/nodes/%s/auto-workers status=%d: %s", id, rec.Code, rec.Body.String())
		}
	}

	// GET /api/nodes should report auto_workers=false and effective_auto_workers=false for both nodes.
	recList := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes status=%d", recList.Code)
	}
	var nodes []nodegrpc.RemoteNode
	if err := json.Unmarshal(recList.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("unmarshal nodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(nodes))
	}
	for _, n := range nodes {
		if n.AutoWorkers || n.EffectiveAutoWorkers {
			t.Fatalf("expected auto_workers=false and effective_auto_workers=false on %s, got %+v", n.NodeID, n)
		}
	}
}

func TestLoggingSettingsDefaultAndPrune(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  t.TempDir(),
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logDir := t.TempDir()
	logStore, err := logs.NewStore(logDir)
	if err != nil {
		t.Fatalf("logs.NewStore: %v", err)
	}
	prof, _ := store.CreateProfile("HEVC", `{}`)
	lib, _ := store.CreateLibrary("TV", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/media/tv/ep.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusSuccess}
	_ = store.UpsertMediaFile(mf)

	base := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("log-job-%d", i)
		rel, sz, _ := logStore.WriteJobLog(id, "sample log")
		ts := base.Add(time.Duration(i) * time.Minute)
		_ = store.CreateJob(&db.Job{
			ID: id, FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU,
			ProfileVersion: 1, Status: db.JobStatusSuccess, LogPath: rel, LogSizeBytes: sz,
			QueuedAt: ts, FinishedAt: &ts,
		})
	}

	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	// Default should be 3 per file, with 5 logs currently stored.
	recGet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/settings/logging", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings/logging status=%d: %s", recGet.Code, recGet.Body.String())
	}
	var got struct {
		MaxLogsPerFile int `json:"max_logs_per_file"`
		LogCount       int `json:"log_count"`
		Pruned         int `json:"pruned"`
	}
	_ = json.Unmarshal(recGet.Body.Bytes(), &got)
	if got.MaxLogsPerFile != 3 || got.LogCount != 5 {
		t.Fatalf("expected default max_logs_per_file=3 and log_count=5, got %+v", got)
	}

	// Updating to 2 should persist and immediately prune the 3 oldest logs.
	recPut := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPut, httptest.NewRequest(http.MethodPut, "/api/settings/logging", strings.NewReader(`{"max_logs_per_file":2}`)))
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/logging status=%d: %s", recPut.Code, recPut.Body.String())
	}
	_ = json.Unmarshal(recPut.Body.Bytes(), &got)
	if got.MaxLogsPerFile != 2 || got.Pruned != 3 || got.LogCount != 2 {
		t.Fatalf("expected max=2 pruned=3 remaining=2, got %+v", got)
	}
	if _, err := os.Stat(filepath.Join(logDir, "log-job-1.log.gz")); !os.IsNotExist(err) {
		t.Fatalf("expected oldest log file to be removed from disk, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(logDir, "log-job-5.log.gz")); err != nil {
		t.Fatalf("expected newest log file to remain on disk, stat err=%v", err)
	}
}

func TestFetchLatestPublishedVersionFollowsPagination(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"token": "tok-1"})
	})
	mux.HandleFunc("/v2/crocokyle/squisharr/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("last") == "0.4.45" {
			writeJSON(w, http.StatusOK, map[string]any{"tags": []string{"0.4.46", "0.4.52", "sha-abc"}})
			return
		}
		w.Header().Set("Link", `</v2/crocokyle/squisharr/tags/list?last=0.4.45&n=0>; rel="next"`)
		writeJSON(w, http.StatusOK, map[string]any{"tags": []string{"latest", "0.4.44", "0.4.45"}})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	got, err := fetchLatestPublishedVersion(context.Background(), ts.URL, "crocokyle/squisharr")
	if err != nil {
		t.Fatalf("fetchLatestPublishedVersion: %v", err)
	}
	if got != "0.4.52" {
		t.Fatalf("expected 0.4.52 from page 2, got %q", got)
	}
}

func TestNodeUploadBinaryEndpoint(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cacheDir := t.TempDir()
	cfg := config.Config{
		ConfigDir: t.TempDir(),
		CacheDir:  cacheDir,
	}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	hub := nodegrpc.NewHub(cacheDir, nil)
	srv.hub = hub

	tok, err := hub.IssueStreamToken("job-bin-1", "/media/in.mkv", time.Hour)
	if err != nil {
		t.Fatalf("IssueStreamToken: %v", err)
	}

	payload := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x00, 0x01, 0x02, 0x03}
	badRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/api/node-upload/job-bin-1?token=wrong", bytes.NewReader(payload)))
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid token, got %d", badRec.Code)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/node-upload/job-bin-1?token="+tok, bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid upload, got %d: %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(cacheDir, "job-bin-1.remote.out"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("expected exact binary payload on disk, got %x err=%v", got, err)
	}
}

func TestLibraryTreemapEndpoint(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", "{}")
	lib, err := store.CreateLibrary("Movies", []string{"/media/Movies"}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	_ = store.UpsertMediaFile(&db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/Movies/Action/Big.mkv",
		SizeBytes:   5_000_000_000,
		Status:      db.FileStatusCompliant,
		FFprobeJSON: `{"streams":[{"codec_type":"video","codec_name":"hevc","width":3840,"height":2160}]}`,
	})
	_ = store.UpsertMediaFile(&db.MediaFile{
		LibraryID:   lib.ID,
		Path:        "/media/Movies/Small.mkv",
		SizeBytes:   1_000_000_000,
		Status:      db.FileStatusQueued,
		FFprobeJSON: `{"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}`,
	})

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/libraries/%d/treemap", lib.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		TotalBytes int64                 `json:"total_bytes"`
		FileCount  int                   `json:"file_count"`
		CodecBytes map[string]int64      `json:"codec_bytes"`
		Files      []db.TreemapFileEntry `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.TotalBytes != 6_000_000_000 || body.FileCount != 2 {
		t.Fatalf("unexpected totals: %+v", body)
	}
	if body.CodecBytes["hevc"] != 5_000_000_000 || body.CodecBytes["h264"] != 1_000_000_000 {
		t.Fatalf("unexpected codec_bytes: %+v", body.CodecBytes)
	}
	if body.Files[0].Path != "Action/Big.mkv" || body.Files[0].Codec != "hevc" || body.Files[0].Width != 3840 {
		t.Fatalf("expected stripped relative path and video metadata, got %+v", body.Files[0])
	}
}

func TestExportServerAndNodeLogsEndpoints(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})
	buf := logs.NewRingBuffer(1024)
	_, _ = buf.Write([]byte("2026/12/07 server boot ok\n"))
	srv.SetServerLogBuffer(buf)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/logs/server/export", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "server boot ok") {
		t.Fatalf("unexpected server log export: code=%d body=%q", rec.Code, rec.Body.String())
	}

	localNodeRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(localNodeRec, httptest.NewRequest(http.MethodGet, "/api/logs/node/export?node_id=local", nil))
	if localNodeRec.Code != http.StatusOK || !strings.Contains(localNodeRec.Body.String(), "server boot ok") {
		t.Fatalf("unexpected local node log export: code=%d body=%q", localNodeRec.Code, localNodeRec.Body.String())
	}

	missingNodeRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(missingNodeRec, httptest.NewRequest(http.MethodGet, "/api/logs/node/export?node_id=offline-node", nil))
	if missingNodeRec.Code != http.StatusServiceUnavailable && missingNodeRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502/503 for offline remote node log export, got %d", missingNodeRec.Code)
	}
}

func TestGetDiskInfoCached(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	root := t.TempDir()
	total1, free1, id1, err1 := srv.getDiskInfoCached(root)
	if err1 != nil || total1 == 0 || id1 == "" {
		t.Fatalf("first getDiskInfoCached failed: total=%d free=%d id=%q err=%v", total1, free1, id1, err1)
	}

	// Second call within TTL must hit cache and match the first call.
	total2, free2, id2, err2 := srv.getDiskInfoCached(root)
	if err2 != nil || total2 != total1 || free2 != free1 || id2 != id1 {
		t.Fatalf("cached getDiskInfoCached mismatch: (%d,%d,%q,%v) vs (%d,%d,%q,%v)", total2, free2, id2, err2, total1, free1, id1, err1)
	}
}

func TestDashboardStatsAndActiveJobsEndpoints(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, err := store.CreateProfile("Balanced", `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	libDir := t.TempDir()
	lib, err := store.CreateLibrary("Movies", []string{libDir}, prof.ID, false, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	mf := &db.MediaFile{LibraryID: lib.ID, Path: filepath.Join(libDir, "sample.mkv"), SizeBytes: 2000, MtimeNS: 1, Status: db.FileStatusRunning}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}
	if err := store.CreateJob(&db.Job{
		ID: "active-1", FileID: mf.ID, LibraryID: lib.ID, NodeID: "remote-1",
		WorkerType: db.WorkerGPU, ProfileVersion: prof.Version, TaskDiffJSON: "[]",
		Status: db.JobStatusRunning, OriginalSizeBytes: 2000, QueuedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	sched.Tracker.SetStage("active-1", "Move to library")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	statsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(statsRec, httptest.NewRequest(http.MethodGet, "/api/dashboard/stats?granularity=minute", nil))
	if statsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard/stats failed: %d %s", statsRec.Code, statsRec.Body.String())
	}

	activeRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(activeRec, httptest.NewRequest(http.MethodGet, "/api/jobs/active", nil))
	if activeRec.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/active failed: %d %s", activeRec.Code, activeRec.Body.String())
	}
	var activeJobs []db.EnrichedJob
	if err := json.Unmarshal(activeRec.Body.Bytes(), &activeJobs); err != nil {
		t.Fatalf("decode active jobs: %v", err)
	}
	if len(activeJobs) != 1 || activeJobs[0].Stage != "Move to library" || activeJobs[0].NodeID != "local" {
		t.Fatalf("expected active-1 with Move to library -> NodeID=local, got %+v", activeJobs)
	}
}

func TestForceScanReevaluatesSuccessFilesForBitrateGating(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	// Profile with 8000 kbps max_bitrate_kbps gating.
	prof, err := store.CreateProfile("HEVC Bitrate Gate", `{
		"container":{"mode":"any_of","target":"mkv"},
		"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced","advanced":{"max_bitrate_kbps":8000}},
		"audio":{"mode":"any_of","codecs":["aac"]},
		"subtitles":{"mode":"keep_all"}
	}`)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	libDir := t.TempDir()
	lib, err := store.CreateLibrary("Movies", []string{libDir}, prof.ID, true, false)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}

	// Simulate an already-succeeded 1080p HEVC file at 35 Mbps (e.g. transcoded before bitrate gating existed).
	mediaPath := filepath.Join(libDir, "Dracula (2025).mkv")
	if err := os.WriteFile(mediaPath, []byte("dummy"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stInfo, _ := os.Stat(mediaPath)
	mf := &db.MediaFile{
		LibraryID:   lib.ID,
		Path:        mediaPath,
		SizeBytes:   stInfo.Size(),
		MtimeNS:     stInfo.ModTime().UnixNano(),
		FFprobeJSON: `{"format":{"format_name":"matroska,webm","duration":"7200","bit_rate":"35000000"},"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2}]}`,
		Status:      db.FileStatusSuccess,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/libraries/%d/scan", lib.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/libraries/%d/scan failed: %d %s", lib.ID, rec.Code, rec.Body.String())
	}

	// Wait briefly for the async scan + EnqueueLibrary to re-evaluate the file and queue it.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := store.ListJobsByStatus(db.JobStatusQueued, 10)
		if err == nil && len(jobs) == 1 && jobs[0].FileID == mf.ID {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	jobs, _ := store.ListJobsByStatus(db.JobStatusQueued, 10)
	t.Fatalf("expected Force Rescan to re-evaluate and queue high-bitrate FileStatusSuccess file, got queued=%+v", jobs)
}

func TestSetNodeScheduleEndpoint(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	now := time.Now()
	s := db.NormalizeNodeSchedule(db.NodeSchedule{Enabled: true})
	s.Days[int(now.Weekday())][now.Hour()] = db.NodeScheduleSlot{Mode: db.ScheduleOff}
	body, _ := json.Marshal(s)

	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/nodes/local/schedule", bytes.NewReader(body)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/nodes/local/schedule failed: %d %s", putRec.Code, putRec.Body.String())
	}

	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes failed: %d", getRec.Code)
	}
	var nodes []nodegrpc.RemoteNode
	if err := json.Unmarshal(getRec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode /api/nodes: %v", err)
	}
	if len(nodes) == 0 || nodes[0].Schedule == nil || !nodes[0].Schedule.Enabled || nodes[0].ScheduleState != "scheduled_off" {
		t.Fatalf("expected local node schedule_state=scheduled_off, got %+v", nodes)
	}
}

func TestJobPreviewEndpointsAndFileHistory(t *testing.T) {
	t.Setenv("SQUISHARR_DISABLE_UPDATE_CHECK", "1")
	cfg := config.Config{ConfigDir: t.TempDir(), CacheDir: t.TempDir()}
	store, err := db.Open(filepath.Join(cfg.ConfigDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("Balanced", `{"container":{"mode":"any_of","target":"mkv"},"video":{"mode":"any_of","codecs":["hevc"],"quality_preset":"balanced"}}`)
	lib, _ := store.CreateLibrary("Movies", []string{t.TempDir()}, prof.ID, true, false)
	mf := &db.MediaFile{LibraryID: lib.ID, Path: "/movies/a.mkv", SizeBytes: 1000, MtimeNS: 1, Status: db.FileStatusSuccess}
	_ = store.UpsertMediaFile(mf)
	now := time.Now().UTC()
	_ = store.CreateJob(&db.Job{
		ID: "prev-job-1", FileID: mf.ID, LibraryID: lib.ID, WorkerType: db.WorkerGPU,
		ProfileVersion: 1, TaskDiffJSON: `[{"type":"video_transcode"}]`, Status: db.JobStatusSuccess,
		OriginalSizeBytes: 1000, QueuedAt: now, FinishedAt: &now,
	})
	_ = store.SetJobPreviewTimestamp("prev-job-1", 42.5)

	prevDir := filepath.Join(cfg.ConfigDir, "previews")
	_ = os.MkdirAll(prevDir, 0o755)
	_ = os.WriteFile(filepath.Join(prevDir, "prev-job-1_before.jpg"), []byte("jpeg-before"), 0o644)
	_ = os.WriteFile(filepath.Join(prevDir, "prev-job-1_after.jpg"), []byte("jpeg-after"), 0o644)

	logStore, _ := logs.NewStore(t.TempDir())
	sched := scheduler.New(store, logStore, cfg, compiler.CPUProvider{}, "ffmpeg", "ffprobe")
	srv := New(cfg, store, logStore, sched, compiler.CPUProvider{})

	histRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(histRec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/files/%d/history", mf.ID), nil))
	if histRec.Code != http.StatusOK {
		t.Fatalf("GET /api/files/%d/history failed: %d", mf.ID, histRec.Code)
	}
	var hist []db.Job
	if err := json.Unmarshal(histRec.Body.Bytes(), &hist); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(hist) != 1 || !hist[0].HasPreview || hist[0].PreviewTSSec != 42.5 {
		t.Fatalf("expected has_preview=true and preview_ts_sec=42.5, got %+v", hist)
	}

	bRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(bRec, httptest.NewRequest(http.MethodGet, "/api/jobs/prev-job-1/preview/before", nil))
	if bRec.Code != http.StatusOK || bRec.Body.String() != "jpeg-before" {
		t.Fatalf("GET preview/before failed: code=%d body=%q", bRec.Code, bRec.Body.String())
	}
	aRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(aRec, httptest.NewRequest(http.MethodGet, "/api/jobs/prev-job-1/preview/after", nil))
	if aRec.Code != http.StatusOK || aRec.Body.String() != "jpeg-after" {
		t.Fatalf("GET preview/after failed: code=%d body=%q", aRec.Code, aRec.Body.String())
	}
}
