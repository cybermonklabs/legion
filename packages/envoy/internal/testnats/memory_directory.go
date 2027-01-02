//go:build unix

package testnats

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

const (
	unlockedDirectory = "testnats-unlocked-"
	ownedDirectory    = "testnats-owned-"
)

// KeepAbandoned is the variable that leaves the directories of killed tests to RemoveAbandoned.
const KeepAbandoned = "TESTNATS_KEEP_ABANDONED"

// RemoveAbandoned removes the directories that killed tests left in memory.
func RemoveAbandoned(logf func(format string, args ...any)) { removeAbandoned(memoryRoot, logf) }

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
			t.Errorf("testnats: the NATS server %s ran out of room for its store: %s %v then", server.label(), memoryRoot, err)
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
