package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/compiler"
	"github.com/crocokyle/Squisharr/internal/db"
	"github.com/crocokyle/Squisharr/internal/profile"
	"github.com/crocokyle/Squisharr/internal/progress"
	"github.com/crocokyle/Squisharr/internal/scheduler"
	"github.com/crocokyle/Squisharr/internal/testmode"
	"github.com/google/uuid"
)

func (s *Server) handleGetTestWorkers(w http.ResponseWriter, r *http.Request) {
	s.testMu.RLock()
	c := s.testWorkers
	paused := s.testPaused
	s.testMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"gpu":    c.GPU,
		"cpu":    c.CPU,
		"io":     c.IO,
		"paused": paused,
	})
}

func (s *Server) handleSetTestWorkers(w http.ResponseWriter, r *http.Request) {
	var counts scheduler.WorkerCounts
	if err := json.NewDecoder(r.Body).Decode(&counts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if counts.GPU < 0 {
		counts.GPU = 0
	}
	if counts.CPU < 0 {
		counts.CPU = 0
	}
	if counts.IO < 0 {
		counts.IO = 0
	}
	s.testMu.Lock()
	s.testWorkers = counts
	s.testMu.Unlock()
	if s.store != nil {
		_ = s.store.SaveWorkerSettings(true, counts.GPU, counts.CPU, counts.IO)
	}
	s.handleGetTestWorkers(w, r)
}

func (s *Server) handleSetTestWorkersPaused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	s.testMu.Lock()
	s.testPaused = req.Paused
	s.testMu.Unlock()
	s.handleGetTestWorkers(w, r)
}

func (s *Server) handleTestModeSignatures(w http.ResponseWriter, r *http.Request) {
	libID, err := strconv.ParseInt(r.URL.Query().Get("library_id"), 10, 64)
	if err != nil || libID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid library_id required"})
		return
	}
	files, err := s.store.ListMediaFilesByLibrary(libID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	uniqueCount, probedCount := testmode.CountUniqueSignatures(files)
	writeJSON(w, http.StatusOK, map[string]any{
		"library_id":        libID,
		"unique_signatures": uniqueCount,
		"probed_files":      probedCount,
	})
}

func (s *Server) handleTestModeRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID      int64   `json:"library_id"`
		ProfileID      int64   `json:"profile_id"`
		OutputDir      string  `json:"output_dir"`
		ExcludeFileIDs []int64 `json:"exclude_file_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.LibraryID == 0 || req.OutputDir == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "library_id and output_dir required"})
		return
	}
	lib, err := s.store.GetLibrary(req.LibraryID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "library not found"})
		return
	}
	profID := req.ProfileID
	if profID == 0 {
		profID = lib.ProfileID
	}
	prof, err := s.store.GetProfile(profID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "profile not found"})
		return
	}
	spec, err := profile.ParseSpec(prof.ConfigJSON)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	files, err := s.store.ListMediaFilesByLibrary(lib.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	uniqueCount, _ := testmode.CountUniqueSignatures(files)
	candidates := testmode.SelectOnePerSignature(files, req.ExcludeFileIDs)
	if len(candidates) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"queued": 0, "selected_file_ids": []int64{}, "unique_signatures": uniqueCount})
		return
	}
	if err := os.MkdirAll(req.OutputDir, 0o755); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	type queuedSample struct {
		cand     testmode.Candidate
		job      *db.Job
		diff     profile.DiffResult
		outPath  string
		compiled compiler.CompiledCommand
		skip     bool
	}
	var batch []queuedSample
	selectedIDs := make([]int64, 0, len(candidates))

	for _, c := range candidates {
		selectedIDs = append(selectedIDs, c.File.ID)
		diff := profile.Evaluate(spec, &c.Probe, c.File.Path)
		base := strings.TrimSuffix(filepath.Base(c.File.Path), filepath.Ext(c.File.Path))
		ext := diff.TargetContainer
		if ext == "" {
			ext = strings.TrimPrefix(filepath.Ext(c.File.Path), ".")
		}
		outPath := filepath.Join(req.OutputDir, fmt.Sprintf("%s.test.%s", base, ext))
		diffBytes, _ := json.Marshal(diff.Tasks)

		if diff.Compliant {
			now := time.Now().UTC()
			outSize := c.File.SizeBytes
			j := &db.Job{
				ID:                uuid.NewString(),
				FileID:            c.File.ID,
				LibraryID:         lib.ID,
				IsTest:            true,
				NodeID:            "test-mode",
				WorkerType:        db.WorkerIO,
				ProfileVersion:    prof.Version,
				TaskDiffJSON:      string(diffBytes),
				FFmpegCommand:     "(Already compliant â€” no transcode needed)",
				Status:            db.JobStatusSuccess,
				OriginalSizeBytes: c.File.SizeBytes,
				OutputSizeBytes:   &outSize,
				QueuedAt:          now,
				StartedAt:         &now,
				FinishedAt:        &now,
			}
			_ = s.store.CreateJob(j)
			batch = append(batch, queuedSample{cand: c, job: j, skip: true})
			continue
		}

		compiled := compiler.Compile(diff, spec, &c.Probe, s.encoder, c.File.Path, outPath)
		j := &db.Job{
			ID:                uuid.NewString(),
			FileID:            c.File.ID,
			LibraryID:         lib.ID,
			IsTest:            true,
			NodeID:            "test-mode",
			WorkerType:        compiled.WorkerType,
			ProfileVersion:    prof.Version,
			TaskDiffJSON:      string(diffBytes),
			FFmpegCommand:     "ffmpeg " + strings.Join(compiled.Args, " "),
			Status:            db.JobStatusQueued,
			OriginalSizeBytes: c.File.SizeBytes,
			QueuedAt:          time.Now().UTC(),
		}
		if err := s.store.CreateJob(j); err == nil {
			batch = append(batch, queuedSample{cand: c, job: j, diff: diff, outPath: outPath, compiled: compiled})
		}
	}

	testCtx, testCancel := context.WithCancel(context.Background())
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
	}
	s.testCancel = testCancel
	s.testRunning = true
	s.testMu.Unlock()

	// Execute test jobs concurrently respecting siloed Test Mode worker counts & pause state.
	go func() {
		defer func() {
			s.testMu.Lock()
			s.testRunning = false
			s.testCancel = nil
			s.testMu.Unlock()
			testCancel()
		}()

		var wg sync.WaitGroup
		var activeMu sync.Mutex
		activeCounts := map[db.WorkerType]int{}
		pending := make([]queuedSample, 0, len(batch))
		for _, item := range batch {
			if !item.skip {
				pending = append(pending, item)
			}
		}

		for len(pending) > 0 {
			if testCtx.Err() != nil {
				break
			}
			s.testMu.RLock()
			paused := s.testPaused
			limits := s.testWorkers
			s.testMu.RUnlock()

			if paused {
				time.Sleep(500 * time.Millisecond)
				continue
			}

			limitFor := func(wt db.WorkerType) int {
				switch wt {
				case db.WorkerGPU:
					return limits.GPU
				case db.WorkerCPU:
					return limits.CPU
				default:
					return limits.IO
				}
			}

			launchItem := func(it queuedSample, slot db.WorkerType, forceCPU bool) {
				wg.Add(1)
				go func(it queuedSample, slot db.WorkerType, forceCPU bool) {
					defer wg.Done()
					defer func() {
						activeMu.Lock()
						activeCounts[slot]--
						activeMu.Unlock()
					}()

					if forceCPU {
						it.compiled = compiler.Compile(it.diff, spec, &it.cand.Probe, compiler.CPUProvider{}, it.cand.File.Path, it.outPath)
						it.job.FFmpegCommand = "ffmpeg " + strings.Join(it.compiled.Args, " ")
					}
					it.job.WorkerType = slot

					start := time.Now().UTC()
					it.job.Status = db.JobStatusRunning
					it.job.StartedAt = &start
					_ = s.store.MarkJobStartedWithWorker(it.job.ID, start, slot)

					var logBuf strings.Builder
					fmt.Fprintf(&logBuf, "[test-mode] job_id=%s signature=%s worker=%s pipeline=%s\n", it.job.ID, it.cand.Signature.Key(), slot, it.compiled.PipelineMode)
					fmt.Fprintf(&logBuf, "[test-mode] command=%s\n", it.job.FFmpegCommand)

					jobCtx, jobCancel := context.WithCancel(testCtx)
					s.testMu.Lock()
					s.testJobCancels[it.job.ID] = jobCancel
					s.testMu.Unlock()
					defer func() {
						jobCancel()
						s.testMu.Lock()
						delete(s.testJobCancels, it.job.ID)
						s.testMu.Unlock()
					}()

					cmd := exec.CommandContext(jobCtx, "ffmpeg", it.compiled.Args...)
					var stdoutBuf, stderrBuf bytes.Buffer
					cmd.Stdout = &stdoutBuf
					cmd.Stderr = progress.NewStderrWriter(s.sched.Tracker, it.job.ID, it.cand.Probe.DurationSeconds(), &stderrBuf)

					runErr := cmd.Run()
					if s.sched != nil && s.sched.Tracker != nil {
						s.sched.Tracker.Delete(it.job.ID)
					}
					exitCode := 0
					if cmd.ProcessState != nil {
						exitCode = cmd.ProcessState.ExitCode()
					}
					it.job.ExitCode = &exitCode

					logBuf.WriteString("--- FFMPEG STDOUT ---\n")
					logBuf.WriteString(stdoutBuf.String())
					logBuf.WriteString("\n--- FFMPEG STDERR ---\n")
					logBuf.WriteString(stderrBuf.String())

					finished := time.Now().UTC()
					it.job.FinishedAt = &finished
					it.job.DurationMS = finished.Sub(start).Milliseconds()

					if jobCtx.Err() != nil && testCtx.Err() == nil {
						_ = os.Remove(it.outPath)
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = "cancelled by user"
					} else if runErr != nil {
						_ = os.Remove(it.outPath)
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = fmt.Sprintf("ffmpeg exited with code %d: %v", exitCode, runErr)
					} else if info, err := os.Stat(it.outPath); err != nil {
						it.job.Status = db.JobStatusFailed
						it.job.ErrorSummary = fmt.Sprintf("output missing: %v", err)
					} else {
						outSize := info.Size()
						it.job.OutputSizeBytes = &outSize
						it.job.Status = db.JobStatusSuccess
						fmt.Fprintf(&logBuf, "\n[test-mode] output=%s original=%d output=%d\n", it.outPath, it.job.OriginalSizeBytes, outSize)
					}

					if s.logStore != nil {
						if relPath, logSize, err := s.logStore.WriteJobLog(it.job.ID, logBuf.String()); err == nil {
							it.job.LogPath = relPath
							it.job.LogSizeBytes = logSize
						}
					}
					_ = s.store.UpdateJobCompletion(it.job)
				}(it, slot, forceCPU)
			}

			tryClaim := func(slot db.WorkerType) bool {
				activeMu.Lock()
				defer activeMu.Unlock()
				if activeCounts[slot] >= limitFor(slot) {
					return false
				}
				activeCounts[slot]++
				return true
			}

			dispatched := false
			afterPass1 := make([]queuedSample, 0, len(pending))
			// Pass 1: Dispatch native jobs to their matching worker type.
			for _, item := range pending {
				if testCtx.Err() != nil {
					break
				}
				if tryClaim(item.job.WorkerType) {
					dispatched = true
					launchItem(item, item.job.WorkerType, false)
					continue
				}
				afterPass1 = append(afterPass1, item)
			}

			// Pass 2: Overflow fill-in only when a worker type has no native jobs remaining.
			hasNativeQueued := map[db.WorkerType]bool{}
			for _, item := range afterPass1 {
				hasNativeQueued[item.job.WorkerType] = true
			}
			remaining := make([]queuedSample, 0, len(afterPass1))
			for _, item := range afterPass1 {
				if testCtx.Err() != nil {
					break
				}
				allowCPU, allowGPU := s.sched.GetLocalOverflow()
				testSchedSpec := profile.SchedulingSpec{AllowCPUForGPU: allowCPU, AllowGPUForCPU: allowGPU}
				if slot, forceCPU, ok := scheduler.PickOverflowSlot(item.job.WorkerType, testSchedSpec, hasNativeQueued[db.WorkerCPU], hasNativeQueued[db.WorkerGPU]); ok {
					if tryClaim(slot) {
						dispatched = true
						launchItem(item, slot, forceCPU)
						continue
					}
				}
				remaining = append(remaining, item)
			}
			pending = remaining
			if !dispatched && len(pending) > 0 {
				time.Sleep(300 * time.Millisecond)
			}
		}
		wg.Wait()
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"queued":            len(batch),
		"selected_file_ids": selectedIDs,
		"unique_signatures": uniqueCount,
	})
}

func (s *Server) runQueuedTestJobs(jobIDs []string) {
	if len(jobIDs) == 0 {
		return
	}
	// Re-run queued test jobs by parsing their stored FFmpegCommand args.
	testCtx, testCancel := context.WithCancel(context.Background())
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
	}
	s.testCancel = testCancel
	s.testRunning = true
	s.testMu.Unlock()

	defer func() {
		s.testMu.Lock()
		s.testRunning = false
		s.testCancel = nil
		s.testMu.Unlock()
		testCancel()
	}()

	jobs, err := s.store.ListEnrichedJobsByStatus(db.JobStatusQueued, true, 200)
	if err != nil {
		return
	}
	wanted := make(map[string]bool, len(jobIDs))
	for _, id := range jobIDs {
		wanted[id] = true
	}

	for _, ej := range jobs {
		if !wanted[ej.ID] || testCtx.Err() != nil {
			continue
		}
		args := strings.Fields(strings.TrimPrefix(ej.FFmpegCommand, "ffmpeg "))
		if len(args) == 0 {
			continue
		}
		outPath := args[len(args)-1]
		start := time.Now().UTC()
		_ = s.store.MarkJobStarted(ej.ID, start)

		jobCtx, jobCancel := context.WithCancel(testCtx)
		s.testMu.Lock()
		s.testJobCancels[ej.ID] = jobCancel
		s.testMu.Unlock()

		cmd := exec.CommandContext(jobCtx, "ffmpeg", args...)
		var stdoutBuf, stderrBuf bytes.Buffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = progress.NewStderrWriter(s.sched.Tracker, ej.ID, 0, &stderrBuf)
		runErr := cmd.Run()

		jobCancel()
		s.testMu.Lock()
		delete(s.testJobCancels, ej.ID)
		s.testMu.Unlock()
		if s.sched != nil && s.sched.Tracker != nil {
			s.sched.Tracker.Delete(ej.ID)
		}

		exitCode := 0
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		ej.Job.ExitCode = &exitCode
		finished := time.Now().UTC()
		ej.Job.StartedAt = &start
		ej.Job.FinishedAt = &finished
		ej.Job.DurationMS = finished.Sub(start).Milliseconds()

		if jobCtx.Err() != nil && testCtx.Err() == nil {
			_ = os.Remove(outPath)
			ej.Job.Status = db.JobStatusFailed
			ej.Job.ErrorSummary = "cancelled by user"
		} else if runErr != nil {
			_ = os.Remove(outPath)
			ej.Job.Status = db.JobStatusFailed
			ej.Job.ErrorSummary = fmt.Sprintf("ffmpeg exited with code %d: %v", exitCode, runErr)
		} else if info, err := os.Stat(outPath); err == nil {
			sz := info.Size()
			ej.Job.OutputSizeBytes = &sz
			ej.Job.Status = db.JobStatusSuccess
		}
		_ = s.store.UpdateJobCompletion(&ej.Job)
	}
}

func (s *Server) handleTestModeStop(w http.ResponseWriter, r *http.Request) {
	s.testMu.Lock()
	if s.testCancel != nil {
		s.testCancel()
		s.testCancel = nil
	}
	s.testRunning = false
	s.testMu.Unlock()

	stoppedCount, err := s.store.StopTestJobs()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": true, "stopped_jobs": stoppedCount})
}

func (s *Server) handleTestModeClear(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearTestJobs(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) handleSampleLibraryStatus(w http.ResponseWriter, r *http.Request) {
	s.sampleLibMu.RLock()
	prog := s.sampleLibProg
	s.sampleLibMu.RUnlock()
	writeJSON(w, http.StatusOK, prog)
}

func (s *Server) handleGenerateSampleLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir         string `json:"dir"`
		DurationSec int    `json:"duration_sec"`
		TotalCount  int    `json:"total_count"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Dir) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "dir is required"})
		return
	}
	dir := strings.TrimSpace(req.Dir)
	durationSec := req.DurationSec
	if durationSec <= 0 {
		durationSec = 1800
	}
	totalCount := req.TotalCount
	if totalCount <= 0 {
		totalCount = 240
	}

	s.sampleLibMu.Lock()
	if s.sampleLibProg.Running {
		s.sampleLibMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sample library generation already running"})
		return
	}
	s.sampleLibProg = testmode.SampleLibraryProgress{
		Running: true,
		Dir:     dir,
		Total:   totalCount,
	}
	prog := s.sampleLibProg
	s.sampleLibMu.Unlock()

	go func() {
		created, err := testmode.GenerateSampleLibrary(context.Background(), testmode.SampleLibraryOptions{
			OutDir:      dir,
			DurationSec: durationSec,
			TotalCount:  totalCount,
			MaxParallel: 6,
		}, func(completed, total int) {
			s.sampleLibMu.Lock()
			s.sampleLibProg.Completed = completed
			s.sampleLibProg.Total = total
			s.sampleLibMu.Unlock()
		})
		s.sampleLibMu.Lock()
		s.sampleLibProg.Running = false
		s.sampleLibProg.Completed = created
		if err != nil {
			s.sampleLibProg.Error = err.Error()
		} else {
			s.sampleLibProg.Error = ""
		}
		s.sampleLibMu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, prog)
}
