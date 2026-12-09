//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func ensureLightweightInstall() {
	// Config persistence is handled by resolveNodeRuntimeConfig in ~/.config/squisharr.
}

func setStartupEnabled(enabled bool) error {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return nil
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return err
	}
	autostartDir := filepath.Join(home, ".config", "autostart")
	desktopPath := filepath.Join(autostartDir, "squisharr-node.desktop")
	if !enabled {
		_ = os.Remove(desktopPath)
		return nil
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	if err := os.MkdirAll(autostartDir, 0o755); err != nil {
		return err
	}
	content := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=Squisharr Node\nExec=%s\nX-GNOME-Autostart-enabled=true\n", exePath)
	return os.WriteFile(desktopPath, []byte(content), 0o644)
}

func applyRunMode(_, _ string, _ func()) {
	// Tray/windowed console toggling is Windows-specific.
}
