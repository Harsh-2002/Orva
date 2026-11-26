package backup

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
)

// SweepLegacyRestoreStages removes only orphan stages from this generation.
// It never touches restore-stage-* directories left by the old online path.
func SweepLegacyRestoreStages(dataDir string) ([]string, error) {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return nil, err
	}
	intentExists, err := legacyPathExists(filepath.Join(root, instancefiles.LegacyRestoreIntentName))
	if err != nil {
		return nil, err
	}
	if intentExists {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, instancefiles.LegacyRestoreStagePrefix()) || !entry.IsDir() {
			continue
		}
		id := strings.TrimPrefix(name, instancefiles.LegacyRestoreStagePrefix())
		if validateLegacyRestoreID(id) != nil {
			continue
		}
		paths := newLegacyRestorePaths(root, id)
		keep := false
		for _, control := range []string{paths.plan, paths.marker, paths.finished, paths.failed, paths.bundle} {
			if exists, err := legacyPathExists(control); err != nil {
				return removed, err
			} else if exists {
				keep = true
				break
			}
		}
		if keep {
			continue
		}
		st, err := legacyLstat(paths.stage)
		if err != nil {
			return removed, err
		}
		if !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) {
			continue
		}
		if err := os.RemoveAll(paths.stage); err != nil {
			return removed, err
		}
		removed = append(removed, name)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, legacyRestoreTempPrefix) {
			continue
		}
		st, err := legacyLstat(filepath.Join(root, name))
		if err != nil {
			return removed, err
		}
		if !st.Mode.IsRegular() || st.Mode.Perm() != 0o600 || st.UID != uint32(os.Geteuid()) || st.Nlink != 1 {
			continue
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			return removed, err
		}
		removed = append(removed, name)
	}
	if len(removed) > 0 {
		if err := legacyFsyncDir(root); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// FinishLegacyRestore rebuilds `current` symlinks after boot migrations. It
// never rolls back a committed restore.
func FinishLegacyRestore(dataDir string) (bool, error) {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return false, err
	}
	intent, intentRaw, err := loadLegacyRestoreIntent(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: read intent: %v", ErrLegacyRestoreAmbiguous, err)
	}
	paths := newLegacyRestorePaths(root, intent.ID)
	if exists, err := legacyPathExists(paths.failed); err != nil {
		return false, err
	} else if exists {
		return false, nil
	}
	plan, _, planDigest, err := loadLegacyPromotionPlan(root, intent.ID)
	if err != nil {
		return false, fmt.Errorf("%w: load promotion plan: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := validateLegacyPlanIntent(plan, intent, intentRaw); err != nil {
		return false, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	marker, _, err := loadLegacyCommittedMarker(root, intent.ID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: load committed marker: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if marker.PlanSHA256 != planDigest || marker.NewDB.Identity != plan.NewDB.Identity ||
		marker.NewDB.Size != plan.NewDB.Size || marker.NewDB.SHA256 != plan.NewDB.SHA256 {
		return false, fmt.Errorf("%w: committed marker does not match the plan", ErrLegacyRestoreAmbiguous)
	}
	if err := verifyLegacyStageDrained(paths, plan); err != nil {
		return false, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := verifyLegacyBundleContents(paths, plan, true); err != nil {
		return false, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := verifyLiveLegacyCode(root); err != nil {
		return false, fmt.Errorf("%w: live function code: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := legacyFault(legacyStepBeforeFinish); err != nil {
		return false, err
	}
	if err := rebuildCurrentSymlinks(paths.liveDB(), root); err != nil {
		return false, fmt.Errorf("restore: rebuild symlinks (data installed; symlinks broken): %w", err)
	}
	if err := fsyncLegacyFunctionDirs(root); err != nil {
		return false, err
	}
	if err := legacyFsyncDir(root); err != nil {
		return false, err
	}
	if err := writeLegacyFinishedMarker(root, paths, plan, planDigest); err != nil {
		return false, err
	}
	if err := legacyFault(legacyStepAfterFinish); err != nil {
		return false, err
	}
	return true, nil
}

func writeLegacyFinishedMarker(root string, paths legacyRestorePaths, plan *legacyPromotionPlan, planDigest string) error {
	marker := &legacyFinishedMarker{
		Version:    legacyPromotionPlanVersion,
		IntentID:   plan.IntentID,
		PlanSHA256: planDigest,
		FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if existing, _, err := loadLegacyFinishedMarker(root, plan.IntentID); err == nil {
		if existing.IntentID != marker.IntentID || existing.PlanSHA256 != marker.PlanSHA256 {
			return fmt.Errorf("restore: an existing finished marker disagrees with the plan")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := writeLegacyJSONNew(paths.finished, marker, maxLegacyRestoreMarker); err != nil {
		return fmt.Errorf("restore: write finished marker: %w", err)
	}
	return nil
}

func fsyncLegacyFunctionDirs(root string) error {
	functions := filepath.Join(root, "functions")
	entries, err := os.ReadDir(functions)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := legacyFsyncDir(filepath.Join(functions, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// verifyLegacyStageDrained checks only the stage. It deliberately does not
// re-check live function paths: boot migrations may rename those directories
// while preserving their inodes.
func verifyLegacyStageDrained(paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	if _, err := legacyLstat(paths.stage); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := legacyLstat(paths.stageDB()); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return fmt.Errorf("restore: staged database is still present")
		}
		return err
	}
	for _, action := range plan.Functions {
		if _, err := legacyLstat(filepath.Join(paths.stage, "functions", action.ID)); err == nil {
			return fmt.Errorf("restore: staged function %s was not installed", action.ID)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, action := range plan.Keys {
		if action.New == nil {
			continue
		}
		if _, err := legacyLstat(legacyStagedKeyPath(paths.stage, action.Name)); err == nil {
			return fmt.Errorf("restore: staged key %s was not installed", action.Name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// CompleteLegacyRestore moves the intent, plan, committed marker and the
// durable finish marker into the rollback bundle. It refuses to run until
// FinishLegacyRestore has recorded that symlink rebuild completed.
func CompleteLegacyRestore(dataDir string) error {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return err
	}
	intent, intentRaw, err := loadLegacyRestoreIntent(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read intent: %v", ErrLegacyRestoreAmbiguous, err)
	}
	paths := newLegacyRestorePaths(root, intent.ID)
	plan, planRaw, planDigest, err := loadLegacyPromotionPlan(root, intent.ID)
	if err != nil {
		return fmt.Errorf("%w: load promotion plan: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := validateLegacyPlanIntent(plan, intent, intentRaw); err != nil {
		return fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	marker, _, err := loadLegacyCommittedMarker(root, intent.ID)
	if err != nil {
		return fmt.Errorf("%w: load committed marker: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if marker.PlanSHA256 != planDigest || marker.NewDB.Identity != plan.NewDB.Identity ||
		marker.NewDB.Size != plan.NewDB.Size || marker.NewDB.SHA256 != plan.NewDB.SHA256 {
		return fmt.Errorf("%w: committed marker does not match the plan", ErrLegacyRestoreAmbiguous)
	}
	finished, _, err := loadLegacyFinishedMarker(root, intent.ID)
	if errors.Is(err, os.ErrNotExist) {
		return ErrLegacyRestoreFinishRequired
	}
	if err != nil {
		return fmt.Errorf("%w: load finished marker: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if finished.PlanSHA256 != planDigest {
		return fmt.Errorf("%w: finished marker does not match the plan", ErrLegacyRestoreAmbiguous)
	}
	bundleStat, err := legacyLstat(paths.bundle)
	if err != nil || !bundleStat.Mode.IsDir() || bundleStat.Mode.Perm() != 0o700 || bundleStat.UID != uint32(os.Geteuid()) {
		return fmt.Errorf("%w: rollback bundle is not an owned 0700 directory", ErrLegacyRestoreAmbiguous)
	}
	if err := verifyLegacyStageDrained(paths, plan); err != nil {
		return fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := verifyLegacyBundleContents(paths, plan, true); err != nil {
		return fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := legacyFault(legacyStepBeforeComplete); err != nil {
		return err
	}
	if err := moveLegacyControl(paths.plan, paths.bundlePlan(), planRaw); err != nil {
		return err
	}
	markerRaw, err := os.ReadFile(paths.bundleMarker())
	if errors.Is(err, os.ErrNotExist) {
		markerRaw, err = os.ReadFile(paths.marker)
	}
	if err != nil {
		return err
	}
	if err := moveLegacyControl(paths.marker, paths.bundleMarker(), markerRaw); err != nil {
		return err
	}
	finishedRaw, err := os.ReadFile(paths.bundleFinished())
	if errors.Is(err, os.ErrNotExist) {
		finishedRaw, err = os.ReadFile(paths.finished)
	}
	if err != nil {
		return err
	}
	if err := moveLegacyControl(paths.finished, paths.bundleFinished(), finishedRaw); err != nil {
		return err
	}
	if err := removeLegacyEmptyStage(paths.stage); err != nil {
		return err
	}
	if err := moveLegacyControl(paths.intent, paths.bundleRestore(), intentRaw); err != nil {
		return err
	}
	if err := legacyFsyncDir(paths.bundle); err != nil {
		return err
	}
	if err := legacyFsyncDir(root); err != nil {
		return err
	}
	if err := legacyFault(legacyStepAfterComplete); err != nil {
		return err
	}
	return nil
}

func moveLegacyControl(src, dst string, want []byte) error {
	srcStat, err := legacyLstat(src)
	if errors.Is(err, os.ErrNotExist) {
		if existing, err := os.ReadFile(dst); err == nil {
			if !bytes.Equal(existing, want) {
				return fmt.Errorf("restore: existing %s disagrees", filepath.Base(dst))
			}
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	if !srcStat.Mode.IsRegular() {
		return fmt.Errorf("restore: %s is not a regular file", filepath.Base(src))
	}
	if existing, err := os.ReadFile(dst); err == nil {
		if !bytes.Equal(existing, want) {
			return fmt.Errorf("restore: existing %s disagrees", filepath.Base(dst))
		}
		if err := os.Remove(src); err != nil {
			return err
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := legacyRenameNoReplace(src, dst); err != nil {
		return err
	}
	dstStat, err := legacyLstat(dst)
	if err != nil || !dstStat.Identity.equal(srcStat.Identity) {
		return fmt.Errorf("restore: %s did not retain its identity", filepath.Base(dst))
	}
	return nil
}

func removeLegacyEmptyStage(stage string) error {
	st, err := legacyLstat(stage)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode.IsDir() {
		return fmt.Errorf("restore: stage is not a directory")
	}
	manifestPath := filepath.Join(stage, "manifest.json")
	if manifestStat, err := legacyLstat(manifestPath); err == nil {
		if !manifestStat.Mode.IsRegular() {
			return fmt.Errorf("restore: stage manifest is not a regular file")
		}
		if err := os.Remove(manifestPath); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var dirs []string
	if err := filepath.WalkDir(stage, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("restore: stage contains an unsupported entry %s", path)
		}
		return os.Remove(path)
	}); err != nil {
		return err
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, dir := range dirs {
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
