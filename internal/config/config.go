package config

import (
	"os"
	"path/filepath"
	"strconv"
)

// Config holds runtime configuration for the Squisharr server.
type Config struct {
	Port                 int
	GRPCPort             int
	NodeToken            string
	ConfigDir            string
	CacheDir             string
	HostCacheDir         string
	DownloadsDir         string
	LogsDir              string
	DBPath               string
	LogRetentionMaxBytes int64
	LogRetentionMaxJobs  int
	LogRetentionMaxDays  int
	AuthEnabled          bool
	AuthUsername         string
	AuthPassword         string
	PUID                 int
	PGID                 int
}

// Load reads configuration from environment variables with sensible defaults.
func Load() Config {
	configDir := getEnv("SQUISHARR_CONFIG_DIR", defaultDir("/config", "./config"))
	cacheDir := getEnv("SQUISHARR_CACHE_DIR", defaultDir("/cache", "./cache"))

	return Config{
		Port:                 getEnvInt("SQUISHARR_PORT", 8484),
		GRPCPort:             getEnvInt("SQUISHARR_GRPC_PORT", 9494),
		NodeToken:            getEnv("SQUISHARR_NODE_TOKEN", ""),
		ConfigDir:            configDir,
		CacheDir:             cacheDir,
		HostCacheDir:         getEnv("SQUISHARR_HOST_CACHE_DIR", ""),
		DownloadsDir:         getEnv("SQUISHARR_DOWNLOADS_DIR", defaultDir("/usr/local/share/squisharr/downloads", "./bin/downloads")),
		LogsDir:              getEnv("SQUISHARR_LOGS_DIR", filepath.Join(configDir, "logs")),
		DBPath:               getEnv("SQUISHARR_DB_PATH", filepath.Join(configDir, "squisharr.db")),
		LogRetentionMaxBytes: getEnvInt64("SQUISHARR_LOG_RETENTION_MAX_BYTES", 10*1024*1024*1024), // 10 GiB
		LogRetentionMaxJobs:  getEnvInt("SQUISHARR_LOG_RETENTION_MAX_JOBS", 20),
		LogRetentionMaxDays:  getEnvInt("SQUISHARR_LOG_RETENTION_MAX_DAYS", 90),
		AuthEnabled:          getEnvBool("SQUISHARR_AUTH_ENABLED", false),
		AuthUsername:         getEnv("SQUISHARR_AUTH_USERNAME", "admin"),
		AuthPassword:         getEnv("SQUISHARR_AUTH_PASSWORD", ""),
		PUID:                 getEnvInt("PUID", 1000),
		PGID:                 getEnvInt("PGID", 1000),
	}
}

func defaultDir(containerPath, localFallback string) string {
	if _, err := os.Stat(containerPath); err == nil {
		return containerPath
	}
	return localFallback
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			return parsed
		}
	}
	return fallback
}
