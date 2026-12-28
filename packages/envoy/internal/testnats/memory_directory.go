//go:build unix

package testnats

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testmemory"
)

func memoryDirectoryOrDisk(t testing.TB) string {
	t.Helper()
	dir, err := testmemory.Own(memoryStoreRoom, t.Logf)
	if err != nil {
		t.Logf("testnats: the cluster's stores are on the disk, since %v", err)
		return ""
	}
	t.Cleanup(func() {
		if err := dir.Remove(); err != nil {
			t.Errorf("testnats: remove the stores' directory in memory: %v", err)
		}
	})
	t.Logf("testnats: the cluster's stores are in memory, in %s", dir.Path)
	return dir.Path
}

// StoreDirectory returns a new directory for the store of a NATS server that the test runs as a
// process of its own. It is in memory where there is room, since a Raft member writes its term and
// vote synchronously before each vote, and on a busy disk an election then outlasts the test.
// Elsewhere it is a directory of the test on the disk. Call it before the server starts, so that the
// server has stopped when the directory goes.
func StoreDirectory(t testing.TB) string {
	t.Helper()
	dir := memoryDirectoryOrDisk(t)
	if dir == "" {
		return t.TempDir()
	}
	t.Cleanup(func() { requireStoresWithinRoom(t, dir) })
	return dir
}

func reportFullMemory(t testing.TB, servers []*Server) {
	t.Helper()
	for _, server := range servers {
		if err := server.log.memoryWhenOutOfRoom(); err != nil {
			t.Errorf("testnats: the NATS server %s ran out of room for its store: %v then", server.label(), err)
		}
	}
}

func requireStoresWithinRoom(t testing.TB, dir string) {
	t.Helper()
	size, err := directorySize(dir)
	if err != nil {
		t.Errorf("testnats: read the size of the cluster's stores in %s: %v", dir, err)
	}
	if size <= memoryStoreRoom {
		return
	}
	report := t.Errorf
	if t.Failed() {
		report = t.Logf
	}
	report("testnats: the cluster's stores in memory hold %d bytes at its stop, more than the %d that a start there keeps free for others (memoryStoreRoom): a test that writes this much starts one server, which keeps its store on the disk", size, memoryStoreRoom)
}

func directorySize(dir string) (size int64, err error) {
	err = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			var info fs.FileInfo
			if info, err = entry.Info(); err == nil {
				size += info.Size()
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	return size, err
}
