package backup

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Harsh-2002/Orva/backend/internal/database"
)

func sqliteSidecar(name string) bool {
	return name == "orva.db-wal" || name == "orva.db-shm" || name == "orva.db-journal"
}

func legacyManifestPath(name string) bool {
	return fs.ValidPath(name) && name != "." && filepath.IsLocal(filepath.FromSlash(name)) &&
		!strings.ContainsRune(name, 0) &&
		(filepath.Separator != '\\' || !strings.ContainsRune(name, '\\'))
}

func legacyRestoreComponent(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func restorePathType(name string, wantDir bool) error {
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if wantDir && info.IsDir() || !wantDir && info.Mode().IsRegular() {
		return nil
	}
	return fmt.Errorf("unexpected file type for %s", filepath.Base(name))
}

func legacyDirExists(name string) (bool, error) {
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("unexpected file type for %s", filepath.Base(name))
	}
	return true, nil
}

func validateStagedLegacyLayout(stage string) error {
	for _, root := range []string{"manifest.json", "orva.db", "functions", "keys", "keys/master.key", "keys/admin.key"} {
		if err := restorePathType(filepath.Join(stage, root), root == "functions" || root == "keys"); err != nil {
			return fmt.Errorf("%w: staged layout: %v", ErrBadArchive, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(stage, "functions"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !legacyRestoreComponent(entry.Name()) {
			return fmt.Errorf("%w: invalid staged function directory", ErrBadArchive)
		}
	}
	return nil
}

// validateLegacyLiveAcceptance is the request-time check. It records nothing:
// live identities are captured later by the boot-time promotion plan.
func validateLegacyLiveAcceptance(dataDir string) error {
	for _, root := range []string{"orva.db", "functions", ".master.key", ".admin-key", "orva.db-wal", "orva.db-shm"} {
		if err := restorePathType(filepath.Join(dataDir, root), root == "functions"); err != nil {
			return fmt.Errorf("restore: live layout: %w", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "orva.db-journal")); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("restore: live rollback journal must be recovered before restoring")
	}
	return nil
}

// validateLegacyPromotionLive permits a pre-commit rollback journal: it is part
// of the old database set and is preserved in the rollback bundle.
func validateLegacyPromotionLive(dataDir string) error {
	for _, root := range []string{"orva.db", "functions", ".master.key", ".admin-key", "orva.db-wal", "orva.db-shm", "orva.db-journal"} {
		if err := restorePathType(filepath.Join(dataDir, root), root == "functions"); err != nil {
			return fmt.Errorf("restore: live layout: %w", err)
		}
	}
	dbExists, err := legacyPathExists(filepath.Join(dataDir, "orva.db"))
	if err != nil {
		return err
	}
	if dbExists {
		return nil
	}
	for _, name := range []string{"orva.db-wal", "orva.db-shm", "orva.db-journal"} {
		exists, err := legacyPathExists(filepath.Join(dataDir, name))
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("restore: %s exists without orva.db", name)
		}
	}
	return nil
}

func legacyPathExists(name string) (bool, error) {
	_, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func validateLegacyAcceptanceDatabaseSet(dataDir string) error {
	dbExists, err := legacyPathExists(filepath.Join(dataDir, "orva.db"))
	if err != nil {
		return err
	}
	if dbExists {
		return nil
	}
	for _, name := range []string{"orva.db-wal", "orva.db-shm", "orva.db-journal"} {
		exists, err := legacyPathExists(filepath.Join(dataDir, name))
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("restore: %s exists without orva.db", name)
		}
	}
	return nil
}

func validateLegacyLayout(stage, dataDir string) error {
	if err := validateStagedLegacyLayout(stage); err != nil {
		return err
	}
	return validateLegacyLiveAcceptance(dataDir)
}

func validateLegacySnapshot(stagedDB, stagedFns, dataDir string) error {
	return validateLegacySnapshotAt(stagedDB, stagedFns, dataDir)
}

func validateLegacySnapshotAt(stagedDB, stagedFns, dataDir string) error {
	db, err := database.OpenReadOnly(stagedDB)
	if err != nil {
		return err
	}
	defer db.Close()
	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		return fmt.Errorf("%w: read snapshot journal mode: %v", ErrBadArchive, err)
	}
	if journal == "wal" {
		return fmt.Errorf("%w: restore requires a self-contained snapshot, not a WAL database", ErrBadArchive)
	}
	hasCodeHash, err := legacyFunctionsHaveCodeHash(db)
	if err != nil {
		return fmt.Errorf("%w: inspect snapshot schema: %v", ErrBadArchive, err)
	}
	if !hasCodeHash {
		return fmt.Errorf("%w: archive database predates the functions.code_hash column; a legacy code/ layout must be rebuilt by a current release before it can be restored", ErrBadArchive)
	}
	rows, err := db.Query(`SELECT id, COALESCE(code_hash,'') FROM functions`)
	if err != nil {
		return fmt.Errorf("%w: read function identities: %v", ErrBadArchive, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return fmt.Errorf("%w: read function identity: %v", ErrBadArchive, err)
		}
		if !legacyRestoreComponent(id) || (hash != "" && !legacyRestoreComponent(hash)) {
			return fmt.Errorf("%w: unsafe restored function identity", ErrBadArchive)
		}
		live := filepath.Join(dataDir, "functions", id)
		if err := restorePathType(live, true); err != nil {
			return fmt.Errorf("restore: live function layout: %w", err)
		}
		root := filepath.Join(stagedFns, id)
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			root = live
		} else if err != nil {
			return err
		}
		if err := validateLegacyVersionPath(root, hash); err != nil {
			if root != live {
				return fmt.Errorf("%w: staged function layout: %v", ErrBadArchive, err)
			}
			return fmt.Errorf("restore: live function layout: %w", err)
		}
	}
	return rows.Err()
}

func legacyFunctionsHaveCodeHash(db *sql.DB) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(functions)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, err
		}
		if name == "code_hash" {
			found = true
		}
	}
	return found, rows.Err()
}

func validateLegacyVersionPath(root, hash string) error {
	for _, dir := range []string{"versions", filepath.Join("versions", hash)} {
		if err := restorePathType(filepath.Join(root, dir), true); err != nil {
			return err
		}
	}
	current, err := os.Lstat(filepath.Join(root, "current"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() && current.Mode()&os.ModeSymlink == 0 {
		return errors.New("unexpected file type for current")
	}
	return nil
}
