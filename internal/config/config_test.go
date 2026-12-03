package config

import (
	"path/filepath"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("SQUISHARR_PORT", "")
	t.Setenv("SQUISHARR_CONFIG_DIR", "")
	t.Setenv("SQUISHARR_CACHE_DIR", "")
	t.Setenv("SQUISHARR_AUTH_ENABLED", "")

	cfg := Load()
	if cfg.Port != 8484 {
		t.Fatalf("expected default port 8484, got %d", cfg.Port)
	}
	if cfg.AuthEnabled {
		t.Fatal("expected auth disabled by default")
	}
	if cfg.LogRetentionMaxBytes != 10*1024*1024*1024 {
		t.Fatalf("expected 10 GiB default log retention, got %d", cfg.LogRetentionMaxBytes)
	}
	if cfg.DBPath != filepath.Join(cfg.ConfigDir, "squisharr.db") {
		t.Fatalf("unexpected db path: %s", cfg.DBPath)
	}
}

func TestLoadOverrides(t *testing.T) {
	t.Setenv("SQUISHARR_PORT", "9090")
	t.Setenv("SQUISHARR_CONFIG_DIR", "/tmp/squisharr-cfg")
	t.Setenv("SQUISHARR_AUTH_ENABLED", "true")
	t.Setenv("PUID", "1001")

	cfg := Load()
	if cfg.Port != 9090 {
		t.Fatalf("expected port 9090, got %d", cfg.Port)
	}
	if cfg.ConfigDir != "/tmp/squisharr-cfg" {
		t.Fatalf("expected config dir /tmp/squisharr-cfg, got %s", cfg.ConfigDir)
	}
	if !cfg.AuthEnabled {
		t.Fatal("expected auth enabled")
	}
	if cfg.PUID != 1001 {
		t.Fatalf("expected PUID 1001, got %d", cfg.PUID)
	}
}
