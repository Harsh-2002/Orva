package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func TestLegacyRestoreRejectsArchiveSidecars(t *testing.T) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			var archive bytes.Buffer
			if err := writeBadArchive(&archive, "orva.db"+suffix, []byte("not part of a snapshot")); err != nil {
				t.Fatal(err)
			}
			dest := t.TempDir()
			err := RestoreFrom(&archive, dest)
			if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "unexpected SQLite sidecar") {
				t.Fatalf("expected sidecar rejection before opening SQLite, got %v", err)
			}
			entries, err := os.ReadDir(dest)
			if err != nil || len(entries) != 0 {
				t.Fatalf("destination changed: entries=%v err=%v", entries, err)
			}
		})
	}
}

func TestLegacyRestoreRejectsUnsafeManifestPath(t *testing.T) {
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), []byte(`{"format_version":1,"files":{"./orva.db":{"size":0}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := readAndVerifyManifest(stage, false)
	if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "reserved or unsafe manifest path") {
		t.Fatalf("expected path validation before file inspection, got %v", err)
	}
}

func TestLegacyRestoreRejectsUnexpectedLiveLayoutBeforePromotion(t *testing.T) {
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	archive := archiveBytes(t, source, snapshot)
	for _, name := range []string{"orva.db-wal", "orva.db-shm", "orva.db-journal", "functions"} {
		t.Run(name, func(t *testing.T) {
			dest := t.TempDir()
			mainDB := filepath.Join(dest, "orva.db")
			old := []byte("original database placeholder")
			if err := os.WriteFile(mainDB, old, 0o600); err != nil {
				t.Fatal(err)
			}
			obstruction := filepath.Join(dest, name)
			switch name {
			case "functions":
				if err := os.Symlink(t.TempDir(), obstruction); err != nil {
					t.Fatal(err)
				}
			case "orva.db-journal":
				if err := os.WriteFile(obstruction, []byte("preserve journal"), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.Mkdir(obstruction, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := RestoreFrom(bytes.NewReader(archive), dest); err == nil || errors.Is(err, ErrBadArchive) {
				t.Fatalf("want live destination error, got %v", err)
			}
			got, err := os.ReadFile(mainDB)
			if err != nil || !bytes.Equal(got, old) {
				t.Fatalf("original database changed: got %q, err %v", got, err)
			}
			if _, err := os.Lstat(obstruction); err != nil {
				t.Fatalf("live obstruction removed: %v", err)
			}
		})
	}
}

func TestLegacyRestoreComponent(t *testing.T) {
	for _, name := range []string{"fn_old_id", "019a0184-27fc-77ec-bdd6-5d7c81593b89", "abc123hash"} {
		if !legacyRestoreComponent(name) {
			t.Errorf("rejected legacy component %q", name)
		}
	}
	for _, name := range []string{"", ".", "..", "two/parts", `two\parts`, "nul\x00byte"} {
		if legacyRestoreComponent(name) {
			t.Errorf("accepted unsafe component %q", name)
		}
	}
}

func TestLegacyRestoreRejectsWALModeDatabaseWithoutSidecars(t *testing.T) {
	source := t.TempDir()
	dbPath := filepath.Join(source, "orva.db")
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	archive := archiveBytes(t, source, dbPath)
	dest := t.TempDir()
	err = RestoreFrom(bytes.NewReader(archive), dest)
	if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "not a WAL database") {
		t.Fatalf("expected WAL-mode rejection, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "orva.db")); !os.IsNotExist(err) {
		t.Fatalf("database was promoted: %v", err)
	}
}

func TestLegacyRestoreValidatesSnapshotFunctionIdentity(t *testing.T) {
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	fn := &database.Function{
		ID: ids.New(), Name: "restore-validation", Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5, NetworkMode: "none", Status: "active",
		CodeHash: "invalid label",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	err = RestoreFrom(bytes.NewReader(archiveBytes(t, source, snapshot)), dest)
	if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "unsafe restored function identity") {
		t.Fatalf("expected staged identity rejection, got %v", err)
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatalf("destination changed: entries=%v err=%v", entries, err)
	}
}

func TestLegacyRestoreAcceptsManifestlessSnapshot(t *testing.T) {
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := writeBadArchive(&archive, "orva.db", raw); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := RestoreFrom(&archive, dest); err != nil {
		t.Fatal(err)
	}
	if err := validateStagedDB(filepath.Join(dest, "orva.db")); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyLayoutDoesNotModifyRegularLiveWALSidecars(t *testing.T) {
	dest := t.TempDir()
	names := []string{"orva.db-wal", "orva.db-shm"}
	want := []byte("preserve during preflight")
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dest, name), want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateLegacyLayout(t.TempDir(), dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s changed: %q, %v", name, got, err)
		}
	}
}
