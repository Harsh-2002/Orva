package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func resolveLegacyWithPlan(root string, paths legacyRestorePaths, intent *LegacyRestoreIntent, intentRaw []byte, plan *legacyPromotionPlan) (LegacyRestoreResolution, error) {
	res := LegacyRestoreResolution{ID: intent.ID, StagePath: paths.stage, BundlePath: paths.bundle}
	if err := validateLegacyPlanIntent(plan, intent, intentRaw); err != nil {
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	stageStat, err := legacyLstat(paths.stage)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("%w: stage is missing", ErrLegacyRestoreAmbiguous)
		}
		return res, err
	}
	if !stageStat.Mode.IsDir() || !stageStat.Identity.equal(plan.StageIdentity) {
		return res, fmt.Errorf("%w: stage identity changed", ErrLegacyRestoreAmbiguous)
	}
	stageDBStat, stageDBErr := legacyLstat(paths.stageDB())
	liveDBStat, liveDBErr := legacyLstat(paths.liveDB())
	stageDBIntact := stageDBErr == nil && stageDBStat.Mode.IsRegular() && stageDBStat.Identity.equal(plan.NewDB.Identity)
	if !stageDBIntact {
		if stageDBErr != nil && !errors.Is(stageDBErr, os.ErrNotExist) {
			return res, fmt.Errorf("%w: read staged database: %v", ErrLegacyRestoreAmbiguous, stageDBErr)
		}
		if liveDBErr != nil || !liveDBStat.Mode.IsRegular() || !liveDBStat.Identity.equal(plan.NewDB.Identity) {
			return res, fmt.Errorf("%w: database is neither staged nor committed", ErrLegacyRestoreAmbiguous)
		}
		if err := verifyCommittedLegacyState(root, paths, plan); err != nil {
			return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
		}
		if err := writeLegacyCommittedMarker(root, paths, plan); err != nil {
			res.Status = LegacyRestoreCommitted
			res.Reason = "database committed; marker not written"
			return res, fmt.Errorf("%w: %v", ErrLegacyRestoreCommittedUnrecorded, err)
		}
		res.Status = LegacyRestorePromoted
		res.NeedsFinish = true
		res.Recovered = true
		res.Reason = "committed marker written after an interrupted commit"
		return res, nil
	}
	if liveDBErr == nil && liveDBStat.Identity.equal(plan.NewDB.Identity) {
		return res, fmt.Errorf("%w: staged and live database share the promoted identity", ErrLegacyRestoreAmbiguous)
	}
	res.Recovered = true
	if err := rollbackLegacyPromotion(root, paths, plan); err != nil {
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := legacyFault(legacyStepAfterRollback); err != nil {
		return res, err
	}
	if err := verifyLiveOldState(root, paths, plan); err != nil {
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := verifyStageNewState(root, paths, plan); err != nil {
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	if err := revalidateLegacyStage(root, intent); err != nil {
		if legacyRejectable(err) {
			return rejectLegacyRestore(root, paths, intent, err)
		}
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
	}
	return promoteLegacyWithRecovery(root, paths, intent, plan)
}

func promoteLegacyWithRecovery(root string, paths legacyRestorePaths, intent *LegacyRestoreIntent, plan *legacyPromotionPlan) (LegacyRestoreResolution, error) {
	res := LegacyRestoreResolution{ID: intent.ID, StagePath: paths.stage, BundlePath: paths.bundle}
	attempt, err := promoteLegacy(root, paths, plan)
	if err == nil {
		res.Status = LegacyRestorePromoted
		res.NeedsFinish = true
		return res, nil
	}
	if errors.Is(err, errLegacySimulatedCrash) {
		res.Recovered = true
		if attempt.dbCommitted {
			res.Status = LegacyRestoreCommitted
			res.Reason = "database committed; process stopped before the marker"
		} else {
			res.Status = LegacyRestoreIncomplete
			res.Reason = err.Error()
		}
		return res, err
	}
	if attempt.dbCommitted {
		res.Recovered = true
		res.Status = LegacyRestoreCommitted
		res.Reason = "database committed; marker not written"
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreCommittedUnrecorded, err)
	}
	res.Recovered = true
	if rbErr := rollbackLegacyPromotion(root, paths, plan); rbErr != nil {
		return res, fmt.Errorf("%w: promotion failed (%v) and rollback failed: %v", ErrLegacyRestoreAmbiguous, err, rbErr)
	}
	if liveErr := verifyLiveOldState(root, paths, plan); liveErr != nil {
		return res, fmt.Errorf("%w: promotion failed (%v) and old state is unproven: %v", ErrLegacyRestoreAmbiguous, err, liveErr)
	}
	if stageErr := verifyStageNewState(root, paths, plan); stageErr != nil {
		return res, fmt.Errorf("%w: promotion failed (%v) and stage is unproven: %v", ErrLegacyRestoreAmbiguous, err, stageErr)
	}
	if revalErr := revalidateLegacyStage(root, intent); revalErr != nil {
		if legacyRejectable(revalErr) {
			return rejectLegacyRestore(root, paths, intent, revalErr)
		}
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, revalErr)
	}
	attempt, retryErr := promoteLegacy(root, paths, plan)
	if retryErr == nil {
		res.Status = LegacyRestorePromoted
		res.NeedsFinish = true
		return res, nil
	}
	if errors.Is(retryErr, errLegacySimulatedCrash) {
		if attempt.dbCommitted {
			res.Status = LegacyRestoreCommitted
			res.Reason = "database committed; process stopped before the marker"
		} else {
			res.Status = LegacyRestoreIncomplete
			res.Reason = retryErr.Error()
		}
		return res, retryErr
	}
	if attempt.dbCommitted {
		res.Status = LegacyRestoreCommitted
		res.Reason = "database committed; marker not written"
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreCommittedUnrecorded, retryErr)
	}
	if rbErr := rollbackLegacyPromotion(root, paths, plan); rbErr != nil {
		return res, fmt.Errorf("%w: retry failed (%v) and rollback failed: %v", ErrLegacyRestoreAmbiguous, retryErr, rbErr)
	}
	if liveErr := verifyLiveOldState(root, paths, plan); liveErr != nil {
		return res, fmt.Errorf("%w: retry failed (%v) and old state is unproven: %v", ErrLegacyRestoreAmbiguous, retryErr, liveErr)
	}
	if stageErr := verifyStageNewState(root, paths, plan); stageErr != nil {
		return res, fmt.Errorf("%w: retry failed (%v) and stage is unproven: %v", ErrLegacyRestoreAmbiguous, retryErr, stageErr)
	}
	if revalErr := revalidateLegacyStage(root, intent); revalErr != nil && !legacyRejectable(revalErr) {
		return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, revalErr)
	}
	return rejectLegacyRestore(root, paths, intent, retryErr)
}

func legacyRejectable(err error) bool {
	return errors.Is(err, ErrBadArchive) || errors.Is(err, ErrIncompatibleFormat)
}

func revalidateLegacyStage(root string, intent *LegacyRestoreIntent) error {
	if err := validateLegacyPromotionLive(root); err != nil {
		return err
	}
	facts := intent.facts(root)
	_, err := verifyLegacyCandidateFacts(root, facts)
	return err
}

type legacyPromotionAttempt struct {
	dbCommitted bool
}

func promoteLegacy(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) (legacyPromotionAttempt, error) {
	var attempt legacyPromotionAttempt
	if err := validateLegacyPromotionLive(root); err != nil {
		return attempt, err
	}
	if err := ensureLegacyBundle(root, paths); err != nil {
		return attempt, err
	}
	oldDBPath := paths.liveDB()
	if plan.OldDB != nil {
		if err := legacyFault(legacyStepBeforeOldDB); err != nil {
			return attempt, err
		}
		if err := moveLegacyVerified(oldDBPath, filepath.Join(paths.bundle, "orva.db"), plan.OldDB.Identity, false); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterOldDB); err != nil {
			return attempt, err
		}
	}
	for _, sidecar := range plan.OldSidecars {
		if !sidecar.Present {
			continue
		}
		if err := moveLegacyVerified(filepath.Join(root, sidecar.Name), filepath.Join(paths.bundle, sidecar.Name), sidecar.Identity, false); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterOldSidecar); err != nil {
			return attempt, err
		}
	}
	for _, action := range plan.Keys {
		if action.Old == nil || action.New == nil {
			continue
		}
		if err := moveLegacyVerified(legacyLiveKeyPath(root, action.Name), filepath.Join(paths.bundle, action.Name), action.Old.Identity, false); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterOldKey); err != nil {
			return attempt, err
		}
	}
	for _, action := range plan.Functions {
		if action.Old == nil {
			continue
		}
		if err := moveLegacyVerified(filepath.Join(root, "functions", action.ID), filepath.Join(paths.bundle, action.ID), action.Old.Identity, true); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterOldFunction); err != nil {
			return attempt, err
		}
	}
	for _, action := range plan.DisplacedFunctions {
		if err := moveLegacyVerified(filepath.Join(root, "functions", action.ID), filepath.Join(paths.bundle, action.ID), action.Old.Identity, true); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterOldFunction); err != nil {
			return attempt, err
		}
	}
	if err := ensureNoLegacySidecars(root); err != nil {
		return attempt, err
	}
	if err := legacyFsyncDir(paths.bundle); err != nil {
		return attempt, err
	}
	if err := legacySyncFilesystem(root); err != nil {
		return attempt, err
	}
	if err := legacyFault(legacyStepAfterOldSet); err != nil {
		return attempt, err
	}
	for _, action := range plan.Keys {
		if action.New == nil {
			continue
		}
		if err := legacyFault(legacyStepBeforeNewKey); err != nil {
			return attempt, err
		}
		target := legacyLiveKeyPath(root, action.Name)
		stagedKey := legacyStagedKeyPath(paths.stage, action.Name)
		// Set the secret mode while it is still inside the 0700 stage so it is
		// never exposed at the archive's mode between rename and chmod.
		if err := os.Chmod(stagedKey, 0o600); err != nil {
			return attempt, err
		}
		if err := moveLegacyVerified(stagedKey, target, action.New.Identity, false); err != nil {
			return attempt, err
		}
		st, err := legacyLstat(target)
		if err != nil || !st.Mode.IsRegular() || st.Mode.Perm() != 0o600 {
			return attempt, fmt.Errorf("restore: installed key %s does not have mode 0600", action.Name)
		}
		if err := legacyFault(legacyStepAfterNewKey); err != nil {
			return attempt, err
		}
	}
	liveFunctions := filepath.Join(root, "functions")
	if plan.FunctionsDir == nil {
		if st, err := legacyLstat(liveFunctions); err == nil {
			if !st.Mode.IsDir() {
				return attempt, fmt.Errorf("restore: live functions path is not a directory")
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(liveFunctions, 0o755); err != nil {
				return attempt, err
			}
		} else {
			return attempt, err
		}
	}
	for _, action := range plan.Functions {
		if err := legacyFault(legacyStepBeforeNewFunction); err != nil {
			return attempt, err
		}
		if err := moveLegacyVerified(filepath.Join(paths.stage, "functions", action.ID), filepath.Join(liveFunctions, action.ID), action.New.Identity, true); err != nil {
			return attempt, err
		}
		if err := legacyFault(legacyStepAfterNewFunction); err != nil {
			return attempt, err
		}
	}
	if err := legacyFsyncDirIfExists(liveFunctions); err != nil {
		return attempt, err
	}
	if err := legacyFsyncDir(paths.stage); err != nil {
		return attempt, err
	}
	if err := ensureNoLegacySidecars(root); err != nil {
		return attempt, err
	}
	if err := legacyFsyncDir(root); err != nil {
		return attempt, err
	}
	if err := legacyFault(legacyStepBeforeDBCommit); err != nil {
		return attempt, err
	}
	stageDBStat, err := legacyLstat(paths.stageDB())
	if err != nil || !stageDBStat.Mode.IsRegular() || !stageDBStat.Identity.equal(plan.NewDB.Identity) {
		return attempt, fmt.Errorf("restore: staged database is not the recorded candidate")
	}
	if _, err := legacyLstat(paths.liveDB()); err == nil {
		return attempt, fmt.Errorf("restore: live database destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return attempt, err
	}
	if err := legacyRenameNoReplace(paths.stageDB(), paths.liveDB()); err != nil {
		return attempt, fmt.Errorf("restore: commit database: %w", err)
	}
	// The rename is the commit point. Set the flag before verifying the
	// destination so a post-rename I/O error can never trigger a rollback.
	attempt.dbCommitted = true
	liveDBStat, err := legacyLstat(paths.liveDB())
	if err != nil || !liveDBStat.Mode.IsRegular() || !liveDBStat.Identity.equal(plan.NewDB.Identity) {
		return attempt, fmt.Errorf("restore: committed database did not retain its identity")
	}
	if _, err := legacyLstat(paths.stageDB()); !errors.Is(err, os.ErrNotExist) {
		return attempt, fmt.Errorf("restore: staged database still exists after the commit")
	}
	if err := legacyFsyncDir(root); err != nil {
		return attempt, err
	}
	if err := legacySyncFilesystem(root); err != nil {
		return attempt, err
	}
	if err := ensureNoLegacySidecars(root); err != nil {
		return attempt, err
	}
	if err := legacyFault(legacyStepAfterDBCommit); err != nil {
		return attempt, err
	}
	if err := legacyFault(legacyStepBeforeMarker); err != nil {
		return attempt, err
	}
	if err := writeLegacyCommittedMarker(root, paths, plan); err != nil {
		return attempt, err
	}
	if err := legacyFault(legacyStepAfterMarker); err != nil {
		return attempt, err
	}
	return attempt, nil
}

func legacyFsyncDirIfExists(path string) error {
	if _, err := legacyLstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return legacyFsyncDir(path)
}

func ensureNoLegacySidecars(root string) error {
	for _, name := range legacyRestoreSidecarNames {
		if exists, err := legacyPathExists(filepath.Join(root, name)); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("restore: unexpected live sidecar %s", name)
		}
	}
	return nil
}

func ensureLegacyBundle(root string, paths legacyRestorePaths) error {
	st, err := legacyLstat(paths.bundle)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(paths.bundle, 0o700); err != nil {
			return fmt.Errorf("restore: create rollback bundle: %w", err)
		}
		if err := os.Chmod(paths.bundle, 0o700); err != nil {
			return err
		}
		if err := legacyFsyncDir(root); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) {
		return fmt.Errorf("restore: rollback bundle is not an owned 0700 directory")
	}
	entries, err := os.ReadDir(paths.bundle)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("restore: rollback bundle is not empty")
	}
	return nil
}

func moveLegacyVerified(src, dst string, want LegacyFileIdentity, wantDir bool) error {
	srcStat, err := legacyLstat(src)
	if err != nil {
		return fmt.Errorf("restore: stat %s: %w", filepath.Base(src), err)
	}
	if !srcStat.Identity.equal(want) {
		return fmt.Errorf("restore: %s identity changed", filepath.Base(src))
	}
	if wantDir && !srcStat.Mode.IsDir() || !wantDir && !srcStat.Mode.IsRegular() {
		return fmt.Errorf("restore: %s has an unexpected type", filepath.Base(src))
	}
	if _, err := legacyLstat(dst); err == nil {
		return fmt.Errorf("restore: destination %s already exists", filepath.Base(dst))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := legacyRenameNoReplace(src, dst); err != nil {
		return fmt.Errorf("restore: move %s: %w", filepath.Base(src), err)
	}
	dstStat, err := legacyLstat(dst)
	if err != nil || !dstStat.Identity.equal(want) {
		return fmt.Errorf("restore: %s did not retain its identity", filepath.Base(dst))
	}
	if _, err := legacyLstat(src); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("restore: %s still exists after rename", filepath.Base(src))
	}
	return nil
}

func writeLegacyCommittedMarker(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	planPath := paths.plan
	if _, err := legacyLstat(planPath); errors.Is(err, os.ErrNotExist) {
		planPath = paths.bundlePlan()
	} else if err != nil {
		return err
	}
	var planCopy legacyPromotionPlan
	planRaw, _, err := readLegacyJSONControl(planPath, maxLegacyRestorePlan, &planCopy)
	if err != nil {
		return err
	}
	if err := planCopy.validate(); err != nil {
		return err
	}
	if planCopy.IntentID != plan.IntentID || planCopy.NewDB.Identity != plan.NewDB.Identity ||
		planCopy.NewDB.Size != plan.NewDB.Size || planCopy.NewDB.SHA256 != plan.NewDB.SHA256 {
		return fmt.Errorf("restore: promotion plan changed before the commit")
	}
	expectedRaw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	expectedRaw = append(expectedRaw, '\n')
	if !bytes.Equal(expectedRaw, planRaw) {
		return fmt.Errorf("restore: promotion plan bytes changed before the commit")
	}
	planDigest := legacyDigest(planRaw)
	marker := &legacyCommittedMarker{
		Version:     legacyPromotionPlanVersion,
		IntentID:    plan.IntentID,
		PlanSHA256:  planDigest,
		CommittedAt: time.Now().UTC().Format(time.RFC3339Nano),
		NewDB:       plan.NewDB,
	}
	if existing, raw, err := loadLegacyCommittedMarker(root, plan.IntentID); err == nil {
		if existing.IntentID != marker.IntentID || existing.PlanSHA256 != marker.PlanSHA256 ||
			existing.NewDB.Identity != marker.NewDB.Identity || existing.NewDB.Size != marker.NewDB.Size ||
			existing.NewDB.SHA256 != marker.NewDB.SHA256 {
			return fmt.Errorf("restore: an existing committed marker disagrees with the plan")
		}
		_ = raw
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := writeLegacyJSONNew(paths.marker, marker, maxLegacyRestoreMarker); err != nil {
		return fmt.Errorf("restore: write committed marker: %w", err)
	}
	return legacyFsyncDir(root)
}

func rollbackLegacyPromotion(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	stageStat, err := legacyLstat(paths.stage)
	if err != nil {
		return fmt.Errorf("read stage: %w", err)
	}
	if !stageStat.Mode.IsDir() || !stageStat.Identity.equal(plan.StageIdentity) {
		return fmt.Errorf("stage identity changed")
	}
	stageDBStat, stageDBErr := legacyLstat(paths.stageDB())
	if stageDBErr != nil && !errors.Is(stageDBErr, os.ErrNotExist) {
		return stageDBErr
	}
	if stageDBErr == nil {
		if !stageDBStat.Mode.IsRegular() || !stageDBStat.Identity.equal(plan.NewDB.Identity) {
			return fmt.Errorf("staged database identity changed")
		}
	}
	liveDBStat, liveDBErr := legacyLstat(paths.liveDB())
	if liveDBErr != nil && !errors.Is(liveDBErr, os.ErrNotExist) {
		return liveDBErr
	}
	if liveDBErr == nil {
		if !liveDBStat.Mode.IsRegular() {
			return fmt.Errorf("live database has an unexpected type")
		}
		switch {
		case liveDBStat.Identity.equal(plan.NewDB.Identity):
			if stageDBErr == nil {
				return fmt.Errorf("promoted database is present in both stage and live")
			}
			if err := moveLegacyVerified(paths.liveDB(), paths.stageDB(), plan.NewDB.Identity, false); err != nil {
				return err
			}
			stageDBErr = nil
		case plan.OldDB != nil && liveDBStat.Identity.equal(plan.OldDB.Identity):
			// Already rolled back.
		default:
			return fmt.Errorf("live database matches neither recorded identity")
		}
	}
	for _, action := range plan.Keys {
		if action.New == nil {
			continue
		}
		live := legacyLiveKeyPath(root, action.Name)
		st, err := legacyLstat(live)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case st.Identity.equal(action.New.Identity):
			if err := os.MkdirAll(filepath.Dir(legacyStagedKeyPath(paths.stage, action.Name)), 0o700); err != nil {
				return err
			}
			if err := moveLegacyVerified(live, legacyStagedKeyPath(paths.stage, action.Name), action.New.Identity, false); err != nil {
				return err
			}
		case action.Old != nil && st.Identity.equal(action.Old.Identity):
			// Already rolled back.
		default:
			return fmt.Errorf("live key %s matches neither recorded identity", action.Name)
		}
	}
	for _, action := range plan.Functions {
		live := filepath.Join(root, "functions", action.ID)
		st, err := legacyLstat(live)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case st.Identity.equal(action.New.Identity):
			if err := os.MkdirAll(filepath.Join(paths.stage, "functions"), 0o700); err != nil {
				return err
			}
			if err := moveLegacyVerified(live, filepath.Join(paths.stage, "functions", action.ID), action.New.Identity, true); err != nil {
				return err
			}
		case action.Old != nil && st.Identity.equal(action.Old.Identity):
			// Already rolled back.
		default:
			return fmt.Errorf("live function %s matches neither recorded identity", action.ID)
		}
	}

	bundleExists := false
	if st, err := legacyLstat(paths.bundle); err == nil {
		if !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) {
			return fmt.Errorf("rollback bundle is not an owned 0700 directory")
		}
		bundleExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	restoreOld := func(bundlePath, livePath string, identity LegacyFileIdentity, wantDir bool) error {
		bundleRecord, err := legacyOptionalRecord(bundlePath, wantDir)
		if err != nil {
			return err
		}
		if bundleRecord == nil {
			liveRecord, err := legacyOptionalRecord(livePath, wantDir)
			if err != nil {
				return err
			}
			if liveRecord == nil || !liveRecord.Identity.equal(identity) {
				return fmt.Errorf("old entry %s is neither in the bundle nor restored", filepath.Base(livePath))
			}
			return nil
		}
		if !bundleRecord.Identity.equal(identity) {
			return fmt.Errorf("old entry %s identity changed in the bundle", filepath.Base(bundlePath))
		}
		if _, err := legacyLstat(livePath); err == nil {
			return fmt.Errorf("old entry %s exists in both the bundle and live", filepath.Base(livePath))
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return moveLegacyVerified(bundlePath, livePath, identity, wantDir)
	}
	if plan.OldDB != nil {
		if !bundleExists {
			liveRecord, err := legacyOptionalRecord(paths.liveDB(), false)
			if err != nil || liveRecord == nil || !liveRecord.Identity.equal(plan.OldDB.Identity) {
				return fmt.Errorf("old database is missing")
			}
		} else if err := restoreOld(filepath.Join(paths.bundle, "orva.db"), paths.liveDB(), plan.OldDB.Identity, false); err != nil {
			return err
		}
	}
	for _, sidecar := range plan.OldSidecars {
		if !sidecar.Present {
			continue
		}
		if !bundleExists {
			st, err := legacyLstat(filepath.Join(root, sidecar.Name))
			if err != nil || !st.Mode.IsRegular() || !st.Identity.equal(sidecar.Identity) {
				return fmt.Errorf("old sidecar %s is missing", sidecar.Name)
			}
			continue
		}
		if err := restoreOld(filepath.Join(paths.bundle, sidecar.Name), filepath.Join(root, sidecar.Name), sidecar.Identity, false); err != nil {
			return err
		}
	}
	for _, action := range plan.Keys {
		if action.Old == nil || action.New == nil {
			continue
		}
		if !bundleExists {
			st, err := legacyLstat(legacyLiveKeyPath(root, action.Name))
			if err != nil || !st.Mode.IsRegular() || !st.Identity.equal(action.Old.Identity) {
				return fmt.Errorf("old key %s is missing", action.Name)
			}
			continue
		}
		if err := restoreOld(filepath.Join(paths.bundle, action.Name), legacyLiveKeyPath(root, action.Name), action.Old.Identity, false); err != nil {
			return err
		}
	}
	for _, action := range plan.Functions {
		if action.Old == nil {
			continue
		}
		if !bundleExists {
			st, err := legacyLstat(filepath.Join(root, "functions", action.ID))
			if err != nil || !st.Mode.IsDir() || !st.Identity.equal(action.Old.Identity) {
				return fmt.Errorf("old function %s is missing", action.ID)
			}
			continue
		}
		if err := restoreOld(filepath.Join(paths.bundle, action.ID), filepath.Join(root, "functions", action.ID), action.Old.Identity, true); err != nil {
			return err
		}
	}
	for _, action := range plan.DisplacedFunctions {
		if !bundleExists {
			st, err := legacyLstat(filepath.Join(root, "functions", action.ID))
			if err != nil || !st.Mode.IsDir() || !st.Identity.equal(action.Old.Identity) {
				return fmt.Errorf("displaced function %s is missing", action.ID)
			}
			continue
		}
		if err := restoreOld(filepath.Join(paths.bundle, action.ID), filepath.Join(root, "functions", action.ID), action.Old.Identity, true); err != nil {
			return err
		}
	}
	if bundleExists {
		entries, err := os.ReadDir(paths.bundle)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("rollback bundle still has entries after rollback")
		}
		if err := os.Remove(paths.bundle); err != nil {
			return err
		}
	}
	if plan.FunctionsDir == nil {
		if st, err := legacyLstat(filepath.Join(root, "functions")); err == nil {
			if st.Mode.IsDir() {
				entries, readErr := os.ReadDir(filepath.Join(root, "functions"))
				if readErr != nil {
					return readErr
				}
				if len(entries) == 0 {
					if err := os.Remove(filepath.Join(root, "functions")); err != nil {
						return err
					}
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := legacyFsyncDir(root); err != nil {
		return err
	}
	return legacySyncFilesystem(root)
}

func verifyLiveOldState(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	liveDB, err := legacyOptionalRecord(paths.liveDB(), false)
	if err != nil {
		return err
	}
	if plan.OldDB == nil {
		if liveDB != nil {
			return fmt.Errorf("live database exists but the plan recorded none")
		}
	} else if liveDB == nil || !liveDB.Identity.equal(plan.OldDB.Identity) || liveDB.Size != plan.OldDB.Size {
		return fmt.Errorf("live database is not the recorded old database")
	}
	for _, sidecar := range plan.OldSidecars {
		st, err := legacyLstat(filepath.Join(root, sidecar.Name))
		exists := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if sidecar.Present {
			if !exists || !st.Mode.IsRegular() || !st.Identity.equal(sidecar.Identity) || st.Size != sidecar.Size {
				return fmt.Errorf("old sidecar %s was not restored", sidecar.Name)
			}
		} else if exists {
			return fmt.Errorf("unrecorded sidecar %s is present", sidecar.Name)
		}
	}
	for _, action := range plan.Keys {
		st, err := legacyLstat(legacyLiveKeyPath(root, action.Name))
		exists := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if action.Old == nil {
			if exists {
				return fmt.Errorf("live key %s is not part of the old state", action.Name)
			}
			continue
		}
		if !exists || !st.Mode.IsRegular() || !st.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("old key %s was not restored", action.Name)
		}
	}
	if plan.FunctionsDir == nil {
		st, err := legacyLstat(filepath.Join(root, "functions"))
		if err == nil {
			if !st.Mode.IsDir() {
				return fmt.Errorf("live functions path has an unexpected type")
			}
			entries, err := os.ReadDir(filepath.Join(root, "functions"))
			if err != nil {
				return err
			}
			if len(entries) != 0 {
				return fmt.Errorf("live functions directory was created with unexpected entries")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		st, err := legacyLstat(filepath.Join(root, "functions"))
		if err != nil || !st.Mode.IsDir() || !st.Identity.equal(*plan.FunctionsDir) {
			return fmt.Errorf("live functions directory identity changed")
		}
	}
	for _, action := range plan.Functions {
		st, err := legacyLstat(filepath.Join(root, "functions", action.ID))
		exists := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if action.Old == nil {
			if exists {
				return fmt.Errorf("live function %s is not part of the old state", action.ID)
			}
			continue
		}
		if !exists || !st.Mode.IsDir() || !st.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("old function %s was not restored", action.ID)
		}
	}
	for _, action := range plan.DisplacedFunctions {
		st, err := legacyLstat(filepath.Join(root, "functions", action.ID))
		if err != nil || !st.Mode.IsDir() || !st.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("displaced function %s was not restored", action.ID)
		}
	}
	return nil
}

func verifyStageNewState(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	st, err := legacyLstat(paths.stage)
	if err != nil || !st.Mode.IsDir() || !st.Identity.equal(plan.StageIdentity) {
		return fmt.Errorf("stage identity changed")
	}
	db, err := legacyOptionalRecord(paths.stageDB(), false)
	if err != nil || db == nil || !db.Identity.equal(plan.NewDB.Identity) || db.Size != plan.NewDB.Size {
		return fmt.Errorf("staged database is not the recorded candidate")
	}
	for _, action := range plan.Keys {
		record, err := legacyOptionalRecord(legacyStagedKeyPath(paths.stage, action.Name), false)
		if err != nil {
			return err
		}
		if action.New == nil {
			if record != nil {
				return fmt.Errorf("staged key %s is not in the plan", action.Name)
			}
			continue
		}
		if record == nil || !record.Identity.equal(action.New.Identity) {
			return fmt.Errorf("staged key %s is missing", action.Name)
		}
	}
	stagedKeys := filepath.Join(paths.stage, "keys")
	keyEntries, err := os.ReadDir(stagedKeys)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range keyEntries {
		planned := false
		for _, action := range plan.Keys {
			if action.Name == entry.Name() && action.New != nil {
				planned = true
				break
			}
		}
		if !planned || !entry.Type().IsRegular() {
			return fmt.Errorf("stage contains an unplanned key entry")
		}
	}
	stagedFunctions := filepath.Join(paths.stage, "functions")
	entries, err := os.ReadDir(stagedFunctions)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			return fmt.Errorf("staged functions path has an unexpected entry")
		}
		seen[entry.Name()] = true
	}
	for _, action := range plan.Functions {
		record, err := legacyOptionalRecord(filepath.Join(stagedFunctions, action.ID), true)
		if err != nil {
			return err
		}
		if record == nil || !record.Identity.equal(action.New.Identity) {
			return fmt.Errorf("staged function %s is missing", action.ID)
		}
		delete(seen, action.ID)
	}
	if len(seen) != 0 {
		return fmt.Errorf("stage contains an unplanned function directory")
	}
	return nil
}

func verifyCommittedLegacyState(root string, paths legacyRestorePaths, plan *legacyPromotionPlan) error {
	liveDB, err := legacyOptionalRecord(paths.liveDB(), false)
	if err != nil {
		return err
	}
	if liveDB == nil || !liveDB.Identity.equal(plan.NewDB.Identity) || liveDB.Size != plan.NewDB.Size {
		return fmt.Errorf("live database is not the promoted database")
	}
	dbHash, err := sha256File(paths.liveDB())
	if err != nil {
		return err
	}
	if dbHash != plan.NewDB.SHA256 {
		return fmt.Errorf("promoted database digest changed before the marker")
	}
	if _, err := legacyLstat(paths.stageDB()); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("staged database still exists after the commit")
	}
	for _, name := range legacyRestoreSidecarNames {
		if exists, err := legacyPathExists(filepath.Join(root, name)); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("unexpected live sidecar %s after the commit", name)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(paths.stage, "keys")); err == nil {
		if len(entries) != 0 {
			return fmt.Errorf("staged keys remain after the commit")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if entries, err := os.ReadDir(filepath.Join(paths.stage, "functions")); err == nil {
		if len(entries) != 0 {
			return fmt.Errorf("staged functions remain after the commit")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, action := range plan.Keys {
		if action.New == nil {
			st, err := legacyLstat(legacyLiveKeyPath(root, action.Name))
			if action.Old == nil {
				if !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("unplanned live key %s is present", action.Name)
				}
			} else if err != nil || !st.Mode.IsRegular() || !st.Identity.equal(action.Old.Identity) {
				return fmt.Errorf("unchanged old key %s is missing", action.Name)
			}
			continue
		}
		st, err := legacyLstat(legacyLiveKeyPath(root, action.Name))
		if err != nil || !st.Mode.IsRegular() || !st.Identity.equal(action.New.Identity) || st.Mode.Perm() != 0o600 {
			return fmt.Errorf("promoted key %s is not installed", action.Name)
		}
	}
	for _, action := range plan.Functions {
		st, err := legacyLstat(filepath.Join(root, "functions", action.ID))
		if err != nil || !st.Mode.IsDir() || !st.Identity.equal(action.New.Identity) {
			return fmt.Errorf("promoted function %s is not installed", action.ID)
		}
	}
	if plan.FunctionsDir == nil {
		entries, err := os.ReadDir(filepath.Join(root, "functions"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		planned := map[string]bool{}
		for _, action := range plan.Functions {
			planned[action.ID] = true
		}
		for _, entry := range entries {
			if !planned[entry.Name()] {
				return fmt.Errorf("unplanned live function %s after the commit", entry.Name())
			}
		}
	} else {
		st, err := legacyLstat(filepath.Join(root, "functions"))
		if err != nil || !st.Mode.IsDir() || !st.Identity.equal(*plan.FunctionsDir) {
			return fmt.Errorf("live functions directory identity changed")
		}
		entries, err := os.ReadDir(filepath.Join(root, "functions"))
		if err != nil {
			return err
		}
		planned := map[string]bool{}
		for _, action := range plan.Functions {
			planned[action.ID] = true
		}
		for _, entry := range entries {
			if entry.IsDir() && !planned[entry.Name()] {
				return fmt.Errorf("undisplaced live function %s after the commit", entry.Name())
			}
		}
	}
	return verifyLegacyBundleContents(paths, plan, false)
}

func verifyLegacyBundleContents(paths legacyRestorePaths, plan *legacyPromotionPlan, allowControls bool) error {
	bundleStat, err := legacyLstat(paths.bundle)
	if err != nil || !bundleStat.Mode.IsDir() || bundleStat.Mode.Perm() != 0o700 || bundleStat.UID != uint32(os.Geteuid()) {
		return fmt.Errorf("rollback bundle is missing or not an owned 0700 directory")
	}
	if plan.OldDB != nil {
		if record, err := legacyOptionalRecord(filepath.Join(paths.bundle, "orva.db"), false); err != nil || record == nil || !record.Identity.equal(plan.OldDB.Identity) {
			return fmt.Errorf("old database is missing from the bundle")
		}
	}
	for _, sidecar := range plan.OldSidecars {
		record, err := legacyOptionalRecord(filepath.Join(paths.bundle, sidecar.Name), false)
		if err != nil {
			return err
		}
		if sidecar.Present {
			if record == nil || !record.Identity.equal(sidecar.Identity) {
				return fmt.Errorf("old sidecar %s is missing from the bundle", sidecar.Name)
			}
		} else if record != nil {
			return fmt.Errorf("unplanned old sidecar %s is in the bundle", sidecar.Name)
		}
	}
	for _, action := range plan.Keys {
		record, err := legacyOptionalRecord(filepath.Join(paths.bundle, action.Name), false)
		if err != nil {
			return err
		}
		if action.New == nil {
			if record != nil {
				return fmt.Errorf("unplanned old key %s is in the bundle", action.Name)
			}
			continue
		}
		if action.Old == nil {
			if record != nil {
				return fmt.Errorf("unplanned old key %s is in the bundle", action.Name)
			}
		} else if record == nil || !record.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("old key %s is missing from the bundle", action.Name)
		}
	}
	for _, action := range plan.Functions {
		record, err := legacyOptionalRecord(filepath.Join(paths.bundle, action.ID), true)
		if err != nil {
			return err
		}
		if action.Old == nil {
			if record != nil {
				return fmt.Errorf("unplanned old function %s is in the bundle", action.ID)
			}
		} else if record == nil || !record.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("old function %s is missing from the bundle", action.ID)
		}
	}
	for _, action := range plan.DisplacedFunctions {
		record, err := legacyOptionalRecord(filepath.Join(paths.bundle, action.ID), true)
		if err != nil || record == nil || !record.Identity.equal(action.Old.Identity) {
			return fmt.Errorf("displaced function %s is missing from the bundle", action.ID)
		}
	}
	expected := map[string]bool{}
	if plan.OldDB != nil {
		expected["orva.db"] = true
	}
	for _, sidecar := range plan.OldSidecars {
		if sidecar.Present {
			expected[sidecar.Name] = true
		}
	}
	for _, action := range plan.Keys {
		if action.New != nil && action.Old != nil {
			expected[action.Name] = true
		}
	}
	for _, action := range plan.Functions {
		if action.Old != nil {
			expected[action.ID] = true
		}
	}
	for _, action := range plan.DisplacedFunctions {
		expected[action.ID] = true
	}
	if allowControls {
		for _, name := range []string{"promotion-plan.json", "committed.json", "finished.json", "restore.json"} {
			expected[name] = true
		}
	}
	entries, err := os.ReadDir(paths.bundle)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !expected[entry.Name()] {
			return fmt.Errorf("unplanned rollback bundle entry %s", entry.Name())
		}
	}
	return nil
}

func rejectLegacyRestore(root string, paths legacyRestorePaths, intent *LegacyRestoreIntent, cause error) (LegacyRestoreResolution, error) {
	res := LegacyRestoreResolution{ID: intent.ID, StagePath: paths.stage, BundlePath: paths.bundle, FailedPath: paths.failed}
	if err := os.Mkdir(paths.failed, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			st, statErr := legacyLstat(paths.failed)
			if statErr != nil || !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) {
				return res, fmt.Errorf("%w: failed evidence path is obstructed", ErrLegacyRestoreAmbiguous)
			}
			if err := clearLegacyRejectionIntent(root, paths); err != nil {
				return res, err
			}
			res.Status = LegacyRestoreRejected
			res.Reason = readLegacyFailureReason(paths.failed)
			return res, nil
		}
		return res, err
	}
	if err := os.Chmod(paths.failed, 0o700); err != nil {
		return res, err
	}
	reason := cause.Error()
	if len(reason) > maxLegacyRestoreReason-1 {
		reason = reason[:maxLegacyRestoreReason-1]
	}
	if err := writeLegacyTextNew(filepath.Join(paths.failed, "reason.txt"), []byte(reason+"\n")); err != nil {
		return res, err
	}
	if err := writeLegacyJSONNew(filepath.Join(paths.failed, "restore.json"), intent, maxLegacyRestoreIntent); err != nil {
		return res, err
	}
	if err := legacyFsyncDir(paths.failed); err != nil {
		return res, err
	}
	if err := clearLegacyRejectionIntent(root, paths); err != nil {
		return res, err
	}
	res.Status = LegacyRestoreRejected
	res.Reason = cause.Error()
	return res, nil
}

func writeLegacyTextNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func readLegacyFailureReason(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "reason.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func clearLegacyRejectionIntent(root string, paths legacyRestorePaths) error {
	if err := os.Remove(paths.intent); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return legacyFsyncDir(root)
}

// SweepLegacyRestoreStages removes only orphan stages from this generation.
// It never touches restore-stage-* directories left by the old online path.
