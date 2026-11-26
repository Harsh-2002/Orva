package legacyrestorestate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func writeControlFile(t *testing.T, path string, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return raw
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func intentRecord(id string) map[string]any {
	return map[string]any{
		"version":     1,
		"id":          id,
		"accepted_at": "2026-11-27T00:00:00Z",
		"stage_dir":   instancefiles.LegacyRestoreStageName(id),
	}
}

func planRecord(id, restoreSHA string, version int) map[string]any {
	if restoreSHA == "" {
		restoreSHA = digest([]byte("intent"))
	}
	return map[string]any{
		"version":       version,
		"intent_id":     id,
		"intent_sha256": restoreSHA,
		"created_at":    "2026-11-27T00:00:00Z",
		"stage_dir":     instancefiles.LegacyRestoreStageName(id),
		"bundle_dir":    instancefiles.LegacyRestoreRollbackName(id),
		"new_db":        map[string]any{"identity": map[string]any{"dev": 1, "ino": 2}, "size": 4096, "sha256": digest([]byte("db"))},
	}
}

func markerRecord(id, planSHA string) map[string]any {
	return map[string]any{
		"version":      2,
		"intent_id":    id,
		"plan_sha256":  planSHA,
		"committed_at": "2026-11-27T00:00:00Z",
		"new_db":       map[string]any{"identity": map[string]any{"dev": 1, "ino": 2}, "size": 4096, "sha256": digest([]byte("db"))},
	}
}

func finishedRecord(id, planSHA string) map[string]any {
	return map[string]any{
		"version":     2,
		"intent_id":   id,
		"plan_sha256": planSHA,
		"finished_at": "2026-11-27T00:00:00Z",
	}
}

func writeLiveDB(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "orva.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectIgnoresScratchSharedWithGuardedRestore(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	report, err := Inspect(root)
	if err != nil || report.State != None {
		t.Fatalf("fresh = %+v, %v", report, err)
	}

	if err := os.Mkdir(filepath.Join(root, "restore-stage-old"), 0o700); err != nil {
		t.Fatal(err)
	}
	report, err = Inspect(root)
	if err != nil || report.State != None {
		t.Fatalf("old stage with db = %+v, %v", report, err)
	}
	if err := os.Remove(filepath.Join(root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	report, err = Inspect(root)
	if err != nil || report.State != None {
		t.Fatalf("old stage without db = %+v, %v", report, err)
	}
}

func TestInspectActiveIntentAndEmptyBundle(t *testing.T) {
	root := t.TempDir()
	id := ids.New()
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreIntentName), intentRecord(id))
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "orva.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(root)
	if err != nil || report.State != Active {
		t.Fatalf("active bundle = %+v, %v", report, err)
	}
}

func TestInspectActiveIntentOldPlanVersionRefused(t *testing.T) {
	root := t.TempDir()
	id := ids.New()
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreIntentName), intentRecord(id))
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(id)), planRecord(id, "", 1))
	report, err := Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("old plan = %+v, %v", report, err)
	}
}

func TestInspectActiveIntentIgnoresRejectedOldPlan(t *testing.T) {
	root := t.TempDir()
	active, old := ids.New(), ids.New()
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreIntentName), intentRecord(active))
	if err := os.Mkdir(filepath.Join(root, instancefiles.LegacyRestoreFailedName(old)), 0o700); err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(old)), planRecord(old, "", 1))
	report, err := Inspect(root)
	if err != nil || report.State != Active {
		t.Fatalf("active plus rejected plan = %+v, %v", report, err)
	}
}

func TestInspectActiveIntentPartialControlMove(t *testing.T) {
	root := t.TempDir()
	id := ids.New()
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreIntentName), intentRecord(id))
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	planRaw := writeControlFile(t, filepath.Join(bundle, "promotion-plan.json"), planRecord(id, "", 2))
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreCommittedName(id)), markerRecord(id, digest(planRaw)))
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreFinishedName(id)), finishedRecord(id, digest(planRaw)))
	report, err := Inspect(root)
	if err != nil || report.State != Active {
		t.Fatalf("partial control move = %+v, %v", report, err)
	}
}

func TestInspectUnsupportedControlName(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	if err := os.WriteFile(filepath.Join(root, ".orva-legacy-restore-future-"+ids.New()), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("unknown control = %+v, %v", report, err)
	}
}

func TestInspectCompletedBundle(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	id := ids.New()
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	restoreRaw := writeControlFile(t, filepath.Join(bundle, "restore.json"), intentRecord(id))
	planRaw := writeControlFile(t, filepath.Join(bundle, "promotion-plan.json"), planRecord(id, digest(restoreRaw), 2))
	writeControlFile(t, filepath.Join(bundle, "committed.json"), markerRecord(id, digest(planRaw)))
	writeControlFile(t, filepath.Join(bundle, "finished.json"), finishedRecord(id, digest(planRaw)))
	report, err := Inspect(root)
	if err != nil || report.State != Completed {
		t.Fatalf("completed = %+v, %v", report, err)
	}
	if err := os.Remove(filepath.Join(root, "orva.db")); err != nil {
		t.Fatal(err)
	}
	report, err = Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("completed without db = %+v, %v", report, err)
	}
}

func TestInspectCompletedBundleControlMismatch(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	id, other := ids.New(), ids.New()
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	restoreRaw := writeControlFile(t, filepath.Join(bundle, "restore.json"), intentRecord(id))
	planRaw := writeControlFile(t, filepath.Join(bundle, "promotion-plan.json"), planRecord(other, digest(restoreRaw), 2))
	writeControlFile(t, filepath.Join(bundle, "committed.json"), markerRecord(id, digest(planRaw)))
	report, err := Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("mismatch = %+v, %v", report, err)
	}
}

func TestInspectIncompleteBundle(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	id := ids.New()
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "orva.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("incomplete = %+v, %v", report, err)
	}
}

func TestInspectRejectedEvidence(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	id := ids.New()
	failed := filepath.Join(root, instancefiles.LegacyRestoreFailedName(id))
	if err := os.Mkdir(failed, 0o700); err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(failed, "reason.txt"), map[string]any{"reason": "bad"})
	report, err := Inspect(root)
	if err != nil || report.State != Rejected {
		t.Fatalf("failed alone = %+v, %v", report, err)
	}
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(id)), planRecord(id, "", 1))
	report, err = Inspect(root)
	if err != nil || report.State != Rejected {
		t.Fatalf("failed plan = %+v, %v", report, err)
	}
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreCommittedName(id)), markerRecord(id, digest([]byte("x"))))
	report, err = Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("failed marker = %+v, %v", report, err)
	}
}

func TestInspectResidueContradictions(t *testing.T) {
	cases := []struct {
		name string
		seed func(t *testing.T, root, id string)
	}{
		{
			name: "committed marker without plan",
			seed: func(t *testing.T, root, id string) {
				writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreCommittedName(id)), markerRecord(id, digest([]byte("x"))))
			},
		},
		{
			name: "finished marker without plan",
			seed: func(t *testing.T, root, id string) {
				writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestoreFinishedName(id)), finishedRecord(id, digest([]byte("x"))))
			},
		},
		{
			name: "failed evidence next to completed bundle",
			seed: func(t *testing.T, root, id string) {
				bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
				if err := os.Mkdir(bundle, 0o700); err != nil {
					t.Fatal(err)
				}
				writeControlFile(t, filepath.Join(bundle, "restore.json"), intentRecord(id))
				if err := os.Mkdir(filepath.Join(root, instancefiles.LegacyRestoreFailedName(id)), 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeLiveDB(t, root)
			tc.seed(t, root, ids.New())
			report, err := Inspect(root)
			if err != nil || report.State != Ambiguous {
				t.Fatalf("residue = %+v, %v", report, err)
			}
		})
	}
}

func TestInspectContradictoryOldEvidence(t *testing.T) {
	root := t.TempDir()
	writeLiveDB(t, root)
	id := ids.New()
	writeControlFile(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(id)), planRecord(id, "", 2))
	report, err := Inspect(root)
	if err != nil || report.State != Ambiguous {
		t.Fatalf("orphan plan = %+v, %v", report, err)
	}
	if err := os.Mkdir(filepath.Join(root, instancefiles.LegacyRestoreFailedName(id)), 0o700); err != nil {
		t.Fatal(err)
	}
	report, err = Inspect(root)
	if err != nil || report.State != Rejected {
		t.Fatalf("failed plan = %+v, %v", report, err)
	}
}
