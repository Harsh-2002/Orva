package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/servingmode"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func TestServeRejectsInvalidWriteTimeout(t *testing.T) {
	for _, value := range []string{"0s", "-1s", "90", "1000000000000h"} {
		t.Run(value, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "instance")
			t.Setenv("ORVA_DATA_DIR", dir)
			cmd := newServeCmd()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if err := cmd.ParseFlags([]string{"--write-timeout=" + value}); err == nil {
				if got := runServe(cmd, nil); got != exitConfig {
					t.Fatalf("exit = %d, want %d", got, exitConfig)
				}
				if !strings.Contains(stderr.String(), "must be a positive duration") {
					t.Fatalf("unexpected diagnostic: %s", &stderr)
				}
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("invalid flag accessed the instance directory: %v", err)
			}
		})
	}
}

func TestServeRejectsInvalidListenerFlagsBeforeStartup(t *testing.T) {
	for _, tc := range []struct {
		flag       string
		diagnostic string
	}{
		{"--host=", "--host must be an IP address or hostname"},
		{"--host=127.0.0.1:8443", "invalid --host"},
		{"--host=[::1]", "invalid --host"},
		{"--port=0", "--port must be between 1 and 65535"},
		{"--port=-1", "--port must be between 1 and 65535"},
		{"--port=65536", "--port must be between 1 and 65535"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			t.Setenv("ORVA_HOST", "")
			t.Setenv("ORVA_PORT", "")
			dir := filepath.Join(t.TempDir(), "instance")
			t.Setenv("ORVA_DATA_DIR", dir)
			cmd := newServeCmd()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if err := cmd.ParseFlags([]string{tc.flag}); err != nil {
				t.Fatal(err)
			}
			if got := runServe(cmd, nil); got != exitConfig {
				t.Fatalf("exit = %d, want %d", got, exitConfig)
			}
			if !strings.Contains(stderr.String(), tc.diagnostic) {
				t.Fatalf("unexpected diagnostic: %s", &stderr)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("invalid flag accessed the instance directory: %v", err)
			}
		})
	}
}

func TestServeListenerPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, host, port string
		flags            []string
		want             string
	}{
		{name: "default", want: "0.0.0.0:8443"},
		{name: "environment", host: "127.0.0.1", port: "8080", want: "127.0.0.1:8080"},
		{name: "flags override invalid environment", host: "[::1]", port: "invalid", flags: []string{"--host=::1", "--port=9000"}, want: "[::1]:9000"},
		{name: "only port overridden", host: "127.0.0.1", port: "8080", flags: []string{"--port=8443"}, want: "127.0.0.1:8443"},
		{name: "only host overridden", host: "127.0.0.1", port: "8080", flags: []string{"--host=0.0.0.0"}, want: "0.0.0.0:8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ORVA_HOST", tc.host)
			t.Setenv("ORVA_PORT", tc.port)
			cmd := newServeCmd()
			if err := cmd.ParseFlags(tc.flags); err != nil {
				t.Fatal(err)
			}
			addr, err := serveListenAddr(cmd)
			if err != nil || addr.String() != tc.want {
				t.Fatalf("listener = %v, err = %v; want %s", addr, err, tc.want)
			}
		})
	}
}

func TestServeRejectsInvalidListenerEnvironmentBeforeStartup(t *testing.T) {
	t.Setenv("ORVA_HOST", "")
	t.Setenv("ORVA_PORT", "")
	for _, tc := range []struct{ name, value string }{
		{"ORVA_HOST", "127.0.0.1:8443"},
		{"ORVA_PORT", "invalid"},
		{"ORVA_PORT", "0"},
		{"ORVA_PORT", "65536"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.name, tc.value)
			dir := filepath.Join(t.TempDir(), "instance")
			t.Setenv("ORVA_DATA_DIR", dir)
			cmd := newServeCmd()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if got := runServe(cmd, nil); got != exitConfig {
				t.Fatalf("exit = %d, want %d", got, exitConfig)
			}
			if !strings.Contains(stderr.String(), tc.name) {
				t.Fatalf("unexpected diagnostic: %s", &stderr)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("invalid environment accessed the instance directory: %v", err)
			}
		})
	}
}

func TestCORSOriginFlag(t *testing.T) {
	for _, tc := range []struct {
		name    string
		values  []string
		invalid bool
	}{
		{name: "wildcard", values: []string{"*"}},
		{name: "literal origins", values: []string{"https://console.example", "http://[::1]:8080", "null"}},
		{name: "empty", values: []string{""}, invalid: true},
		{name: "mixed wildcard", values: []string{"*", "https://console.example"}, invalid: true},
		{name: "comma-separated", values: []string{"https://a.example,https://b.example"}, invalid: true},
		{name: "path", values: []string{"https://console.example/"}, invalid: true},
		{name: "credentials", values: []string{"https://user@console.example"}, invalid: true},
		{name: "query", values: []string{"https://console.example?"}, invalid: true},
		{name: "fragment", values: []string{"https://console.example#"}, invalid: true},
		{name: "invalid port", values: []string{"https://console.example:65536"}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newServeCmd()
			args := make([]string, 0, len(tc.values))
			for _, origin := range tc.values {
				args = append(args, "--cors-origin="+origin)
			}
			if err := cmd.ParseFlags(args); err != nil {
				t.Fatal(err)
			}
			origins, err := cmd.Flags().GetStringArray("cors-origin")
			if err != nil || (!tc.invalid && !slices.Equal(origins, tc.values)) {
				t.Fatalf("origins = %q, err = %v; want %q", origins, err, tc.values)
			}
			if err := validateCORSOrigins(origins); (err != nil) != tc.invalid {
				t.Fatalf("validate %q = %v, want invalid=%t", origins, err, tc.invalid)
			}
		})
	}
}

func TestServeRefusesUnmigratedCORSEnvironment(t *testing.T) {
	t.Setenv("ORVA_CORS_ORIGINS", "https://console.example")
	dir := filepath.Join(t.TempDir(), "instance")
	t.Setenv("ORVA_DATA_DIR", dir)
	cmd := newServeCmd()
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	if got := runServe(cmd, nil); got != exitConfig {
		t.Fatalf("exit = %d, want %d", got, exitConfig)
	}
	if !strings.Contains(stderr.String(), "ORVA_CORS_ORIGINS no longer configures browser origins") {
		t.Fatalf("unexpected diagnostic: %s", &stderr)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("unmigrated environment accessed the instance directory: %v", err)
	}
}

func TestServeRejectsInvalidStartupSettingsBeforeStorage(t *testing.T) {
	for _, tc := range []struct {
		name, env, value, flag, diagnostic string
	}{
		{name: "legacy log level", env: "ORVA_LOG_LEVEL", value: "debug", diagnostic: "supply --log-level explicitly"},
		{name: "legacy proxy trust", env: "ORVA_TRUSTED_PROXY", value: "true", diagnostic: "supply --trusted-proxy explicitly"},
		{name: "invalid log level", flag: "--log-level=verbose", diagnostic: "--log-level must be debug, info, warn, or error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ORVA_LOG_LEVEL", "")
			t.Setenv("ORVA_TRUSTED_PROXY", "")
			t.Setenv("ORVA_CORS_ORIGINS", "")
			if tc.env != "" {
				t.Setenv(tc.env, tc.value)
			}
			dir := filepath.Join(t.TempDir(), "instance")
			t.Setenv("ORVA_DATA_DIR", dir)
			cmd := newServeCmd()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if tc.flag != "" {
				if err := cmd.ParseFlags([]string{tc.flag}); err != nil {
					t.Fatal(err)
				}
			}
			if got := runServe(cmd, nil); got != exitConfig || !strings.Contains(stderr.String(), tc.diagnostic) {
				t.Fatalf("exit = %d, stderr = %q; want %d and %q", got, stderr.String(), exitConfig, tc.diagnostic)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("invalid startup setting accessed the instance directory: %v", err)
			}
		})
	}
}

func TestPprofListenerUsesLoopback(t *testing.T) {
	profiler, err := startPprof(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = profiler.Close() })
	host, _, err := net.SplitHostPort(profiler.Addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("profiling listener = %q, want IPv4 loopback", profiler.Addr)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	for path, want := range map[string]int{
		"/debug/pprof/":          http.StatusOK,
		"/debug/pprof/goroutine": http.StatusOK,
		"/api/v1/system/health":  http.StatusNotFound,
	} {
		resp, err := client.Get("http://" + profiler.Addr + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status = %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestServeRefusesBeforeOpeningDatabase(t *testing.T) {
	logger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(logger) })
	t.Setenv(managedParentEnv, "")
	for _, mode := range []string{
		"tombstone", servingmode.Managed, servingmode.Provisioning, servingmode.Legacy,
		"malformed marker", "dangling marker", "lock held", "portable intent",
		"portable provisioning intent", "invalid legacy restore intent",
	} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ORVA_DATA_DIR", dir)
			db := filepath.Join(dir, "orva.db")
			switch mode {
			case "invalid legacy restore intent":
				if err := os.WriteFile(filepath.Join(dir, servingmode.LegacyRestoreIntentName), []byte("not JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			case "tombstone":
				if err := os.Mkdir(db, 0500); err != nil {
					t.Fatal(err)
				}
			case servingmode.Managed, servingmode.Provisioning, servingmode.Legacy:
				marker := fmt.Sprintf(`{"version":1,"mode":%q,"owner":%q,"operation":%q}`, mode, ids.New(), ids.New())
				if err := os.WriteFile(filepath.Join(dir, servingmode.MarkerName), []byte(marker), 0600); err != nil {
					t.Fatal(err)
				}
			case "malformed marker":
				if err := os.WriteFile(filepath.Join(dir, servingmode.MarkerName), []byte("not JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			case "dangling marker":
				if err := os.Symlink("missing", filepath.Join(dir, servingmode.MarkerName)); err != nil {
					t.Fatal(err)
				}
			case "lock held":
				layout, err := servingmode.AcquireLegacy(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer layout.Close()
			case "portable intent", "portable provisioning intent":
				l, err := servingmode.Acquire(dir)
				mustManagedBoot(t, err)
				if mode == "portable provisioning intent" {
					mustManagedBoot(t, l.BeginProvisioning())
				}
				_, err = l.BeginPortableRestore(ids.New())
				mustManagedBoot(t, err)
				mustManagedBoot(t, l.Close())
			}
			if got := runServe(newServeCmd(), nil); got != 78 {
				t.Fatalf("exit status = %d, want 78", got)
			}
			if mode != "tombstone" {
				if _, err := os.Lstat(db); !os.IsNotExist(err) {
					t.Fatalf("legacy SQLite path touched: %v", err)
				}
			}
		})
	}
}

func TestServeRequiresOfflineEnrollmentForExistingData(t *testing.T) {
	logger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(logger) })
	for _, layout := range []string{"group writable", "symlinked data", "symlinked parent"} {
		t.Run(layout, func(t *testing.T) {
			parent := t.TempDir()
			realDir := filepath.Join(parent, "data")
			if err := os.Mkdir(realDir, 0700); err != nil {
				t.Fatal(err)
			}
			configured := realDir
			switch layout {
			case "group writable":
				if err := os.Chmod(realDir, 0775); err != nil {
					t.Fatal(err)
				}
			case "symlinked data":
				configured = filepath.Join(parent, "alias")
				if err := os.Symlink(realDir, configured); err != nil {
					t.Fatal(err)
				}
			case "symlinked parent":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(parent, alias); err != nil {
					t.Fatal(err)
				}
				configured = filepath.Join(alias, "data")
			}
			db := filepath.Join(realDir, "orva.db")
			if err := os.WriteFile(db, []byte("existing database"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ORVA_DATA_DIR", configured)
			if got := runServe(newServeCmd(), nil); got != exitConfig {
				t.Fatalf("exit status = %d, want %d", got, exitConfig)
			}
			if got, err := os.ReadFile(db); err != nil || string(got) != "existing database" {
				t.Fatal("startup changed the existing database")
			}
			if _, err := os.Lstat(filepath.Join(realDir, servingmode.MarkerName)); !os.IsNotExist(err) {
				t.Fatal("startup published a marker over existing data")
			}
		})
	}
}
