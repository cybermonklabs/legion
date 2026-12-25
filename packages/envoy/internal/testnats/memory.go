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
	cluster := noFileStoreLimit.startCluster(t, memoryRoot, n, "", nil)
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) StartClusterConfigOnMemoryFilesystem(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	l.require(t)
	requireMemoryFilesystem(t, memoryRoot)
	cluster := l.startCluster(t, memoryRoot, n, config, nil)
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	l.require(t)
	requireMemoryFilesystem(t, memoryRoot)
	cluster := l.startCluster(t, memoryRoot, n, "")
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
