package testmode

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// SampleLibraryOptions configures sample media library generation, mirroring scripts/regen-test-library.ps1.
type SampleLibraryOptions struct {
	OutDir      string
	DurationSec int
	TotalCount  int
	MaxParallel int
	FFmpegPath  string
}

// SampleLibraryProgress reports the current state of sample library generation.
type SampleLibraryProgress struct {
	Running   bool   `json:"running"`
	Dir       string `json:"dir"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
	Error     string `json:"error,omitempty"`
}

const (
	srtTemplate = `1
00:00:01,000 --> 00:00:05,000
Squisharr Test Subtitle Line 1

2
00:15:00,000 --> 00:15:05,000
Squisharr Test Subtitle Line 2
`
	assTemplate = `[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Arial,36,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:01.00,0:00:05.00,Default,,0,0,0,,Squisharr ASS Subtitle
`
)

type sampleTemplate struct {
	Name string
	Args []string
}

func buildSampleTemplates(outDir string, durationSec int, useNVENC bool) []sampleTemplate {
	dur := fmt.Sprintf("%d", durationSec)
	srtPath := filepath.Join(outDir, "_sub_template.srt")
	assPath := filepath.Join(outDir, "_sub_template.ass")

	h264Enc := []string{"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "1500k"}
	h264Enc1400 := []string{"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "1400k"}
	hevcEnc2000 := []string{"-c:v", "libx265", "-preset", "ultrafast", "-b:v", "2000k"}
	hevcEnc1200 := []string{"-c:v", "libx265", "-preset", "ultrafast", "-b:v", "1200k"}
	hevcEnc900 := []string{"-c:v", "libx265", "-preset", "ultrafast", "-b:v", "900k"}
	if useNVENC {
		h264Enc = []string{"-c:v", "h264_nvenc", "-preset", "p1", "-b:v", "1500k"}
		h264Enc1400 = []string{"-c:v", "h264_nvenc", "-preset", "p1", "-b:v", "1400k"}
		hevcEnc2000 = []string{"-c:v", "hevc_nvenc", "-preset", "p1", "-b:v", "2000k"}
		hevcEnc1200 = []string{"-c:v", "hevc_nvenc", "-preset", "p1", "-b:v", "1200k"}
		hevcEnc900 = []string{"-c:v", "hevc_nvenc", "-preset", "p1", "-b:v", "900k"}
	}

	out := func(name string) string { return filepath.Join(outDir, name) }
	args := func(parts ...[]string) []string {
		var res []string
		for _, p := range parts {
			res = append(res, p...)
		}
		return res
	}

	return []sampleTemplate{
		// GPU tasks
		{
			Name: "gpu-01-1080p-h264-aac-eng-srt.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				h264Enc,
				[]string{"-c:a", "aac", "-b:a", "128k", "-c:s", "srt", "-metadata:s:a:0", "language=eng", "-metadata:s:s:0", "language=eng", out("gpu-01-1080p-h264-aac-eng-srt.mkv")},
			),
		},
		{
			Name: "gpu-02-720p-mpeg4-mp3-spa.avi",
			Args: []string{"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=520:sample_rate=44100:duration=" + dur, "-c:v", "mpeg4", "-q:v", "8", "-c:a", "libmp3lame", "-b:a", "128k", "-metadata:s:a:0", "language=spa", out("gpu-02-720p-mpeg4-mp3-spa.avi")},
		},
		{
			Name: "gpu-03-2160p-hevc-hdr-eac3-eng-jpn.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=3840x2160:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:a:0", "-map", "3:s:0"},
				hevcEnc2000,
				[]string{"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc", "-c:a", "eac3", "-b:a", "192k", "-c:s", "srt", "-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=jpn", "-metadata:s:s:0", "language=eng", out("gpu-03-2160p-hevc-hdr-eac3-eng-jpn.mkv")},
			),
		},
		{
			Name: "gpu-04-1080p-vp9-opus-deu.webm",
			Args: []string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000:duration=" + dur, "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-b:v", "800k", "-c:a", "libopus", "-b:a", "96k", "-metadata:s:a:0", "language=deu", out("gpu-04-1080p-vp9-opus-deu.webm")},
		},
		{
			Name: "gpu-05-1080p-h264-flac-jpn-ass.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=490:sample_rate=48000:duration=" + dur, "-i", assPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				h264Enc1400,
				[]string{"-c:a", "flac", "-c:s", "ass", "-metadata:s:a:0", "language=jpn", "-metadata:s:s:0", "language=eng", out("gpu-05-1080p-h264-flac-jpn-ass.mkv")},
			),
		},

		// CPU tasks
		{
			Name: "cpu-01-1080p-hevc-ac3-6ch-eng-srt.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				hevcEnc1200,
				[]string{"-c:a", "ac3", "-ac", "6", "-b:a", "384k", "-c:s", "srt", "-metadata:s:a:0", "language=eng", "-metadata:s:s:0", "language=eng", out("cpu-01-1080p-hevc-ac3-6ch-eng-srt.mkv")},
			),
		},
		{
			Name: "cpu-02-1080p-hevc-flac-jpn-ass.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=480:sample_rate=48000:duration=" + dur, "-i", assPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				hevcEnc1200,
				[]string{"-c:a", "flac", "-c:s", "ass", "-metadata:s:a:0", "language=jpn", "-metadata:s:s:0", "language=eng", out("cpu-02-1080p-hevc-flac-jpn-ass.mkv")},
			),
		},
		{
			Name: "cpu-03-720p-hevc-opus-eng-fra.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=500:sample_rate=48000:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=600:sample_rate=48000:duration=" + dur, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:a:0"},
				hevcEnc900,
				[]string{"-c:a", "libopus", "-b:a", "128k", "-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=fra", out("cpu-03-720p-hevc-opus-eng-fra.mkv")},
			),
		},
		{
			Name: "cpu-04-720p-hevc-mp3-eng.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=540:sample_rate=44100:duration=" + dur},
				hevcEnc900,
				[]string{"-c:a", "libmp3lame", "-b:a", "128k", "-metadata:s:a:0", "language=eng", out("cpu-04-720p-hevc-mp3-eng.mkv")},
			),
		},
		{
			Name: "cpu-05-1080p-hevc-eac3-jpn-srt.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=390:sample_rate=48000:duration=" + dur, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				hevcEnc1200,
				[]string{"-c:a", "eac3", "-b:a", "256k", "-c:s", "srt", "-metadata:s:a:0", "language=jpn", "-metadata:s:s:0", "language=jpn", out("cpu-05-1080p-hevc-eac3-jpn-srt.mkv")},
			),
		},

		// I/O tasks
		{
			Name: "io-01-1080p-hevc-aac-movtext-remux.mp4",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0"},
				hevcEnc1200,
				[]string{"-tag:v", "hvc1", "-c:a", "aac", "-b:a", "128k", "-c:s", "mov_text", "-metadata:s:a:0", "language=eng", "-metadata:s:s:0", "language=eng", "-movflags", "+faststart", out("io-01-1080p-hevc-aac-movtext-remux.mp4")},
			),
		},
		{
			Name: "io-02-720p-hevc-aac-remux.mov",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=460:sample_rate=48000:duration=" + dur},
				hevcEnc900,
				[]string{"-tag:v", "hvc1", "-c:a", "aac", "-b:a", "128k", "-metadata:s:a:0", "language=eng", out("io-02-720p-hevc-aac-remux.mov")},
			),
		},
		{
			Name: "io-03-1080p-hevc-aac-multilang-audio.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=550:sample_rate=48000:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000:duration=" + dur, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:a:0", "-map", "3:a:0"},
				hevcEnc1200,
				[]string{"-c:a", "aac", "-b:a", "128k", "-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=spa", "-metadata:s:a:2", "language=fra", out("io-03-1080p-hevc-aac-multilang-audio.mkv")},
			),
		},
		{
			Name: "io-04-1080p-hevc-aac-multilang-subs.mkv",
			Args: args(
				[]string{"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=2:duration=" + dur, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=" + dur, "-i", srtPath, "-i", srtPath, "-i", srtPath, "-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0", "-map", "3:s:0", "-map", "4:s:0"},
				hevcEnc1200,
				[]string{"-c:a", "aac", "-b:a", "128k", "-c:s", "srt", "-metadata:s:a:0", "language=eng", "-metadata:s:s:0", "language=eng", "-metadata:s:s:1", "language=spa", "-metadata:s:s:2", "language=fra", out("io-04-1080p-hevc-aac-multilang-subs.mkv")},
			),
		},
	}
}

func nvencUsable(ctx context.Context, ffmpegPath string) bool {
	out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-encoders").Output()
	if err != nil {
		return false
	}
	s := string(out)
	if !strings.Contains(s, "h264_nvenc") || !strings.Contains(s, "hevc_nvenc") {
		return false
	}
	// Verify CUDA/NVENC actually works on this host (not just compiled in).
	testCmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=128x128:d=0.1", "-c:v", "h264_nvenc", "-f", "null", "-")
	return testCmd.Run() == nil
}

// GenerateSampleLibrary cleans outDir, creates Movies/TV/Anime subdirectories,
// generates the 14 GPU/CPU/IO base templates in parallel using ffmpeg, and duplicates them up to TotalCount.
func GenerateSampleLibrary(ctx context.Context, opts SampleLibraryOptions, onProgress func(completed, total int)) (int, error) {
	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		return 0, fmt.Errorf("library directory is required")
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return 0, fmt.Errorf("resolve directory: %w", err)
	}
	if absOut == "/" || absOut == filepath.VolumeName(absOut)+string(os.PathSeparator) {
		return 0, fmt.Errorf("refusing to clean root directory %q", absOut)
	}

	durationSec := opts.DurationSec
	if durationSec <= 0 {
		durationSec = 1800
	}
	totalCount := opts.TotalCount
	if totalCount <= 0 {
		totalCount = 240
	}
	maxParallel := opts.MaxParallel
	if maxParallel <= 0 {
		maxParallel = 6
	}
	ffmpegPath := opts.FFmpegPath
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}

	// Clean existing entries inside absOut without removing absOut itself (which may be a mount point).
	if entries, err := os.ReadDir(absOut); err == nil {
		for _, e := range entries {
			if rmErr := os.RemoveAll(filepath.Join(absOut, e.Name())); rmErr != nil {
				return 0, fmt.Errorf("clean existing entry %s: %w", e.Name(), rmErr)
			}
		}
	} else if os.IsNotExist(err) {
		if mkErr := os.MkdirAll(absOut, 0o755); mkErr != nil {
			return 0, fmt.Errorf("create output directory: %w", mkErr)
		}
	} else {
		return 0, fmt.Errorf("read output directory: %w", err)
	}

	subdirs := []string{"Movies", "TV", "Anime"}
	for _, sub := range subdirs {
		if err := os.MkdirAll(filepath.Join(absOut, sub), 0o755); err != nil {
			return 0, fmt.Errorf("create subdir %s: %w", sub, err)
		}
	}

	srtPath := filepath.Join(absOut, "_sub_template.srt")
	assPath := filepath.Join(absOut, "_sub_template.ass")
	if err := os.WriteFile(srtPath, []byte(srtTemplate), 0o644); err != nil {
		return 0, fmt.Errorf("write srt template: %w", err)
	}
	if err := os.WriteFile(assPath, []byte(assTemplate), 0o644); err != nil {
		return 0, fmt.Errorf("write ass template: %w", err)
	}
	defer func() {
		_ = os.Remove(srtPath)
		_ = os.Remove(assPath)
	}()

	useNVENC := nvencUsable(ctx, ffmpegPath)
	templates := buildSampleTemplates(absOut, durationSec, useNVENC)
	if totalCount < len(templates) {
		templates = templates[:totalCount]
	}

	if onProgress != nil {
		onProgress(0, totalCount)
	}

	sem := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	completed := 0

	for _, tpl := range templates {
		wg.Add(1)
		go func(t sampleTemplate) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				mu.Unlock()
				return
			}

			ffArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, t.Args...)
			cmd := exec.CommandContext(ctx, ffmpegPath, ffArgs...)
			if out, err := cmd.CombinedOutput(); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("template %s failed: %v (%s)", t.Name, err, strings.TrimSpace(string(out)))
				}
				mu.Unlock()
				return
			}

			mu.Lock()
			completed++
			cur := completed
			mu.Unlock()
			if onProgress != nil {
				onProgress(cur, totalCount)
			}
		}(tpl)
	}
	wg.Wait()

	if firstErr != nil {
		return completed, firstErr
	}

	baseFiles := make([]string, len(templates))
	for i, tpl := range templates {
		baseFiles[i] = filepath.Join(absOut, tpl.Name)
	}

	created := len(baseFiles)
	idx := 1
	for created < totalCount {
		for _, src := range baseFiles {
			if created >= totalCount {
				break
			}
			if ctx.Err() != nil {
				return created, ctx.Err()
			}
			sub := subdirs[idx%len(subdirs)]
			base := filepath.Base(src)
			ext := filepath.Ext(base)
			nameNoExt := strings.TrimSuffix(base, ext)
			dest := filepath.Join(absOut, sub, fmt.Sprintf("%03d-%s%s", idx, nameNoExt, ext))
			if err := copyFile(src, dest); err != nil {
				return created, fmt.Errorf("duplicate %s: %w", dest, err)
			}
			created++
			idx++
			if onProgress != nil && (created%20 == 0 || created == totalCount) {
				onProgress(created, totalCount)
			}
		}
	}

	return created, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
