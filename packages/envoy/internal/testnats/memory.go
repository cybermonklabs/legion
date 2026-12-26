//go:build unix

package testnats

import (
	"fmt"
	"path/filepath"
	"strings"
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

// StartClusterConfigOnMemoryFilesystem is StartClusterConfig with every member's directory, and
// with it its JetStream store, made under /dev/shm and removed when the test ends, as
// StartClusterOnMemoryFilesystem makes them. A row that bounds its wall-clock time on these servers'
// answers must not also time a disk that other pods share: a write-back or a sync there can hold a
// store write, and every answer that waits on it, for most of a second. Before it starts a member it
// fails the test unless /dev/shm is a memory filesystem with room bytes free (requireMemoryRoom).
func StartClusterConfigOnMemoryFilesystem(t testing.TB, n int, config string, room uint64) *Cluster {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	requireMemoryRoom(t, memoryRoot, room)
	cluster := noFileStoreLimit.startCluster(t, memoryRoot, n, config)
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) StartClusterWithCalloutOnMemoryFilesystem(t testing.TB, n int, keys CalloutKeys, static ...StaticUser) *Cluster {
	t.Helper()
	l.require(t)
	requireMemoryFilesystem(t, memoryRoot)
	return l.startClusterWithCallout(t, memoryRoot, n, keys, static...)
}

// StoreInMemory answers nil when dir, a member's store directory (Server.StoreDir), is under
// /dev/shm on a memory filesystem, tmpfs or ramfs (memoryFilesystem), as each store of a
// cluster StartClusterConfigOnMemoryFilesystem started is, and otherwise where dir is.
func StoreInMemory(dir string) error {
	rel, err := filepath.Rel(memoryRoot, filepath.Clean(dir))
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s is not under %s", dir, memoryRoot)
	}
	if err := memoryFilesystem(dir); err != nil {
		return fmt.Errorf("%s %v", dir, err)
	}
	return nil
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
