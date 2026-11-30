//go:build !linux

package backup

import (
	"errors"
	"os"
)

var errLegacyRestoreUnsupported = errors.New("legacy restore promotion is supported on Linux only")

func legacyLstat(string) (legacyStat, error) { return legacyStat{}, errLegacyRestoreUnsupported }

func legacyRenameNoReplace(oldPath, newPath string) error {
	if _, err := os.Lstat(newPath); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func legacyFsyncDir(string) error { return nil }

func legacySyncFilesystem(string) error { return nil }
