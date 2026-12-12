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
// Provision its table with WithMaxBytesCap(MemoryFilesystemMaxBytesCap): at FixtureMaxBytesCap's
// 8 MiB per row, the table cannot fit the JetStream store on a 64 MiB /dev/shm.
func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	server := startIn(t, memoryRoot, "", []string{"-js"}, nil)
	return server, server.URL()
}

// requireMemoryFilesystem fails t, naming path and what it found there, unless path is on a
// memory filesystem, tmpfs or ramfs (memoryFilesystem).
func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
}
