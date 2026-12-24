//go:build unix

package testnats

import "testing"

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

// memoryStoreRoom is the room a start on a memory filesystem requires free there: several times
// what a three-member cluster's stores hold at once (.github/ci-notes/forced-order.md, "The
// clusters' stores, and the room they need"). A full /dev/shm fails JetStream's store writes, and a
// start would then wait for a JetStream that never answers until the test's give-up.
const memoryStoreRoom = 16 << 20

func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
	if err := memoryRoom(path, memoryStoreRoom); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs %d bytes free at %s (memoryStoreRoom), and %s %v", memoryStoreRoom, path, path, err)
	}
}
