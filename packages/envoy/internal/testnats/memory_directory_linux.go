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

var abandoned sync.Once

func removeAbandonedOnce(t testing.TB) {
	t.Helper()
	abandoned.Do(func() { removeAbandonedUnlessKept(t, memoryRoot) })
}

func removeAbandonedUnlessKept(t testing.TB, root string) {
	t.Helper()
	if os.Getenv(KeepAbandoned) == "" {
		removeAbandoned(root, t.Logf)
	}
}

func removeAbandoned(root string, logf func(format string, args ...any)) {
	directories, _ := filepath.Glob(filepath.Join(root, ownedDirectory+"*"))
	for _, dir := range directories {
		lock, err := lockDirectory(dir)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			logf("testnats: %s, which a killed test left, stays: %v", dir, err)
		} else {
			logf("testnats: removed %s, which a killed test left", dir)
		}
		_ = unix.Close(lock)
	}
}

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
		_ = unix.Close(lock)
		return "", fmt.Errorf("gives no locked directory: %w", err)
	}
	t.Cleanup(func() {
		if lock < 0 {
			return
		}
		err := os.Remove(owned)
		if errors.Is(err, unix.ENOTEMPTY) {
			t.Logf("testnats: %s stays, with its lock, since a server's directory in it stays", owned)
			return
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("testnats: remove the stores' directory in memory: %v", err)
		}
		_ = unix.Close(lock)
		lock = -1
	})
	return owned, nil
}

func lockDirectory(dir string) (int, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("lock %s: %w", dir, err)
	}
	return fd, nil
}
