//go:build unix

package testnatsinprocess

import (
	"testing"

	internal "github.com/sjawhar/envoy/internal/testnats"
)

func StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartClusterOnMemoryFilesystem(t, n)
}
