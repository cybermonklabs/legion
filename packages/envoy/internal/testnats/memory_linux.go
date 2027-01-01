//go:build linux

package testnats

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func memoryFilesystem(path string) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return fmt.Errorf("cannot be read (statfs): %w", err)
	}
	switch magic := uint32(stat.Type); magic {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return nil
	default:
		return fmt.Errorf("is on a filesystem of type %#x, not tmpfs (%#x) or ramfs (%#x)", magic, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC)
	}
}

func memoryRoom(path string, need uint64) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return fmt.Errorf("cannot be read (statfs): %w", err)
	}
	if uint32(stat.Type) == unix.RAMFS_MAGIC {
		return nil
	}
	if free := stat.Bavail * uint64(stat.Bsize); free < need {
		return fmt.Errorf("has %d bytes free", free)
	}
	return nil
}
