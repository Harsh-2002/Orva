package config

import (
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const DefaultWriteTimeout = 60 * time.Second

// maxConcurrentDefault scales the sandbox concurrency ceiling by CPU count.
// Was hard-coded at 200; with the warm pool landing, the real gate is pool
// size, not this ceiling, so we want headroom on bigger hosts.
func maxConcurrentDefault() int {
	n := runtime.NumCPU() * 64
	if n < 200 {
		n = 200
	}
	return n
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "/var/lib/orva"
	}
	return filepath.Join(home, ".orva")
}

func Defaults() *Config {
	dataDir := defaultDataDir()
	return &Config{
		Server: ServerConfig{
			Host:           "0.0.0.0",
			Port:           8443,
			ReadTimeoutSec: 30,
			WriteTimeout:   DefaultWriteTimeout,
			MaxBodyBytes:   6 * 1024 * 1024, // 6MB
		},
		Database: DatabaseConfig{
			Path: filepath.Join(dataDir, "orva.db"),
		},
		Sandbox: SandboxConfig{
			NsjailBin:     "/usr/local/bin/nsjail",
			RootfsDir:     filepath.Join(dataDir, "rootfs"),
			MaxConcurrent: maxConcurrentDefault(),
			SeccompPolicy: "default",
		},
		Functions: FunctionsConfig{
			DefaultCPUs:    0.5,
			MaxCodeSize:    50 * 1024 * 1024, // 50MB
			DefaultMaxPids: 32,
		},
		Logging: LoggingConfig{
			Level:  "info",
			Format: "json",
		},
		Security: SecurityConfig{
			CORSOrigins: []string{"*"},
			SessionDays: 7,
		},
		Data: DataConfig{
			Dir: dataDir,
		},
	}
}
