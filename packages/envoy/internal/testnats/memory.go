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

// memoryStoreRoom is the room a start on a memory filesystem requires free there. The rows of
// internal/bus, consumernames and cmd/listener held at most 1.44 MB in /dev/shm at once, read
// every 200 ms with du over a whole run of the three, and a build Job's container gets 64 MiB there
// with no size of its own: 16 MiB is over eleven times that peak and a quarter of the Job's. A full
// /dev/shm fails JetStream's store writes, and a start would then wait for a JetStream that never
// answers until the test's give-up.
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
