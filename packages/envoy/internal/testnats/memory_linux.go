//go:build linux

package testnats

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// memoryFilesystem answers nil when path is on tmpfs or ramfs, by the filesystem type statfs reads
// there, and otherwise what it found: that statfs could not read path, or the type it read.
func memoryFilesystem(path string) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return fmt.Errorf("cannot be read (statfs): %w", err)
	}
	// A filesystem's magic number is 32 bits, in a field whose width and sign differ by
	// architecture.
	switch magic := uint32(stat.Type); magic {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return nil
	default:
		return fmt.Errorf("is on a filesystem of type %#x, not tmpfs (%#x) or ramfs (%#x)", magic, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC)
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
