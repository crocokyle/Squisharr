package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/fsbrowse"
	"github.com/crocokyle/Squisharr/internal/profiler"
	"github.com/crocokyle/Squisharr/internal/scanner"
)

func (s *Server) getDiskInfoCached(rootPath string) (uint64, uint64, string, error) {
	now := time.Now()
	s.diskCacheMu.Lock()
	if s.diskCache == nil {
		s.diskCache = make(map[string]*cachedDiskInfo)
	}
	entry, ok := s.diskCache[rootPath]
	if ok && now.Sub(entry.fetchedAt) < diskInfoCacheTTL {
		total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
		s.diskCacheMu.Unlock()
		return total, free, driveID, err
	}
	if ok {
		// Serve stale cached disk info immediately while refreshing asynchronously
		// so slow Statfs/Stat syscalls on saturated media mounts never stall HTTP polls.
		total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
		if !entry.refreshing {
			entry.refreshing = true
			go s.refreshDiskInfo(rootPath)
		}
		s.diskCacheMu.Unlock()
		return total, free, driveID, err
	}
	// Cold cache: create placeholder entry and fetch asynchronously, waiting briefly so
	// fast local disks populate on the first request without blocking slow NAS mounts.
	entry = &cachedDiskInfo{refreshing: true}
	s.diskCache[rootPath] = entry
	s.diskCacheMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.refreshDiskInfo(rootPath)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1200 * time.Millisecond):
		return 0, 0, "", fmt.Errorf("disk info pending")
	}

	s.diskCacheMu.Lock()
	entry = s.diskCache[rootPath]
	total, free, driveID, err := entry.total, entry.free, entry.driveID, entry.err
	s.diskCacheMu.Unlock()
	return total, free, driveID, err
}

func (s *Server) refreshDiskInfo(rootPath string) {
	total, free, driveID, err := fsbrowse.DiskInfo(rootPath)
	s.diskCacheMu.Lock()
	if s.diskCache == nil {
		s.diskCache = make(map[string]*cachedDiskInfo)
	}
	entry, ok := s.diskCache[rootPath]
	if !ok {
		entry = &cachedDiskInfo{}
		s.diskCache[rootPath] = entry
	}
	entry.total = total
	entry.free = free
	entry.driveID = driveID
	entry.err = err
	entry.fetchedAt = time.Now()
	entry.refreshing = false
	s.diskCacheMu.Unlock()
}

// ScanState describes the current or recently completed background library scan.
type ScanState struct {
	Active      bool      `json:"active"`
	LibraryID   int64     `json:"library_id"`
	LibraryName string    `json:"library_name"`
	Scanned     int       `json:"scanned"`
	Total       int       `json:"total"`
	Probed      int       `json:"probed"`
	Cached      int       `json:"cached"`
	Errors      int       `json:"errors"`
	Queued      int       `json:"queued"`
	CurrentFile string    `json:"current_file,omitempty"`
	Done        bool      `json:"done,omitempty"`
	Error       string    `json:"error,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SetServerLogBuffer wires the in-memory ring buffer capturing server log output.

func (s *Server) SetOnLibrariesChanged(fn func()) {
	s.onLibsMu.Lock()
	s.onLibrariesChanged = fn
	s.onLibsMu.Unlock()
}

func (s *Server) notifyLibrariesChanged(scanLib *db.Library) {
	s.onLibsMu.RLock()
	fn := s.onLibrariesChanged
	s.onLibsMu.RUnlock()
	if fn != nil {
		fn()
	}
	if scanLib != nil && scanLib.Enabled && s.store != nil && s.sched != nil {
		s.startLibraryScan(*scanLib)
	}
}

func (s *Server) startLibraryScan(lib db.Library) {
	if s.store == nil || s.sched == nil || !lib.Enabled {
		return
	}
	go s.runLibraryScanSync(context.Background(), lib)
}

// StartStartupScans resumes scanning and enqueuing for all enabled libraries in the background.
func (s *Server) StartStartupScans(ctx context.Context) {
	if s.store == nil || s.sched == nil {
		return
	}
	go func() {
		libs, err := s.store.ListLibraries()
		if err != nil {
			log.Printf("Startup library scan skipped: list libraries failed: %v", err)
			return
		}
		for _, lib := range libs {
			if !lib.Enabled || ctx.Err() != nil {
				continue
			}
			s.runLibraryScanSync(ctx, lib)
		}
	}()
}

func (s *Server) runLibraryScanSync(ctx context.Context, lib db.Library) {
	if s.store == nil || s.sched == nil || !lib.Enabled {
		return
	}
	s.scanRunMu.Lock()
	defer s.scanRunMu.Unlock()
	log.Printf("Library scan starting for %q (id=%d)", lib.Name, lib.ID)
	if pErr := s.store.PruneOutOfScopeFilesForLibrary(lib.ID, lib.Paths); pErr != nil {
		log.Printf("Prune out-of-scope files warning for %q (id=%d): %v", lib.Name, lib.ID, pErr)
	}
	if pruned, reset, rErr := s.store.ReconcileOrphanedQueuedFiles(lib.ID); rErr != nil {
		log.Printf("Reconcile orphaned queued files warning for %q (id=%d): %v", lib.Name, lib.ID, rErr)
	} else if pruned > 0 || reset > 0 {
		log.Printf("Reconciled orphaned queued files for %q (id=%d): pruned=%d reset=%d", lib.Name, lib.ID, pruned, reset)
	}
	s.scanMu.Lock()
	s.scanState = ScanState{
		Active:      true,
		LibraryID:   lib.ID,
		LibraryName: lib.Name,
		UpdatedAt:   time.Now().UTC(),
	}
	s.scanMu.Unlock()

	queuedTotal := 0
	// Enqueue any pending files already probed before a prior interruption right away.
	if q, qErr := s.sched.EnqueueLibrary(lib); qErr == nil && q > 0 {
		queuedTotal += q
		s.scanMu.Lock()
		s.scanState.Queued = queuedTotal
		s.scanState.UpdatedAt = time.Now().UTC()
		s.scanMu.Unlock()
	}

	lastProbed := 0
	lastEnqueueAt := time.Now()
	stats, err := scanner.ScanLibraryWithProgress(ctx, s.store, lib, "ffprobe", func(p scanner.ScanProgress) {
		if p.Probed > lastProbed && (p.Probed-lastProbed >= 10 || time.Since(lastEnqueueAt) >= 2*time.Second) {
			lastProbed = p.Probed
			lastEnqueueAt = time.Now()
			if q, qErr := s.sched.EnqueueLibrary(lib); qErr == nil && q > 0 {
				queuedTotal += q
			}
		}
		s.scanMu.Lock()
		s.scanState.Scanned = p.Scanned
		s.scanState.Total = p.Total
		s.scanState.Probed = p.Probed
		s.scanState.Cached = p.Cached
		s.scanState.Errors = p.Errors
		s.scanState.Queued = queuedTotal
		s.scanState.CurrentFile = p.CurrentFile
		s.scanState.UpdatedAt = time.Now().UTC()
		s.scanMu.Unlock()
	})
	var errMsg string
	if err != nil {
		errMsg = err.Error()
		log.Printf("Library scan failed for %q (id=%d): %v", lib.Name, lib.ID, err)
	} else if q, qErr := s.sched.EnqueueLibrary(lib); qErr != nil {
		errMsg = qErr.Error()
		log.Printf("Library enqueue failed for %q (id=%d): %v", lib.Name, lib.ID, qErr)
	} else {
		queuedTotal += q
		log.Printf("Library scan complete for %q (id=%d): scanned=%d, probed=%d, cached=%d, errors=%d, queued=%d",
			lib.Name, lib.ID, stats.Scanned, stats.Probed, stats.Cached, stats.Errors, queuedTotal)
	}
	s.scanMu.Lock()
	s.scanState = ScanState{
		Active:      false,
		Done:        true,
		LibraryID:   lib.ID,
		LibraryName: lib.Name,
		Scanned:     stats.Scanned,
		Total:       s.scanState.Total,
		Probed:      stats.Probed,
		Cached:      stats.Cached,
		Errors:      stats.Errors,
		Queued:      queuedTotal,
		Error:       errMsg,
		UpdatedAt:   time.Now().UTC(),
	}
	s.scanMu.Unlock()
}

// New constructs a Server with all API routes and embedded SPA handler.

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	profs, err := s.store.ListProfiles()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if profs == nil {
		profs = []db.TargetProfile{}
	}
	writeJSON(w, http.StatusOK, profs)
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		ConfigJSON string `json:"config_json"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name and config_json required"})
		return
	}
	if req.ConfigJSON == "" {
		req.ConfigJSON = "{}"
	}
	prof, err := s.store.CreateProfile(req.Name, req.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, prof)
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	existing, err := s.store.GetProfile(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "profile not found"})
		return
	}
	var req struct {
		Name       string `json:"name"`
		ConfigJSON string `json:"config_json"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Name == "" {
		req.Name = existing.Name
	}
	if req.ConfigJSON == "" {
		req.ConfigJSON = existing.ConfigJSON
	}
	prof, err := s.store.UpdateProfile(id, req.Name, req.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	go func(profileID int64) {
		_ = s.store.ResetProfileFilesForReevaluation(profileID)
		if s.sched != nil {
			if libs, err := s.store.ListLibraries(); err == nil {
				for _, lib := range libs {
					if lib.ProfileID == profileID && lib.Enabled {
						_, _ = s.sched.EnqueueLibrary(lib)
					}
				}
			}
		}
	}(id)
	writeJSON(w, http.StatusOK, prof)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	if err := s.store.DeleteProfile(id); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot delete profile while it is assigned to a library"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleListLibraries(w http.ResponseWriter, r *http.Request) {
	libs, err := s.store.ListLibraries()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if libs == nil {
		libs = []db.Library{}
	}
	writeJSON(w, http.StatusOK, libs)
}

func normalizeSingleLibraryPath(paths []string) ([]string, bool) {
	var clean []string
	for _, p := range paths {
		if t := strings.TrimSpace(p); t != "" {
			clean = append(clean, t)
		}
	}
	return clean, len(clean) == 1
}

func (s *Server) handleCreateLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name                string   `json:"name"`
		Paths               []string `json:"paths"`
		Enabled             bool     `json:"enabled"`
		ProfileID           int64    `json:"profile_id"`
		AutoDeleteFailures  bool     `json:"auto_delete_failures"`
		ThoroughHealthCheck bool     `json:"thorough_health_check"`
		OutputDir           string   `json:"output_dir"`
		CacheDir            string   `json:"cache_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name, paths, and profile_id required"})
		return
	}
	paths, ok := normalizeSingleLibraryPath(req.Paths)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "exactly one library path is required"})
		return
	}
	lib, err := s.store.CreateLibraryWithDirs(req.Name, paths, req.ProfileID, req.Enabled, req.AutoDeleteFailures, req.OutputDir, req.CacheDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.ThoroughHealthCheck {
		lib.ThoroughHealthCheck = true
		_ = s.store.UpdateLibrary(lib)
	}
	s.notifyLibrariesChanged(lib)
	writeJSON(w, http.StatusCreated, lib)
}

func (s *Server) handleUpdateLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	var req db.Library
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	paths, ok := normalizeSingleLibraryPath(req.Paths)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "exactly one library path is required"})
		return
	}
	req.Paths = paths
	req.ID = id
	prevLib, prevErr := s.store.GetLibrary(id)
	pathsChanged := prevErr == nil && !equalStringSlices(prevLib.Paths, req.Paths)
	profileChanged := prevErr == nil && prevLib.ProfileID != req.ProfileID
	newlyEnabled := prevErr == nil && !prevLib.Enabled && req.Enabled
	if pathsChanged {
		if cerr := s.store.ClearLibraryQueueOnPathChange(id, req.Paths); cerr != nil {
			log.Printf("clear library queue warning for id=%d: %v", id, cerr)
		}
	}
	if err := s.store.UpdateLibrary(&req); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var scanLib *db.Library
	if prevErr != nil || pathsChanged || profileChanged || newlyEnabled {
		scanLib = &req
	}
	s.notifyLibrariesChanged(scanLib)
	writeJSON(w, http.StatusOK, req)
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i]) != strings.TrimSpace(b[i]) {
			return false
		}
	}
	return true
}

func (s *Server) handleDeleteLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	if err := s.store.DeleteLibrary(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.notifyLibrariesChanged(nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleScanLibrary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	lib, err := s.store.GetLibrary(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	if err := s.store.ResetLibraryFilesForReevaluation(lib.ID); err != nil {
		log.Printf("Reset library files warning for %q (id=%d): %v", lib.Name, lib.ID, err)
	}
	s.startLibraryScan(*lib)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "scanning",
		"library_id": lib.ID,
	})
}

func (s *Server) handleGetScanStatus(w http.ResponseWriter, r *http.Request) {
	s.scanMu.RLock()
	st := s.scanState
	s.scanMu.RUnlock()
	if !st.Active && st.Done && !st.UpdatedAt.IsZero() && time.Since(st.UpdatedAt) > 6*time.Second {
		st = ScanState{}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleGetLibraryTreemap(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}
	lib, err := s.store.GetLibrary(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	files, err := s.store.ListLibraryTreemapFiles(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var totalBytes int64
	codecBytes := make(map[string]int64)
	normRoots := make([]string, 0, len(lib.Paths))
	for _, rp := range lib.Paths {
		nr := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(rp), "\\", "/"), "/")
		if nr != "" {
			normRoots = append(normRoots, nr)
		}
	}
	for i := range files {
		totalBytes += files[i].SizeBytes
		c := files[i].Codec
		if c == "" {
			c = "unknown"
		}
		codecBytes[c] += files[i].SizeBytes
		np := strings.ReplaceAll(files[i].Path, "\\", "/")
		for _, nr := range normRoots {
			if strings.HasPrefix(np, nr+"/") {
				np = strings.TrimPrefix(np, nr+"/")
				break
			}
		}
		files[i].Path = np
	}
	if files == nil {
		files = []db.TreemapFileEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"library_id":  lib.ID,
		"name":        lib.Name,
		"total_bytes": totalBytes,
		"file_count":  len(files),
		"codec_bytes": codecBytes,
		"files":       files,
	})
}

func (s *Server) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
	path := r.URL.Query().Get("path")
	if nodeID == "" || nodeID == "local" {
		res, err := fsbrowse.Browse(path)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if s.hub == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node hub unavailable"})
		return
	}
	res, err := s.hub.BrowseRemoteNode(r.Context(), nodeID, path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRunProfiler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryDir   string `json:"library_dir"`
		PayloadBytes int64  `json:"payload_bytes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.LibraryDir == "" {
		req.LibraryDir = s.cfg.ConfigDir
	}
	if req.PayloadBytes <= 0 {
		req.PayloadBytes = 64 * 1024 * 1024
	}
	res, err := profiler.RunProfile(req.LibraryDir, s.cfg.CacheDir, req.PayloadBytes)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	counts := s.sched.GetWorkerCounts()
	counts.IO = res.RecommendedIOWorkers
	s.sched.SetWorkerCounts(counts)
	writeJSON(w, http.StatusOK, res)
}
