package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/crocokyle/Squisharr/internal/nodedefaults"
)

type nodeSavedConfig struct {
	ServerURL string `json:"server_url,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	CacheDir  string `json:"cache_dir,omitempty"`
}

var configDirOverride string

func systemNodeConfigDir() string {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("ProgramData")); base != "" {
			return filepath.Join(base, "squisharr")
		}
		return filepath.Join(`C:\ProgramData`, "squisharr")
	}
	return "/etc/squisharr"
}

func nodeInstallDir() string {
	if strings.TrimSpace(configDirOverride) != "" {
		return strings.TrimSpace(configDirOverride)
	}
	if isRunningAsService() {
		return systemNodeConfigDir()
	}
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "squisharr")
		}
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "squisharr")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "squisharr")
	}
	return "."
}

func buildSystemServiceConfig(serverAddr, nodeID, cacheDir string) nodeSavedConfig {
	sysDir := systemNodeConfigDir()
	resolvedCache := strings.TrimSpace(cacheDir)
	if resolvedCache == "" {
		resolvedCache = filepath.Join(sysDir, "node-cache")
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		cleanCache := filepath.Clean(resolvedCache)
		cleanHome := filepath.Clean(home)
		if strings.HasPrefix(strings.ToLower(cleanCache), strings.ToLower(cleanHome)) {
			resolvedCache = filepath.Join(sysDir, "node-cache")
		}
	}
	return nodeSavedConfig{
		ServerURL: strings.TrimSpace(serverAddr),
		NodeID:    strings.TrimSpace(nodeID),
		CacheDir:  resolvedCache,
	}
}

func loadNodeConfig(installDir string) nodeSavedConfig {
	data, err := os.ReadFile(filepath.Join(installDir, "node-config.json"))
	if err != nil {
		return nodeSavedConfig{}
	}
	var cfg nodeSavedConfig
	_ = json.Unmarshal(data, &cfg)
	return cfg
}

func saveNodeConfig(installDir string, cfg nodeSavedConfig) error {
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(installDir, "node-config.json"), data, 0o644)
}

// resolveNodeRuntimeConfig merges env vars with persisted node-config.json so
// auto-started nodes (without shell env vars) retain their server URL, node ID, and cache dir.
func resolveNodeRuntimeConfig(installDir, envServer, envNodeID, envCacheDir, defaultHostname string) (serverAddr, nodeID, cacheDir string) {
	saved := loadNodeConfig(installDir)

	serverAddr = strings.TrimSpace(envServer)
	if serverAddr == "" {
		serverAddr = strings.TrimSpace(saved.ServerURL)
	}
	if serverAddr == "" {
		if embedded, ok := nodedefaults.ReadFromExecutable(); ok {
			serverAddr = embedded.ServerURL
		}
	}
	if serverAddr == "" {
		serverAddr = "localhost:9494"
	}

	nodeID = strings.TrimSpace(envNodeID)
	if nodeID == "" {
		nodeID = strings.TrimSpace(saved.NodeID)
	}
	if nodeID == "" {
		nodeID = defaultHostname
	}

	cacheDir = strings.TrimSpace(envCacheDir)
	if cacheDir == "" {
		cacheDir = strings.TrimSpace(saved.CacheDir)
	}
	if cacheDir == "" {
		if _, err := os.Stat("/.dockerenv"); err == nil {
			cacheDir = "./node-cache"
		} else {
			cacheDir = filepath.Join(installDir, "node-cache")
		}
	}

	next := nodeSavedConfig{
		ServerURL: serverAddr,
		NodeID:    nodeID,
		CacheDir:  cacheDir,
	}
	// Persist whenever explicit env vars were provided or a non-default server is configured.
	if strings.TrimSpace(envServer) != "" || strings.TrimSpace(envNodeID) != "" || strings.TrimSpace(envCacheDir) != "" || serverAddr != "localhost:9494" {
		if next != saved {
			_ = saveNodeConfig(installDir, next)
		}
	}
	return serverAddr, nodeID, cacheDir
}

func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		old := dst + ".old"
		_ = os.Remove(old)
		_ = os.Rename(dst, old)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(dst + ".old")
	return nil
}
