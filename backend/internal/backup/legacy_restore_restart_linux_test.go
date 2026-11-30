package backup

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/servingmode"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func TestLegacyRestoreAcceptanceReportsPublishedButUnsyncedIntent(t *testing.T) {
	_, _, archive := newLegacySource(t)
	dest := newLegacyDestination(t)
	candidate, err := StageLegacyRestore(bytes.NewReader(archive), dest.root, LegacyStageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("fixture directory sync failure")
	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterNewControlRename {
			return fault
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	intent, err := AcceptLegacyRestore(dest.root, candidate)
	if !errors.Is(err, fault) || intent == nil || intent.ID != candidate.ID {
		t.Fatalf("acceptance should report the possibly published intent, got %+v, %v", intent, err)
	}
	mustBytes(t, filepath.Join(dest.root, "orva.db"), dest.oldDB)
	legacyRestoreFault = nil
	res, err := ResolveLegacyRestore(dest.root)
	if err != nil || !res.NeedsFinish {
		t.Fatalf("published intent should be recoverable, got %+v, %v", res, err)
	}
}

func TestLegacyRestoreRestartChild(t *testing.T) {
	root := os.Getenv("ORVA_RESTORE_RESTART_TEST_ROOT")
	if root == "" {
		return
	}
	lock, err := servingmode.AcquireLegacy(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	step := os.Getenv("ORVA_RESTORE_RESTART_TEST_STEP")
	legacyRestoreFault = func(actual string) error {
		if actual == step {
			return syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
		return nil
	}
	if _, err := ResolveLegacyRestore(root); err != nil {
		t.Fatal(err)
	}
	t.Fatal("process was not interrupted at the requested boundary")
}

func TestLegacyRestoreRecoversAfterProcessKill(t *testing.T) {
	id, hash := ids.New(), strings.Repeat("a", 64)
	_, _, archive := newLegacySource(t, legacyFunctionSpec{ID: id, Hash: hash, Content: "new fixture"})
	for _, step := range []string{legacyStepAfterOldSet, legacyStepAfterDBCommit} {
		t.Run(step, func(t *testing.T) {
			dest := newLegacyDestination(t)
			candidate, _ := stageAndAcceptLegacy(t, archive, dest.root)
			cmd := exec.Command(os.Args[0], "-test.run=^TestLegacyRestoreRestartChild$")
			cmd.Env = append(os.Environ(), "ORVA_RESTORE_RESTART_TEST_ROOT="+dest.root,
				"ORVA_RESTORE_RESTART_TEST_STEP="+step)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected child SIGKILL, got %v: %s", err, out)
			}
			lock, err := servingmode.AcquireLegacy(dest.root)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			res, err := ResolveLegacyRestore(dest.root)
			if err != nil || !res.NeedsFinish {
				t.Fatalf("recovery = %+v, %v", res, err)
			}
			mustFileDigest(t, filepath.Join(dest.root, "orva.db"), candidate.DB.SHA256)
			mustBytes(t, filepath.Join(res.BundlePath, "orva.db"), dest.oldDB)
			mustBytes(t, filepath.Join(res.BundlePath, "orva.db-wal"), dest.oldWAL)
			mustBytes(t, filepath.Join(res.BundlePath, "orva.db-shm"), dest.oldSHM)
		})
	}
}

func TestLegacyRestoreCommittedMarkerDoesNotPermitEmptyDatabase(t *testing.T) {
	_, _, archive := newLegacySource(t)
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dest.root, "orva.db")
	if err := os.Rename(db, db+".fixture-missing"); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, ErrLegacyRestoreAmbiguous) {
		t.Fatalf("missing committed database should refuse boot, got %v", err)
	}
	if _, err := os.Lstat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolver recreated the database: %v", err)
	}
}

func TestLegacyRestoreRecoversWithEarlierCompletedBundle(t *testing.T) {
	_, _, archive := newLegacySource(t)
	dest := newLegacyDestination(t)
	stageAndAcceptLegacy(t, archive, dest.root)
	if _, err := ResolveLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	if finished, err := FinishLegacyRestore(dest.root); err != nil || !finished {
		t.Fatalf("first restore finish: %v, %v", finished, err)
	}
	if err := CompleteLegacyRestore(dest.root); err != nil {
		t.Fatal(err)
	}
	stageAndAcceptLegacy(t, archive, dest.root)
	legacyRestoreFault = func(step string) error {
		if step == legacyStepAfterOldSet {
			return errLegacySimulatedCrash
		}
		return nil
	}
	t.Cleanup(func() { legacyRestoreFault = nil })
	if _, err := ResolveLegacyRestore(dest.root); !errors.Is(err, errLegacySimulatedCrash) {
		t.Fatalf("interrupted second restore: %v", err)
	}
	legacyRestoreFault = nil
	if _, err := os.Lstat(filepath.Join(dest.root, "orva.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live DB should be in the active bundle: %v", err)
	}
	if res, err := ResolveLegacyRestore(dest.root); err != nil || !res.NeedsFinish {
		t.Fatalf("recover second restore: %+v, %v", res, err)
	}
}
