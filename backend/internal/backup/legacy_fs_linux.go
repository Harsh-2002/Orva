//go:build linux

package backup

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func legacyLstat(path string) (legacyStat, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return legacyStat{}, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return legacyStat{}, fmt.Errorf("legacy restore: unsupported stat for %s", path)
	}
	return legacyStat{
		Identity: LegacyFileIdentity{Dev: uint64(sys.Dev), Ino: sys.Ino},
		Mode:     st.Mode(),
		UID:      sys.Uid,
		Nlink:    uint64(sys.Nlink),
		Size:     st.Size(),
	}, nil
}

func legacyRenameNoReplace(oldPath, newPath string) error {
	err := unix.Renameat2(unix.AT_FDCWD, oldPath, unix.AT_FDCWD, newPath, unix.RENAME_NOREPLACE)
	if err == nil {
		return nil
	}
	// Some filesystems do not implement RENAME_NOREPLACE. The caller holds
	// the data-directory lock, so a checked rename is the best available
	// fallback rather than silently overwriting.
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
		if _, statErr := os.Lstat(newPath); statErr == nil {
			return os.ErrExist
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		return os.Rename(oldPath, newPath)
	}
	return err
}

func legacyFsyncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func legacySyncFilesystem(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}
