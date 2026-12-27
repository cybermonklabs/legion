//go:build unix

package testnats

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

func requireMemoryDirectory(t testing.TB) string {
	t.Helper()
	removeAbandonedOnce(t)
	requireMemoryFilesystem(t, memoryRoot)
	dir, err := ownMemoryDirectory(t)
	if err != nil {
		t.Fatalf("testnats: a server whose store is in memory needs a directory of its own at %s: %v", memoryRoot, err)
	}
	return dir
}

func memoryDirectoryOrDisk(t testing.TB) string {
	t.Helper()
	removeAbandonedOnce(t)
	err := memoryFilesystem(memoryRoot)
	if err == nil {
		err = memoryRoom(memoryRoot, memoryStoreRoom)
	}
	var dir string
	if err == nil {
		dir, err = ownMemoryDirectory(t)
	}
	if err != nil {
		t.Logf("testnats: the cluster's stores are on the disk, since %s %v", memoryRoot, err)
		return ""
	}
	t.Logf("testnats: the cluster's stores are in memory, in %s", dir)
	return dir
}

func reportFullMemory(t testing.TB, servers []*Server) {
	t.Helper()
	for _, server := range servers {
		if err := server.log.memoryWhenOutOfRoom(); err != nil {
			t.Errorf("testnats: the NATS server %s turned its JetStream off for want of room: %s %v then", server.name, memoryRoot, err)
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
	report("testnats: the cluster's stores in memory hold %d bytes at its stop, more than the %d that a start there keeps free for others (memoryStoreRoom): start it with testnats.StartClusterOnDisk", size, memoryStoreRoom)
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
