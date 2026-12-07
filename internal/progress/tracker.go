package progress

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Info holds live transcode metrics parsed from FFmpeg stderr.
type Info struct {
	Percent            float64 `json:"progress_percent"`
	FPS                float64 `json:"fps"`
	Speed              string  `json:"speed"`
	OutTimeSec         float64 `json:"out_time_sec"`
	ETASec             float64 `json:"eta_sec"`
	CurrentSizeBytes   int64   `json:"current_size_bytes,omitempty"`
	ProjectedSizeBytes int64   `json:"projected_size_bytes,omitempty"`
	ExtraETASec        float64 `json:"-"`
	Stage              string  `json:"stage,omitempty"`
	Bottleneck         string  `json:"bottleneck,omitempty"`
}

// Tracker stores thread-safe live progress for currently running jobs.
type Tracker struct {
	mu   sync.RWMutex
	jobs map[string]Info
}

// NewTracker creates a Tracker.
func NewTracker() *Tracker {
	return &Tracker{jobs: make(map[string]Info)}
}

// Set updates live progress for jobID, preserving Stage and ExtraETASec when omitted.
func (t *Tracker) Set(jobID string, info Info) {
	t.mu.Lock()
	if prev, ok := t.jobs[jobID]; ok {
		if info.Stage == "" {
			info.Stage = prev.Stage
		}
		if info.ExtraETASec == 0 {
			info.ExtraETASec = prev.ExtraETASec
		}
		if info.Bottleneck == "" {
			info.Bottleneck = prev.Bottleneck
		}
		if info.CurrentSizeBytes == 0 {
			info.CurrentSizeBytes = prev.CurrentSizeBytes
		}
		if info.ProjectedSizeBytes == 0 {
			info.ProjectedSizeBytes = prev.ProjectedSizeBytes
		}
	}
	if info.ExtraETASec > 0 && info.ETASec > 0 {
		info.ETASec += info.ExtraETASec
	}
	t.jobs[jobID] = info
	t.mu.Unlock()
}

// SetExtraETA sets the post-transcode ETA (in seconds) added to transcode ETAs.
func (t *Tracker) SetExtraETA(jobID string, extraETASec float64) {
	t.mu.Lock()
	info := t.jobs[jobID]
	info.ExtraETASec = extraETASec
	t.jobs[jobID] = info
	t.mu.Unlock()
}

// SetStage updates only the active stage label for jobID while preserving progress metrics.
func (t *Tracker) SetStage(jobID, stage string) {
	t.mu.Lock()
	info := t.jobs[jobID]
	info.Stage = stage
	if stage != "Transcoding" {
		info.Bottleneck = ""
	}
	t.jobs[jobID] = info
	t.mu.Unlock()
}

// SetStageProgress updates the active stage label, percent, and total ETA for jobID.
func (t *Tracker) SetStageProgress(jobID, stage string, percent, etaSec float64) {
	t.mu.Lock()
	info := t.jobs[jobID]
	info.Stage = stage
	info.Percent = percent
	info.ETASec = etaSec
	if stage != "Transcoding" {
		info.Bottleneck = ""
	}
	t.jobs[jobID] = info
	t.mu.Unlock()
}

// SetBottleneck sets the live bottleneck ("gpu", "cpu", "io") for jobID.
func (t *Tracker) SetBottleneck(jobID, bottleneck string) {
	t.mu.Lock()
	info := t.jobs[jobID]
	info.Bottleneck = bottleneck
	t.jobs[jobID] = info
	t.mu.Unlock()
}

// Get returns the current live progress for jobID, if any.
func (t *Tracker) Get(jobID string) (Info, bool) {
	t.mu.RLock()
	info, ok := t.jobs[jobID]
	t.mu.RUnlock()
	return info, ok
}

// Snapshot returns a shallow copy of all active job progress entries.
func (t *Tracker) Snapshot() map[string]Info {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]Info, len(t.jobs))
	for k, v := range t.jobs {
		out[k] = v
	}
	return out
}

// Delete removes jobID once execution completes.
func (t *Tracker) Delete(jobID string) {
	t.mu.Lock()
	delete(t.jobs, jobID)
	t.mu.Unlock()
}

// NewStderrWriter returns an io.Writer that captures all FFmpeg stderr into buf
// while simultaneously parsing live progress lines into tracker.
func NewStderrWriter(tracker *Tracker, jobID string, totalDurationSec float64, buf *bytes.Buffer) io.Writer {
	return &stderrWriter{
		tracker:          tracker,
		jobID:            jobID,
		totalDurationSec: totalDurationSec,
		buf:              buf,
	}
}

type stderrWriter struct {
	tracker          *Tracker
	jobID            string
	totalDurationSec float64
	buf              *bytes.Buffer
	partial          []byte
}

func (w *stderrWriter) Write(p []byte) (int, error) {
	if w.buf != nil {
		w.buf.Write(p)
	}
	if w.tracker == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		idx := bytes.IndexAny(w.partial, "\r\n")
		if idx < 0 {
			break
		}
		line := string(w.partial[:idx])
		w.partial = w.partial[idx+1:]
		if info, ok := ParseFFmpegLine(line, w.totalDurationSec); ok {
			w.tracker.Set(w.jobID, info)
		}
	}
	return len(p), nil
}

var (
	reFPS   = regexp.MustCompile(`fps=\s*([0-9.]+)`)
	reSize  = regexp.MustCompile(`(?:L?size)=\s*([0-9.]+)\s*(KiB|kB|MiB|MB|GiB|GB|B)`)
	reTime  = regexp.MustCompile(`time=\s*([0-9]+):([0-9]+):([0-9.]+)`)
	reSpeed = regexp.MustCompile(`speed=\s*([0-9.]+x)`)
)

// ParseFFmpegLine extracts FPS, elapsed media time, percentage, and speed from an FFmpeg stderr progress chunk.
func ParseFFmpegLine(line string, totalDurationSec float64) (Info, bool) {
	var info Info
	matched := false

	if m := reFPS.FindStringSubmatch(line); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			info.FPS = v
			matched = true
		}
	}
	if m := reSize.FindStringSubmatch(line); len(m) == 3 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v >= 0 {
			mult := 1.0
			switch m[2] {
			case "KiB":
				mult = 1024
			case "kB":
				mult = 1000
			case "MiB":
				mult = 1024 * 1024
			case "MB":
				mult = 1000 * 1000
			case "GiB":
				mult = 1024 * 1024 * 1024
			case "GB":
				mult = 1000 * 1000 * 1000
			}
			info.CurrentSizeBytes = int64(v * mult)
			matched = true
		}
	}
	if m := reTime.FindStringSubmatch(line); len(m) == 4 {
		h, _ := strconv.ParseFloat(m[1], 64)
		min, _ := strconv.ParseFloat(m[2], 64)
		sec, _ := strconv.ParseFloat(m[3], 64)
		info.OutTimeSec = h*3600 + min*60 + sec
		matched = true
		if totalDurationSec > 0 {
			pct := (info.OutTimeSec / totalDurationSec) * 100.0
			if pct < 0 {
				pct = 0
			}
			if pct > 99.9 {
				pct = 99.9
			}
			info.Percent = pct
		}
	}
	if m := reSpeed.FindStringSubmatch(line); len(m) == 2 {
		info.Speed = strings.TrimSpace(m[1])
		matched = true
		if totalDurationSec > 0 && info.OutTimeSec >= 0 && totalDurationSec > info.OutTimeSec {
			if spd, err := strconv.ParseFloat(strings.TrimSuffix(info.Speed, "x"), 64); err == nil && spd > 0 {
				info.ETASec = (totalDurationSec - info.OutTimeSec) / spd
			}
		}
	}
	if info.CurrentSizeBytes > 0 && info.OutTimeSec > 1.0 && totalDurationSec > 0 && info.Percent >= 2.0 {
		info.ProjectedSizeBytes = int64(float64(info.CurrentSizeBytes) / info.OutTimeSec * totalDurationSec)
	}
	return info, matched
}
