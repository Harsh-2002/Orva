// Package legacyrestorestate classifies host-owned legacy restore evidence
// without mutating it. It is a leaf so both the boot resolver and servingmode
// can share one read-only decision without an import cycle.
package legacyrestorestate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/google/uuid"
)

type State string

const (
	None      State = "none"
	Active    State = "active"
	Rejected  State = "rejected"
	Completed State = "completed"
	Ambiguous State = "ambiguous"
)

const (
	maxIntent = 64 << 10
	maxPlan   = 16 << 20
	maxMarker = 16 << 10
)

type Report struct {
	State        State
	ID           string
	Reason       string
	IntentPath   string
	PlanPath     string
	MarkerPath   string
	FinishedPath string
	BundlePath   string
	FailedPath   string
	StagePath    string
}

type fileIdentity struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

type fileRecord struct {
	Identity fileIdentity `json:"identity"`
	Size     int64        `json:"size"`
	SHA256   string       `json:"sha256,omitempty"`
}

type control struct {
	Version     int        `json:"version"`
	ID          string     `json:"id"`
	IntentID    string     `json:"intent_id"`
	IntentSHA   string     `json:"intent_sha256"`
	PlanSHA     string     `json:"plan_sha256"`
	StageDir    string     `json:"stage_dir"`
	BundleDir   string     `json:"bundle_dir"`
	NewDB       fileRecord `json:"new_db"`
	Stage       any        `json:"stage_identity"`
	DB          any        `json:"db"`
	AcceptedAt  string     `json:"accepted_at"`
	CommittedAt string     `json:"committed_at"`
	FinishedAt  string     `json:"finished_at"`
}

type named struct {
	name string
	path string
	id   string
}

func Inspect(root string) (Report, error) {
	report := Report{State: None}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	var plans, markers, finished, bundles, failed, stages []named
	var intentPath string
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == instancefiles.LegacyRestoreIntentName:
			intentPath = filepath.Join(root, name)
			report.IntentPath = intentPath
		case strings.HasPrefix(name, instancefiles.LegacyRestorePlanPrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestorePlanPrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			plans = append(plans, item)
		case strings.HasPrefix(name, instancefiles.LegacyRestoreCommittedPrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestoreCommittedPrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			markers = append(markers, item)
		case strings.HasPrefix(name, instancefiles.LegacyRestoreFinishedPrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestoreFinishedPrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			finished = append(finished, item)
		case strings.HasPrefix(name, instancefiles.LegacyRestoreRollbackPrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestoreRollbackPrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			if !entry.IsDir() {
				return ambiguous(report, fmt.Errorf("bundle %s is not a directory", name))
			}
			bundles = append(bundles, item)
		case strings.HasPrefix(name, instancefiles.LegacyRestoreFailedPrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestoreFailedPrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			if !entry.IsDir() {
				return ambiguous(report, fmt.Errorf("failed evidence %s is not a directory", name))
			}
			failed = append(failed, item)
		case strings.HasPrefix(name, instancefiles.LegacyRestoreStagePrefix()):
			item, err := namedItem(root, entry, instancefiles.LegacyRestoreStagePrefix())
			if err != nil {
				return ambiguous(report, err)
			}
			if !entry.IsDir() {
				return ambiguous(report, fmt.Errorf("stage %s is not a directory", name))
			}
			stages = append(stages, item)
		default:
			if strings.HasPrefix(name, ".orva-legacy-restore-") && !strings.HasPrefix(name, ".orva-legacy-restore-tmp-") {
				return ambiguous(report, fmt.Errorf("unsupported legacy restore control %s", name))
			}
		}
	}
	liveDB, err := liveDBRegular(root)
	if err != nil {
		return report, err
	}
	if intentPath != "" {
		return inspectIntent(intentPath, plans, markers, finished, bundles, failed, liveDB, report)
	}
	return inspectResidue(root, plans, markers, finished, bundles, failed, stages, liveDB, report)
}

func namedItem(root string, entry os.DirEntry, prefix string) (named, error) {
	name := entry.Name()
	id := strings.TrimPrefix(name, prefix)
	if !validID(id) {
		return named{}, fmt.Errorf("unsupported %s control name %s", prefix, name)
	}
	return named{name: name, path: filepath.Join(root, name), id: id}, nil
}

func ambiguous(report Report, err error) (Report, error) {
	report.State = Ambiguous
	report.Reason = err.Error()
	return report, nil
}

func inspectIntent(intentPath string, plans, markers, finished, bundles, failed []named, liveDB bool, report Report) (Report, error) {
	intent, _, err := readIntent(intentPath)
	if err != nil {
		return ambiguous(report, err)
	}
	report.ID = intent.ID
	if len(markers) > 1 || len(finished) > 1 {
		return ambiguous(report, errors.New("multiple pending control records"))
	}
	failedIDs := map[string]bool{}
	for _, item := range failed {
		failedIDs[item.id] = true
	}
	var plan *named
	for i := range plans {
		item := plans[i]
		if item.id == intent.ID {
			if plan != nil {
				return ambiguous(report, errors.New("multiple pending plans for the active intent"))
			}
			if _, _, err := readPlan(item.path, item.id, false); err != nil {
				return ambiguous(report, err)
			}
			plan = &plans[i]
			report.PlanPath = item.path
			continue
		}
		if failedIDs[item.id] {
			// A rejected restore may leave its plan next to failed evidence.
			if _, _, err := readPlan(item.path, item.id, true); err != nil {
				return ambiguous(report, err)
			}
			continue
		}
		return ambiguous(report, errors.New("pending plan belongs to another intent"))
	}
	if len(markers) == 1 {
		if markers[0].id != intent.ID {
			return ambiguous(report, errors.New("committed marker belongs to another intent"))
		}
		if plan == nil {
			// Complete moves the plan into the bundle before the markers.
			for _, bundle := range bundles {
				if bundle.id != intent.ID {
					continue
				}
				item := named{name: "promotion-plan.json", path: filepath.Join(bundle.path, "promotion-plan.json"), id: intent.ID}
				if _, _, err := readPlan(item.path, intent.ID, false); err == nil {
					plan = &item
					report.PlanPath = item.path
					break
				} else if !errors.Is(err, os.ErrNotExist) {
					return ambiguous(report, err)
				}
			}
			if plan == nil {
				return ambiguous(report, errors.New("committed marker lacks a pending plan"))
			}
		}
		if _, err := readMarker(markers[0].path, markers[0].id, false); err != nil {
			return ambiguous(report, err)
		}
		report.MarkerPath = markers[0].path
	}
	if len(finished) == 1 {
		if finished[0].id != intent.ID {
			return ambiguous(report, errors.New("finished marker belongs to another intent"))
		}
		if plan == nil {
			for _, bundle := range bundles {
				if bundle.id != intent.ID {
					continue
				}
				item := named{name: "promotion-plan.json", path: filepath.Join(bundle.path, "promotion-plan.json"), id: intent.ID}
				if _, _, err := readPlan(item.path, intent.ID, false); err == nil {
					plan = &item
					report.PlanPath = item.path
					break
				} else if !errors.Is(err, os.ErrNotExist) {
					return ambiguous(report, err)
				}
			}
			if plan == nil {
				return ambiguous(report, errors.New("finished marker lacks a pending plan"))
			}
		}
		if _, err := readFinished(finished[0].path, finished[0].id, false); err != nil {
			return ambiguous(report, err)
		}
		report.FinishedPath = finished[0].path
	}
	completed := map[string]bool{}
	for _, bundle := range bundles {
		restorePath := filepath.Join(bundle.path, "restore.json")
		restore, raw, err := readIntent(restorePath)
		if errors.Is(err, os.ErrNotExist) {
			if bundle.id == intent.ID {
				// A bundle created before promotion is part of the active
				// restore; it legitimately has no restore.json yet.
				continue
			}
			return ambiguous(report, fmt.Errorf("bundle %s has no restore.json", bundle.name))
		}
		if err != nil {
			return ambiguous(report, err)
		}
		if restore.ID != bundle.id {
			return ambiguous(report, fmt.Errorf("bundle %s restore.json names another id", bundle.name))
		}
		completed[bundle.id] = true
		if bundle.id == intent.ID {
			return ambiguous(report, errors.New("intent and completed bundle share an id"))
		}
		if err := validateBundleControls(bundle, raw); err != nil {
			return ambiguous(report, err)
		}
	}
	for _, item := range failed {
		if completed[item.id] || markerID(markers, item.id) || finishedID(finished, item.id) {
			return ambiguous(report, fmt.Errorf("failed evidence for %s contradicts other evidence", item.id))
		}
		if bundle := findBundle(bundles, item.id); bundle != nil && nonEmptyDir(bundle.path) {
			return ambiguous(report, errors.New("failed evidence has a non-empty bundle"))
		}
	}
	// The active plan can explain a temporarily parked live database;
	// historical evidence alone cannot authorize creating a fresh one.
	if !liveDB && plan == nil && len(completed) != 0 {
		return ambiguous(report, errors.New("prior restore evidence exists without a live database or active promotion plan"))
	}
	report.State = Active
	report.Reason = "legacy restore is pending"
	return report, nil
}

func inspectResidue(root string, plans, markers, finished, bundles, failed, stages []named, liveDB bool, report Report) (Report, error) {
	completed := map[string]bool{}
	for _, bundle := range bundles {
		restorePath := filepath.Join(bundle.path, "restore.json")
		restore, raw, err := readIntent(restorePath)
		if errors.Is(err, os.ErrNotExist) {
			return ambiguous(report, fmt.Errorf("bundle %s has no restore.json", bundle.name))
		}
		if err != nil {
			return ambiguous(report, err)
		}
		if restore.ID != bundle.id {
			return ambiguous(report, fmt.Errorf("bundle %s restore.json names another id", bundle.name))
		}
		if !liveDB {
			return ambiguous(report, fmt.Errorf("completed bundle %s has no regular live database", bundle.name))
		}
		if err := validateBundleControls(bundle, raw); err != nil {
			return ambiguous(report, err)
		}
		completed[bundle.id] = true
	}
	planIDs := map[string]bool{}
	markerIDs := map[string]bool{}
	finishedIDs := map[string]bool{}
	for _, item := range plans {
		if _, _, err := readPlan(item.path, item.id, true); err != nil {
			return ambiguous(report, err)
		}
		planIDs[item.id] = true
	}
	for _, item := range markers {
		if _, err := readMarker(item.path, item.id, true); err != nil {
			return ambiguous(report, err)
		}
		markerIDs[item.id] = true
	}
	for _, item := range finished {
		if _, err := readFinished(item.path, item.id, true); err != nil {
			return ambiguous(report, err)
		}
		finishedIDs[item.id] = true
	}
	failedIDs := map[string]bool{}
	for _, item := range failed {
		failedIDs[item.id] = true
		if completed[item.id] || markerID(markers, item.id) || finishedID(finished, item.id) {
			return ambiguous(report, fmt.Errorf("failed evidence and completed evidence share id %s", item.id))
		}
	}
	// A root control is either a completed restore (same id) or a rejected
	// plan with failed evidence. Committed/finished records are only evidence
	// next to a completed bundle.
	for id := range planIDs {
		switch {
		case completed[id]:
		case failedIDs[id]:
		default:
			return ambiguous(report, fmt.Errorf("unresolved pending plan %s", id))
		}
	}
	for id := range markerIDs {
		if !completed[id] {
			return ambiguous(report, fmt.Errorf("unresolved committed marker %s", id))
		}
	}
	for id := range finishedIDs {
		if !completed[id] {
			return ambiguous(report, fmt.Errorf("unresolved finished marker %s", id))
		}
	}
	for id := range failedIDs {
		if completed[id] {
			return ambiguous(report, fmt.Errorf("failed evidence and completed bundle share id %s", id))
		}
	}
	for _, stage := range stages {
		if completed[stage.id] {
			// A completed bundle may keep a stage only if it is empty; Sweep
			// handles it. An incomplete stage next to completed evidence is
			// ambiguous below.
			if nonEmptyDir(stage.path) {
				return ambiguous(report, fmt.Errorf("stage %s remains next to completed evidence", stage.name))
			}
		}
	}
	if len(completed) > 0 {
		report.State = Completed
		report.Reason = "completed legacy restore evidence"
		return report, nil
	}
	if len(failed) > 0 {
		report.State = Rejected
		report.FailedPath = failed[0].path
		report.ID = failed[0].id
		report.Reason = "rejected legacy restore evidence"
		return report, nil
	}
	// No intent/control/bundle/failed evidence. An orphan stage is removed by
	// Sweep; an old artifact was rejected above if the live DB was missing.
	report.State = None
	return report, nil
}

func validateBundleControls(bundle named, restoreRaw []byte) error {
	planPath := filepath.Join(bundle.path, "promotion-plan.json")
	markerPath := filepath.Join(bundle.path, "committed.json")
	finishedPath := filepath.Join(bundle.path, "finished.json")
	plan, planRaw, planErr := readPlan(planPath, bundle.id, true)
	marker, markerErr := readMarker(markerPath, bundle.id, true)
	finished, finishedErr := readFinished(finishedPath, bundle.id, true)
	planPresent := planErr == nil
	markerPresent := markerErr == nil
	finishedPresent := finishedErr == nil
	if planErr != nil && !errors.Is(planErr, os.ErrNotExist) {
		return planErr
	}
	if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		return markerErr
	}
	if finishedErr != nil && !errors.Is(finishedErr, os.ErrNotExist) {
		return finishedErr
	}
	if markerPresent || finishedPresent {
		if !planPresent {
			return errors.New("bundle has a marker without a promotion plan")
		}
	}
	if planPresent {
		if plan.IntentID != bundle.id {
			return errors.New("bundle plan names another id")
		}
		if plan.IntentSHA != sha256Hex(restoreRaw) {
			return errors.New("bundle plan does not match restore.json")
		}
		if plan.NewDB.Identity.Ino == 0 || plan.NewDB.Size < 0 || !validSHA(plan.NewDB.SHA256) {
			return errors.New("bundle plan has an invalid database record")
		}
		if markerPresent {
			if marker.PlanSHA != sha256Hex(planRaw) {
				return errors.New("bundle committed marker does not match the plan")
			}
			if marker.NewDB != plan.NewDB {
				return errors.New("bundle committed marker database record does not match the plan")
			}
		}
		if finishedPresent && finished.PlanSHA != sha256Hex(planRaw) {
			return errors.New("bundle finished marker does not match the plan")
		}
	}
	return nil
}

func readIntent(path string) (control, []byte, error) {
	rec, raw, err := readControl(path, maxIntent)
	if err != nil {
		return control{}, nil, err
	}
	if rec.Version != instancefiles.LegacyRestoreControlVersion || !validID(rec.ID) ||
		rec.StageDir != instancefiles.LegacyRestoreStageName(rec.ID) {
		return control{}, nil, fmt.Errorf("invalid restore intent %s", filepath.Base(path))
	}
	return rec, raw, nil
}

func readPlan(path, id string, allowOld bool) (control, []byte, error) {
	rec, raw, err := readControl(path, maxPlan)
	if err != nil {
		return control{}, nil, err
	}
	if !allowOld && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, nil, fmt.Errorf("unsupported pending plan version %d", rec.Version)
	}
	if allowOld && rec.Version != 1 && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, nil, fmt.Errorf("unsupported plan version %d", rec.Version)
	}
	if rec.IntentID != id || rec.StageDir != instancefiles.LegacyRestoreStageName(id) ||
		rec.BundleDir != instancefiles.LegacyRestoreRollbackName(id) ||
		!validSHA(rec.IntentSHA) {
		return control{}, nil, fmt.Errorf("plan %s does not match its id", filepath.Base(path))
	}
	return rec, raw, nil
}

func readMarker(path, id string, allowOld bool) (control, error) {
	rec, _, err := readControl(path, maxMarker)
	if err != nil {
		return control{}, err
	}
	if !allowOld && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, fmt.Errorf("unsupported pending committed marker version %d", rec.Version)
	}
	if allowOld && rec.Version != 1 && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, fmt.Errorf("unsupported committed marker version %d", rec.Version)
	}
	if rec.IntentID != id || !validSHA(rec.PlanSHA) {
		return control{}, fmt.Errorf("committed marker %s does not match its plan", filepath.Base(path))
	}
	return rec, nil
}

func readFinished(path, id string, allowOld bool) (control, error) {
	rec, _, err := readControl(path, maxMarker)
	if err != nil {
		return control{}, err
	}
	if !allowOld && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, fmt.Errorf("unsupported pending finished marker version %d", rec.Version)
	}
	if allowOld && rec.Version != 1 && rec.Version != instancefiles.LegacyPromotionPlanVersion {
		return control{}, fmt.Errorf("unsupported finished marker version %d", rec.Version)
	}
	if rec.IntentID != id || !validSHA(rec.PlanSHA) {
		return control{}, fmt.Errorf("finished marker %s does not match its plan", filepath.Base(path))
	}
	return rec, nil
}

func readControl(path string, max int64) (control, []byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return control{}, nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return control{}, nil, fmt.Errorf("%s is not an owned 0600 regular file", filepath.Base(path))
	}
	if st.Size() <= 0 || st.Size() > max {
		return control{}, nil, fmt.Errorf("%s has an invalid size", filepath.Base(path))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return control{}, nil, err
	}
	var rec control
	if err := json.Unmarshal(raw, &rec); err != nil {
		return control{}, nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	return rec, raw, nil
}

func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id && u.Version() == 7 && u.Variant() == uuid.RFC4122
}

func validSHA(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func liveDBRegular(root string) (bool, error) {
	st, err := os.Lstat(filepath.Join(root, "orva.db"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st.Mode().IsRegular(), nil
}

func nonEmptyDir(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

func findBundle(bundles []named, id string) *named {
	for i := range bundles {
		if bundles[i].id == id {
			return &bundles[i]
		}
	}
	return nil
}

func markerID(markers []named, id string) bool {
	for _, item := range markers {
		if item.id == id {
			return true
		}
	}
	return false
}

func finishedID(finished []named, id string) bool { return markerID(finished, id) }
