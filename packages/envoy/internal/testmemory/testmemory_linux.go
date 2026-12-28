package testmemory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	unlockedDirectory = "testmemory-unlocked-"
	ownedDirectory    = "testmemory-owned-"
)

func removeAbandoned(logf func(string, ...any)) {
	directories, _ := filepath.Glob(filepath.Join(Root, ownedDirectory+"*"))
	for _, dir := range directories {
		lock, err := lockDirectory(dir)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			logf("testmemory: %s, which a killed test left, stays: %v", dir, err)
		} else {
			logf("testmemory: removed %s, which a killed test left", dir)
		}
		_ = lock.Close()
	}
}

func own() (*Directory, error) {
	unlocked, err := os.MkdirTemp(Root, unlockedDirectory)
	if err != nil {
		return nil, fmt.Errorf("%s gives no directory: %w", Root, err)
	}
	lock, err := lockDirectory(unlocked)
	if err != nil {
		_ = os.Remove(unlocked)
		return nil, fmt.Errorf("%s gives no locked directory: %w", Root, err)
	}
	owned := filepath.Join(Root, ownedDirectory+strings.TrimPrefix(filepath.Base(unlocked), unlockedDirectory))
	if err := os.Rename(unlocked, owned); err != nil {
		_ = os.Remove(unlocked)
		_ = lock.Close()
		return nil, fmt.Errorf("%s gives no locked directory: %w", Root, err)
	}
	return &Directory{Path: owned, lock: lock}, nil
}

func lockDirectory(dir string) (*os.File, error) {
	directory, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(directory.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = directory.Close()
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return directory, nil
}

func statfs(path string) (unix.Statfs_t, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return stat, fmt.Errorf("%s cannot be read (statfs): %w", path, err)
	}
	return stat, nil
}

// Filesystem answers why path is not on a memory filesystem, and nil where it is.
func Filesystem(path string) error {
	stat, err := statfs(path)
	if err != nil {
		return err
	}
	switch magic := uint32(stat.Type); magic {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return nil
	default:
		return fmt.Errorf("%s is on a filesystem of type %#x, not tmpfs (%#x) or ramfs (%#x)", path, magic, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC)
	}
}

// Room answers what path has free where that is less than need bytes, and nil otherwise.
func Room(path string, need uint64) error {
	stat, err := statfs(path)
	if err != nil {
		return err
	}
	if uint32(stat.Type) == unix.RAMFS_MAGIC {
		return nil
	}
	if free := stat.Bavail * uint64(stat.Bsize); free < need {
		return fmt.Errorf("%s has %d bytes free", path, free)
	}
	return nil
}

func runsPrograms(path string) error {
	stat, err := statfs(path)
	if err != nil {
		return err
	}
	if stat.Flags&unix.MS_NOEXEC != 0 {
		return fmt.Errorf("%s is mounted noexec", path)
	}
	return nil
}
