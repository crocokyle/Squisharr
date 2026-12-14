package main

import (
	"path/filepath"
	"testing"
)

func TestResolveNodeRuntimeConfigPersistsAcrossRestarts(t *testing.T) {
	installDir := t.TempDir()

	// 1. Initial launch with env vars (like PowerShell snippet from Node Downloads).
	srv, nid, cache := resolveNodeRuntimeConfig(installDir, "mint-docker-01:9494", "", "", "KYLES-PC")
	if srv != "mint-docker-01:9494" {
		t.Fatalf("expected server mint-docker-01:9494, got %q", srv)
	}
	if nid != "KYLES-PC" {
		t.Fatalf("expected nodeID KYLES-PC, got %q", nid)
	}
	expectedCache := filepath.Join(installDir, "node-cache")
	if cache != expectedCache {
		t.Fatalf("expected cache %q, got %q", expectedCache, cache)
	}

	// 2. Subsequent boot at Windows login with NO env vars must restore saved config.
	srv2, nid2, cache2 := resolveNodeRuntimeConfig(installDir, "", "", "", "KYLES-PC")
	if srv2 != "mint-docker-01:9494" || nid2 != "KYLES-PC" || cache2 != expectedCache {
		t.Fatalf("expected persisted config on boot, got server=%q nodeID=%q cache=%q", srv2, nid2, cache2)
	}

	// 3. Explicit env var overrides and updates persisted config.
	srv3, _, _ := resolveNodeRuntimeConfig(installDir, "new-server:9494", "", "", "KYLES-PC")
	if srv3 != "new-server:9494" {
		t.Fatalf("expected override new-server:9494, got %q", srv3)
	}
	srv4, _, _ := resolveNodeRuntimeConfig(installDir, "", "", "", "KYLES-PC")
	if srv4 != "new-server:9494" {
		t.Fatalf("expected updated persisted server new-server:9494, got %q", srv4)
	}
}

func TestBuildSystemServiceConfigAndOverride(t *testing.T) {
	orig := configDirOverride
	t.Cleanup(func() { configDirOverride = orig })

	customDir := t.TempDir()
	configDirOverride = customDir
	if got := nodeInstallDir(); got != customDir {
		t.Fatalf("expected nodeInstallDir()=%q, got %q", customDir, got)
	}

	cfg := buildSystemServiceConfig("mint-docker-01:9494", "KYLES-PC", "")
	expectedCache := filepath.Join(systemNodeConfigDir(), "node-cache")
	if cfg.ServerURL != "mint-docker-01:9494" || cfg.NodeID != "KYLES-PC" || cfg.CacheDir != expectedCache {
		t.Fatalf("unexpected service config: %+v", cfg)
	}

	customCache := filepath.Join(string(filepath.Separator), "mnt", "nvme-cache")
	cfgCustom := buildSystemServiceConfig("mint-docker-01:9494", "KYLES-PC", customCache)
	if cfgCustom.CacheDir != customCache {
		t.Fatalf("expected custom cache %q to be preserved, got %q", customCache, cfgCustom.CacheDir)
	}
}
