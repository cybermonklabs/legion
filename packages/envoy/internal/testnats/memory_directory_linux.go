//go:build linux

package testnats

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	unlockedDirectory = "testnats-unlocked-"
	ownedDirectory    = "testnats-owned-"
)

var abandoned sync.Once

func removeAbandonedOnce(t testing.TB) {
	t.Helper()
	abandoned.Do(func() { removeAbandoned(t) })
}

func removeAbandoned(t testing.TB) {
	t.Helper()
	directories, _ := filepath.Glob(filepath.Join(memoryRoot, ownedDirectory+"*"))
	for _, dir := range directories {
		lock, err := lockDirectory(dir)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Logf("testnats: %s, which a killed test left, stays: %v", dir, err)
		} else {
			t.Logf("testnats: removed %s, which a killed test left", dir)
		}
		_ = lock.Close()
	}
}

// ownMemoryDirectory makes a directory under memoryRoot that this process holds locked. At t's
// cleanup it removes the directory once each server's cleanup has removed its own directory there.
// A directory a server keeps for an unfinished shutdown stays, and so does the lock, so that no
// other process's removeAbandoned removes it before this process ends.
func ownMemoryDirectory(t testing.TB) (string, error) {
	t.Helper()
	unlocked, err := os.MkdirTemp(memoryRoot, unlockedDirectory)
	if err != nil {
		return "", fmt.Errorf("gives no directory: %w", err)
	}
	lock, err := lockDirectory(unlocked)
	if err != nil {
		_ = os.Remove(unlocked)
		return "", fmt.Errorf("gives no locked directory: %w", err)
	}
	owned := filepath.Join(memoryRoot, ownedDirectory+strings.TrimPrefix(filepath.Base(unlocked), unlockedDirectory))
	if err := os.Rename(unlocked, owned); err != nil {
		_ = os.Remove(unlocked)
		_ = lock.Close()
		return "", fmt.Errorf("gives no locked directory: %w", err)
	}
	t.Cleanup(func() {
		err := os.Remove(owned)
		if errors.Is(err, unix.ENOTEMPTY) {
			t.Logf("testnats: %s stays, with its lock, since a server's directory in it stays", owned)
			return
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("testnats: remove the stores' directory in memory: %v", err)
		}
		_ = lock.Close()
	})
	return owned, nil
}

func lockDirectory(dir string) (*os.File, error) {
	directory, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(directory.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = directory.Close()
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return directory, nil
}
