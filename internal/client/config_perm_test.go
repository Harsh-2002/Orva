package client

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestSaveConfigSecuresAnExistingWorldReadableFile — os.WriteFile's mode
// argument only applies at creation, so a config that already existed at
// 0644 kept 0644 and `orva login` wrote the API key into a world-readable
// file while reporting success. The docs and the installer both promise
// mode 0600 unconditionally. Copying a config to make a second profile
// (`cp` creates under umask) is the ordinary way to land here.
func TestSaveConfigSecuresAnExistingWorldReadableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	if err := os.WriteFile(path, []byte("endpoint: http://old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ORVA_CONFIG", path)
	cfg := &CLIConfig{Endpoint: "https://orva.example", APIKey: "orva_secret_key"}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatalf("save: %v", err)
	}

	got, err := LoadCLIConfig()
	if err != nil {
		t.Fatal(err)
	}
	if *got != *cfg {
		t.Error("config did not round-trip")
	}
	assertPrivateMode(t, path)
}

func TestSaveConfigCreatesAt0600(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fresh.yaml")
	t.Setenv("ORVA_CONFIG", path)
	cfg := &CLIConfig{Endpoint: "https://x", APIKey: "k"}
	if err := SaveCLIConfig(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCLIConfig()
	if err != nil {
		t.Fatal(err)
	}
	if *got != *cfg {
		t.Error("config did not round-trip")
	}
	assertPrivateMode(t, path)
}

func assertPrivateMode(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Log("POSIX permission check not applicable; Windows uses ACLs")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("new config mode = %04o, want 0600", mode)
	}
}
