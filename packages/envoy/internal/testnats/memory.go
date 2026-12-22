//go:build unix

package testnats

import "testing"

// memoryRoot is the directory StartOnMemoryFilesystem makes its server's directory in: a tmpfs on
// CI's Linux runners, and a memory emptyDir in the build cluster's Jobs.
const memoryRoot = "/dev/shm"

// StartOnMemoryFilesystem runs a NATS server with JetStream, as Start does, whose directory, and
// with it the server's JetStream store, is made under /dev/shm and removed when the test ends. A
// row that bounds a client's wait on the wall clock must not also measure the node's disk under the
// server's store writes: nats-server writes a consumer's files to its store as it creates the
// consumer, and a write-back on a loaded node can hold that create for hundreds of milliseconds,
// which the row would then charge to the client. With the store in memory the bound holds the
// client's wait and the row's own calls. Before it starts the server it fails the test, naming
// /dev/shm and what it found there, when that is no memory filesystem (requireMemoryFilesystem):
// it never falls back to a store on disk.
func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	server := startIn(t, memoryRoot, "", []string{"-js"}, nil)
	return server, server.URL()
}

// StartClusterOnMemoryFilesystem is StartCluster with every member's directory, and with it its
// JetStream store, made under /dev/shm and removed when the test ends. A Raft member syncs each
// term and vote to its store before it sends a vote request or grants a vote (nats-server's
// writeTermVote), so every election waits on the store's disk. nats-server v2.15.4 starts a new
// cluster's meta group as a recovering one, so no member's empty log counts toward a quorum and the
// first leader needs every member's vote in one term (raft.go runAsCandidate, processVoteRequest):
// a disk whose sync takes seconds can split that vote term after term. On a memory filesystem the
// sync waits on no disk. Before it starts a member it fails the test when /dev/shm is no memory
// filesystem, or has too little room free (requireMemoryFilesystem): it never falls back to a
// store on disk.
func StartClusterOnMemoryFilesystem(t testing.TB, n int) *Cluster {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	cluster := noFileStoreLimit.startCluster(t, memoryRoot, n, "")
	cluster.awaitInitial(t)
	return cluster
}

// StartClusterWithCalloutOnMemoryFilesystem is StartClusterWithCallout with its file stores under
// /dev/shm, subject to the same filesystem check as StartClusterOnMemoryFilesystem.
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

// requireMemoryFilesystem fails t, naming path and what it found there, unless path is on a
// memory filesystem, tmpfs or ramfs (memoryFilesystem), with at least memoryStoreRoom bytes free
// (memoryRoom).
func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
	if err := memoryRoom(path, memoryStoreRoom); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs %d bytes free at %s (memoryStoreRoom), and %s %v", memoryStoreRoom, path, path, err)
	}
}
