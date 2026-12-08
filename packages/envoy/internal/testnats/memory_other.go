//go:build unix && !linux

package testnats

import (
	"fmt"
	"runtime"
)

// memoryFilesystem answers that path cannot be shown to be on a memory filesystem: this build
// reads no filesystem's type, and a store it cannot show to be in memory is never taken for one.
func memoryFilesystem(string) (uint32, error) {
	return 0, fmt.Errorf("cannot be shown to be on a memory filesystem on %s, where this package reads no filesystem's type", runtime.GOOS)
}
