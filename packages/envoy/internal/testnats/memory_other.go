//go:build unix && !linux

package testnats

import (
	"fmt"
	"runtime"
)

// memoryFilesystem answers that path cannot be shown to be on a memory filesystem: this build
// reads no filesystem's type, and a store it cannot show to be in memory is never taken for one.
func memoryFilesystem(string) error {
	return fmt.Errorf("cannot be shown to be on a memory filesystem on %s, where this package reads no filesystem's type", runtime.GOOS)
}

// memoryRoom answers, as memoryFilesystem does, that this build reads no filesystem.
func memoryRoom(string, uint64) error {
	return fmt.Errorf("cannot be read on %s, where this package reads no filesystem", runtime.GOOS)
}
