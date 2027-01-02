//go:build unix && !linux

package testnats

import (
	"fmt"
	"runtime"
	"testing"
)

func removeAbandonedOnce(testing.TB) {}

func removeAbandoned(string, func(string, ...any)) {}

func ownMemoryDirectory(testing.TB) (string, error) {
	return "", fmt.Errorf("cannot be shown to be on a memory filesystem on %s", runtime.GOOS)
}
