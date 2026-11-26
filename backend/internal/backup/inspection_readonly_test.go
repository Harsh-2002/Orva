package backup

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

// snapshotWithFunction writes a VACUUM INTO snapshot containing one function.
// The snapshot writer is deliberately untouched by this change; it is the
// input every inspection path must read without modifying or recreating it.
const testCodeHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func snapshotWithFunction(t *testing.T, snapshot string) string {
	t.Helper()
	db, err := database.New(filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	id := ids.New()
	if err := db.InsertFunction(&database.Function{
		ID: id, Name: "fn-" + id[:13], Runtime: "node", Entrypoint: "handler.js",
		Status: "active", CodeHash: testCodeHash,
	}); err != nil {
		t.Fatal(err)
	}
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	return id
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestInspectionDoesNotCreateMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	t.Run("loadLiveFunctionIDs", func(t *testing.T) {
		if _, err := loadLiveFunctionIDs(missing); err == nil {
			t.Fatal("inspection accepted a missing database")
		}
		if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inspection created a missing database: %v", err)
		}
	})
	t.Run("validateStagedDB", func(t *testing.T) {
		if err := validateStagedDB(missing); err == nil {
			t.Fatal("validation accepted a missing database")
		}
		if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("validation created a missing database: %v", err)
		}
	})
	t.Run("rebuildCurrentSymlinks", func(t *testing.T) {
		if err := rebuildCurrentSymlinks(missing, t.TempDir()); err == nil {
			t.Fatal("symlink rebuild accepted a missing database")
		}
		if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("symlink rebuild created a missing database: %v", err)
		}
	})
	t.Run("validateRecoveryStage", func(t *testing.T) {
		stage := t.TempDir()
		if err := validateRecoveryStage(stage, t.TempDir(), false); err == nil {
			t.Fatal("recovery validation accepted a missing database")
		}
		if _, err := os.Stat(filepath.Join(stage, "orva.db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("recovery validation created a missing database: %v", err)
		}
	})
}

// A read-only database file must be enough: opening it for inspection must
// not require write permission and must leave its bytes untouched.
func TestInspectionOnlyNeedsReadPermission(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "orva.db")
	id := snapshotWithFunction(t, snap)
	if err := os.Chmod(snap, 0o444); err != nil {
		t.Fatal(err)
	}
	before := hashFile(t, snap)

	live, err := loadLiveFunctionIDs(snap)
	if err != nil {
		t.Fatalf("load snapshot read-only: %v", err)
	}
	if _, ok := live[id]; !ok {
		t.Fatalf("snapshot function %s missing", id)
	}
	if err := validateStagedDB(snap); err != nil {
		t.Fatalf("validate read-only snapshot: %v", err)
	}
	dataDir := t.TempDir()
	if err := rebuildCurrentSymlinks(snap, dataDir); err != nil {
		t.Fatalf("rebuild from read-only snapshot: %v", err)
	}
	target, err := os.Readlink(filepath.Join(dataDir, "functions", id, "current"))
	if err != nil || target != filepath.Join("versions", testCodeHash) {
		t.Fatalf("rebuilt symlink = %q, %v", target, err)
	}
	stage := t.TempDir()
	staged := filepath.Join(stage, "orva.db")
	copyFile(t, snap, staged)
	if err := os.Chmod(staged, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := validateRecoveryStage(stage, t.TempDir(), false); err != nil {
		t.Fatalf("validate read-only recovery stage: %v", err)
	}
	if got := hashFile(t, snap); got != before {
		t.Fatal("read-only inspection changed the snapshot")
	}
	if st, err := os.Stat(snap); err != nil || st.Mode().Perm() != 0o444 {
		t.Fatalf("snapshot permissions changed: %v %v", st, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "orva.db" {
		t.Fatalf("inspection created side files: %v", entries)
	}
}

// A filesystem path is not a DSN. '?' used to truncate it at the driver's
// query split, '#' and '%' were left for SQLite to reinterpret, and the
// legacy read-write open created the truncated path as a new empty database.
func TestInspectionEncodesReservedURICharacters(t *testing.T) {
	base := filepath.Join(t.TempDir(), "snap?dir#1%25")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(base, "orva.db")
	id := snapshotWithFunction(t, snap)

	live, err := loadLiveFunctionIDs(snap)
	if err != nil {
		t.Fatalf("load snapshot with reserved characters: %v", err)
	}
	if _, ok := live[id]; !ok {
		t.Fatalf("snapshot function %s missing", id)
	}
	if err := validateStagedDB(snap); err != nil {
		t.Fatalf("validate snapshot with reserved characters: %v", err)
	}
	dataDir := t.TempDir()
	if err := rebuildCurrentSymlinks(snap, dataDir); err != nil {
		t.Fatalf("rebuild snapshot with reserved characters: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "functions", id, "current")); err != nil {
		t.Fatalf("rebuilt symlink missing: %v", err)
	}

	stage := filepath.Join(t.TempDir(), "stage?dir#1%25")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stage, "orva.db")
	snapshotWithFunction(t, staged)
	if err := validateRecoveryStage(stage, t.TempDir(), false); err != nil {
		t.Fatalf("validate recovery stage with reserved characters: %v", err)
	}

	truncated := strings.SplitN(snap, "?", 2)[0]
	if truncated != snap {
		if _, err := os.Stat(truncated); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inspection created the truncated path %s: %v", truncated, err)
		}
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
