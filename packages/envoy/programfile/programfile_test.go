package programfile_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/programfile"
)

//nolint:paralleltest // The test observes the process-wide fork lock.
func TestAProgramWrittenWhileTheProcessForksRuns(t *testing.T) {
	t.Run("guarded writer", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "program")
		writeBesideFork(t, path, "#!/bin/sh\nprintf 'ran\\n'\n", true, func(content io.Reader) error {
			return programfile.Write(path, os.O_EXCL, 0o755, content)
		})
	})
	t.Run("unlocked writer control", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "program")
		writeBesideFork(t, path, "#!/bin/sh\nprintf 'ran\\n'\n", false, func(content io.Reader) error {
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
			if err != nil {
				return err
			}
			_, err = io.Copy(file, content)
			return errors.Join(err, file.Close())
		})
	})
}

//nolint:paralleltest // The test observes the process-wide fork lock.
func TestAProgramAppendedToWhileTheProcessForksRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "program")
	if err := programfile.Write(path, os.O_EXCL, 0o755, strings.NewReader("#!/bin/sh\n")); err != nil {
		t.Fatal(err)
	}
	writeBesideFork(t, path, "printf 'ran\\n'\n", true, func(content io.Reader) error {
		return programfile.Append(path, content)
	})
}

type pausedReader struct {
	io.Reader
	beforeRead func()
}

func (r pausedReader) Read(p []byte) (int, error) {
	r.beforeRead()
	return r.Reader.Read(p)
}

func writeBesideFork(t *testing.T, path, script string, guarded bool, write func(io.Reader) error) {
	t.Helper()
	ctx := testwait.Context(t)
	opened := make(chan struct{})
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	written := make(chan error, 1)
	go func() {
		written <- write(pausedReader{strings.NewReader(script), sync.OnceFunc(func() {
			close(opened)
			<-resume
		})})
	}()
	testwait.Receive(t, "the writer to open the program", opened)

	// Try the same exclusive lock as a fork while the writer has the file open.
	lockFree := make(chan bool, 1)
	type result struct {
		output []byte
		err    error
	}
	ran := make(chan result, 1)
	go func() {
		free := syscall.ForkLock.TryLock()
		if free {
			syscall.ForkLock.Unlock()
		}
		lockFree <- free
		cmd := exec.CommandContext(ctx, path)
		if !guarded {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'ran\\n'")
		}
		out, err := cmd.CombinedOutput()
		ran <- result{out, err}
	}()
	free := testwait.Receive(t, "the exclusive fork-lock attempt", lockFree)
	if free == guarded {
		t.Errorf("a fork could take the lock while the file was open: %v; want %v", free, !guarded)
	}
	if guarded {
		release()
	}
	run := testwait.Receive(t, "the child to run", ran)
	if run.err != nil || string(run.output) != "ran\n" {
		t.Errorf("the child printed %q, %v; want ran", run.output, run.err)
	}
	release()
	if err := testwait.Receive(t, "the writer to close the program", written); err != nil {
		t.Fatal(err)
	}
}

// Write gives the file the mode it names whatever the umask, writes what the reader holds, and
// opens with the caller's flag: os.O_EXCL refuses a file already there and leaves it as it was,
// and os.O_TRUNC writes over one.
//
//nolint:paralleltest // it sets the process's umask.
func TestWriteGivesTheModeItNamesAndOpensWithTheFlag(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "program")
	umask := syscall.Umask(0o077)
	err := programfile.Write(path, os.O_EXCL, 0o755, strings.NewReader("#!/bin/sh\necho first\n"))
	syscall.Umask(umask)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("the program's mode = %v under umask 077, want -rwxr-xr-x", info.Mode().Perm())
	}
	if out, err := exec.Command(path).Output(); err != nil || string(out) != "first\n" {
		t.Errorf("the program printed %q, %v, want first", out, err)
	}
	// Under umask 0377, which takes every bit but the owner's read, the mode is still the one named,
	// as main's private-copy row asked of writeCopyFile, whose writes are now programfile.Write's.
	masked := filepath.Join(dir, "masked")
	umask = syscall.Umask(0o377)
	err = programfile.Write(masked, os.O_EXCL, 0o500, strings.NewReader("#!/bin/sh\n"))
	syscall.Umask(umask)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(masked); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o500 {
		t.Errorf("the program's mode = %v under umask 0377, want -r-x------", info.Mode().Perm())
	}

	if err := programfile.Write(path, os.O_EXCL, 0o700, strings.NewReader("#!/bin/sh\necho second\n")); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Write with os.O_EXCL over a file = %v, want it refused as existing", err)
	}
	if out, err := exec.Command(path).Output(); err != nil || string(out) != "first\n" {
		t.Errorf("after the refused write the program printed %q, %v, want first", out, err)
	}

	if err := programfile.Write(path, os.O_TRUNC, 0o700, strings.NewReader("#!/bin/sh\necho third\n")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o700 {
		t.Errorf("after the write over it the program's mode = %v, want -rwx------", info.Mode().Perm())
	}
	if out, err := exec.Command(path).Output(); err != nil || string(out) != "third\n" {
		t.Errorf("after the write over it the program printed %q, %v, want third", out, err)
	}
}
