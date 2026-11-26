package backup

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/safepath"
)

// legacyFunctionRow is the part of a restored function row that names code on
// disk. run_entrypoint is empty for rows written before that column existed.
type legacyFunctionRow struct {
	ID            string
	CodeHash      string
	Entrypoint    string
	RunEntrypoint string
}

func loadLegacyFunctionRows(stagedDB string) ([]legacyFunctionRow, error) {
	return loadLegacyFunctionRowsAt(stagedDB, true)
}

// loadLiveLegacyFunctionRows reads the post-migration live database. It does
// not require a standalone snapshot: the live database is WAL by design.
func loadLiveLegacyFunctionRows(liveDB string) ([]legacyFunctionRow, error) {
	return loadLegacyFunctionRowsAt(liveDB, false)
}

func loadLegacyFunctionRowsAt(dbPath string, requireStandalone bool) ([]legacyFunctionRow, error) {
	db, err := database.OpenReadOnly(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if requireStandalone {
		var journal string
		if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
			return nil, fmt.Errorf("%w: read snapshot journal mode: %v", ErrBadArchive, err)
		}
		if journal == "wal" {
			return nil, fmt.Errorf("%w: restore requires a self-contained snapshot, not a WAL database", ErrBadArchive)
		}
	}
	hasCodeHash, hasEntrypoint, hasRunEntrypoint, err := legacyFunctionColumns(db)
	if err != nil {
		return nil, fmt.Errorf("%w: inspect function schema: %v", ErrBadArchive, err)
	}
	if !hasCodeHash {
		return nil, fmt.Errorf("%w: database predates the functions.code_hash column", ErrBadArchive)
	}
	entryExpr := "COALESCE(entrypoint,'')"
	if !hasEntrypoint {
		entryExpr = "'handler.js'"
	}
	runExpr := "COALESCE(run_entrypoint,'')"
	if !hasRunEntrypoint {
		runExpr = "''"
	}
	rows, err := db.Query(`SELECT id, COALESCE(code_hash,''), ` + entryExpr + `, ` + runExpr + ` FROM functions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("%w: read function rows: %v", ErrBadArchive, err)
	}
	defer rows.Close()
	var out []legacyFunctionRow
	for rows.Next() {
		var row legacyFunctionRow
		if err := rows.Scan(&row.ID, &row.CodeHash, &row.Entrypoint, &row.RunEntrypoint); err != nil {
			return nil, fmt.Errorf("%w: read function row: %v", ErrBadArchive, err)
		}
		if !legacyRestoreComponent(row.ID) || (row.CodeHash != "" && !legacyRestoreComponent(row.CodeHash)) {
			return nil, fmt.Errorf("%w: unsafe restored function identity", ErrBadArchive)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func legacyFunctionColumns(db *sql.DB) (hasCodeHash, hasEntrypoint, hasRunEntrypoint bool, err error) {
	rows, err := db.Query(`PRAGMA table_info(functions)`)
	if err != nil {
		return false, false, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, false, false, err
		}
		switch name {
		case "code_hash":
			hasCodeHash = true
		case "entrypoint":
			hasEntrypoint = true
		case "run_entrypoint":
			hasRunEntrypoint = true
		}
	}
	return hasCodeHash, hasEntrypoint, hasRunEntrypoint, rows.Err()
}

// normalizeLegacyStagedTree moves a pre-Round-G flat code/ directory into
// versions/<hash>/ before any digest or promotion. The archive copy survives;
// the destructive, capped boot migration is never the only path.
func normalizeLegacyStagedTree(stage string, rows []legacyFunctionRow, manifest *Manifest) (*Manifest, error) {
	rowByID := make(map[string]legacyFunctionRow, len(rows))
	for _, row := range rows {
		rowByID[row.ID] = row
	}
	stagedFns := filepath.Join(stage, "functions")
	entries, err := os.ReadDir(stagedFns)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	type rewrite struct {
		from string
		to   string
	}
	var rewrites []rewrite
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		row, ok := rowByID[entry.Name()]
		if !ok {
			return nil, fmt.Errorf("%w: staged function has no database row", ErrBadArchive)
		}
		functionDir := filepath.Join(stagedFns, entry.Name())
		codeDir := filepath.Join(functionDir, "code")
		versionDir := filepath.Join(functionDir, "versions", row.CodeHash)
		codeExists, err := legacyDirExists(codeDir)
		if err != nil {
			return nil, fmt.Errorf("%w: staged code layout: %v", ErrBadArchive, err)
		}
		versionExists, err := legacyDirExists(versionDir)
		if err != nil {
			return nil, fmt.Errorf("%w: staged version layout: %v", ErrBadArchive, err)
		}
		if !codeExists {
			continue
		}
		if row.CodeHash == "" {
			return nil, fmt.Errorf("%w: staged flat code for a function without code_hash", ErrBadArchive)
		}
		if versionExists {
			return nil, fmt.Errorf("%w: staged function has both code/ and versions/%s", ErrBadArchive, row.CodeHash)
		}
		versionsDir := filepath.Join(functionDir, "versions")
		if st, err := legacyLstat(versionsDir); err == nil {
			if !st.Mode.IsDir() {
				return nil, fmt.Errorf("%w: versions path is not a directory", ErrBadArchive)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(versionsDir, 0o755); err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
		if err := legacyRenameNoReplace(codeDir, versionDir); err != nil {
			return nil, fmt.Errorf("%w: normalize flat code: %v", ErrBadArchive, err)
		}
		rewrites = append(rewrites, rewrite{
			from: filepath.ToSlash(filepath.Join("functions", entry.Name(), "code")),
			to:   filepath.ToSlash(filepath.Join("functions", entry.Name(), "versions", row.CodeHash)),
		})
	}
	manifestPath := filepath.Join(stage, "manifest.json")
	manifestExists, err := legacyPathExists(manifestPath)
	if err != nil {
		return nil, err
	}
	if !manifestExists || len(rewrites) == 0 {
		return manifest, nil
	}
	if manifest == nil {
		manifest = &Manifest{Files: map[string]FileDigest{}}
	}
	newFiles := make(map[string]FileDigest, len(manifest.Files))
	for path, digest := range manifest.Files {
		newPath := path
		for _, rw := range rewrites {
			if newPath == rw.from {
				newPath = rw.to
				break
			}
			if strings.HasPrefix(newPath, rw.from+"/") {
				newPath = rw.to + strings.TrimPrefix(newPath, rw.from)
				break
			}
		}
		if _, exists := newFiles[newPath]; exists {
			return nil, fmt.Errorf("%w: normalized manifest path collision", ErrBadArchive)
		}
		newFiles[newPath] = digest
	}
	rewritten := *manifest
	rewritten.Files = newFiles
	if err := writeLegacyJSONReplace(manifestPath, &rewritten, maxLegacyRestorePlan); err != nil {
		return nil, err
	}
	verified, err := readAndVerifyManifest(stage, false)
	if err != nil {
		return nil, err
	}
	return verified, nil
}

// verifyLiveLegacyCode checks the post-migration live database against the
// live function tree. It uses row ids from the database, so UUIDv7 directory
// renames are handled naturally.
func verifyLiveLegacyCode(root string) error {
	rows, err := loadLiveLegacyFunctionRows(filepath.Join(root, "orva.db"))
	if err != nil {
		return err
	}
	return verifyLiveLegacyTree(root, rows)
}

func verifyLiveLegacyTree(root string, rows []legacyFunctionRow) error {
	rowByID := make(map[string]legacyFunctionRow, len(rows))
	for _, row := range rows {
		rowByID[row.ID] = row
	}
	functionsDir := filepath.Join(root, "functions")
	entries, err := os.ReadDir(functionsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	liveIDs := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			if _, ok := rowByID[name]; ok {
				return fmt.Errorf("live function %s is not a directory", name)
			}
			if legacyRestoreComponent(name) {
				return fmt.Errorf("unsupported live functions entry %s", name)
			}
			continue
		}
		row, ok := rowByID[name]
		if !ok {
			return fmt.Errorf("live function directory %s has no database row", name)
		}
		liveIDs[name] = true
		if row.CodeHash == "" {
			inner, err := os.ReadDir(filepath.Join(functionsDir, name))
			if err != nil {
				return err
			}
			if len(inner) != 0 {
				return fmt.Errorf("live code exists for function %s without code_hash", name)
			}
			continue
		}
		if err := validateStagedFunctionTree(filepath.Join(functionsDir, name), row); err != nil {
			return fmt.Errorf("live function %s: %w", name, err)
		}
	}
	for _, row := range rows {
		if row.CodeHash != "" && !liveIDs[row.ID] {
			return fmt.Errorf("deployed function %s has no live directory", row.ID)
		}
	}
	return nil
}

func validateStagedLegacyTree(stage string, rows []legacyFunctionRow) error {
	stagedFns := filepath.Join(stage, "functions")
	rowByID := make(map[string]legacyFunctionRow, len(rows))
	for _, row := range rows {
		rowByID[row.ID] = row
	}
	entries, err := os.ReadDir(stagedFns)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stagedIDs := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !legacyRestoreComponent(entry.Name()) {
			return fmt.Errorf("%w: invalid staged function directory", ErrBadArchive)
		}
		row, ok := rowByID[entry.Name()]
		if !ok {
			return fmt.Errorf("%w: staged function has no database row", ErrBadArchive)
		}
		stagedIDs[entry.Name()] = true
		if err := validateStagedFunctionTree(filepath.Join(stagedFns, entry.Name()), row); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if row.CodeHash != "" && !stagedIDs[row.ID] {
			return fmt.Errorf("%w: deployed function %s has no staged tree", ErrBadArchive, row.ID)
		}
	}
	return nil
}

func validateStagedFunctionTree(functionDir string, row legacyFunctionRow) error {
	sub, err := os.ReadDir(functionDir)
	if err != nil {
		return fmt.Errorf("%w: read staged function: %v", ErrBadArchive, err)
	}
	if row.CodeHash == "" {
		if len(sub) != 0 {
			return fmt.Errorf("%w: staged code for a function without code_hash", ErrBadArchive)
		}
		return nil
	}
	for _, entry := range sub {
		switch entry.Name() {
		case "versions":
			if !entry.IsDir() {
				return fmt.Errorf("%w: staged versions path is not a directory", ErrBadArchive)
			}
		case "current":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				return fmt.Errorf("%w: staged current has an unexpected type", ErrBadArchive)
			}
		case "code":
			return fmt.Errorf("%w: unnormalized flat code remains in the stage", ErrBadArchive)
		default:
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: unexpected entry %s in staged function", ErrBadArchive, entry.Name())
			}
			if legacyFlatEntrypointName(entry.Name(), row) {
				return fmt.Errorf("%w: staged flat entrypoint %s in function root", ErrBadArchive, entry.Name())
			}
		}
	}
	versionDir := filepath.Join(functionDir, "versions", row.CodeHash)
	exists, err := legacyDirExists(versionDir)
	if err != nil {
		return fmt.Errorf("%w: staged version layout: %v", ErrBadArchive, err)
	}
	if !exists {
		return fmt.Errorf("%w: deployed function %s is missing versions/%s", ErrBadArchive, row.ID, row.CodeHash)
	}
	return validateStagedEntrypoints(versionDir, row)
}

func validateStagedEntrypoints(versionDir string, row legacyFunctionRow) error {
	if row.Entrypoint == "" {
		return fmt.Errorf("%w: function %s has no entrypoint", ErrBadArchive, row.ID)
	}
	if err := safepath.Validate(row.Entrypoint); err != nil {
		return fmt.Errorf("%w: unsafe authored entrypoint: %v", ErrBadArchive, err)
	}
	if err := verifyLegacyRegularFile(versionDir, row.Entrypoint); err != nil {
		return fmt.Errorf("%w: authored entrypoint for %s: %v", ErrBadArchive, row.ID, err)
	}
	if row.RunEntrypoint != "" {
		if err := safepath.Validate(row.RunEntrypoint); err != nil {
			return fmt.Errorf("%w: unsafe runtime entrypoint: %v", ErrBadArchive, err)
		}
		if err := verifyLegacyRegularFile(versionDir, row.RunEntrypoint); err != nil {
			return fmt.Errorf("%w: runtime entrypoint for %s: %v", ErrBadArchive, row.ID, err)
		}
		return nil
	}
	if !legacyTypeScriptEntrypoint(row.Entrypoint) {
		return nil
	}
	resolved, err := legacyCompiledTypeScriptEntrypoint(versionDir, row.Entrypoint)
	if err != nil {
		return fmt.Errorf("%w: legacy TypeScript entrypoint for %s: %v", ErrBadArchive, row.ID, err)
	}
	if err := verifyLegacyRegularFile(versionDir, resolved); err != nil {
		return fmt.Errorf("%w: compiled entrypoint for %s: %v", ErrBadArchive, row.ID, err)
	}
	return nil
}

func legacyTypeScriptEntrypoint(entrypoint string) bool {
	ext := strings.ToLower(filepath.Ext(entrypoint))
	return ext == ".ts" || ext == ".tsx"
}

// legacyFlatEntrypointName reports a regular file at the function root that
// would be an entrypoint outside versions/<hash>/. Other regular files (for
// example notes.txt) are ordinary archive content and must survive promotion.
func legacyFlatEntrypointName(name string, row legacyFunctionRow) bool {
	if filepath.Dir(row.Entrypoint) == "." && filepath.Base(row.Entrypoint) == name {
		return true
	}
	return row.RunEntrypoint != "" && filepath.Dir(row.RunEntrypoint) == "." &&
		filepath.Base(row.RunEntrypoint) == name
}

func verifyLegacyRegularFile(versionDir, rel string) error {
	full, err := safepath.Join(versionDir, rel)
	if err != nil {
		return err
	}
	st, err := legacyLstat(full)
	if err != nil {
		return err
	}
	if !st.Mode.IsRegular() {
		return fmt.Errorf("not a regular file: %s", rel)
	}
	return nil
}

// legacyCompiledTypeScriptEntrypoint mirrors the builder's legacy resolution:
// tsconfig.json outDir (falling back to dist), source stem, then .js.
func legacyCompiledTypeScriptEntrypoint(versionDir, authored string) (string, error) {
	tsconfig := filepath.Join(versionDir, "tsconfig.json")
	st, err := legacyLstat(tsconfig)
	if err != nil {
		return "", fmt.Errorf("TypeScript version has no tsconfig.json")
	}
	if !st.Mode.IsRegular() {
		return "", fmt.Errorf("tsconfig.json is not a regular file")
	}
	raw, err := os.ReadFile(tsconfig)
	if err != nil {
		return "", err
	}
	outDir := "dist"
	var cfg struct {
		CompilerOptions struct {
			OutDir string `json:"outDir"`
		} `json:"compilerOptions"`
	}
	if err := json.Unmarshal(raw, &cfg); err == nil {
		if candidate := strings.TrimSpace(cfg.CompilerOptions.OutDir); candidate != "" {
			clean := filepath.Clean(filepath.FromSlash(candidate))
			escapes := clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator))
			if !filepath.IsAbs(clean) && !escapes && !(len(candidate) >= 2 && candidate[1] == ':') {
				outDir = clean
			}
		}
	}
	stem := strings.TrimSuffix(authored, filepath.Ext(authored))
	if outDir != "." {
		stem = strings.TrimPrefix(stem, outDir+string(filepath.Separator))
	}
	candidate := filepath.Join(outDir, stem+".js")
	if err := safepath.Validate(candidate); err != nil {
		return "", err
	}
	return candidate, nil
}
