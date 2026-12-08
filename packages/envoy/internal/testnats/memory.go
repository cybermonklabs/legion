//go:build unix

package testnats

import (
	"os"
	"testing"
)

// memoryRoot is the fallback when TEST_TMPDIR is unset or empty: a tmpfs on CI's Linux runners,
// and a memory emptyDir in the build cluster's Jobs.
const memoryRoot = "/dev/shm"

// StartOnMemoryFilesystem runs a NATS server with JetStream, as Start does, whose directory, and
// with it the server's JetStream store, is made under nonempty TEST_TMPDIR, or /dev/shm otherwise,
// and removed when the test ends. A row that bounds a client's wait on the wall clock must not
// also measure the node's disk under the server's store writes: nats-server writes a consumer's
// files to its store as it creates the consumer, and a write-back on a loaded node can hold that
// create for hundreds of milliseconds, which the row would then charge to the client. With the
// store in memory the bound holds the client's wait and the row's own calls. Before creating
// anything it checks the selected root (requireMemoryFilesystem), failing the test with that
// root and what it found there unless it is on tmpfs or ramfs. It never falls back from a
// configured root or uses a store on disk.
func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	return startOnMemoryFilesystem(t, os.Getenv("TEST_TMPDIR"))
}

// startOnMemoryFilesystem takes TEST_TMPDIR as an argument so its rows can choose real
// filesystems without changing the process environment while other tests run beside them.
func startOnMemoryFilesystem(t testing.TB, root string) (*Server, string) {
	t.Helper()
	if root == "" {
		root = memoryRoot
	}
	filesystemType := requireMemoryFilesystem(t, root)
	server := startIn(t, root, "", []string{"-js"}, startSettings{})
	t.Logf("testnats: memory store root=%s filesystem_type=%#x StoreDir=%s", root, filesystemType, server.StoreDir())
	return server, server.URL()
}

// requireMemoryFilesystem returns the filesystem type it checked, or fails t, naming path and
// what it found there, unless path is on a memory filesystem, tmpfs or ramfs (memoryFilesystem).
func requireMemoryFilesystem(t testing.TB, path string) uint32 {
	t.Helper()
	filesystemType, err := memoryFilesystem(path)
	if err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
	return filesystemType
}
