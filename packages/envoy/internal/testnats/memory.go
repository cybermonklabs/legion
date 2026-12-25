//go:build unix

package testnats

import (
	"os"
	"testing"
)

const memoryRoot = "/dev/shm"

// MemoryDir is a directory of t's own on a memory filesystem, for the stores of servers that t
// starts itself. nats-server syncs the Raft state of each replicated stream to its store, so on a
// slow disk a test that makes many of them waits for the disk.
func MemoryDir(t testing.TB) string {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	dir, err := os.MkdirTemp(memoryRoot, "testnats")
	if err != nil {
		t.Fatalf("testnats: make a directory on the memory filesystem: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("testnats: remove %s: %v", dir, err)
		}
	})
	return dir
}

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
