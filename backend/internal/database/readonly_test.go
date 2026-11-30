package database

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A reader cannot mutate the main database even if it mistakenly issues DDL.
func TestNewReaderRejectsWrites(t *testing.T) {
	db := newTestDB(t)

	if _, err := db.ReadDB().Exec(`CREATE TABLE reader_must_not_write (x INTEGER)`); err == nil {
		t.Fatal("read pool accepted CREATE TABLE")
	}
	var n int
	if err := db.WriteDB().QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='reader_must_not_write'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("read pool created a table")
	}
}

// mode=ro is the narrow setting: it refuses writes to the source database but
// still lets VACUUM INTO read that source and write the snapshot elsewhere.
// Keep the ability to snapshot through ReadDB; inspection-only opens are separate.
func TestNewReaderStillAllowsVacuumInto(t *testing.T) {
	db := newTestDB(t)
	out := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := db.ReadDB().Exec(`VACUUM INTO '` + strings.ReplaceAll(out, "'", "''") + `'`); err != nil {
		t.Fatalf("VACUUM INTO through read pool: %v", err)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		t.Fatalf("snapshot not written: stat=%v err=%v", st, err)
	}
}

// The reader must remain usable immediately after New, before Migrate has
// created any table: it inherits WAL from the writer instead of asking for a
// journal conversion of its own.
func TestNewReaderWorksBeforeMigration(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.ReadDB().QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		t.Fatalf("reader before migration: %v", err)
	}
}

func TestNewReaderReadsCommittedWALAndCannotRecreateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orva.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	// Force fresh reader connections rather than reusing an open file descriptor.
	db.ReadDB().SetMaxIdleConns(0)
	if _, err := db.WriteDB().Exec(`CREATE TABLE reader_wal (value INTEGER); INSERT INTO reader_wal VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	if wal, err := os.Stat(path + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("expected active WAL: %v, %v", wal, err)
	}
	var n int
	if err := db.ReadDB().QueryRow(`SELECT value FROM reader_wal`).Scan(&n); err != nil || n != 42 {
		t.Fatalf("reader missed WAL state: %d, %v", n, err)
	}
	// Close the writer before simulating an absent main file.
	if err := db.WriteDB().Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(t.Context()); err == nil {
		t.Fatal("reader reported healthy with the database absent")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reader recreated the absent database: %v", err)
	}
}

func TestNewEncodesReservedURICharactersInPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  string
	}{
		{"question", "data?dir"},
		{"hash", "data#dir"},
		{"percent", "data%41dir"},
		{"all", "data?#%dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.dir, "orva.db")
			db, err := New(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.Migrate(); err != nil {
				t.Fatal(err)
			}
			if err := db.InsertFunction(&Function{
				ID: "fn_" + tc.name, Name: "fn-" + tc.name, Runtime: "node",
				Entrypoint: "handler.js", Status: "active",
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.GetFunction("fn_" + tc.name); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
				t.Fatalf("database was not created at the requested path: stat=%v err=%v", st, err)
			}
			// A bare path is split by the driver at the first '?', so the old
			// code created this truncated sibling instead.
			if truncated := strings.SplitN(path, "?", 2)[0]; truncated != path {
				if _, err := os.Stat(truncated); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("truncated database path exists: %s (%v)", truncated, err)
				}
			}
			// '%41' must stay literal rather than decoding to 'A'.
			if tc.name == "percent" {
				if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(path)), "dataAdir", "orva.db")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("percent escape was decoded in the filename: %v", err)
				}
			}
		})
	}
}

// url.URL{Scheme:"file", Path:"relative/x.db"}.String() produces
// file://relative/x.db, which SQLite rejects as an authority. Relative paths
// therefore need the file:rel/x.db form.
func TestNewAcceptsRelativePath(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.MkdirAll(filepath.Join("relative ?dir#1", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("relative ?dir#1", "nested", "a%b.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, path)); err != nil {
		t.Fatalf("relative database not created where requested: %v", err)
	}
}
