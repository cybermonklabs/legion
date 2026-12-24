//go:build unix

package testnats

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// memoryRoot is the directory StartOnMemoryFilesystem makes its server's directory in: a tmpfs on
// CI's Linux runners, the runner's own, and in a legion-remote-test.sh Job of the build cluster, a
// 64 MiB one unless the Job mounts a larger one; gVisor on the dispatch cluster does not hold a test
// to that size.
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
// filesystem (requireMemoryFilesystem): it never falls back to a store on disk.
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

// StartClusterWithCalloutOnMemoryFilesystem is StartClusterWithCallout with its file stores under
// /dev/shm, subject to the same filesystem check as StartClusterOnMemoryFilesystem.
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

// requireMemoryFilesystem fails t, naming path and what it found there, unless path is on a
// memory filesystem, tmpfs or ramfs (memoryFilesystem).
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
