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
		return fmt.Errorf("is on a filesystem of type %#x, not tmpfs (%#x) or ramfs (%#x)", magic, uint32(unix.TMPFS_MAGIC), uint32(unix.RAMFS_MAGIC))
	}
}

// memoryFree answers the bytes statfs reads as free to this process at path (Bavail blocks of
// Bsize), or that statfs could not read path.
func memoryFree(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("cannot be read (statfs): %w", err)
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}
