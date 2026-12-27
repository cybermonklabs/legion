//go:build unix

package testnats

import (
	"fmt"
	"testing"
)

const memoryRoot = "/dev/shm"

func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	server := startIn(t, memoryRoot, "", []string{"-js"}, nil)
	return server, server.URL()
}

func StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	cluster := noFileStoreLimit.startCluster(t, memoryRoot, n, "")
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) StartClusterWithCalloutOnMemoryFilesystem(t testing.TB, n int, keys CalloutKeys, static ...StaticUser) *Cluster {
	t.Helper()
	l.require(t)
	requireMemoryFilesystem(t, memoryRoot)
	return l.startClusterWithCallout(t, memoryRoot, n, keys, static...)
}

func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
}

// memoryRoom answers the bytes free to this process at path (memoryFree), with an error when they
// are fewer than need or cannot be read.
func memoryRoom(path string, need uint64) (uint64, error) {
	free, err := memoryFree(path)
	if err != nil {
		return 0, fmt.Errorf("%s %v", path, err)
	}
	if free < need {
		return free, fmt.Errorf("%s has %d bytes free, less than the %d the stores need", path, free, need)
	}
	return free, nil
}

// requireMemoryRoom fails t unless path has need bytes free (memoryRoom), and logs the bytes free
// beside need, so a run's log shows the room each test had. A store that fills its memory
// filesystem has its writes refused, so a test that runs out of room would fail at whichever wait
// meets the refusal first, long after the cause: this check fails it before any member starts.
func requireMemoryRoom(t testing.TB, path string, need uint64) {
	t.Helper()
	free, err := memoryRoom(path, need)
	if err != nil {
		t.Fatalf("testnats: a cluster whose stores are in memory needs room at %s: %v", path, err)
	}
	t.Logf("testnats: %s has %d bytes free; the stores need %d", path, free, need)
}
