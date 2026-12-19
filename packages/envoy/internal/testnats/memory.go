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

// StartClusterOnMemoryFilesystem is StartClusterConfig with every member's directory, and with it
// its JetStream store, made under /dev/shm and removed when the test ends. A new cluster's
// JetStream meta group elects its first leader only on the votes of every member in one term:
// nats-server v2.15.4 starts that group as a recovering one (jetstream_cluster.go's meta
// RaftConfig), so no member's empty log counts toward a quorum (raft.go initRaftNode,
// runAsCandidate, processVoteRequest). Each member syncs every term and vote it takes to its store
// while it holds its group's lock (writeTermVote), so on a disk whose sync takes seconds, as a
// node's does under write-back, a second member's election timer runs out before it has taken the
// first candidate's request, both stand in one term, neither gets every vote, and the next term can
// go the same way for as long as the disk stays slow. In memory the sync takes no time the election
// can see. Before it starts a member it fails the test when /dev/shm is no memory filesystem
// (requireMemoryFilesystem): it never falls back to a store on disk. The forced-order rows of
// internal/bus, consumernames and cmd/listener held at most 1.5 MB there at once, measured over a
// whole run of the three packages, against the 64 MiB a container gets with no size of its own.
func StartClusterOnMemoryFilesystem(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	cluster := noFileStoreLimit.startCluster(t, memoryRoot, n, config)
	cluster.awaitInitial(t)
	return cluster
}

// requireMemoryFilesystem fails t, naming path and what it found there, unless path is on a
// memory filesystem, tmpfs or ramfs (memoryFilesystem).
func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
}
