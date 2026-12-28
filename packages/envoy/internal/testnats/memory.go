//go:build unix

package testnats

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testmemory"
)

func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	requireMemoryFilesystem(t, testmemory.Root)
	parent := memoryDirectoryOrDisk(t)
	server := startIn(t, parent, "", []string{"-js"}, nil)
	if parent != "" {
		t.Cleanup(func() { reportFullMemory(t, []*Server{server}) })
	}
	return server, server.URL()
}

const memoryStoreRoom = 16 << 20

func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := testmemory.Filesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %v", path, err)
	}
}
