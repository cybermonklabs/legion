//go:build unix

package testnats

import "testing"

const memoryRoot = "/dev/shm"

func StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	return startOnMemoryFilesystem(t, "")
}

// StartOnMemoryFilesystem starts one server whose store is in memory and whose file store limit is l.
// Without one, nats-server takes its limit from the filesystem's free space, and the 64 MiB that a
// container's /dev/shm has by default is below what the declared streams reserve.
func (l FileStoreLimit) StartOnMemoryFilesystem(t testing.TB) (*Server, string) {
	t.Helper()
	l.require(t)
	return startOnMemoryFilesystem(t, hostOnlyConfig+l.jetStreamConfig()+"\n")
}

func startOnMemoryFilesystem(t testing.TB, config string) (*Server, string) {
	t.Helper()
	requireMemoryFilesystem(t, memoryRoot)
	parent := memoryDirectoryOrDisk(t)
	server := startIn(t, parent, config, []string{"-js"}, nil)
	if parent != "" {
		t.Cleanup(func() { reportFullMemory(t, []*Server{server}) })
	}
	return server, server.URL()
}

const memoryStoreRoom = 16 << 20

func requireMemoryFilesystem(t testing.TB, path string) {
	t.Helper()
	if err := memoryFilesystem(path); err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a memory filesystem at %s, and %s %v", path, path, err)
	}
}
