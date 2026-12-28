package testmemory

import (
	"fmt"
	"os"
	"sync"
)

// Root is the memory filesystem a test keeps files on. A container that sets no size has 64 MiB there.
const Root = "/dev/shm"

const tempDirChosen = "TESTMEMORY_TEMP_DIR_CHOSEN"

// Directory is a directory in Root that one process owns, by a lock that ends with the process.
type Directory struct {
	Path string
	lock *os.File
}

// Remove removes the directory with what it holds.
func (d *Directory) Remove() error {
	err := os.RemoveAll(d.Path)
	_ = d.lock.Close()
	return err
}

var abandoned sync.Once

// Own returns a new directory in Root. It answers why there is none where Root is no memory
// filesystem, has less than need bytes free or refuses the lock. The check reserves nothing, so need
// is what a caller may write there. The process's first call removes the directories that killed
// processes left, and says so through logf.
func Own(need uint64, logf func(format string, args ...any)) (*Directory, error) {
	abandoned.Do(func() { removeAbandoned(logf) })
	if err := Filesystem(Root); err != nil {
		return nil, err
	}
	if err := Room(Root, need); err != nil {
		return nil, fmt.Errorf("%w, and %d are needed", err, need)
	}
	return own()
}

// KeepTempDir points TMPDIR at a directory in memory, so that no test of the process waits for a busy
// disk when a file it wrote is synced. TMPDIR stays where it is in memory already. It also stays, and
// a line on standard error says why, where Root runs no program or Own answers no directory. The go
// command's work files stay where they were, since a build needs far more room than need. A test
// that starts this binary again reads what it prints, so a process with this one's environment keeps
// its TMPDIR and says nothing. Call remove after the last test.
func KeepTempDir(need uint64) (remove func() error) {
	logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	remove = func() error { return nil }
	if os.Getenv(tempDirChosen) != "" || Filesystem(os.TempDir()) == nil {
		return remove
	}
	if err := os.Setenv(tempDirChosen, "1"); err != nil {
		logf("testmemory: temporary files stay in %s, since %s cannot be set: %v", os.TempDir(), tempDirChosen, err)
		return remove
	}
	err := runsPrograms(Root)
	var dir *Directory
	if err == nil {
		dir, err = Own(need, logf)
	}
	if err != nil {
		logf("testmemory: temporary files stay in %s, since %v", os.TempDir(), err)
		return remove
	}
	if os.Getenv("GOTMPDIR") == "" {
		err = os.Setenv("GOTMPDIR", os.TempDir())
	}
	if err == nil {
		err = os.Setenv("TMPDIR", dir.Path)
	}
	if err != nil {
		logf("testmemory: temporary files stay in %s, since the environment cannot be set: %v", os.TempDir(), err)
	}
	return dir.Remove
}
