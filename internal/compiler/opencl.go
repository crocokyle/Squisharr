package compiler

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	openclProbeW = 128
	openclProbeH = 72
)

// ProbeOpenCLTonemap verifies at runtime that ffmpeg supports OpenCL hardware init
// and tonemap_opencl without stderr errors or color-channel corruption.
func ProbeOpenCLTonemap(ctx context.Context, ffmpegPath string) bool {
	ok, _ := ProbeOpenCLTonemapWithReason(ctx, ffmpegPath)
	return ok
}

// ProbeOpenCLTonemapWithReason runs the OpenCL tonemap probe and returns a diagnostic reason on failure.
func ProbeOpenCLTonemapWithReason(ctx context.Context, ffmpegPath string) (bool, string) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(pCtx, ffmpegPath,
		"-hide_banner",
		"-v", "error",
		"-init_hw_device", "opencl=ocl:0",
		"-filter_hw_device", "ocl",
		"-f", "lavfi",
		"-i", fmt.Sprintf("color=c=0x808080:s=%dx%d:d=0.1,format=yuv420p10le", openclProbeW, openclProbeH),
		"-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,hwupload,tonemap_opencl=tonemap=hable:desat=0:format=nv12,hwdownload,format=nv12",
		"-frames:v", "1",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"pipe:1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return false, fmt.Sprintf("ffmpeg error: %s", msg)
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return false, fmt.Sprintf("ffmpeg stderr: %s", msg)
	}
	if !validateNonGreenRGB24(stdout.Bytes(), openclProbeW, openclProbeH) {
		return false, fmt.Sprintf("rgb24 validation failed (bytes=%d)", stdout.Len())
	}
	return true, "ok"
}

func validateNonGreenRGB24(rgb []byte, w, h int) bool {
	n := w * h
	if n <= 0 || len(rgb) < n*3 {
		return false
	}
	var sumR, sumG, sumB float64
	for i := 0; i < n; i++ {
		sumR += float64(rgb[i*3])
		sumG += float64(rgb[i*3+1])
		sumB += float64(rgb[i*3+2])
	}
	meanR := sumR / float64(n)
	meanG := sumG / float64(n)
	meanB := sumB / float64(n)
	meanL := 0.299*meanR + 0.587*meanG + 0.114*meanB
	if meanL < 15 {
		return false
	}
	// Neutral gray input must not turn heavily green/magenta after tone-mapping.
	if math.Abs(meanG-(meanR+meanB)/2.0) > 40 {
		return false
	}
	return true
}

var openclTonemapRe = regexp.MustCompile(`hwupload,tonemap_opencl=[^,]+,hwdownload,format=nv12`)

// StripOpenCLToCPUTonemap converts an OpenCL tonemap command into the safe CPU
// zscale+tonemap fallback command when OpenCL initialization or filtering fails.
func StripOpenCLToCPUTonemap(args []string) ([]string, bool) {
	hasOpenCL := false
	for _, a := range args {
		if strings.Contains(a, "tonemap_opencl") || a == "opencl=ocl:0" {
			hasOpenCL = true
			break
		}
	}
	if !hasOpenCL {
		return nil, false
	}

	out := make([]string, 0, len(args))
	replacedVF := false
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && (args[i] == "-init_hw_device" || args[i] == "-filter_hw_device") {
			i++
			continue
		}
		if i+1 < len(args) && args[i] == "-vf" && openclTonemapRe.MatchString(args[i+1]) {
			out = append(out, "-vf", openclTonemapRe.ReplaceAllString(
				args[i+1],
				"zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p",
			))
			i++
			replacedVF = true
			continue
		}
		out = append(out, args[i])
	}
	if !replacedVF {
		return nil, false
	}
	return out, true
}
