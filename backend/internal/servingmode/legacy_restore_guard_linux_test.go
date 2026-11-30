package servingmode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func guardJSON(t *testing.T, path string, value any) []byte {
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

func guardDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func guardCompletedBundle(t *testing.T, root, id string, liveDB bool) {
	t.Helper()
	if liveDB {
		if err := os.WriteFile(filepath.Join(root, "orva.db"), []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id))
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	restore := guardJSON(t, filepath.Join(bundle, "restore.json"), map[string]any{
		"version": 1, "id": id, "stage_dir": instancefiles.LegacyRestoreStageName(id),
	})
	plan := guardJSON(t, filepath.Join(bundle, "promotion-plan.json"), map[string]any{
		"version": 2, "intent_id": id, "intent_sha256": guardDigest(restore),
		"stage_dir":  instancefiles.LegacyRestoreStageName(id),
		"bundle_dir": instancefiles.LegacyRestoreRollbackName(id),
		"new_db":     map[string]any{"identity": map[string]any{"dev": 1, "ino": 2}, "size": 4096, "sha256": guardDigest([]byte("db"))},
	})
	guardJSON(t, filepath.Join(bundle, "committed.json"), map[string]any{
		"version": 2, "intent_id": id, "plan_sha256": guardDigest(plan),
		"new_db": map[string]any{"identity": map[string]any{"dev": 1, "ino": 2}, "size": 4096, "sha256": guardDigest([]byte("db"))},
	})
	guardJSON(t, filepath.Join(bundle, "finished.json"), map[string]any{
		"version": 2, "intent_id": id, "plan_sha256": guardDigest(plan),
		"new_db": map[string]any{"identity": map[string]any{"dev": 1, "ino": 2}, "size": 4096, "sha256": guardDigest([]byte("db"))},
	})
}

func TestLegacyRestoreResidueExcludesManagedTransitions(t *testing.T) {
	t.Run("orphan plan", func(t *testing.T) {
		root := t.TempDir()
		id := ids.New()
		guardJSON(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(id)), map[string]any{
			"version": 2, "intent_id": id, "intent_sha256": guardDigest([]byte("intent")),
			"stage_dir":  instancefiles.LegacyRestoreStageName(id),
			"bundle_dir": instancefiles.LegacyRestoreRollbackName(id),
		})
		lock, err := Acquire(root)
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, errLegacyRestorePending) {
			t.Fatalf("orphan plan = %v", err)
		}
	})
	t.Run("incomplete bundle enrollment", func(t *testing.T) {
		root := t.TempDir()
		legacy, err := AcquireLegacy(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := legacy.Close(); err != nil {
			t.Fatal(err)
		}
		bundle := filepath.Join(root, instancefiles.LegacyRestoreRollbackName(ids.New()))
		if err := os.Mkdir(bundle, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "orva.db"), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		lock, err := AcquireEnrollment(root)
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, errLegacyRestorePending) {
			t.Fatalf("incomplete bundle = %v", err)
		}
	})
	t.Run("completed bundle", func(t *testing.T) {
		root := t.TempDir()
		guardCompletedBundle(t, root, ids.New(), true)
		lock, err := Acquire(root)
		if err != nil {
			t.Fatalf("completed bundle with db = %v", err)
		}
		lock.Close()
	})
	t.Run("completed bundle without db", func(t *testing.T) {
		root := t.TempDir()
		guardCompletedBundle(t, root, ids.New(), false)
		lock, err := Acquire(root)
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, errLegacyRestorePending) {
			t.Fatalf("completed bundle without db = %v", err)
		}
	})
	t.Run("failed plan", func(t *testing.T) {
		root := t.TempDir()
		id := ids.New()
		if err := os.Mkdir(filepath.Join(root, instancefiles.LegacyRestoreFailedName(id)), 0o700); err != nil {
			t.Fatal(err)
		}
		guardJSON(t, filepath.Join(root, instancefiles.LegacyRestorePlanName(id)), map[string]any{
			"version": 1, "intent_id": id, "intent_sha256": guardDigest([]byte("intent")),
			"stage_dir":  instancefiles.LegacyRestoreStageName(id),
			"bundle_dir": instancefiles.LegacyRestoreRollbackName(id),
		})
		lock, err := Acquire(root)
		if err != nil {
			t.Fatalf("failed plan should be recoverable old state: %v", err)
		}
		lock.Close()
	})
}

func TestLegacyRestoreIntentExcludesManagedTransitions(t *testing.T) {
	root := t.TempDir()
	legacy, err := AcquireLegacy(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, LegacyRestoreIntentName), []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, acquire := range map[string]func(string) (*Lock, error){
		"managed": Acquire, "enrollment": AcquireEnrollment, "inspection": AcquireForInspection,
	} {
		t.Run(name, func(t *testing.T) {
			lock, err := acquire(root)
			if lock != nil {
				lock.Close()
			}
			if !errors.Is(err, errLegacyRestorePending) {
				t.Fatalf("expected pending-restore refusal, got %v", err)
			}
		})
	}
	legacy, err = AcquireLegacy(root)
	if err != nil {
		t.Fatalf("legacy must acquire the lock to recover: %v", err)
	}
	legacy.Close()
}
