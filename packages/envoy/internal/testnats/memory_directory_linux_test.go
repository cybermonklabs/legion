//go:build linux

package testnats

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeptMemoryDirectoryStaysLockedOnceItsOwnerIsGone(t *testing.T) {
	t.Parallel()
	if err := memoryFilesystem(memoryRoot); err != nil {
		t.Skipf("no memory filesystem: %s %v", memoryRoot, err)
	}
	owned := keepMemoryDirectory(t)
	collectGarbage(t)
	if !lockedElsewhere(t, owned) {
		t.Fatalf("%s, kept for a server's directory, lost its lock once its owner was collected", owned)
	}
}

func TestOnlyTheDirectoriesOfKilledTestsAreRemoved(t *testing.T) {
	root := t.TempDir()
	left, held, other := filepath.Join(root, ownedDirectory+"left"), filepath.Join(root, ownedDirectory+"held"), filepath.Join(root, "other")
	for _, dir := range []string{left, held, other} {
		if err := os.MkdirAll(filepath.Join(dir, "store"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := lockDirectory(held)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(lock) })

	t.Setenv(KeepAbandoned, "1")
	removeAbandonedUnlessKept(t, root)
	requireDirectories(t, root, left, held, other)

	t.Setenv(KeepAbandoned, "")
	removeAbandonedUnlessKept(t, root)
	requireDirectories(t, root, held, other)
}

func requireDirectories(t *testing.T, root string, want ...string) {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(root, "*"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s holds %q, want %q", root, got, want)
	}
}

func keepMemoryDirectory(t *testing.T) string {
	t.Helper()
	owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
	owned, err := ownMemoryDirectory(owner)
	if err != nil {
		t.Skipf("no memory directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(owned) })
	if err := os.Mkdir(filepath.Join(owned, "testnats-kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	owner.run()
	if failures := owner.recorded(); len(failures) != 0 {
		t.Fatalf("the cleanup that keeps the directory failed: %q", failures)
	}
	if _, err := os.Stat(owned); err != nil {
		t.Fatalf("the cleanup removed a directory that holds a server's directory: %v", err)
	}
	return owned
}

func collectGarbage(t *testing.T) {
	t.Helper()
	for range 2 {
		finalized := make(chan struct{})
		armFinalizer(finalized)
		runtime.GC()
		testwait.Receive(t, "the finalizers of a collection to run", finalized)
	}
}

func armFinalizer(finalized chan struct{}) {
	runtime.SetFinalizer(&struct{ _ [64]byte }{}, func(*struct{ _ [64]byte }) { close(finalized) })
}

func lockedElsewhere(t *testing.T, dir string) bool {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer func() { _ = unix.Close(fd) }()
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true
	}
	if err != nil {
		t.Fatalf("lock %s: %v", dir, err)
	}
	return false
}
