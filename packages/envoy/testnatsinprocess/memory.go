//go:build unix

package testnatsinprocess

import (
	"testing"

	internal "github.com/sjawhar/envoy/internal/testnats"
)

// StartClusterOnMemoryFilesystem starts an n-member cluster whose members keep their stores under
// /dev/shm. It fails the test where /dev/shm is not tmpfs or ramfs, which is always the case off
// Linux, and where less than 16 MiB is free there. A Raft member writes its term and vote with
// O_SYNC before each vote it asks for or grants, so a store on disk makes every election wait on
// the disk.
func StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartClusterOnMemoryFilesystem(t, n)
}
