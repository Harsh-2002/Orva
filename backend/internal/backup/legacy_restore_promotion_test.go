//go:build linux

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/internal/ids"
)

type legacyFunctionSpec struct {
	ID      string
	Hash    string
	Content string
}

func newLegacySource(t *testing.T, specs ...legacyFunctionSpec) (string, string, []byte) {
	t.Helper()
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	for i, spec := range specs {
		if err := db.InsertFunction(&database.Function{
			ID:          spec.ID,
			Name:        fmt.Sprintf("legacy-restore-%d-%s", i, spec.ID),
			Runtime:     "node",
			Entrypoint:  "handler.js",
			TimeoutMS:   30000,
			MemoryMB:    64,
			CPUs:        0.5,
			EnvVars:     map[string]string{},
			NetworkMode: "none",
			Status:      "active",
			CodeHash:    spec.Hash,
		}); err != nil {
			t.Fatal(err)
		}
		writeLegacyVersion(t, source, spec.ID, spec.Hash, spec.Content)
	}
	if err := os.WriteFile(filepath.Join(source, ".master.key"), []byte("source-master-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ".admin-key"), []byte("source-admin-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := ArchiveTo(&archive, source, snapshot); err != nil {
		t.Fatal(err)
	}
	return source, snapshot, archive.Bytes()
}

func writeLegacyVersion(t *testing.T, root, id, hash, content string) {
	t.Helper()
	dir := filepath.Join(root, "functions", id, "versions", hash)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "handler.js"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".orva-ready"), []byte(hash), 0o644); err != nil {
		t.Fatal(err)
	}
}

type legacyDestination struct {
	root          string
	oldDB         []byte
	oldWAL        []byte
	oldSHM        []byte
	oldJournal    []byte
	oldMaster     []byte
	oldAdmin      []byte
	collidingID   string
	collidingHash string
	collidingBody string
	unrelatedID   string
	unrelatedHash string
	unrelatedBody string
}

func newLegacyDestination(t *testing.T) *legacyDestination {
	t.Helper()
	root := t.TempDir()
	d := &legacyDestination{
		root:          root,
		oldDB:         []byte("old database bytes\n"),
		oldWAL:        []byte("old wal bytes\n"),
		oldSHM:        []byte("old shm bytes\n"),
		oldJournal:    []byte("old journal bytes\n"),
		oldMaster:     []byte("old-master-key\n"),
		oldAdmin:      []byte("old-admin-key\n"),
		collidingID:   ids.New(),
		collidingHash: strings.Repeat("c", 64),
		collidingBody: "old colliding code\n",
		unrelatedID:   ids.New(),
		unrelatedHash: strings.Repeat("d", 64),
		unrelatedBody: "unrelated code\n",
	}
	for name, data := range map[string][]byte{
		"orva.db":     d.oldDB,
		"orva.db-wal": d.oldWAL,
		"orva.db-shm": d.oldSHM,
		".master.key": d.oldMaster,
		".admin-key":  d.oldAdmin,
	} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeLegacyVersion(t, root, d.collidingID, d.collidingHash, d.collidingBody)
	if err := os.Symlink(filepath.Join("versions", d.collidingHash), filepath.Join(root, "functions", d.collidingID, "current")); err != nil {
		t.Fatal(err)
	}
	writeLegacyVersion(t, root, d.unrelatedID, d.unrelatedHash, d.unrelatedBody)
	return d
}

func (d *legacyDestination) addJournal(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(d.root, "orva.db-journal"), d.oldJournal, 0o600); err != nil {
		t.Fatal(err)
	}
}

func stageAndAcceptLegacy(t *testing.T, archive []byte, dataDir string) (*LegacyCandidate, *LegacyRestoreIntent) {
	t.Helper()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dataDir, LegacyStageOptions{ArchiveName: "backup.tar.gz"})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	intent, err := AcceptLegacyRestore(dataDir, candidate)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	return candidate, intent
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s should not exist: %v", path, err)
	}
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s should exist: %v", path, err)
	}
}

func mustBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got := mustReadFile(t, path)
	if !bytes.Equal(got, want) {
		t.Fatalf("%s changed: got %q want %q", path, got, want)
	}
}

func mustFileDigest(t *testing.T, path, want string) {
	t.Helper()
	got, err := sha256File(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s digest = %s, want %s", path, got, want)
	}
}

func TestLegacyStageAcceptChangesNoLivePath(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{
		ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n",
	})
	dest := newLegacyDestination(t)
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest.root, LegacyStageOptions{ArchiveName: "../unsafe/name.tar.gz"})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if candidate.Archive != "name.tar.gz" {
		t.Fatalf("archive label = %q", candidate.Archive)
	}
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
	mustBytes(t, filepath.Join(dest.root, ".master.key"), dest.oldMaster)
	mustBytes(t, filepath.Join(dest.root, "functions", dest.collidingID, "versions", dest.collidingHash, "handler.js"), []byte(dest.collidingBody))

	intent, err := AcceptLegacyRestore(dest.root, candidate)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	raw := mustReadFile(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	for _, forbidden := range [][]byte{
		[]byte(dest.collidingID),
		[]byte(dest.unrelatedID),
		dest.oldMaster,
		[]byte(`"old_db"`),
		[]byte(`"functions"`),
	} {
		if bytes.Contains(raw, forbidden) {
			t.Fatalf("intent carried live inventory %q: %s", forbidden, raw)
		}
	}
	if intent.ID != candidate.ID || intent.DB.Identity != candidate.DB.Identity {
		t.Fatalf("intent does not describe the candidate: %+v", intent)
	}
	if _, err := AcceptLegacyRestore(dest.root, candidate); !errors.Is(err, ErrLegacyRestorePending) {
		t.Fatalf("second accept = %v, want pending", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
}

func TestLegacyResolvePromotesAndPreservesOldState(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	dest := newLegacyDestination(t)
	// The colliding function row in the new database must describe the
	// colliding old directory; the source fixture uses its own id, so seed a
	// second old directory that matches the staged function id.
	writeLegacyVersion(t, dest.root, newID, newHash, "old colliding code\n")
	candidate, intent := stageAndAcceptLegacy(t, archive, dest.root)
	dest.addJournal(t)

	res, err := ResolveLegacyRestore(dest.root)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if res.Status != LegacyRestorePromoted || !res.NeedsFinish {
		t.Fatalf("resolution = %+v", res)
	}
	liveDB := filepath.Join(dest.root, "orva.db")
	mustFileDigest(t, liveDB, candidate.DB.SHA256)
	bundle := filepath.Join(dest.root, instancefiles.LegacyRestoreRollbackName(intent.ID))
	mustBytes(t, filepath.Join(bundle, "orva.db"), dest.oldDB)
	mustBytes(t, filepath.Join(bundle, "orva.db-wal"), dest.oldWAL)
	mustBytes(t, filepath.Join(bundle, "orva.db-shm"), dest.oldSHM)
	mustBytes(t, filepath.Join(bundle, "orva.db-journal"), dest.oldJournal)
	mustBytes(t, filepath.Join(bundle, "master.key"), dest.oldMaster)
	mustBytes(t, filepath.Join(bundle, "admin.key"), dest.oldAdmin)
	mustBytes(t, filepath.Join(dest.root, ".master.key"), []byte("source-master-key\n"))
	mustBytes(t, filepath.Join(dest.root, ".admin-key"), []byte("source-admin-key\n"))
	mustBytes(t, filepath.Join(dest.root, "functions", newID, "versions", newHash, "handler.js"), []byte("new code\n"))
	mustBytes(t, filepath.Join(bundle, newID, "versions", newHash, "handler.js"), []byte("old colliding code\n"))
	mustBytes(t, filepath.Join(bundle, dest.unrelatedID, "versions", dest.unrelatedHash, "handler.js"), []byte(dest.unrelatedBody))
	mustBytes(t, filepath.Join(bundle, dest.collidingID, "versions", dest.collidingHash, "handler.js"), []byte(dest.collidingBody))
	mustNotExist(t, filepath.Join(dest.root, "functions", dest.unrelatedID))
	mustNotExist(t, filepath.Join(dest.root, "functions", dest.collidingID))
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestorePlanName(intent.ID)))
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreCommittedName(intent.ID)))

	finished, err := FinishLegacyRestore(dest.root)
	if err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	target, err := os.Readlink(filepath.Join(dest.root, "functions", newID, "current"))
	if err != nil || target != filepath.Join("versions", newHash) {
		t.Fatalf("current target = %q, %v", target, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete: %v", err)
	}
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreStageName(intent.ID)))
	mustExist(t, filepath.Join(bundle, "restore.json"))
	mustExist(t, filepath.Join(bundle, "promotion-plan.json"))
	mustExist(t, filepath.Join(bundle, "committed.json"))
	res, err = ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestoreNone {
		t.Fatalf("resolve after complete = %+v, %v", res, err)
	}
}

func TestLegacyResolveEveryCrashBoundary(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	steps := []string{
		legacyStepAfterPlan,
		legacyStepBeforeOldDB,
		legacyStepAfterOldDB,
		legacyStepAfterOldSidecar,
		legacyStepAfterOldKey,
		legacyStepAfterOldFunction,
		legacyStepAfterOldSet,
		legacyStepBeforeNewKey,
		legacyStepAfterNewKey,
		legacyStepBeforeNewFunction,
		legacyStepAfterNewFunction,
		legacyStepBeforeDBCommit,
		legacyStepAfterDBCommit,
		legacyStepBeforeMarker,
		legacyStepAfterMarker,
	}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			dest := newLegacyDestination(t)
			writeLegacyVersion(t, dest.root, newID, newHash, "old colliding code\n")
			candidate, _ := stageAndAcceptLegacy(t, archive, dest.root)
			dest.addJournal(t)
			fired := false
			legacyRestoreFault = func(got string) error {
				if !fired && got == step {
					fired = true
					return errLegacySimulatedCrash
				}
				return nil
			}
			t.Cleanup(func() { legacyRestoreFault = nil })
			if _, err := ResolveLegacyRestore(dest.root); err == nil {
				t.Fatalf("expected the injected stop at %s", step)
			}
			legacyRestoreFault = nil
			res, err := ResolveLegacyRestore(dest.root)
			if err != nil {
				t.Fatalf("recovery: %v", err)
			}
			if res.Status != LegacyRestorePromoted && res.Status != LegacyRestoreCommitted {
				t.Fatalf("recovery status = %+v", res)
			}
			mustFileDigest(t, filepath.Join(dest.root, "orva.db"), candidate.DB.SHA256)
			bundle := filepath.Join(dest.root, instancefiles.LegacyRestoreRollbackName(res.ID))
			mustBytes(t, filepath.Join(bundle, "orva.db"), dest.oldDB)
			mustBytes(t, filepath.Join(bundle, "orva.db-wal"), dest.oldWAL)
		})
	}
}

func TestLegacyResolveRefusesThirdDatabase(t *testing.T) {
	t.Cleanup(func() { legacyRestoreFault = nil })
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	fired := false
	legacyRestoreFault = func(step string) error {
		if !fired && step == legacyStepAfterPlan {
			fired = true
			return errLegacySimulatedCrash
		}
		return nil
	}
	if _, err := ResolveLegacyRestore(dest.root); err == nil {
		t.Fatal("expected the plan stop")
	}
	legacyRestoreFault = nil
	if err := os.Remove(filepath.Join(dest.root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest.root, "orva.db"), []byte("third database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveLegacyRestore(dest.root)
	if !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), []byte("third database\n"))
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
}

func TestLegacyResolveRejectsInvalidCandidateAndRetainsEvidence(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	dest := newLegacyDestination(t)
	candidate, _ := stageAndAcceptLegacy(t, archive, dest.root)
	// Deleting a manifest-listed file is a deterministic archive defect, not
	// an ambiguous live state.
	if err := os.Remove(filepath.Join(candidate.StageDir, "functions", newID, "versions", newHash, "handler.js")); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if res.Status != LegacyRestoreRejected {
		t.Fatalf("resolution = %+v", res)
	}
	failed := filepath.Join(dest.root, instancefiles.LegacyRestoreFailedName(candidate.ID))
	mustExist(t, failed)
	mustExist(t, filepath.Join(failed, "reason.txt"))
	mustExist(t, filepath.Join(failed, "restore.json"))
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
	mustExist(t, candidate.StageDir)
	finished, err := FinishLegacyRestore(dest.root)
	if err != nil || finished {
		t.Fatalf("finish after rejection = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete after rejection: %v", err)
	}
	res, err = ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestoreRejected {
		t.Fatalf("resolve after rejection = %+v, %v", res, err)
	}
}

func TestLegacyResolveManifestlessArchive(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	source, snapshot, _ := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	archive := manifestlessArchive(t, source, snapshot, newID, newHash, "new code\n")
	dest := newLegacyDestination(t)
	writeLegacyVersion(t, dest.root, newID, newHash, "old colliding code\n")
	candidate, _ := stageAndAcceptLegacy(t, archive, dest.root)
	if candidate.ManifestSHA256 != "" {
		t.Fatalf("manifestless candidate carried %q", candidate.ManifestSHA256)
	}
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	mustFileDigest(t, filepath.Join(dest.root, "orva.db"), candidate.DB.SHA256)
	mustBytes(t, filepath.Join(dest.root, "functions", newID, "versions", newHash, "handler.js"), []byte("new code\n"))
}

func manifestlessArchive(t *testing.T, source, snapshot, id, hash, content string) []byte {
	t.Helper()
	entries := map[string][]byte{
		"orva.db": mustReadFile(t, snapshot),
		filepath.ToSlash(filepath.Join("functions", id, "versions", hash, "handler.js")):  []byte(content),
		filepath.ToSlash(filepath.Join("functions", id, "versions", hash, ".orva-ready")): []byte(hash),
		"keys/master.key": mustReadFile(t, filepath.Join(source, ".master.key")),
		"keys/admin.key":  mustReadFile(t, filepath.Join(source, ".admin-key")),
	}
	return writeLegacyTar(t, entries)
}

func writeLegacyTar(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := entries[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestLegacyAcceptRefusesLiveRollbackJournal(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	dest.addJournal(t)
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest.root, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := AcceptLegacyRestore(dest.root, candidate); err == nil || !strings.Contains(err.Error(), "rollback journal") {
		t.Fatalf("accept = %v, want journal refusal", err)
	}
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
	mustBytes(t, filepath.Join(dest.root, "orva.db-journal"), dest.oldJournal)
}

func TestLegacyResolveMarkerSurvivesDatabaseInodeChange(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	live := filepath.Join(dest.root, "orva.db")
	data := mustReadFile(t, live)
	moved := filepath.Join(dest.root, "orva.db.pre-migration")
	if err := os.Rename(live, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, data, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestoreCommitted {
		t.Fatalf("resolve after inode change = %+v, %v", res, err)
	}
	mustBytes(t, live, data)
	mustBytes(t, moved, data)
}

func TestLegacyPromotedDatabaseSurvivesBootMigrations(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	dest := newLegacyDestination(t)
	writeLegacyVersion(t, dest.root, newID, newHash, "old colliding code\n")
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	db, err := database.New(filepath.Join(dest.root, "orva.db"))
	if err != nil {
		t.Fatalf("open promoted database: %v", err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate promoted database: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestoreCommitted {
		t.Fatalf("resolve after migrations = %+v, %v", res, err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish after migrations = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete after migrations: %v", err)
	}
}

func TestLegacyResolveRefusesBundleObstruction(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	bundle := filepath.Join(dest.root, instancefiles.LegacyRestoreRollbackName(intent.ID))
	if err := os.WriteFile(bundle, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
	mustBytes(t, bundle, []byte("not a directory\n"))
}

func TestLegacyFinishAndCompleteFaultBoundaries(t *testing.T) {
	t.Cleanup(func() { legacyRestoreFault = nil })
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	legacyRestoreFault = func(step string) error {
		if step == legacyStepBeforeFinish {
			return errLegacySimulatedCrash
		}
		return nil
	}
	if _, err := FinishLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("finish fault = %v", err)
	}
	legacyRestoreFault = nil
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish retry = %v, %v", finished, err)
	}

	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterFinish {
			return errLegacySimulatedCrash
		}
		return nil
	}
	if _, err := FinishLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("finish after fault = %v", err)
	}
	legacyRestoreFault = nil
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish after retry = %v, %v", finished, err)
	}

	legacyRestoreFault = func(step string) error {
		if step == legacyStepBeforeComplete {
			return errLegacySimulatedCrash
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if err := CompleteLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("complete fault = %v", err)
	}
	legacyRestoreFault = nil
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete retry: %v", err)
	}
}

func TestLegacyCompleteStopsAfterMovingEvidence(t *testing.T) {
	t.Cleanup(func() { legacyRestoreFault = nil })
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterComplete {
			return errLegacySimulatedCrash
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if err := CompleteLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("complete after fault = %v", err)
	}
	legacyRestoreFault = nil
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	mustNotExist(t, paths.intent)
	mustExist(t, paths.bundleRestore())
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete after retry: %v", err)
	}
}

func TestLegacyResolveRetryAfterRollbackStop(t *testing.T) {
	t.Cleanup(func() { legacyRestoreFault = nil })
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	fired := false
	legacyRestoreFault = func(step string) error {
		if !fired && step == legacyStepAfterPlan {
			fired = true
			return errLegacySimulatedCrash
		}
		return nil
	}
	if _, err := ResolveLegacyRestore(dest.root); err == nil {
		t.Fatal("expected plan stop")
	}
	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterRollback {
			return errLegacySimulatedCrash
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("rollback stop = %v", err)
	}
	legacyRestoreFault = nil
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve after rollback stop = %+v, %v", res, err)
	}
}

func TestLegacyResolveFreshDataDirectory(t *testing.T) {
	newID := ids.New()
	newHash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: newID, Hash: newHash, Content: "new code\n"})
	dest := t.TempDir()
	candidate, _ := stageAndAcceptLegacy(t, archive, dest)
	res, err := ResolveLegacyRestore(dest)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	mustFileDigest(t, filepath.Join(dest, "orva.db"), candidate.DB.SHA256)
	mustBytes(t, filepath.Join(dest, "functions", newID, "versions", newHash, "handler.js"), []byte("new code\n"))
	if finished, err := FinishLegacyRestore(dest); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

func TestLegacyResolveReadsControlFilesFromBundle(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	if err := os.Rename(paths.plan, paths.bundlePlan()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(paths.marker, paths.bundleMarker()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(paths.finished, paths.bundleFinished()); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestoreCommitted {
		t.Fatalf("resolve with bundled control files = %+v, %v", res, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete: %v", err)
	}
	mustNotExist(t, paths.intent)
	mustExist(t, paths.bundleRestore())
	mustExist(t, paths.bundleFinished())
}

func TestLegacySyncUsesOnlyNewStagePrefix(t *testing.T) {
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, "orva.db"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dest, "restore-stage-old")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest)
	if err != nil || res.Status != LegacyRestoreNone {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	mustNotExist(t, candidate.StageDir)
	mustExist(t, old)
}

func TestLegacyLegacyCodeArchivePromotes(t *testing.T) {
	id := ids.New()
	hash := strings.Repeat("e", 64)
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertFunction(&database.Function{
		ID: id, Name: "legacy-code", Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5, EnvVars: map[string]string{},
		NetworkMode: "none", Status: "active", CodeHash: hash,
	}); err != nil {
		t.Fatal(err)
	}
	codeDir := filepath.Join(source, "functions", id, "code")
	if err := os.MkdirAll(codeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codeDir, "handler.js"), []byte("legacy code\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := ArchiveTo(&archive, source, snapshot); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	candidate, _ := stageAndAcceptLegacy(t, archive.Bytes(), dest)
	res, err := ResolveLegacyRestore(dest)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	mustBytes(t, filepath.Join(dest, "functions", id, "versions", hash, "handler.js"), []byte("legacy code\n"))
	mustNotExist(t, filepath.Join(dest, "functions", id, "code"))
	mustFileDigest(t, filepath.Join(dest, "orva.db"), candidate.DB.SHA256)
}

func TestLegacyResolveOldDatabaseWithoutMainFileRefused(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if err := os.Remove(filepath.Join(dest.root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db-wal"), dest.oldWAL)
	mustNotExist(t, filepath.Join(dest.root, "orva.db"))
}

func TestLegacyAcceptRefusesSidecarsWithoutDatabase(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	if err := os.Remove(filepath.Join(dest.root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest.root, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := AcceptLegacyRestore(dest.root, candidate); err == nil || !strings.Contains(err.Error(), "exists without orva.db") {
		t.Fatalf("accept = %v, want database-set refusal", err)
	}
	mustNotExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
	mustBytes(t, filepath.Join(dest.root, "orva.db-wal"), dest.oldWAL)
}

func TestLegacyIntentValidationRejectsModeChange(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	intentPath := filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName)
	if err := os.Chmod(intentPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
}

func TestLegacyIntentRoundTripIsCanonical(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := t.TempDir()
	_, intent := stageAndAcceptLegacy(t, archive, dest)
	raw := mustReadFile(t, filepath.Join(dest, instancefiles.LegacyRestoreIntentName))
	var decoded LegacyRestoreIntent
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ID != intent.ID || decoded.Version != legacyRestoreControlVersion {
		t.Fatalf("decoded intent = %+v", decoded)
	}
}

func TestLegacyStageAndAcceptHonorPendingControls(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := t.TempDir()
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	// A forged candidate id must not attach to control files from another
	// restore. Build a real candidate, then plant a stale plan for its id.
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage second: %v", err)
	}
	paths := newLegacyRestorePaths(dest, candidate.ID)
	if err := os.WriteFile(paths.plan, []byte("stale plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest, candidate); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("accept with forged control = %v", err)
	}
	mustNotExist(t, filepath.Join(dest, instancefiles.LegacyRestoreIntentName))

	// A pending intent refuses a new stage before extraction.
	dest2 := t.TempDir()
	stageAndAcceptLegacy(t, archive, dest2)
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest2, LegacyStageOptions{}); !errors.Is(err, ErrLegacyRestorePending) {
		t.Fatalf("stage with pending intent = %v", err)
	}
}
