//go:build unix

package testnatsinprocess

import (
	"testing"

	internal "github.com/sjawhar/envoy/internal/testnats"
)

// A Raft member writes its term and vote with O_SYNC before each vote it asks for or grants, so a
// cluster whose stores lie on disk makes every election wait on the disk.
func StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartClusterOnMemoryFilesystem(t, n)
}
