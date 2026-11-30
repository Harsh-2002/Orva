package database

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenReadOnlyDoesNotCreateOrMutate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ro.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		ro.Close()
		t.Fatal(err)
	}
	if _, err := ro.Exec(`CREATE TABLE reader_must_not_write (x INTEGER)`); err == nil {
		ro.Close()
		t.Fatal("read-only connection accepted CREATE TABLE")
	}
	out := filepath.Join(t.TempDir(), "inspection-must-not-write.db")
	if _, err := ro.Exec(`VACUUM INTO '` + strings.ReplaceAll(out, "'", "''") + `'`); err == nil {
		ro.Close()
		t.Fatal("inspection connection accepted VACUUM INTO")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("read-only inspection changed the database")
	}

	missing := filepath.Join(t.TempDir(), "missing.db")
	ro, err = OpenReadOnly(missing)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.Ping(); err == nil {
		ro.Close()
		t.Fatal("read-only open accepted a missing database")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only open created the missing database: %v", err)
	}
}

func TestReadOnlyDSNEncoding(t *testing.T) {
	if got := sqliteFileDSN("/tmp/a b/x?y#z%25.db", "mode=ro"); !strings.HasPrefix(got, "file:///tmp/a%20b/x%3Fy%23z%2525.db?") {
		t.Fatalf("absolute DSN not encoded: %q", got)
	}
	if got := sqliteFileDSN("rel/x?y.db", "mode=ro"); got != "file:rel/x%3Fy.db?mode=ro" {
		t.Fatalf("relative DSN must not use a URI authority: %q", got)
	}
	dsn := sqliteFileDSN("/tmp/db", "mode=ro")
	if strings.Count(dsn, "?") != 1 {
		t.Fatalf("DSN query separator is ambiguous: %q", dsn)
	}
}
