package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	httpprof "net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/version"
)

// DevSignatureStatus tracks background generation of library-signatures.json.
type DevSignatureStatus struct {
	Active      bool   `json:"active"`
	Done        bool   `json:"done"`
	Available   bool   `json:"available"`
	Processed   int    `json:"processed"`
	Total       int    `json:"total"`
	UniqueCount int    `json:"unique_count"`
	GeneratedAt string `json:"generated_at,omitempty"`
	Error       string `json:"error,omitempty"`
}

type exportedLibrarySignature struct {
	Signature       string              `json:"signature"`
	Count           int                 `json:"count"`
	Libraries       []string            `json:"libraries"`
	SamplePath      string              `json:"sample_path"`
	Extension       string              `json:"extension"`
	SampleSizeBytes int64               `json:"sample_size_bytes"`
	Probe           scanner.ProbeResult `json:"probe"`
}

type exportedLibrarySignaturesPayload struct {
	GeneratedAt string                     `json:"generated_at"`
	Version     string                     `json:"version"`
	TotalFiles  int                        `json:"total_files"`
	UniqueCount int                        `json:"unique_count"`
	Signatures  []exportedLibrarySignature `json:"signatures"`
}

func (s *Server) signaturesFilePath() string {
	dir := s.cfg.ConfigDir
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "library-signatures.json")
}

func buildVideoSignatureKey(ext string, probe scanner.ProbeResult) string {
	var videoParts, audioParts, subParts []string
	for _, st := range probe.Streams {
		lang := strings.ToLower(strings.TrimSpace(st.Tags["language"]))
		if lang == "" {
			lang = "und"
		}
		switch st.CodecType {
		case "video":
			var sdParts []string
			for _, sd := range st.SideDataList {
				if sd.DVProfile > 0 || sd.SideDataType != "" {
					sdParts = append(sdParts, fmt.Sprintf("%s:%d", sd.SideDataType, sd.DVProfile))
				}
			}
			sort.Strings(sdParts)
			videoParts = append(videoParts, fmt.Sprintf(
				"%s:%s:%dx%d:%s:%s:%s:[%s]",
				st.CodecName, st.CodecTagString, st.Width, st.Height, st.PixFmt,
				st.ColorTransfer, st.ColorPrimaries, strings.Join(sdParts, ","),
			))
		case "audio":
			audioParts = append(audioParts, fmt.Sprintf(
				"%s:%dch:%s:%s",
				st.CodecName, st.Channels, st.ChannelLayout, lang,
			))
		case "subtitle":
			subParts = append(subParts, fmt.Sprintf("%s:%s", st.CodecName, lang))
		}
	}
	return fmt.Sprintf(
		"ext=%s | container=%s | v=[%s] | a=[%s] | s=[%s]",
		strings.ToLower(ext),
		probe.Format.FormatName,
		strings.Join(videoParts, ";"),
		strings.Join(audioParts, ";"),
		strings.Join(subParts, ";"),
	)
}

func (s *Server) currentSignatureStatus() DevSignatureStatus {
	s.devSigMu.Lock()
	st := s.devSigStatus
	s.devSigMu.Unlock()

	if !st.Active {
		if raw, err := os.ReadFile(s.signaturesFilePath()); err == nil {
			var meta struct {
				GeneratedAt string `json:"generated_at"`
				TotalFiles  int    `json:"total_files"`
				UniqueCount int    `json:"unique_count"`
			}
			if json.Unmarshal(raw, &meta) == nil {
				st.Available = true
				st.Done = true
				st.Total = meta.TotalFiles
				st.Processed = meta.TotalFiles
				st.UniqueCount = meta.UniqueCount
				st.GeneratedAt = meta.GeneratedAt
			}
		}
	}
	return st
}

func (s *Server) handleLibrarySignaturesStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.currentSignatureStatus())
}

func (s *Server) handleGenerateLibrarySignatures(w http.ResponseWriter, _ *http.Request) {
	s.devSigMu.Lock()
	if s.devSigStatus.Active {
		cur := s.devSigStatus
		s.devSigMu.Unlock()
		writeJSON(w, http.StatusAccepted, cur)
		return
	}
	s.devSigStatus = DevSignatureStatus{
		Active: true,
	}
	s.devSigMu.Unlock()

	go s.runGenerateLibrarySignatures()

	writeJSON(w, http.StatusAccepted, s.currentSignatureStatus())
}

func (s *Server) runGenerateLibrarySignatures() {
	files, err := s.store.ListAllMediaFilesWithLibrary()
	if err != nil {
		s.devSigMu.Lock()
		s.devSigStatus.Active = false
		s.devSigStatus.Done = true
		s.devSigStatus.Error = err.Error()
		s.devSigMu.Unlock()
		return
	}

	s.devSigMu.Lock()
	s.devSigStatus.Total = len(files)
	s.devSigMu.Unlock()

	byKey := make(map[string]*exportedLibrarySignature)
	libSeen := make(map[string]map[string]bool)
	var order []string
	totalProbed := 0

	for idx, f := range files {
		var probe scanner.ProbeResult
		if err := json.Unmarshal([]byte(f.FFprobeJSON), &probe); err == nil {
			totalProbed++
			ext := strings.ToLower(filepath.Ext(f.Path))
			key := buildVideoSignatureKey(ext, probe)
			entry, ok := byKey[key]
			if !ok {
				entry = &exportedLibrarySignature{
					Signature:       key,
					SamplePath:      f.Path,
					Extension:       ext,
					SampleSizeBytes: f.SizeBytes,
					Probe:           probe,
				}
				byKey[key] = entry
				libSeen[key] = make(map[string]bool)
				order = append(order, key)
			}
			entry.Count++
			if f.LibraryName != "" && !libSeen[key][f.LibraryName] {
				libSeen[key][f.LibraryName] = true
				entry.Libraries = append(entry.Libraries, f.LibraryName)
			}
		}
		if (idx+1)%25 == 0 || idx+1 == len(files) {
			s.devSigMu.Lock()
			s.devSigStatus.Processed = idx + 1
			s.devSigStatus.UniqueCount = len(order)
			s.devSigMu.Unlock()
		}
	}

	signatures := make([]exportedLibrarySignature, 0, len(order))
	for _, k := range order {
		signatures = append(signatures, *byKey[k])
	}
	sort.Slice(signatures, func(i, j int) bool {
		if signatures[i].Count != signatures[j].Count {
			return signatures[i].Count > signatures[j].Count
		}
		return signatures[i].Signature < signatures[j].Signature
	})

	generatedAt := time.Now().UTC().Format(time.RFC3339)
	payload := exportedLibrarySignaturesPayload{
		GeneratedAt: generatedAt,
		Version:     version.Version,
		TotalFiles:  totalProbed,
		UniqueCount: len(signatures),
		Signatures:  signatures,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err == nil {
		sigPath := s.signaturesFilePath()
		_ = os.MkdirAll(filepath.Dir(sigPath), 0o755)
		tmpPath := sigPath + ".tmp"
		if writeErr := os.WriteFile(tmpPath, raw, 0o644); writeErr != nil {
			err = writeErr
		} else {
			err = os.Rename(tmpPath, sigPath)
		}
	}

	s.devSigMu.Lock()
	s.devSigStatus.Active = false
	s.devSigStatus.Done = true
	if err != nil {
		s.devSigStatus.Error = err.Error()
	} else {
		s.devSigStatus.Available = true
		s.devSigStatus.Processed = len(files)
		s.devSigStatus.Total = totalProbed
		s.devSigStatus.UniqueCount = len(signatures)
		s.devSigStatus.GeneratedAt = generatedAt
		s.devSigStatus.Error = ""
	}
	s.devSigMu.Unlock()
}

func (s *Server) handleExportLibrarySignatures(w http.ResponseWriter, r *http.Request) {
	raw, err := os.ReadFile(s.signaturesFilePath())
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "signatures not generated yet"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="squisharr-library-signatures.json"`)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleExportFailureLogs(w http.ResponseWriter, r *http.Request) {
	failures, err := s.store.ListEnrichedJobsByStatus(db.JobStatusFailed, false, 10000)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "# Squisharr Failure Logs Export\n")
	fmt.Fprintf(&sb, "# Version: v%s\n", version.Version)
	fmt.Fprintf(&sb, "# Generated: %s\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&sb, "# Total Failures: %d\n\n", len(failures))

	for i, job := range failures {
		fmt.Fprintf(&sb, "================================================================================\n")
		fmt.Fprintf(&sb, "Failure %d/%d\n", i+1, len(failures))
		fmt.Fprintf(&sb, "Job ID: %s\n", job.ID)
		fmt.Fprintf(&sb, "File: %s\n", job.FilePath)
		if job.LibraryName != "" {
			fmt.Fprintf(&sb, "Library: %s\n", job.LibraryName)
		}
		fmt.Fprintf(&sb, "Node: %s | Worker: %s\n", job.NodeID, job.WorkerType)
		fmt.Fprintf(&sb, "Status: %s\n", job.FailureStatus)
		if job.ErrorSummary != "" {
			fmt.Fprintf(&sb, "Error: %s\n", job.ErrorSummary)
		}
		if job.FFmpegCommand != "" {
			fmt.Fprintf(&sb, "FFmpeg Command: %s\n", job.FFmpegCommand)
		}
		finishedStr := "-"
		if job.FinishedAt != nil {
			finishedStr = job.FinishedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&sb, "Queued: %s | Finished: %s\n", job.QueuedAt.UTC().Format(time.RFC3339), finishedStr)
		fmt.Fprintf(&sb, "--------------------------------------------------------------------------------\n")

		logText := ""
		if s.sched != nil {
			if live, ok := s.sched.GetLiveLog(job.ID); ok {
				logText = live
			}
		}
		if logText == "" && s.logStore != nil {
			relPath := job.LogPath
			if relPath == "" {
				relPath = fmt.Sprintf("%s.log.gz", job.ID)
			}
			if content, lerr := s.logStore.ReadJobLog(relPath); lerr == nil {
				logText = content
			}
		}
		if strings.TrimSpace(logText) == "" {
			sb.WriteString("(no log file recorded)\n")
		} else {
			sb.WriteString(strings.TrimRight(logText, "\n"))
			sb.WriteByte('\n')
		}
		sb.WriteByte('\n')
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="squisharr-failure-logs.txt"`)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sb.String()))
}

func (s *Server) handleDevPprofProfile(w http.ResponseWriter, r *http.Request) {
	httpprof.Profile(w, r)
}

func (s *Server) handleDevPprofHeap(w http.ResponseWriter, r *http.Request) {
	httpprof.Handler("heap").ServeHTTP(w, r)
}

func (s *Server) handleDevPprofGoroutine(w http.ResponseWriter, r *http.Request) {
	httpprof.Handler("goroutine").ServeHTTP(w, r)
}

func (s *Server) handleDevPprofBundle(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	fmt.Fprintf(&out, "# Squisharr Server Profile Bundle\n")
	fmt.Fprintf(&out, "# Captured: %s\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&out, "# Version: %s\n\n", version.Version)

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Fprintf(&out, "=== RUNTIME & MEMORY ===\n")
	fmt.Fprintf(&out, "Go: %s (%s/%s)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&out, "NumCPU: %d  GOMAXPROCS: %d  NumGoroutine: %d\n", runtime.NumCPU(), runtime.GOMAXPROCS(0), runtime.NumGoroutine())
	fmt.Fprintf(&out, "HeapAlloc: %d bytes  HeapInuse: %d bytes  HeapSys: %d bytes  NumGC: %d\n\n", ms.HeapAlloc, ms.HeapInuse, ms.HeapSys, ms.NumGC)

	var cpuBuf bytes.Buffer
	if err := pprof.StartCPUProfile(&cpuBuf); err == nil {
		timer := time.NewTimer(10 * time.Second)
		select {
		case <-r.Context().Done():
			timer.Stop()
			pprof.StopCPUProfile()
			return
		case <-timer.C:
		}
		pprof.StopCPUProfile()
	} else {
		fmt.Fprintf(&out, "=== 10s CPU PROFILE ERROR ===\n%v\n\n", err)
	}

	fmt.Fprintf(&out, "=== GOROUTINE STACKS (debug=1) ===\n")
	if p := pprof.Lookup("goroutine"); p != nil {
		_ = p.WriteTo(&out, 1)
	}
	fmt.Fprintf(&out, "\n=== HEAP PROFILE (debug=1) ===\n")
	if p := pprof.Lookup("heap"); p != nil {
		_ = p.WriteTo(&out, 1)
	}
	if cpuBuf.Len() > 0 {
		fmt.Fprintf(&out, "\n=== 10s CPU PROFILE (base64 pprof) ===\n")
		enc := base64.StdEncoding.EncodeToString(cpuBuf.Bytes())
		for i := 0; i < len(enc); i += 100 {
			end := min(i+100, len(enc))
			out.WriteString(enc[i:end])
			out.WriteByte('\n')
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="squisharr-server-profile.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out.Bytes())
}

type devAutoScaleNodeView struct {
	Hostname string `json:"hostname,omitempty"`
	scheduler.AutoScaleNodeSnapshot
}

func (s *Server) handleDevAutoScale(w http.ResponseWriter, r *http.Request) {
	if s.sched == nil {
		writeJSON(w, http.StatusOK, map[string]any{"nodes": []devAutoScaleNodeView{}})
		return
	}
	hostByID := map[string]string{"local": s.localNodeDisplayName()}
	if s.hub != nil {
		for _, rn := range s.hub.ListNodes() {
			if rn.Hostname != "" {
				hostByID[rn.NodeID] = rn.Hostname
			}
		}
	}
	snaps := s.sched.GetAutoScaleSnapshot()
	views := make([]devAutoScaleNodeView, 0, len(snaps))
	for _, sn := range snaps {
		views = append(views, devAutoScaleNodeView{
			Hostname:              hostByID[sn.NodeID],
			AutoScaleNodeSnapshot: sn,
		})
	}
	payload := map[string]any{
		"intelligent_queuing": s.sched.GetIntelligentQueuing(),
		"constants": map[string]any{
			"scale_up_cooldown_sec":   12,
			"scale_down_cooldown_sec": 6,
			"burn_reprobe_ttl_sec":    60,
			"burn_min_gain_ratio":     1.08,
		},
		"nodes": views,
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="squisharr-autoscale-weights.json"`)
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleDevAutoScaleReset(w http.ResponseWriter, _ *http.Request) {
	if s.sched != nil {
		if err := s.sched.ResetAutoScaleState(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
