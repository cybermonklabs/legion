//go:build unix && !linux

package testnats

import (
	"fmt"
	"runtime"
)

func memoryFilesystem(string) error {
	return fmt.Errorf("cannot be shown to be on a memory filesystem on %s, where this package reads no filesystem's type", runtime.GOOS)
}
