//go:build !linux

package testmemory

import (
	"fmt"
	"runtime"
)

func removeAbandoned(func(string, ...any)) {}

func own() (*Directory, error) { return nil, unread(Root) }

// Filesystem answers why path is not on a memory filesystem, and nil where it is.
func Filesystem(path string) error { return unread(path) }

// Room answers what path has free where that is less than need bytes, and nil otherwise.
func Room(path string, _ uint64) error { return unread(path) }

func runsPrograms(path string) error { return unread(path) }

func unread(path string) error {
	return fmt.Errorf("%s cannot be shown to be in memory on %s, where this package reads no filesystem", path, runtime.GOOS)
}
