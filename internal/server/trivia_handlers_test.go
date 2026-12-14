package server

import (
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestRateScreenshotObscurity(t *testing.T) {
	dir := t.TempDir()

	// 1. Dark, flat image -> high obscurity.
	darkPath := filepath.Join(dir, "dark.jpg")
	darkImg := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 160; x++ {
			darkImg.Set(x, y, color.RGBA{R: 12, G: 12, B: 14, A: 255})
		}
	}
	df, err := os.Create(darkPath)
	if err != nil {
		t.Fatalf("create dark.jpg: %v", err)
	}
	_ = jpeg.Encode(df, darkImg, &jpeg.Options{Quality: 90})
	df.Close()

	// 2. High-contrast, detailed checkerboard -> low obscurity.
	clearPath := filepath.Join(dir, "clear.jpg")
	clearImg := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 160; x++ {
			if ((x/4)+(y/4))%2 == 0 {
				clearImg.Set(x, y, color.RGBA{R: 220, G: 220, B: 220, A: 255})
			} else {
				clearImg.Set(x, y, color.RGBA{R: 40, G: 40, B: 40, A: 255})
			}
		}
	}
	cf, err := os.Create(clearPath)
	if err != nil {
		t.Fatalf("create clear.jpg: %v", err)
	}
	_ = jpeg.Encode(cf, clearImg, &jpeg.Options{Quality: 90})
	cf.Close()

	darkScore := rateScreenshotObscurity("", darkPath)
	clearScore := rateScreenshotObscurity("", clearPath)
	if darkScore <= clearScore+30 {
		t.Fatalf("expected dark/flat screenshot (%d) to score much higher obscurity than detailed/clear (%d)", darkScore, clearScore)
	}
}
