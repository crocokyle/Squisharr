//go:build !windows

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	linuxServiceName     = "squisharr-node.service"
	linuxServiceUnitPath = "/etc/systemd/system/squisharr-node.service"
	linuxServiceBinPath  = "/usr/local/bin/squisharr-node"
)

func isRunningAsService() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return strings.TrimSpace(os.Getenv("INVOCATION_ID")) != "" || strings.TrimSpace(configDirOverride) == "/etc/squisharr"
}

func runAsServiceIfApplicable(_ func(context.Context)) (bool, error) {
	return false, nil
}

func isServiceInstalled() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat(linuxServiceUnitPath)
	return err == nil
}

func isServiceRunning() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return exec.Command("systemctl", "is-active", "--quiet", linuxServiceName).Run() == nil
}

func installSystemService(serverAddr, nodeID, cacheDir string) error {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return nil
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("system service installation is only supported on Windows and Linux")
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	if os.Geteuid() != 0 {
		args := []string{"-n", exePath, "--install-service"}
		if serverAddr != "" {
			args = append(args, "--server", serverAddr)
		}
		if nodeID != "" {
			args = append(args, "--node-id", nodeID)
		}
		if cacheDir != "" {
			args = append(args, "--cache-dir", cacheDir)
		}
		if out, err := exec.Command("sudo", args...).CombinedOutput(); err == nil {
			return nil
		} else {
			return fmt.Errorf("installing systemd service requires root (run `sudo %s --install-service`): %v (%s)", exePath, err, strings.TrimSpace(string(out)))
		}
	}

	if filepath.Clean(exePath) != linuxServiceBinPath {
		if err := copyFileAtomic(exePath, linuxServiceBinPath); err != nil {
			return fmt.Errorf("copy binary to %s: %w", linuxServiceBinPath, err)
		}
		_ = os.Chmod(linuxServiceBinPath, 0o755)
	}

	sysDir := systemNodeConfigDir()
	cfg := buildSystemServiceConfig(serverAddr, nodeID, cacheDir)
	if cfg.ServerURL != "" || cfg.NodeID != "" || cfg.CacheDir != "" {
		if err := saveNodeConfig(sysDir, cfg); err != nil {
			return fmt.Errorf("save service config: %w", err)
		}
	}
	_ = os.MkdirAll(cfg.CacheDir, 0o755)

	unit := fmt.Sprintf(`[Unit]
Description=Squisharr Remote Node
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s --config-dir %s
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`, linuxServiceBinPath, sysDir)

	if err := os.WriteFile(linuxServiceUnitPath, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", linuxServiceUnitPath, err)
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "enable", "--now", linuxServiceName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl enable --now %s: %w (%s)", linuxServiceName, err, strings.TrimSpace(string(out)))
	}
	log.Printf("Installed and started systemd service %s using %s", linuxServiceName, sysDir)
	return nil
}

func uninstallSystemService() error {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return nil
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	if os.Geteuid() != 0 {
		exePath, _ := os.Executable()
		if out, err := exec.Command("sudo", "-n", exePath, "--uninstall-service").CombinedOutput(); err == nil {
			return nil
		} else {
			return fmt.Errorf("uninstalling systemd service requires root (run `sudo %s --uninstall-service`): %v (%s)", exePath, err, strings.TrimSpace(string(out)))
		}
	}
	_ = exec.Command("systemctl", "disable", "--now", linuxServiceName).Run()
	_ = os.Remove(linuxServiceUnitPath)
	_ = exec.Command("systemctl", "daemon-reload").Run()
	log.Printf("Uninstalled systemd service %s", linuxServiceName)
	return nil
}

func uninstallNodeApp() error {
	if isServiceInstalled() {
		_ = uninstallSystemService()
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		_ = os.Remove(filepath.Join(home, ".config", "autostart", "squisharr-node.desktop"))
		_ = os.RemoveAll(filepath.Join(home, ".config", "squisharr"))
	}
	_ = os.RemoveAll(systemNodeConfigDir())
	return nil
}

func setServiceEnabled(enabled bool, serverAddr, nodeID, cacheDir string) error {
	if enabled {
		if isRunningAsService() || isServiceInstalled() {
			return nil
		}
		return installSystemService(serverAddr, nodeID, cacheDir)
	}
	if !isRunningAsService() && !isServiceInstalled() {
		return nil
	}
	return uninstallSystemService()
}
