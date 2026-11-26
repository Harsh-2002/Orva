package database

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
)

// SQLite ignores mode on plain filenames; preserve local paths and never turn
// the first component of a relative path into a URI authority.
func sqliteFileDSN(path, query string) string {
	escaped := (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath()
	switch {
	case strings.HasPrefix(escaped, "/"):
		return "file://" + escaped + "?" + query
	case filepath.VolumeName(path) != "":
		return "file:///" + escaped + "?" + query
	default:
		return "file:" + escaped + "?" + query
	}
}

// OpenReadOnly is for inspection only. A missing source fails on first use;
// query_only also prevents a successful VACUUM INTO on this handle.
func OpenReadOnly(path string) (*sql.DB, error) {
	const pragmas = "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	return sql.Open("sqlite", sqliteFileDSN(path, pragmas))
}
