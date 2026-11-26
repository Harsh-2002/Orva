//go:build linux

package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func customLegacySource(t *testing.T, fn *database.Function) (string, string) {
	t.Helper()
	source := t.TempDir()
	db, err := database.New(filepath.Join(source, "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if fn != nil {
		if fn.Name == "" {
			fn.Name = "custom-" + fn.ID
		}
		if fn.Runtime == "" {
			fn.Runtime = "node"
		}
		if fn.Entrypoint == "" {
			fn.Entrypoint = "handler.js"
		}
		if fn.Status == "" {
			fn.Status = "active"
		}
		if fn.EnvVars == nil {
			fn.EnvVars = map[string]string{}
		}
		if err := db.InsertFunction(fn); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := filepath.Join(source, "snapshot.db")
	if err := SnapshotDB(db.WriteDB(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return source, snapshot
}

func customLegacyArchive(t *testing.T, fn *database.Function, layout func(string)) []byte {
	t.Helper()
	source, snapshot := customLegacySource(t, fn)
	if layout != nil {
		layout(source)
	}
	var archive bytes.Buffer
	if err := ArchiveTo(&archive, source, snapshot); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func writeCustomVersion(t *testing.T, root, id, hash string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "functions", id, "versions", hash)
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLegacyStageRejectsWALModeSnapshot(t *testing.T) {
	source := t.TempDir()
	dbPath := filepath.Join(source, "orva.db")
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	archive := archiveBytes(t, source, dbPath)
	if _, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "not a WAL database") {
		t.Fatalf("stage = %v, want WAL refusal", err)
	}
}

func TestLegacyStageRejectsIncompleteDeployedTrees(t *testing.T) {
	hash := strings.Repeat("a", 64)
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, nil)
	dest := t.TempDir()
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "no staged tree") {
		t.Fatalf("stage = %v, want missing staged tree", err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed stage left files: %v %v", entries, err)
	}

	archive = customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, func(root string) {
		writeCustomVersion(t, root, id, hash, map[string]string{".orva-ready": hash})
	})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "authored entrypoint") {
		t.Fatalf("stage = %v, want missing entrypoint", err)
	}
}

func TestLegacyStageNeverFallsBackToLiveCode(t *testing.T) {
	hash := strings.Repeat("a", 64)
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, nil)
	dest := t.TempDir()
	writeCustomVersion(t, dest, id, hash, map[string]string{"handler.js": "live only\n"})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("stage = %v, want staged-tree refusal", err)
	}
	mustBytes(t, filepath.Join(dest, "functions", id, "versions", hash, "handler.js"), []byte("live only\n"))
}

func TestLegacyStageNormalizesFlatCode(t *testing.T) {
	hash := strings.Repeat("b", 64)
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, func(root string) {
		dir := filepath.Join(root, "functions", id, "code")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "handler.js"), []byte("flat code\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	mustNotExist(t, filepath.Join(candidate.StageDir, "functions", id, "code"))
	mustBytes(t, filepath.Join(candidate.StageDir, "functions", id, "versions", hash, "handler.js"), []byte("flat code\n"))
	manifest, err := readAndVerifyManifest(candidate.StageDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := manifest.Files[filepath.ToSlash(filepath.Join("functions", id, "versions", hash, "handler.js"))]; !ok {
		t.Fatalf("manifest was not rewritten: %+v", manifest.Files)
	}
	if _, err := AcceptLegacyRestore(dest, candidate); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := ResolveLegacyRestore(dest); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	mustBytes(t, filepath.Join(dest, "functions", id, "versions", hash, "handler.js"), []byte("flat code\n"))
	mustNotExist(t, filepath.Join(dest, "functions", id, "code"))
}

func TestLegacyStageNormalizesManifestlessFlatCode(t *testing.T) {
	hash := strings.Repeat("c", 64)
	id := ids.New()
	source, snapshot := customLegacySource(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"})
	archive := writeLegacyTar(t, map[string][]byte{
		"orva.db": mustReadFile(t, snapshot),
		filepath.ToSlash(filepath.Join("functions", id, "code", "handler.js")): []byte("flat code\n"),
	})
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if candidate.ManifestSHA256 != "" {
		t.Fatal("manifestless archive gained a manifest")
	}
	mustBytes(t, filepath.Join(candidate.StageDir, "functions", id, "versions", hash, "handler.js"), []byte("flat code\n"))
	if _, err := AcceptLegacyRestore(dest, candidate); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := ResolveLegacyRestore(dest); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	_ = source
}

func TestLegacyStageRejectsFlatCodeForEmptyHash(t *testing.T) {
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, Entrypoint: "handler.js"}, func(root string) {
		dir := filepath.Join(root, "functions", id, "code")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "handler.js"), []byte("flat\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "without code_hash") {
		t.Fatalf("stage = %v, want empty-hash flat-code refusal", err)
	}
}

func TestLegacyStageRejectsDuplicateFlatAndVersionTrees(t *testing.T) {
	hash := strings.Repeat("d", 64)
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, func(root string) {
		writeCustomVersion(t, root, id, hash, map[string]string{"handler.js": "version\n", ".orva-ready": hash})
		code := filepath.Join(root, "functions", id, "code")
		if err := os.MkdirAll(code, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(code, "handler.js"), []byte("code\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "both code/") {
		t.Fatalf("stage = %v, want duplicate-layout refusal", err)
	}
}

func TestLegacyStageRejectsStagedFunctionWithoutRow(t *testing.T) {
	hash := strings.Repeat("e", 64)
	id := ids.New()
	source, snapshot := customLegacySource(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"})
	_ = source
	extra := ids.New()
	archive := writeLegacyTar(t, map[string][]byte{
		"orva.db": mustReadFile(t, snapshot),
		filepath.ToSlash(filepath.Join("functions", id, "versions", hash, "handler.js")):     []byte("ok\n"),
		filepath.ToSlash(filepath.Join("functions", id, "versions", hash, ".orva-ready")):    []byte(hash),
		filepath.ToSlash(filepath.Join("functions", extra, "versions", hash, "handler.js")):  []byte("extra\n"),
		filepath.ToSlash(filepath.Join("functions", extra, "versions", hash, ".orva-ready")): []byte(hash),
	})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "no database row") {
		t.Fatalf("stage = %v, want extra-function refusal", err)
	}
}

func TestLegacyStageValidatesEntrypoints(t *testing.T) {
	hash := strings.Repeat("f", 64)
	cases := []struct {
		name      string
		entry     string
		run       string
		files     map[string]string
		wantError string
	}{
		{
			name: "unsafe_authored", entry: "../handler.js", files: map[string]string{"handler.js": "x"},
			wantError: "unsafe authored entrypoint",
		},
		{
			name: "missing_authored", entry: "handler.js", files: map[string]string{".orva-ready": hash},
			wantError: "authored entrypoint",
		},
		{
			name: "unsafe_runtime", entry: "handler.ts", run: "../dist/handler.js",
			files:     map[string]string{"handler.ts": "x", "dist/handler.js": "x"},
			wantError: "unsafe runtime entrypoint",
		},
		{
			name: "missing_runtime", entry: "handler.ts", run: "dist/handler.js",
			files:     map[string]string{"handler.ts": "x"},
			wantError: "runtime entrypoint",
		},
		{
			name: "legacy_ts_ok", entry: "handler.ts",
			files: map[string]string{
				"handler.ts":      "x",
				"tsconfig.json":   `{"compilerOptions":{"outDir":"dist"}}`,
				"dist/handler.js": "x",
			},
		},
		{
			name: "explicit_ts_runtime_ok", entry: "handler.ts", run: "dist/handler.js",
			files: map[string]string{
				"handler.ts":      "x",
				"dist/handler.js": "x",
			},
		},
		{
			name: "legacy_ts_missing_compiled", entry: "handler.ts",
			files: map[string]string{
				"handler.ts":    "x",
				"tsconfig.json": `{"compilerOptions":{"outDir":"dist"}}`,
			},
			wantError: "compiled entrypoint",
		},
		{
			name: "legacy_ts_escaping_outdir_falls_back", entry: "handler.ts",
			files: map[string]string{
				"handler.ts":      "x",
				"tsconfig.json":   `{"compilerOptions":{"outDir":"../evil"}}`,
				"dist/handler.js": "x",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := ids.New()
			archive := customLegacyArchive(t, &database.Function{
				ID: id, CodeHash: hash, Entrypoint: tc.entry, RunEntrypoint: tc.run,
			}, func(root string) {
				files := map[string]string{".orva-ready": hash}
				for name, body := range tc.files {
					files[name] = body
				}
				writeCustomVersion(t, root, id, hash, files)
			})
			_, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{})
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("stage: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("stage = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestLegacyCompleteRequiresFinish(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := CompleteLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreFinishRequired) {
		t.Fatalf("complete before finish = %v", err)
	}
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	mustExist(t, paths.intent)
	mustExist(t, paths.plan)
	mustExist(t, paths.marker)
	mustExist(t, paths.stage)
	mustNotExist(t, paths.finished)
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	mustExist(t, paths.finished)
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatalf("complete after finish: %v", err)
	}
	mustNotExist(t, paths.finished)
	mustExist(t, paths.bundleFinished())
}

func TestLegacyControlWriterCapRefusedBeforePublication(t *testing.T) {
	dir := t.TempDir()
	value := map[string]string{"v": strings.Repeat("x", 64)}
	if err := writeLegacyJSONNew(filepath.Join(dir, "new"), value, 16); !errors.Is(err, ErrLegacyRestoreControlTooLarge) {
		t.Fatalf("capped new = %v", err)
	}
	mustNotExist(t, filepath.Join(dir, "new"))
	if err := writeLegacyJSONReplace(filepath.Join(dir, "replace"), value, 16); !errors.Is(err, ErrLegacyRestoreControlTooLarge) {
		t.Fatalf("capped replace = %v", err)
	}
	mustNotExist(t, filepath.Join(dir, "replace"))
}

func TestLegacyPlanFactsMustMatchIntent(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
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
	legacyRestoreFault = nil
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	raw := mustReadFile(t, paths.plan)
	var plan legacyPromotionPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	plan.StageIdentity.Ino++
	tampered, err := json.Marshal(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.plan, append(tampered, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
}

func TestLegacyPlanModeMustRemainPrivate(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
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
	legacyRestoreFault = nil
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	if err := os.Chmod(paths.plan, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("resolve = %v, want ambiguous", err)
	}
}

func TestLegacyDiscardCandidateNeverRemovesAcceptedStage(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	keep, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := DiscardLegacyCandidate(dest, candidate); err != nil {
		t.Fatalf("discard orphan: %v", err)
	}
	mustNotExist(t, candidate.StageDir)
	mustExist(t, keep.StageDir)
	if err := DiscardLegacyCandidate(dest, keep); err != nil {
		t.Fatalf("discard kept: %v", err)
	}

	accepted, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest, accepted); err != nil {
		t.Fatal(err)
	}
	if err := DiscardLegacyCandidate(dest, accepted); !errors.Is(err, ErrLegacyRestorePending) {
		t.Fatalf("discard accepted = %v", err)
	}
	mustExist(t, accepted.StageDir)

	dest2 := t.TempDir()
	planned, err := StageLegacyRestore(bytes.NewReader(archive), dest2, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	paths := newLegacyRestorePaths(dest2, planned.ID)
	if err := os.WriteFile(paths.plan, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := DiscardLegacyCandidate(dest2, planned); !errors.Is(err, ErrLegacyRestoreCandidateAccepted) {
		t.Fatalf("discard planned = %v", err)
	}
	mustExist(t, planned.StageDir)

	dest3 := t.TempDir()
	obstructed, err := StageLegacyRestore(bytes.NewReader(archive), dest3, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(obstructed.StageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := DiscardLegacyCandidate(dest3, obstructed); err == nil {
		t.Fatal("discard removed a non-0700 stage")
	}
	mustExist(t, obstructed.StageDir)

	dest4 := t.TempDir()
	failed, err := StageLegacyRestore(bytes.NewReader(archive), dest4, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dest4, instancefiles.LegacyRestoreFailedName(failed.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := DiscardLegacyCandidate(dest4, failed); !errors.Is(err, ErrLegacyRestoreCandidateAccepted) {
		t.Fatalf("discard failed evidence = %v", err)
	}
	mustExist(t, failed.StageDir)
}

func TestLegacyKeyModeIsSetBeforeExposure(t *testing.T) {
	id := ids.New()
	hash := strings.Repeat("a", 64)
	source, snapshot := customLegacySource(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"})
	writeCustomVersion(t, source, id, hash, map[string]string{"handler.js": "code\n", ".orva-ready": hash})
	if err := os.WriteFile(filepath.Join(source, ".master.key"), []byte("master\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := ArchiveTo(&archive, source, snapshot); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive.Bytes()), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest, candidate); err != nil {
		t.Fatal(err)
	}
	legacyRestoreFault = func(step string) error {
		if step == legacyStepBeforeNewKey {
			if _, err := os.Lstat(filepath.Join(dest, ".master.key")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("key was exposed before its mode was set")
			}
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if _, err := ResolveLegacyRestore(dest); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	legacyRestoreFault = nil
	st, err := os.Lstat(filepath.Join(dest, ".master.key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %v, %v", st.Mode().Perm(), err)
	}
}

func TestLegacyStageAllowsBenignFunctionRootFiles(t *testing.T) {
	hash := strings.Repeat("9", 64)
	id := ids.New()
	source, snapshot := customLegacySource(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"})
	writeCustomVersion(t, source, id, hash, map[string]string{"handler.js": "code\n", ".orva-ready": hash})
	if err := os.WriteFile(filepath.Join(source, "functions", id, "notes.txt"), []byte("operator notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := ArchiveTo(&archive, source, snapshot); err != nil {
		t.Fatal(err)
	}
	dest2 := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive.Bytes()), dest2, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest2, candidate); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLegacyRestore(dest2)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	if finished, err := FinishLegacyRestore(dest2); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest2); err != nil {
		t.Fatalf("complete: %v", err)
	}
	mustBytes(t, filepath.Join(dest2, "functions", id, "notes.txt"), []byte("operator notes\n"))
	mustBytes(t, filepath.Join(dest2, "functions", id, "versions", hash, "handler.js"), []byte("code\n"))
}

func TestLegacyStageRejectsFlatEntrypointAtFunctionRoot(t *testing.T) {
	hash := strings.Repeat("8", 64)
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, CodeHash: hash, Entrypoint: "handler.js"}, func(root string) {
		writeCustomVersion(t, root, id, hash, map[string]string{"handler.js": "code\n", ".orva-ready": hash})
		if err := os.WriteFile(filepath.Join(root, "functions", id, "handler.js"), []byte("flat\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := StageLegacyRestore(bytes.NewReader(archive), t.TempDir(), LegacyStageOptions{}); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "flat entrypoint") {
		t.Fatalf("stage = %v, want flat-entrypoint refusal", err)
	}
}

func TestLegacyFinishVerifiesLiveCodeAfterMigrations(t *testing.T) {
	hash := strings.Repeat("a", 64)
	id := ids.New()
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: id, Hash: hash, Content: "code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dest.root, "functions", id, "versions", hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("finish missing version = %v", err)
	}
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	if _, err := os.Lstat(paths.finished); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("finish recorded despite missing version: %v", err)
	}
}

func TestLegacyFinishRejectsUnplannedLiveFunction(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	extra := ids.New()
	if err := os.Mkdir(filepath.Join(dest.root, "functions", extra), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("finish unplanned live dir = %v", err)
	}
}

func TestLegacyFinishRejectsEmptyHashLiveCode(t *testing.T) {
	id := ids.New()
	archive := customLegacyArchive(t, &database.Function{ID: id, Entrypoint: "handler.js"}, nil)
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest, candidate); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dest, "functions", id, "versions", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FinishLegacyRestore(dest); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("finish empty-hash live code = %v", err)
	}
}

func TestLegacyResolveRejectsOldPendingPlanVersion(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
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
	legacyRestoreFault = nil
	paths := newLegacyRestorePaths(dest.root, intent.ID)
	raw := mustReadFile(t, paths.plan)
	var plan legacyPromotionPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	plan.Version = 1
	tampered, err := json.Marshal(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.plan, append(tampered, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("old plan version = %v", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
}

func TestLegacyResolveEmptyDataDirectoryBootsNormally(t *testing.T) {
	dest := t.TempDir()
	res, err := ResolveLegacyRestore(dest)
	if err != nil || res.Status != LegacyRestoreNone {
		t.Fatalf("empty data dir = %+v, %v", res, err)
	}
	mustNotExist(t, filepath.Join(dest, "orva.db"))
	mustNotExist(t, filepath.Join(dest, "functions"))
}

func TestLegacyResolveRejectsIncompleteBundleWithoutDatabase(t *testing.T) {
	dest := t.TempDir()
	id := ids.New()
	bundle := filepath.Join(dest, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "orva.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("incomplete bundle = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "orva.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolver created a database: %v", err)
	}
}

func TestLegacyResolveRefusesCompletedEvidenceWithoutDatabase(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dest.root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("missing completed db = %v", err)
	}
	mustNotExist(t, filepath.Join(dest.root, "orva.db"))
}

func TestLegacyAcceptRefusesIncompleteBundleResidue(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "code\n"})
	dest := t.TempDir()
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dest, instancefiles.LegacyRestoreRollbackName(ids.New()))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "orva.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcceptLegacyRestore(dest, candidate); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("accept incomplete residue = %v", err)
	}
	mustNotExist(t, filepath.Join(dest, instancefiles.LegacyRestoreIntentName))
	dest2 := t.TempDir()
	bundle2 := filepath.Join(dest2, instancefiles.LegacyRestoreRollbackName(ids.New()))
	if err := os.Mkdir(bundle2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle2, "orva.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StageLegacyRestore(bytes.NewReader(archive), dest2, LegacyStageOptions{}); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("stage incomplete residue = %v", err)
	}
}

func TestLegacyResolveRejectsUnsupportedLiveFunctionDir(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if err := os.Mkdir(filepath.Join(dest.root, "functions", "notes.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("unsupported live dir = %v", err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
}

func TestLegacyAcceptAllowsRestoreAfterCompletedEvidence(t *testing.T) {
	id := ids.New()
	hash := strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: id, Hash: hash, Content: "code\n"})
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("finish = %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest.root, LegacyStageOptions{})
	if err != nil {
		t.Fatalf("stage after completed evidence: %v", err)
	}
	if _, err := AcceptLegacyRestore(dest.root, candidate); err != nil {
		t.Fatalf("accept after completed evidence: %v", err)
	}
	mustExist(t, filepath.Join(dest.root, instancefiles.LegacyRestoreIntentName))
}

func TestLegacyDisplacedFunctionsRestoreOnRollback(t *testing.T) {
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: ids.New(), Hash: strings.Repeat("a", 64), Content: "new code\n"})
	dest := newLegacyDestination(t)
	_, intent := stageAndAcceptLegacy(t, archive, dest.root)
	fired := false
	legacyRestoreFault = func(step string) error {
		if !fired && step == legacyStepAfterOldFunction {
			fired = true
			return errLegacySimulatedCrash
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if _, err := ResolveLegacyRestore(dest.root); err == nil {
		t.Fatal("expected displaced move stop")
	}
	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterRollback {
			return errLegacySimulatedCrash
		}
		return nil
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("rollback stop = %v", err)
	}
	legacyRestoreFault = nil
	mustBytes(t, filepath.Join(dest.root, "functions", dest.collidingID, "versions", dest.collidingHash, "handler.js"), []byte(dest.collidingBody))
	mustBytes(t, filepath.Join(dest.root, "functions", dest.unrelatedID, "versions", dest.unrelatedHash, "handler.js"), []byte(dest.unrelatedBody))
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || res.Status != LegacyRestorePromoted {
		t.Fatalf("resolve after rollback = %+v, %v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(dest.root, "functions", dest.unrelatedID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("displaced function stayed live after promotion: %v", err)
	}
	bundle := filepath.Join(dest.root, instancefiles.LegacyRestoreRollbackName(intent.ID))
	mustBytes(t, filepath.Join(bundle, dest.unrelatedID, "versions", dest.unrelatedHash, "handler.js"), []byte(dest.unrelatedBody))
}
