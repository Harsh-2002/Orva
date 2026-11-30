package backup

// Legacy HTTP restore is two-phase. The request extracts and validates a
// candidate into a stage and writes one immutable intent containing only
// candidate facts (id, stage identity, database digest, tree digest). It never
// records live identities. The boot path, already holding the data-directory
// lock, builds a second immutable promotion plan that captures the actual live
// database set, keys, colliding function trees and the function trees the new
// database no longer references. The database rename is the
// commit point; a separately fsynced committed marker makes that status
// explicit before any new SQLite handle is opened, because a database inode can
// change across migrations. A pre-commit failure is reconciled back to the
// stage, a post-commit failure rolls forward, and anything that cannot be
// proven is refused with its evidence left in place. After boot migrations,
// Finish rebuilds current symlinks and records a durable finished marker;
// Complete refuses to move the evidence until that marker exists.
//
// The old set (database, WAL/SHM/journal, replaced keys and every live function
// directory the new database no longer references) is preserved in the
// rollback bundle. Displacing those trees matters: left in place they would be
// orphaned by the new database and the build GC could delete the only copy.
// The bundle is displaced-state evidence, not a byte-complete snapshot: a row
// whose directory was already missing stays missing, non-directory entries
// under functions/ stay live, and a key the archive did not replace stays
// live. A manual rollback therefore combines the old database in the bundle
// with the bundle's displaced trees and any unchanged live paths. Archives
// without keys keep the live keys. Managed directories are never read or
// written.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/instancefiles"
	"github.com/Harsh-2002/Orva/internal/ids"
	"github.com/google/uuid"
)

const (
	legacyRestoreControlVersion = instancefiles.LegacyRestoreControlVersion
	legacyRestoreTempPrefix     = ".orva-legacy-restore-tmp-"
	maxLegacyRestoreIntent      = 64 << 10
	maxLegacyRestorePlan        = 16 << 20
	maxLegacyRestoreMarker      = 16 << 10
	maxLegacyRestoreReason      = 8 << 10
)

var (
	// ErrLegacyRestorePending means another accepted restore is waiting for a
	// restart. It is the request-time 409 condition.
	ErrLegacyRestorePending = errors.New("legacy restore already pending")
	// ErrLegacyRestoreAmbiguous means the on-disk state cannot be attributed to
	// either the old or the promoted set. Callers must not open SQLite.
	ErrLegacyRestoreAmbiguous = errors.New("legacy restore state is ambiguous")
	// ErrLegacyRestoreCommittedUnrecorded means the database rename happened but
	// the committed marker could not be written. The next boot rolls it forward.
	ErrLegacyRestoreCommittedUnrecorded = errors.New("legacy restore committed without a committed marker")
	// ErrLegacyRestoreControlTooLarge means a control record would exceed the
	// size its reader accepts; refuse to publish it.
	ErrLegacyRestoreControlTooLarge = errors.New("legacy restore control record exceeds its size cap")
	// ErrLegacyRestoreFinishRequired means completion was attempted before the
	// durable finish marker was written.
	ErrLegacyRestoreFinishRequired = errors.New("legacy restore finish is not recorded")
	// ErrLegacyRestoreCandidateAccepted means a stage is referenced by an
	// intent, plan, marker, evidence or bundle and must not be discarded.
	ErrLegacyRestoreCandidateAccepted = errors.New("legacy restore candidate is accepted or referenced")
)

type legacyControlSyncError struct{ cause error }

func (e *legacyControlSyncError) Error() string {
	return "restore record published but directory sync failed: " + e.cause.Error()
}
func (e *legacyControlSyncError) Unwrap() error { return e.cause }

// LegacyFileIdentity is a device/inode pair. Renames preserve it; copies do not.
type LegacyFileIdentity struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

func (id LegacyFileIdentity) valid() bool { return id.Ino != 0 }

func (id LegacyFileIdentity) equal(other LegacyFileIdentity) bool {
	return id.Dev == other.Dev && id.Ino == other.Ino
}

// LegacyFileRecord is the identity and size of one file. SHA256 is set only for
// database records.
type LegacyFileRecord struct {
	Identity LegacyFileIdentity `json:"identity"`
	Size     int64              `json:"size"`
	SHA256   string             `json:"sha256,omitempty"`
}

type legacyStat struct {
	Identity LegacyFileIdentity
	Mode     os.FileMode
	UID      uint32
	Nlink    uint64
	Size     int64
}

// LegacyStageOptions carries request metadata that is not recoverable from the
// archive bytes. Both fields are optional and are not part of validation.
type LegacyStageOptions struct {
	ArchiveName string
	StagedAt    time.Time
}

// LegacyCandidate is the in-memory result of staging. It is not durable; the
// accepted intent is.
type LegacyCandidate struct {
	ID             string
	StagedAt       time.Time
	Archive        string
	OrvaVersion    string
	FormatVersion  int
	ContainsKeys   bool
	FunctionCount  int
	StageDir       string
	StageIdentity  LegacyFileIdentity
	DB             LegacyFileRecord
	TreeSHA256     string
	ManifestSHA256 string
}

// LegacyRestoreIntent is the only durable request-time record. It deliberately
// contains no live inventory: the boot-time plan captures that under the lock.
type LegacyRestoreIntent struct {
	Version        int                `json:"version"`
	ID             string             `json:"id"`
	AcceptedAt     string             `json:"accepted_at"`
	Archive        string             `json:"archive,omitempty"`
	OrvaVersion    string             `json:"orva_version,omitempty"`
	FormatVersion  int                `json:"format_version"`
	ContainsKeys   bool               `json:"contains_keys"`
	FunctionCount  int                `json:"function_count"`
	StageDir       string             `json:"stage_dir"`
	StageIdentity  LegacyFileIdentity `json:"stage_identity"`
	DB             LegacyFileRecord   `json:"db"`
	TreeSHA256     string             `json:"tree_sha256"`
	ManifestSHA256 string             `json:"manifest_sha256,omitempty"`
}

// LegacyRestoreStatus is the outcome of the boot-side state machine.
type LegacyRestoreStatus string

// LegacyRestoreNone means no request is pending. Promoted means this boot
// applied the restore. Committed means an earlier boot committed it and the
// finish step may still be needed. Incomplete means a pre-commit partial state
// was left in place for the next boot. Rejected means the candidate was
// refused and the old state is authoritative.
const (
	LegacyRestoreNone       LegacyRestoreStatus = "none"
	LegacyRestorePromoted   LegacyRestoreStatus = "promoted"
	LegacyRestoreCommitted  LegacyRestoreStatus = "committed"
	LegacyRestoreIncomplete LegacyRestoreStatus = "incomplete"
	LegacyRestoreRejected   LegacyRestoreStatus = "rejected"
)

// LegacyRestoreResolution reports what the boot resolver did. NeedsFinish is
// true for a promoted or already-committed restore until FinishLegacyRestore
// succeeds; Recovered is true when this boot reconciled a partial state.
type LegacyRestoreResolution struct {
	Status      LegacyRestoreStatus
	ID          string
	StagePath   string
	BundlePath  string
	FailedPath  string
	NeedsFinish bool
	Recovered   bool
	Reason      string
}

type legacyCandidateFacts struct {
	ID             string
	StageDir       string
	StageIdentity  LegacyFileIdentity
	DB             LegacyFileRecord
	TreeSHA256     string
	ManifestSHA256 string
}

// StageLegacyRestore extracts and validates an archive into a new immutable
// stage. It changes no live path and writes no durable request.
func StageLegacyRestore(r io.Reader, dataDir string, opts LegacyStageOptions) (_ *LegacyCandidate, err error) {
	if r == nil {
		return nil, fmt.Errorf("restore: nil archive reader")
	}
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return nil, err
	}
	if pending, err := legacyPathExists(filepath.Join(root, instancefiles.LegacyRestoreIntentName)); err != nil {
		return nil, err
	} else if pending {
		return nil, ErrLegacyRestorePending
	}
	if err := legacyAllowNewRestore(root); err != nil {
		return nil, err
	}
	id := ids.New()
	stage := filepath.Join(root, instancefiles.LegacyRestoreStageName(id))
	if err := os.Mkdir(stage, 0o700); err != nil {
		return nil, fmt.Errorf("restore: create stage: %w", err)
	}
	if err := os.Chmod(stage, 0o700); err != nil {
		_ = os.RemoveAll(stage)
		return nil, fmt.Errorf("restore: protect stage: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stage)
		}
	}()

	if err := extractTarGz(r, stage); err != nil {
		return nil, fmt.Errorf("restore: extract: %w", err)
	}
	if err := validateStagedLegacyLayout(stage); err != nil {
		return nil, err
	}
	manifest, err := readAndVerifyManifest(stage, false)
	if err != nil {
		return nil, err
	}
	stagedFns := filepath.Join(stage, "functions")
	stagedDB := filepath.Join(stage, "orva.db")
	if _, err := os.Stat(stagedDB); err != nil {
		return nil, fmt.Errorf("%w: archive missing orva.db", ErrBadArchive)
	}
	if err := validateStagedDB(stagedDB); err != nil {
		return nil, fmt.Errorf("%w: validate staged db: %v", ErrBadArchive, err)
	}
	rows, err := loadLegacyFunctionRows(stagedDB)
	if err != nil {
		return nil, err
	}
	manifest, err = normalizeLegacyStagedTree(stage, rows, manifest)
	if err != nil {
		return nil, err
	}
	if err := healReadyMarkers(stagedFns); err != nil {
		return nil, fmt.Errorf("restore: heal readiness markers: %w", err)
	}
	if err := validateStagedLegacyTree(stage, rows); err != nil {
		return nil, err
	}

	stageStat, err := legacyLstat(stage)
	if err != nil {
		return nil, err
	}
	dbStat, err := legacyLstat(stagedDB)
	if err != nil {
		return nil, err
	}
	if !stageStat.Mode.IsDir() || !dbStat.Mode.IsRegular() {
		return nil, fmt.Errorf("%w: staged layout changed during validation", ErrBadArchive)
	}
	dbHash, err := sha256File(stagedDB)
	if err != nil {
		return nil, fmt.Errorf("restore: hash staged db: %w", err)
	}
	manifestHash, err := legacyManifestDigest(stage)
	if err != nil {
		return nil, err
	}
	treeHash, err := legacyStagedTreeDigest(stage, manifest, manifestHash != "")
	if err != nil {
		return nil, err
	}
	stagedAt := opts.StagedAt
	if stagedAt.IsZero() {
		stagedAt = time.Now().UTC()
	}
	fnCount, keys, err := legacyStageCounts(stage)
	if err != nil {
		return nil, err
	}
	ok = true
	return &LegacyCandidate{
		ID:             id,
		StagedAt:       stagedAt.UTC(),
		Archive:        legacyArchiveName(opts.ArchiveName),
		OrvaVersion:    legacyVersionLabel(manifest.OrvaVersion),
		FormatVersion:  manifest.FormatVersion,
		ContainsKeys:   keys,
		FunctionCount:  fnCount,
		StageDir:       stage,
		StageIdentity:  stageStat.Identity,
		DB:             LegacyFileRecord{Identity: dbStat.Identity, Size: dbStat.Size, SHA256: dbHash},
		TreeSHA256:     treeHash,
		ManifestSHA256: manifestHash,
	}, nil
}

// AcceptLegacyRestore durably records a staged candidate as pending. It never
// changes a live path. The intent is immutable and O_EXCL-created.
func AcceptLegacyRestore(dataDir string, candidate *LegacyCandidate) (*LegacyRestoreIntent, error) {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		return nil, fmt.Errorf("restore: nil candidate")
	}
	if err := validateLegacyRestoreID(candidate.ID); err != nil {
		return nil, err
	}
	stage := filepath.Join(root, instancefiles.LegacyRestoreStageName(candidate.ID))
	if filepath.Clean(candidate.StageDir) != stage {
		return nil, fmt.Errorf("restore: candidate stage is not a direct child")
	}
	if err := legacyAllowNewRestore(root); err != nil {
		return nil, err
	}
	intentPath := filepath.Join(root, instancefiles.LegacyRestoreIntentName)
	if _, err := os.Lstat(intentPath); err == nil {
		return nil, ErrLegacyRestorePending
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// A candidate id is fresh, but Accept is exported: never let a forged id
	// attach to control artifacts from an older restore.
	controlPaths := newLegacyRestorePaths(root, candidate.ID)
	for _, control := range []string{controlPaths.plan, controlPaths.marker, controlPaths.finished, controlPaths.bundle, controlPaths.failed} {
		if exists, err := legacyPathExists(control); err != nil {
			return nil, err
		} else if exists {
			return nil, ErrLegacyRestorePending
		}
	}
	if err := validateLegacyLiveAcceptance(root); err != nil {
		return nil, err
	}
	if err := validateLegacyAcceptanceDatabaseSet(root); err != nil {
		return nil, err
	}
	if err := validateLegacySameFilesystem(root); err != nil {
		return nil, err
	}
	facts := legacyCandidateFacts{
		ID:             candidate.ID,
		StageDir:       stage,
		StageIdentity:  candidate.StageIdentity,
		DB:             candidate.DB,
		TreeSHA256:     candidate.TreeSHA256,
		ManifestSHA256: candidate.ManifestSHA256,
	}
	manifest, err := verifyLegacyCandidateFacts(root, facts)
	if err != nil {
		return nil, err
	}
	fnCount, keys, err := legacyStageCounts(stage)
	if err != nil {
		return nil, err
	}
	// The intent is only useful if the stage it names survives a power loss.
	if err := legacySyncFilesystem(root); err != nil {
		return nil, fmt.Errorf("restore: sync candidate: %w", err)
	}
	intent := &LegacyRestoreIntent{
		Version:        legacyRestoreControlVersion,
		ID:             candidate.ID,
		AcceptedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Archive:        legacyArchiveName(candidate.Archive),
		OrvaVersion:    legacyVersionLabel(manifest.OrvaVersion),
		FormatVersion:  manifest.FormatVersion,
		ContainsKeys:   keys,
		FunctionCount:  fnCount,
		StageDir:       instancefiles.LegacyRestoreStageName(candidate.ID),
		StageIdentity:  candidate.StageIdentity,
		DB:             candidate.DB,
		TreeSHA256:     candidate.TreeSHA256,
		ManifestSHA256: candidate.ManifestSHA256,
	}
	if err := writeLegacyJSONNew(intentPath, intent, maxLegacyRestoreIntent); err != nil {
		var published *legacyControlSyncError
		if errors.As(err, &published) {
			return intent, err
		}
		if errors.Is(err, os.ErrExist) {
			return nil, ErrLegacyRestorePending
		}
		return nil, fmt.Errorf("restore: write intent: %w", err)
	}
	return intent, nil
}

// DiscardLegacyCandidate removes a staged candidate only when no durable
// control record references it. It refuses an accepted or possibly published
// stage instead of guessing.
func DiscardLegacyCandidate(dataDir string, candidate *LegacyCandidate) error {
	root, err := prepareLegacyDataDir(dataDir)
	if err != nil {
		return err
	}
	if candidate == nil {
		return fmt.Errorf("restore: nil candidate")
	}
	if err := validateLegacyRestoreID(candidate.ID); err != nil {
		return err
	}
	stage := filepath.Join(root, instancefiles.LegacyRestoreStageName(candidate.ID))
	if filepath.Clean(candidate.StageDir) != stage {
		return fmt.Errorf("restore: candidate stage is not a direct child")
	}
	if exists, err := legacyPathExists(filepath.Join(root, instancefiles.LegacyRestoreIntentName)); err != nil {
		return err
	} else if exists {
		return ErrLegacyRestorePending
	}
	paths := newLegacyRestorePaths(root, candidate.ID)
	for _, control := range []string{paths.plan, paths.marker, paths.finished, paths.bundle, paths.failed} {
		if exists, err := legacyPathExists(control); err != nil {
			return err
		} else if exists {
			return ErrLegacyRestoreCandidateAccepted
		}
	}
	st, err := legacyLstat(stage)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode.IsDir() || st.Mode.Perm() != 0o700 || st.UID != uint32(os.Geteuid()) ||
		!candidate.StageIdentity.valid() || !st.Identity.equal(candidate.StageIdentity) {
		return fmt.Errorf("restore: refusing to discard a stage that is not the recorded owned 0700 candidate")
	}
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	return legacyFsyncDir(root)
}

func prepareLegacyDataDir(dataDir string) (string, error) {
	if dataDir == "" {
		return "", fmt.Errorf("restore: empty data dir")
	}
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("restore: ensure data dir: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("restore: resolve data directory: %w", err)
	}
	st, err := legacyLstat(root)
	if err != nil {
		return "", err
	}
	if !st.Mode.IsDir() {
		return "", fmt.Errorf("restore: data dir is not a directory")
	}
	return root, nil
}

func validateLegacyRestoreID(id string) error {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id || u.Version() != 7 || u.Variant() != uuid.RFC4122 {
		return fmt.Errorf("restore: invalid restore id")
	}
	return nil
}

func legacyArchiveName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsRune(name, 0) || len(name) > 255 {
		return ""
	}
	name = filepath.Base(name)
	if name == "." || name == ".." || name == string(filepath.Separator) || len(name) > 255 {
		return ""
	}
	return name
}

func legacyVersionLabel(name string) string {
	if len(name) > 128 || strings.ContainsRune(name, 0) {
		return ""
	}
	return name
}

func legacyManifestDigest(stage string) (string, error) {
	data, err := os.ReadFile(filepath.Join(stage, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func legacyStageCounts(stage string) (functions int, keys bool, err error) {
	entries, err := os.ReadDir(filepath.Join(stage, "functions"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, false, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			functions++
		}
	}
	for _, name := range []string{"master.key", "admin.key"} {
		if _, err := os.Lstat(filepath.Join(stage, "keys", name)); err == nil {
			keys = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
	}
	return functions, keys, nil
}

func verifyLegacyCandidateFacts(dataDir string, facts legacyCandidateFacts) (*Manifest, error) {
	if err := validateLegacyRestoreID(facts.ID); err != nil {
		return nil, err
	}
	stage := filepath.Join(dataDir, instancefiles.LegacyRestoreStageName(facts.ID))
	if filepath.Clean(facts.StageDir) != stage {
		return nil, fmt.Errorf("restore: candidate stage is not a direct child")
	}
	stageStat, err := legacyLstat(stage)
	if err != nil {
		return nil, fmt.Errorf("restore: read stage: %w", err)
	}
	if !stageStat.Mode.IsDir() || stageStat.Mode.Perm() != 0o700 || stageStat.UID != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("restore: stage is not an owned 0700 directory")
	}
	if !facts.StageIdentity.valid() || !stageStat.Identity.equal(facts.StageIdentity) {
		return nil, fmt.Errorf("restore: stage identity changed")
	}
	stagedDB := filepath.Join(stage, "orva.db")
	dbStat, err := legacyLstat(stagedDB)
	if err != nil {
		return nil, fmt.Errorf("restore: read staged db: %w", err)
	}
	if !dbStat.Mode.IsRegular() || !dbStat.Identity.equal(facts.DB.Identity) || dbStat.Size != facts.DB.Size {
		return nil, fmt.Errorf("restore: staged db identity changed")
	}
	if !legacySHA256(facts.DB.SHA256) {
		return nil, fmt.Errorf("restore: staged db digest is missing")
	}
	dbHash, err := sha256File(stagedDB)
	if err != nil {
		return nil, err
	}
	if dbHash != facts.DB.SHA256 {
		return nil, fmt.Errorf("restore: staged db digest changed")
	}
	if err := validateStagedLegacyLayout(stage); err != nil {
		return nil, err
	}
	// A missing readiness marker is host-local metadata, not archive content;
	// repair it before the tree digest so a lost marker cannot make restored
	// versions report as garbage-collected.
	if err := healReadyMarkers(filepath.Join(stage, "functions")); err != nil {
		return nil, fmt.Errorf("restore: heal readiness markers: %w", err)
	}
	manifest, err := readAndVerifyManifest(stage, false)
	if err != nil {
		return nil, err
	}
	rows, err := loadLegacyFunctionRows(stagedDB)
	if err != nil {
		return nil, err
	}
	if err := validateStagedLegacyTree(stage, rows); err != nil {
		return nil, err
	}
	manifestHash, err := legacyManifestDigest(stage)
	if err != nil {
		return nil, err
	}
	if manifestHash != facts.ManifestSHA256 {
		return nil, fmt.Errorf("restore: staged manifest changed")
	}
	treeHash, err := legacyStagedTreeDigest(stage, manifest, manifestHash != "")
	if err != nil {
		return nil, err
	}
	if treeHash != facts.TreeSHA256 {
		return nil, fmt.Errorf("restore: staged tree changed")
	}
	return manifest, nil
}

func legacySHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func legacyStagedTreeDigest(stage string, manifest *Manifest, manifestPresent bool) (string, error) {
	h := sha256.New()
	if manifestPresent {
		paths := make([]string, 0, len(manifest.Files))
		for path := range manifest.Files {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			digest := manifest.Files[path]
			fmt.Fprintf(h, "file\x00%s\x00%d\x00%s\n", path, digest.Size, digest.SHA256)
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	type entry struct {
		path string
		size int64
		hash string
	}
	var entries []entry
	if err := filepath.WalkDir(stage, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == stage {
			return nil
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: staged tree contains an unsupported entry", ErrBadArchive)
		}
		digest, err := sha256File(path)
		if err != nil {
			return err
		}
		entries = append(entries, entry{path: rel, size: info.Size(), hash: digest})
		return nil
	}); err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	for _, item := range entries {
		fmt.Fprintf(h, "file\x00%s\x00%d\x00%s\n", item.path, item.size, item.hash)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validateLegacySameFilesystem(dataDir string) error {
	rootStat, err := legacyLstat(dataDir)
	if err != nil {
		return err
	}
	for _, name := range []string{"orva.db", "orva.db-wal", "orva.db-shm", "orva.db-journal", "functions", ".master.key", ".admin-key"} {
		st, err := legacyLstat(filepath.Join(dataDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if st.Identity.Dev != rootStat.Identity.Dev {
			return fmt.Errorf("restore: %s is on a different filesystem", name)
		}
	}
	return nil
}

func writeLegacyJSONNew(path string, value any, maxBytes int64) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrLegacyRestoreControlTooLarge, len(data), maxBytes)
	}
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, legacyRestoreTempPrefix+ids.New())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := legacyRenameNoReplace(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := legacyFault(legacyStepAfterNewControlRename); err != nil {
		return &legacyControlSyncError{cause: err}
	}
	if err := legacyFsyncDir(dir); err != nil {
		return &legacyControlSyncError{cause: err}
	}
	return nil
}

const legacyStepAfterNewControlRename = "after_new_control_rename"

func writeLegacyJSONReplace(path string, value any, maxBytes int64) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrLegacyRestoreControlTooLarge, len(data), maxBytes)
	}
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, legacyRestoreTempPrefix+ids.New())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return legacyFsyncDir(dir)
}

func readLegacyJSONControl(path string, maxSize int64, out any) ([]byte, LegacyFileIdentity, error) {
	st, err := legacyLstat(path)
	if err != nil {
		return nil, LegacyFileIdentity{}, err
	}
	if !st.Mode.IsRegular() || st.Mode.Perm() != 0o600 || st.UID != uint32(os.Geteuid()) || st.Nlink != 1 {
		return nil, LegacyFileIdentity{}, fmt.Errorf("restore: %s is not an owned 0600 regular file", filepath.Base(path))
	}
	if st.Size <= 0 || st.Size > maxSize {
		return nil, LegacyFileIdentity{}, fmt.Errorf("restore: %s has an invalid size", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, LegacyFileIdentity{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return nil, LegacyFileIdentity{}, fmt.Errorf("restore: parse %s: %w", filepath.Base(path), err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, LegacyFileIdentity{}, fmt.Errorf("restore: %s has trailing data", filepath.Base(path))
	}
	return data, st.Identity, nil
}
