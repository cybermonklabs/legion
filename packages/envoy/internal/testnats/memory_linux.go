//go:build linux

package testnats

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// memoryFilesystem returns the filesystem type statfs reads at path, with nil when it is tmpfs
// or ramfs, and otherwise why the check failed: statfs could not read path, or the type it read.
func memoryFilesystem(path string) (uint32, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("cannot be read (statfs): %w", err)
	}
	// A filesystem's magic number is 32 bits, in a field whose width and sign differ by
	// architecture.
	switch magic := uint32(stat.Type); magic {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return magic, nil
	default:
		return magic, fmt.Errorf("is on a filesystem of type %#x, not tmpfs (%#x) or ramfs (%#x)", magic, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC)
	}
}
