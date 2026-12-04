package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/scanner"
	"github.com/crocokyle/Squisharr/internal/version"
)

type exportedLibrarySignature struct {
	Signature       string              `json:"signature"`
	Count           int                 `json:"count"`
	Libraries       []string            `json:"libraries"`
	SamplePath      string              `json:"sample_path"`
	Extension       string              `json:"extension"`
	SampleSizeBytes int64               `json:"sample_size_bytes"`
	Probe           scanner.ProbeResult `json:"probe"`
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

func (s *Server) handleExportLibrarySignatures(w http.ResponseWriter, r *http.Request) {
	files, err := s.store.ListAllMediaFilesWithLibrary()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	byKey := make(map[string]*exportedLibrarySignature)
	libSeen := make(map[string]map[string]bool)
	var order []string
	totalProbed := 0

	for _, f := range files {
		var probe scanner.ProbeResult
		if err := json.Unmarshal([]byte(f.FFprobeJSON), &probe); err != nil {
			continue
		}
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

	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="squisharr-library-signatures.json"`)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"version":      version.Version,
		"total_files":  totalProbed,
		"unique_count": len(signatures),
		"signatures":   signatures,
	})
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
