package backup

import (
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

func validateLegacyLayout(stage, dataDir string) error {
	for _, root := range []string{"orva.db", "functions", "keys", "keys/master.key", "keys/admin.key"} {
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

func validateLegacySnapshot(stagedDB, stagedFns, dataDir string) error {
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
		if hash != "" {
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
	}
	return rows.Err()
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
