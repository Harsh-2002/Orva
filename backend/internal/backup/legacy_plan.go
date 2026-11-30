package backup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/backend/internal/legacyrestorestate"
)

const legacyPromotionPlanVersion = instancefiles.LegacyPromotionPlanVersion

var (
	legacyRestoreSidecarNames = []string{"orva.db-wal", "orva.db-shm", "orva.db-journal"}
	legacyRestoreKeyNames     = []string{"master.key", "admin.key"}
)

const (
	legacyStepAfterPlan         = "after_plan"
	legacyStepBeforeOldDB       = "before_old_db"
	legacyStepAfterOldDB        = "after_old_db"
	legacyStepAfterOldSidecar   = "after_old_sidecar"
	legacyStepAfterOldKey       = "after_old_key"
	legacyStepAfterOldFunction  = "after_old_function"
	legacyStepAfterOldSet       = "after_old_set"
	legacyStepBeforeNewKey      = "before_new_key"
	legacyStepAfterNewKey       = "after_new_key"
	legacyStepBeforeNewFunction = "before_new_function"
	legacyStepAfterNewFunction  = "after_new_function"
	legacyStepBeforeDBCommit    = "before_db_commit"
	legacyStepAfterDBCommit     = "after_db_commit"
	legacyStepBeforeMarker      = "before_marker"
	legacyStepAfterMarker       = "after_marker"
	legacyStepAfterRollback     = "after_rollback"
	legacyStepBeforeFinish      = "before_finish"
	legacyStepAfterFinish       = "after_finish"
	legacyStepBeforeComplete    = "before_complete"
	legacyStepAfterComplete     = "after_complete"
)

var (
	// errLegacySimulatedCrash is a test seam. Production failures are normal
	// errors and take the recovery path; this sentinel leaves the partial state
	// in place, exactly as a process death would.
	errLegacySimulatedCrash = errors.New("legacy restore simulated crash")
	legacyRestoreFault      func(step string) error
)

func legacyFault(step string) error {
	if legacyRestoreFault == nil {
		return nil
	}
	return legacyRestoreFault(step)
}

type legacySidecarRecord struct {
	Name     string             `json:"name"`
	Present  bool               `json:"present"`
	Identity LegacyFileIdentity `json:"identity,omitempty"`
	Size     int64              `json:"size,omitempty"`
}

type legacyKeyAction struct {
	Name string            `json:"name"`
	Old  *LegacyFileRecord `json:"old,omitempty"`
	New  *LegacyFileRecord `json:"new,omitempty"`
}

type legacyFunctionAction struct {
	ID         string            `json:"id"`
	Old        *LegacyFileRecord `json:"old,omitempty"`
	New        LegacyFileRecord  `json:"new"`
	OldCurrent bool              `json:"old_current,omitempty"`
	NewCurrent bool              `json:"new_current,omitempty"`
}

type legacyDisplacedFunction struct {
	ID         string           `json:"id"`
	Old        LegacyFileRecord `json:"old"`
	OldCurrent bool             `json:"old_current,omitempty"`
}

type legacyPromotionPlan struct {
	Version            int                       `json:"version"`
	IntentID           string                    `json:"intent_id"`
	IntentSHA256       string                    `json:"intent_sha256"`
	CreatedAt          string                    `json:"created_at"`
	StageDir           string                    `json:"stage_dir"`
	StageIdentity      LegacyFileIdentity        `json:"stage_identity"`
	BundleDir          string                    `json:"bundle_dir"`
	NewDB              LegacyFileRecord          `json:"new_db"`
	OldDB              *LegacyFileRecord         `json:"old_db,omitempty"`
	OldSidecars        []legacySidecarRecord     `json:"old_sidecars"`
	Keys               []legacyKeyAction         `json:"keys"`
	Functions          []legacyFunctionAction    `json:"functions"`
	DisplacedFunctions []legacyDisplacedFunction `json:"displaced_functions,omitempty"`
	FunctionsDir       *LegacyFileIdentity       `json:"functions_dir,omitempty"`
}

type legacyCommittedMarker struct {
	Version     int              `json:"version"`
	IntentID    string           `json:"intent_id"`
	PlanSHA256  string           `json:"plan_sha256"`
	CommittedAt string           `json:"committed_at"`
	NewDB       LegacyFileRecord `json:"new_db"`
}

type legacyFinishedMarker struct {
	Version    int    `json:"version"`
	IntentID   string `json:"intent_id"`
	PlanSHA256 string `json:"plan_sha256"`
	FinishedAt string `json:"finished_at"`
}

type legacyRestorePaths struct {
	root     string
	intent   string
	stage    string
	plan     string
	marker   string
	finished string
	bundle   string
	failed   string
}

func newLegacyRestorePaths(root, id string) legacyRestorePaths {
	return legacyRestorePaths{
		root:     root,
		intent:   filepath.Join(root, instancefiles.LegacyRestoreIntentName),
		stage:    filepath.Join(root, instancefiles.LegacyRestoreStageName(id)),
		plan:     filepath.Join(root, instancefiles.LegacyRestorePlanName(id)),
		marker:   filepath.Join(root, instancefiles.LegacyRestoreCommittedName(id)),
		finished: filepath.Join(root, instancefiles.LegacyRestoreFinishedName(id)),
		bundle:   filepath.Join(root, instancefiles.LegacyRestoreRollbackName(id)),
		failed:   filepath.Join(root, instancefiles.LegacyRestoreFailedName(id)),
	}
}

func (p legacyRestorePaths) bundlePlan() string {
	return filepath.Join(p.bundle, "promotion-plan.json")
}
func (p legacyRestorePaths) bundleMarker() string   { return filepath.Join(p.bundle, "committed.json") }
func (p legacyRestorePaths) bundleFinished() string { return filepath.Join(p.bundle, "finished.json") }
func (p legacyRestorePaths) bundleRestore() string  { return filepath.Join(p.bundle, "restore.json") }
func (p legacyRestorePaths) liveDB() string         { return filepath.Join(p.root, "orva.db") }
func (p legacyRestorePaths) stageDB() string        { return filepath.Join(p.stage, "orva.db") }

func loadLegacyRestoreIntent(root string) (*LegacyRestoreIntent, []byte, error) {
	path := filepath.Join(root, instancefiles.LegacyRestoreIntentName)
	var intent LegacyRestoreIntent
	raw, _, err := readLegacyJSONControl(path, maxLegacyRestoreIntent, &intent)
	if err != nil {
		return nil, nil, err
	}
	if err := intent.validate(); err != nil {
		return nil, nil, err
	}
	return &intent, raw, nil
}

func (intent *LegacyRestoreIntent) validate() error {
	if intent.Version != legacyRestoreControlVersion {
		return fmt.Errorf("restore: unknown intent version %d", intent.Version)
	}
	if err := validateLegacyRestoreID(intent.ID); err != nil {
		return err
	}
	if intent.StageDir != instancefiles.LegacyRestoreStageName(intent.ID) {
		return fmt.Errorf("restore: intent stage name mismatch")
	}
	if _, err := time.Parse(time.RFC3339Nano, intent.AcceptedAt); err != nil {
		return fmt.Errorf("restore: intent accepted_at: %w", err)
	}
	if !intent.StageIdentity.valid() || !intent.DB.Identity.valid() || intent.DB.Size < 0 || !legacySHA256(intent.DB.SHA256) {
		return fmt.Errorf("restore: intent candidate facts are incomplete")
	}
	if !legacySHA256(intent.TreeSHA256) {
		return fmt.Errorf("restore: intent tree digest is missing")
	}
	if intent.ManifestSHA256 != "" && !legacySHA256(intent.ManifestSHA256) {
		return fmt.Errorf("restore: intent manifest digest is invalid")
	}
	if intent.Archive != legacyArchiveName(intent.Archive) {
		return fmt.Errorf("restore: intent archive name is not a basename")
	}
	if intent.FormatVersion < 0 || intent.FunctionCount < 0 {
		return fmt.Errorf("restore: intent counts are invalid")
	}
	return nil
}

func (intent *LegacyRestoreIntent) facts(root string) legacyCandidateFacts {
	return legacyCandidateFacts{
		ID:             intent.ID,
		StageDir:       filepath.Join(root, intent.StageDir),
		StageIdentity:  intent.StageIdentity,
		DB:             intent.DB,
		TreeSHA256:     intent.TreeSHA256,
		ManifestSHA256: intent.ManifestSHA256,
	}
}

func loadLegacyPromotionPlan(root, id string) (*legacyPromotionPlan, []byte, string, error) {
	paths := newLegacyRestorePaths(root, id)
	var chosen *legacyPromotionPlan
	var chosenRaw []byte
	for _, path := range []string{paths.plan, paths.bundlePlan()} {
		var plan legacyPromotionPlan
		raw, _, err := readLegacyJSONControl(path, maxLegacyRestorePlan, &plan)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, "", err
		}
		if err := plan.validate(); err != nil {
			return nil, nil, "", err
		}
		if chosen != nil {
			if !bytes.Equal(chosenRaw, raw) {
				return nil, nil, "", fmt.Errorf("restore: promotion plan copies disagree")
			}
			continue
		}
		chosen, chosenRaw = &plan, raw
	}
	if chosen == nil {
		return nil, nil, "", os.ErrNotExist
	}
	if chosen.IntentID != id {
		return nil, nil, "", fmt.Errorf("restore: promotion plan intent mismatch")
	}
	return chosen, chosenRaw, legacyDigest(chosenRaw), nil
}

func validateLegacyPlanIntent(plan *legacyPromotionPlan, intent *LegacyRestoreIntent, intentRaw []byte) error {
	if plan.IntentID != intent.ID ||
		plan.IntentSHA256 != legacyDigest(intentRaw) ||
		plan.StageDir != intent.StageDir ||
		plan.StageIdentity != intent.StageIdentity ||
		plan.NewDB != intent.DB {
		return fmt.Errorf("restore: promotion plan does not match the intent facts")
	}
	return nil
}

func (plan *legacyPromotionPlan) validate() error {
	if plan.Version != legacyPromotionPlanVersion || plan.IntentID == "" {
		return fmt.Errorf("restore: unsupported promotion plan")
	}
	if err := validateLegacyRestoreID(plan.IntentID); err != nil {
		return err
	}
	if !legacySHA256(plan.IntentSHA256) || !plan.StageIdentity.valid() ||
		!plan.NewDB.Identity.valid() || plan.NewDB.Size < 0 || !legacySHA256(plan.NewDB.SHA256) {
		return fmt.Errorf("restore: promotion plan facts are incomplete")
	}
	if plan.StageDir != instancefiles.LegacyRestoreStageName(plan.IntentID) ||
		plan.BundleDir != instancefiles.LegacyRestoreRollbackName(plan.IntentID) {
		return fmt.Errorf("restore: promotion plan paths do not match its intent")
	}
	if _, err := time.Parse(time.RFC3339Nano, plan.CreatedAt); err != nil {
		return fmt.Errorf("restore: promotion plan created_at: %w", err)
	}
	if plan.OldDB != nil {
		if !plan.OldDB.Identity.valid() || plan.OldDB.Size < 0 || plan.OldDB.SHA256 != "" {
			return fmt.Errorf("restore: promotion plan old database record is invalid")
		}
	}
	if len(plan.OldSidecars) != len(legacyRestoreSidecarNames) {
		return fmt.Errorf("restore: promotion plan sidecar set is incomplete")
	}
	for i, name := range legacyRestoreSidecarNames {
		record := plan.OldSidecars[i]
		if record.Name != name || record.Present != record.Identity.valid() || record.Size < 0 {
			return fmt.Errorf("restore: promotion plan sidecar record is invalid")
		}
		if !record.Present && (record.Identity.valid() || record.Size != 0) {
			return fmt.Errorf("restore: promotion plan absent sidecar carries an identity")
		}
	}
	if len(plan.Keys) != len(legacyRestoreKeyNames) {
		return fmt.Errorf("restore: promotion plan key set is incomplete")
	}
	seenKeys := map[string]bool{}
	for _, action := range plan.Keys {
		if !legacyRestoreKeyName(action.Name) || seenKeys[action.Name] {
			return fmt.Errorf("restore: promotion plan key action is invalid")
		}
		seenKeys[action.Name] = true
		if action.Old != nil && (!action.Old.Identity.valid() || action.Old.Size < 0 || action.Old.SHA256 != "") {
			return fmt.Errorf("restore: promotion plan old key record is invalid")
		}
		if action.New != nil && (!action.New.Identity.valid() || action.New.Size < 0 || action.New.SHA256 != "") {
			return fmt.Errorf("restore: promotion plan new key record is invalid")
		}
	}
	seenFunctions := map[string]bool{}
	var previous string
	for _, action := range plan.Functions {
		if !legacyRestoreComponent(action.ID) || seenFunctions[action.ID] {
			return fmt.Errorf("restore: promotion plan function action is invalid")
		}
		if previous != "" && action.ID <= previous {
			return fmt.Errorf("restore: promotion plan functions are not sorted")
		}
		previous = action.ID
		seenFunctions[action.ID] = true
		if !action.New.Identity.valid() || action.New.Size < 0 || action.New.SHA256 != "" {
			return fmt.Errorf("restore: promotion plan new function record is invalid")
		}
		if action.Old != nil && (!action.Old.Identity.valid() || action.Old.Size < 0 || action.Old.SHA256 != "") {
			return fmt.Errorf("restore: promotion plan old function record is invalid")
		}
	}
	seenDisplaced := map[string]bool{}
	previous = ""
	for _, action := range plan.DisplacedFunctions {
		if !legacyRestoreComponent(action.ID) || seenDisplaced[action.ID] || seenFunctions[action.ID] {
			return fmt.Errorf("restore: promotion plan displaced function is invalid")
		}
		if previous != "" && action.ID <= previous {
			return fmt.Errorf("restore: promotion plan displaced functions are not sorted")
		}
		previous = action.ID
		seenDisplaced[action.ID] = true
		if !action.Old.Identity.valid() || action.Old.Size < 0 || action.Old.SHA256 != "" {
			return fmt.Errorf("restore: promotion plan displaced function record is invalid")
		}
	}
	if plan.FunctionsDir != nil && !plan.FunctionsDir.valid() {
		return fmt.Errorf("restore: promotion plan functions directory is invalid")
	}
	return nil
}

func legacyRestoreKeyName(name string) bool {
	for _, candidate := range legacyRestoreKeyNames {
		if candidate == name {
			return true
		}
	}
	return false
}

func legacyLiveKeyPath(root, name string) string {
	if name == "master.key" {
		return filepath.Join(root, ".master.key")
	}
	return filepath.Join(root, ".admin-key")
}

func legacyStagedKeyPath(stage, name string) string {
	return filepath.Join(stage, "keys", name)
}

func legacyDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func loadLegacyCommittedMarker(root, id string) (*legacyCommittedMarker, []byte, error) {
	paths := newLegacyRestorePaths(root, id)
	var chosen *legacyCommittedMarker
	var chosenRaw []byte
	for _, path := range []string{paths.marker, paths.bundleMarker()} {
		var marker legacyCommittedMarker
		raw, _, err := readLegacyJSONControl(path, maxLegacyRestoreMarker, &marker)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if err := marker.validate(); err != nil {
			return nil, nil, err
		}
		if chosen != nil {
			if !bytes.Equal(chosenRaw, raw) {
				return nil, nil, fmt.Errorf("restore: committed marker copies disagree")
			}
			continue
		}
		chosen, chosenRaw = &marker, raw
	}
	if chosen == nil {
		return nil, nil, os.ErrNotExist
	}
	if chosen.IntentID != id {
		return nil, nil, fmt.Errorf("restore: committed marker intent mismatch")
	}
	return chosen, chosenRaw, nil
}

func (marker *legacyCommittedMarker) validate() error {
	if marker.Version != legacyPromotionPlanVersion || marker.IntentID == "" {
		return fmt.Errorf("restore: unsupported committed marker")
	}
	if err := validateLegacyRestoreID(marker.IntentID); err != nil {
		return err
	}
	if !legacySHA256(marker.PlanSHA256) || !marker.NewDB.Identity.valid() || marker.NewDB.Size < 0 || !legacySHA256(marker.NewDB.SHA256) {
		return fmt.Errorf("restore: committed marker facts are incomplete")
	}
	if _, err := time.Parse(time.RFC3339Nano, marker.CommittedAt); err != nil {
		return fmt.Errorf("restore: committed marker committed_at: %w", err)
	}
	return nil
}

func loadLegacyFinishedMarker(root, id string) (*legacyFinishedMarker, []byte, error) {
	paths := newLegacyRestorePaths(root, id)
	var chosen *legacyFinishedMarker
	var chosenRaw []byte
	for _, path := range []string{paths.finished, paths.bundleFinished()} {
		var marker legacyFinishedMarker
		raw, _, err := readLegacyJSONControl(path, maxLegacyRestoreMarker, &marker)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if err := marker.validate(); err != nil {
			return nil, nil, err
		}
		if chosen != nil {
			if !bytes.Equal(chosenRaw, raw) {
				return nil, nil, fmt.Errorf("restore: finished marker copies disagree")
			}
			continue
		}
		chosen, chosenRaw = &marker, raw
	}
	if chosen == nil {
		return nil, nil, os.ErrNotExist
	}
	if chosen.IntentID != id {
		return nil, nil, fmt.Errorf("restore: finished marker intent mismatch")
	}
	return chosen, chosenRaw, nil
}

func (marker *legacyFinishedMarker) validate() error {
	if marker.Version != legacyPromotionPlanVersion || marker.IntentID == "" {
		return fmt.Errorf("restore: unsupported finished marker")
	}
	if err := validateLegacyRestoreID(marker.IntentID); err != nil {
		return err
	}
	if !legacySHA256(marker.PlanSHA256) {
		return fmt.Errorf("restore: finished marker plan digest is invalid")
	}
	if _, err := time.Parse(time.RFC3339Nano, marker.FinishedAt); err != nil {
		return fmt.Errorf("restore: finished marker finished_at: %w", err)
	}
	return nil
}

// ResolveLegacyRestore runs the boot-side state machine. The caller must hold
// the existing exclusive data-directory lock; this package does not acquire it.
func ResolveLegacyRestore(dataDir string) (LegacyRestoreResolution, error) {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return LegacyRestoreResolution{}, err
	}
	residue, err := legacyrestorestate.Inspect(root)
	if err != nil {
		return LegacyRestoreResolution{}, err
	}
	if residue.State == legacyrestorestate.Ambiguous {
		return LegacyRestoreResolution{}, fmt.Errorf("%w: %s", ErrLegacyRestoreAmbiguous, residue.Reason)
	}
	if residue.IntentPath == "" {
		return resolveLegacyWithoutIntent(root)
	}
	intent, rawIntent, err := loadLegacyRestoreIntent(root)
	if errors.Is(err, os.ErrNotExist) {
		return resolveLegacyWithoutIntent(root)
	}
	if err != nil {
		return LegacyRestoreResolution{}, fmt.Errorf("%w: read intent: %v", ErrLegacyRestoreAmbiguous, err)
	}
	paths := newLegacyRestorePaths(root, intent.ID)
	res := LegacyRestoreResolution{ID: intent.ID, StagePath: paths.stage, BundlePath: paths.bundle}
	if st, err := legacyLstat(paths.failed); err == nil {
		if !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) {
			return res, fmt.Errorf("%w: failed evidence path is not an owned 0700 directory", ErrLegacyRestoreAmbiguous)
		}
		if _, _, markerErr := loadLegacyCommittedMarker(root, intent.ID); markerErr == nil {
			return res, fmt.Errorf("%w: rejected evidence and a committed marker coexist", ErrLegacyRestoreAmbiguous)
		} else if !errors.Is(markerErr, os.ErrNotExist) {
			return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, markerErr)
		}
		if _, _, finishedErr := loadLegacyFinishedMarker(root, intent.ID); finishedErr == nil {
			return res, fmt.Errorf("%w: rejected evidence and a finished marker coexist", ErrLegacyRestoreAmbiguous)
		} else if !errors.Is(finishedErr, os.ErrNotExist) {
			return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, finishedErr)
		}
		if err := clearLegacyRejectionIntent(root, paths); err != nil {
			return res, err
		}
		res.Status = LegacyRestoreRejected
		res.FailedPath = paths.failed
		res.Reason = readLegacyFailureReason(paths.failed)
		return res, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, err
	}

	plan, _, planDigest, planErr := loadLegacyPromotionPlan(root, intent.ID)
	marker, _, markerErr := loadLegacyCommittedMarker(root, intent.ID)
	if planErr == nil {
		if err := validateLegacyPlanIntent(plan, intent, rawIntent); err != nil {
			return res, fmt.Errorf("%w: %v", ErrLegacyRestoreAmbiguous, err)
		}
	}
	switch {
	case planErr == nil && markerErr == nil:
		if marker.IntentID != intent.ID || marker.PlanSHA256 != planDigest ||
			marker.NewDB.Identity != plan.NewDB.Identity || marker.NewDB.Size != plan.NewDB.Size || marker.NewDB.SHA256 != plan.NewDB.SHA256 {
			return res, fmt.Errorf("%w: committed marker does not match the plan", ErrLegacyRestoreAmbiguous)
		}
		if finished, _, ferr := loadLegacyFinishedMarker(root, intent.ID); ferr == nil {
			if finished.PlanSHA256 != planDigest {
				return res, fmt.Errorf("%w: finished marker does not match the plan", ErrLegacyRestoreAmbiguous)
			}
		} else if !errors.Is(ferr, os.ErrNotExist) {
			return res, fmt.Errorf("%w: load finished marker: %v", ErrLegacyRestoreAmbiguous, ferr)
		}
		liveDB, err := legacyLstat(paths.liveDB())
		if err != nil || !liveDB.Mode.IsRegular() {
			return res, fmt.Errorf("%w: committed restore has no regular live database", ErrLegacyRestoreAmbiguous)
		}
		res.Status = LegacyRestoreCommitted
		res.NeedsFinish = true
		return res, nil
	case planErr == nil && errors.Is(markerErr, os.ErrNotExist):
		return resolveLegacyWithPlan(root, paths, intent, rawIntent, plan)
	case errors.Is(planErr, os.ErrNotExist) && errors.Is(markerErr, os.ErrNotExist):
		plan, err := buildLegacyPromotionPlan(root, intent, rawIntent)
		if err != nil {
			if legacyRejectable(err) {
				return rejectLegacyRestore(root, paths, intent, err)
			}
			return res, fmt.Errorf("%w: build promotion plan: %v", ErrLegacyRestoreAmbiguous, err)
		}
		if err := writeLegacyJSONNew(paths.plan, plan, maxLegacyRestorePlan); err != nil {
			if errors.Is(err, ErrLegacyRestoreControlTooLarge) {
				return rejectLegacyRestore(root, paths, intent, err)
			}
			if errors.Is(err, os.ErrExist) {
				return res, fmt.Errorf("%w: promotion plan already exists", ErrLegacyRestoreAmbiguous)
			}
			return res, fmt.Errorf("restore: write promotion plan: %w", err)
		}
		if err := legacyFault(legacyStepAfterPlan); err != nil {
			return res, err
		}
		return promoteLegacyWithRecovery(root, paths, intent, plan)
	case errors.Is(planErr, os.ErrNotExist):
		return res, fmt.Errorf("%w: committed marker without a promotion plan", ErrLegacyRestoreAmbiguous)
	default:
		return res, fmt.Errorf("%w: load promotion plan: %v", ErrLegacyRestoreAmbiguous, planErr)
	}
}

func resolveLegacyWithoutIntent(root string) (LegacyRestoreResolution, error) {
	report, err := legacyrestorestate.Inspect(root)
	if err != nil {
		return LegacyRestoreResolution{}, err
	}
	switch report.State {
	case legacyrestorestate.Ambiguous:
		return LegacyRestoreResolution{}, fmt.Errorf("%w: %s", ErrLegacyRestoreAmbiguous, report.Reason)
	case legacyrestorestate.Active:
		return LegacyRestoreResolution{}, fmt.Errorf("%w: pending restore has no intent", ErrLegacyRestoreAmbiguous)
	case legacyrestorestate.None, legacyrestorestate.Rejected, legacyrestorestate.Completed:
	default:
		return LegacyRestoreResolution{}, fmt.Errorf("%w: unsupported restore state %q", ErrLegacyRestoreAmbiguous, report.State)
	}
	if _, err := SweepLegacyRestoreStages(root); err != nil {
		return LegacyRestoreResolution{}, err
	}
	if report.State == legacyrestorestate.Rejected {
		return LegacyRestoreResolution{
			Status:     LegacyRestoreRejected,
			ID:         report.ID,
			FailedPath: report.FailedPath,
			Reason:     report.Reason,
		}, nil
	}
	return LegacyRestoreResolution{Status: LegacyRestoreNone}, nil
}

func legacyAllowNewRestore(root string) error {
	report, err := legacyrestorestate.Inspect(root)
	if err != nil {
		return err
	}
	switch report.State {
	case legacyrestorestate.None, legacyrestorestate.Rejected, legacyrestorestate.Completed:
		return nil
	case legacyrestorestate.Active:
		return ErrLegacyRestorePending
	default:
		return fmt.Errorf("%w: %s", ErrLegacyRestoreAmbiguous, report.Reason)
	}
}

func buildLegacyPromotionPlan(root string, intent *LegacyRestoreIntent, intentRaw []byte) (*legacyPromotionPlan, error) {
	if err := validateLegacyPromotionLive(root); err != nil {
		return nil, err
	}
	if err := validateLegacySameFilesystem(root); err != nil {
		return nil, err
	}
	facts := intent.facts(root)
	if _, err := verifyLegacyCandidateFacts(root, facts); err != nil {
		return nil, err
	}
	stageStat, err := legacyLstat(filepath.Join(root, intent.StageDir))
	if err != nil {
		return nil, err
	}
	if !stageStat.Identity.equal(intent.StageIdentity) {
		return nil, fmt.Errorf("restore: stage identity changed")
	}
	plan := &legacyPromotionPlan{
		Version:       legacyPromotionPlanVersion,
		IntentID:      intent.ID,
		IntentSHA256:  legacyDigest(intentRaw),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		StageDir:      intent.StageDir,
		StageIdentity: intent.StageIdentity,
		BundleDir:     instancefiles.LegacyRestoreRollbackName(intent.ID),
		NewDB:         intent.DB,
	}
	plan.OldDB, err = legacyOptionalRecord(plan.liveDB(root), false)
	if err != nil {
		return nil, fmt.Errorf("restore: live database: %w", err)
	}
	for _, name := range legacyRestoreSidecarNames {
		record := legacySidecarRecord{Name: name}
		st, err := legacyLstat(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			plan.OldSidecars = append(plan.OldSidecars, record)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Mode.IsRegular() {
			return nil, fmt.Errorf("restore: live %s is not a regular file", name)
		}
		record.Present = true
		record.Identity = st.Identity
		record.Size = st.Size
		plan.OldSidecars = append(plan.OldSidecars, record)
	}
	for _, name := range legacyRestoreKeyNames {
		action := legacyKeyAction{Name: name}
		action.Old, err = legacyOptionalRecord(legacyLiveKeyPath(root, name), false)
		if err != nil {
			return nil, fmt.Errorf("restore: live %s: %w", name, err)
		}
		action.New, err = legacyOptionalRecord(legacyStagedKeyPath(filepath.Join(root, intent.StageDir), name), false)
		if err != nil {
			return nil, fmt.Errorf("restore: staged %s: %w", name, err)
		}
		plan.Keys = append(plan.Keys, action)
	}
	liveFunctions := filepath.Join(root, "functions")
	if st, err := legacyLstat(liveFunctions); err == nil {
		if !st.Mode.IsDir() {
			return nil, fmt.Errorf("restore: live functions path is not a directory")
		}
		identity := st.Identity
		plan.FunctionsDir = &identity
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	stagedFunctions := filepath.Join(root, intent.StageDir, "functions")
	stagedEntries, err := os.ReadDir(stagedFunctions)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	stagedIDs := make(map[string]bool, len(stagedEntries))
	for _, entry := range stagedEntries {
		if !entry.IsDir() || !legacyRestoreComponent(entry.Name()) {
			return nil, fmt.Errorf("%w: invalid staged function directory", ErrBadArchive)
		}
		stagedIDs[entry.Name()] = true
		stagedPath := filepath.Join(stagedFunctions, entry.Name())
		stagedStat, err := legacyLstat(stagedPath)
		if err != nil {
			return nil, err
		}
		action := legacyFunctionAction{
			ID:         entry.Name(),
			New:        LegacyFileRecord{Identity: stagedStat.Identity, Size: 0},
			NewCurrent: legacyCurrentExists(stagedPath),
		}
		livePath := filepath.Join(liveFunctions, entry.Name())
		if st, err := legacyLstat(livePath); err == nil {
			if !st.Mode.IsDir() {
				return nil, fmt.Errorf("restore: live function %s is not a directory", entry.Name())
			}
			action.Old = &LegacyFileRecord{Identity: st.Identity, Size: 0}
			action.OldCurrent = legacyCurrentExists(livePath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		plan.Functions = append(plan.Functions, action)
	}
	// Preserve live function trees the new database does not reference. If
	// they stayed in place the new database would orphan them and the build
	// GC could remove the only copy.
	if liveEntries, err := os.ReadDir(liveFunctions); err == nil {
		for _, entry := range liveEntries {
			name := entry.Name()
			if stagedIDs[name] {
				continue
			}
			if !entry.IsDir() {
				if legacyRestoreComponent(name) {
					return nil, fmt.Errorf("unsupported live function entry %s", name)
				}
				continue
			}
			if !legacyRestoreComponent(name) {
				return nil, fmt.Errorf("unsupported live function directory %s", name)
			}
			st, err := legacyLstat(filepath.Join(liveFunctions, name))
			if err != nil {
				return nil, err
			}
			if !st.Mode.IsDir() {
				return nil, fmt.Errorf("live function %s is not a directory", name)
			}
			plan.DisplacedFunctions = append(plan.DisplacedFunctions, legacyDisplacedFunction{
				ID:         name,
				Old:        LegacyFileRecord{Identity: st.Identity, Size: 0},
				OldCurrent: legacyCurrentExists(filepath.Join(liveFunctions, name)),
			})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	sort.Slice(plan.Functions, func(i, j int) bool { return plan.Functions[i].ID < plan.Functions[j].ID })
	sort.Slice(plan.DisplacedFunctions, func(i, j int) bool { return plan.DisplacedFunctions[i].ID < plan.DisplacedFunctions[j].ID })
	if err := plan.validate(); err != nil {
		return nil, err
	}
	return plan, nil
}

func (plan *legacyPromotionPlan) liveDB(root string) string {
	return filepath.Join(root, "orva.db")
}

func legacyOptionalRecord(path string, wantDir bool) (*LegacyFileRecord, error) {
	st, err := legacyLstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if wantDir {
		if !st.Mode.IsDir() {
			return nil, fmt.Errorf("unexpected file type for %s", filepath.Base(path))
		}
	} else if !st.Mode.IsRegular() {
		return nil, fmt.Errorf("unexpected file type for %s", filepath.Base(path))
	}
	return &LegacyFileRecord{Identity: st.Identity, Size: st.Size}, nil
}

func legacyCurrentExists(dir string) bool {
	st, err := legacyLstat(filepath.Join(dir, "current"))
	if err != nil {
		return false
	}
	return st.Mode.IsRegular() || st.Mode&os.ModeSymlink != 0
}
