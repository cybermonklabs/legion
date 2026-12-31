package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// markVariable tells where the marks of the engine's recorder are (tools/incremental/engine/README.md). It is not set
// where the engine does not watch this run. Then a look at a mark is a look at a path that is not there.
const markVariable = "INCREMENTAL_MARK"

// readyVariable tells the test binary where to look once code of the project is about to run (early.go.txt). What the binary
// used before that, it used only to start.
const readyVariable = "LEGION_RECORD_READY"

// place is the directory for all that this plug-in makes outside the project. It stays, so that the directory for temporary
// files holds the same names in each run. It and the directory above it can be entered and not listed: some programs, such
// as Bun, list each directory above the one they work in, and what runs beside them would be another answer each time. Both
// are in the user's cache, where such a program finds one name of the plug-in. Where there is no such cache, or it is in the
// project, the place is in the directory for temporary files, which such a program lists.
func place() (string, error) {
	const enter = 0o311
	above, prefix := os.TempDir(), "gotests-"
	if cache, err := os.UserCacheDir(); err == nil && !inProject(cache) && os.MkdirAll(cache, 0o700) == nil {
		if mine, err := ours(filepath.Join(cache, "gotests"), enter); err == nil && mine {
			above, prefix = filepath.Join(cache, "gotests"), ""
		}
	}
	for n := range 1000 {
		name := filepath.Join(above, prefix+strconv.Itoa(n))
		mine, err := ours(name, enter)
		if err != nil {
			return "", err
		}
		if !mine {
			continue
		}
		if err := os.Mkdir(filepath.Join(name, "locks"), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		return name, nil
	}
	return "", fmt.Errorf("each of the 1000 names %s* in %s is somebody else's", prefix, above)
}

func ours(name string, mode os.FileMode) (bool, error) {
	if err := os.Mkdir(name, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return false, err
	}
	// Another user can have made it, and then what is in it is not ours alone.
	at, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	owner, known := at.Sys().(*syscall.Stat_t)
	return known && at.IsDir() && int(owner.Uid) == os.Geteuid() && at.Mode().Perm()&^mode == 0, nil
}

func inProject(dir string) bool {
	root, err := os.Getwd()
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	inside, err := filepath.Rel(root, dir)
	return err == nil && inside != ".." && !strings.HasPrefix(inside, "../")
}

func clearLeft() error {
	where, err := place()
	if err != nil {
		return err
	}
	locks := filepath.Join(where, "locks")
	in, err := os.ReadDir(locks)
	if err != nil {
		return err
	}
	for _, one := range in {
		name, isLock := strings.CutSuffix(one.Name(), ".lock")
		if !isLock {
			continue
		}
		held, err := lock(filepath.Join(locks, one.Name()))
		if err != nil {
			return err
		}
		if held != nil {
			release(held, takeAway(filepath.Join(where, name)) == nil)
		}
	}
	return nil
}

// takeAway removes a directory in the place, with all that is in it. os.RemoveAll cannot: it opens the directory above.
func takeAway(dir string) error {
	in, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, one := range in {
		if err := os.RemoveAll(filepath.Join(dir, one.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// home is a directory that one test process has for itself, in the place of the plug-in. No directory above it is one that
// is gone after the run. So a test that looks at each of them, as filepath.EvalSymlinks(t.TempDir()) does, finds the same
// the next time.
//
// The name says what runs in it and is the same in each run. The record holds that nothing was at that path before, and an
// earlier record counts only if it holds all that a later run asked, which it could not with another name each time.
type home string

// claim gives the home for these units, or the directory for what else these words name, with what takes it away again. While
// another process has it, it is the next free one.
func claim(units []string) (h home, leave func(), err error) {
	where, err := place()
	if err != nil {
		return "", nil, err
	}
	name := digest(units...)[:12]
	for n := range 1000 {
		h = home(filepath.Join(where, name+"-"+strconv.Itoa(n)))
		held, err := lock(filepath.Join(where, "locks", filepath.Base(string(h))+".lock"))
		if err != nil {
			return "", nil, err
		}
		if held == nil {
			continue
		}
		// A process that was killed can have left it, and a test can leave a file there that nobody but it may remove.
		if err := takeAway(string(h)); err != nil {
			release(held, false)
			continue
		}
		return h, func() { release(held, takeAway(string(h)) == nil) }, nil
	}
	return "", nil, fmt.Errorf("each of the 1000 directories %s-* is in use or cannot be removed", strings.TrimSuffix(string(h), "-999"))
}

// lock makes this file and holds it until release. Where another process holds it, held is nil.
func lock(name string) (held *os.File, err error) {
	for {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
		if errors.Is(err, os.ErrPermission) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, nil
			}
			return nil, err
		}
		// Who held it before can have taken it away since it was opened here, and then it locks nothing.
		mine, err := f.Stat()
		if there, thereErr := os.Stat(name); err == nil && thereErr == nil && os.SameFile(mine, there) {
			return f, nil
		}
		_ = f.Close()
	}
}

func release(held *os.File, gone bool) {
	if gone {
		_ = os.Remove(held.Name())
	}
	_ = held.Close()
}

// temp is empty as the tests start.
func (h home) temp() string { return filepath.Join(string(h), "tmp") }

// counters is where a go command that a test starts counts how often it is used. Else it does so in files that all go
// commands of the user share, and each run finds others there. A test that reads those is still one that read them.
func (h home) counters() string { return filepath.Join(string(h), "counters") }

// marks is where the recorder's hook writes, which makes it.
func (h home) marks() string { return filepath.Join(string(h), "marks") }

// number is the file with the number of the test process, where another program started it.
func (h home) number() string { return filepath.Join(string(h), "number") }

// signal is the file with the signal that ended the test process, where one did.
func (h home) signal() string { return filepath.Join(string(h), "signal") }

func (h home) make() error {
	// Without a new token the go command starts a process that looks for counters to send, and leaves it running.
	local := filepath.Join(h.counters(), "local")
	return errors.Join(os.Mkdir(string(h), 0o755), os.Mkdir(h.temp(), 0o755), os.MkdirAll(local, 0o755), os.WriteFile(filepath.Join(local, "upload.token"), nil, 0o644))
}

func (h home) holds(name string) bool {
	return name == string(h) || strings.HasPrefix(name, string(h)+"/")
}

// marked does the work of these units in a process of its own:
//
//	gotests marked <home> <unit>... -- <program> [<argument>...]
//
// What this program and all below it use between its two marks belongs to these units. So the home is made in between: what
// a unit makes itself is no input of it.
func marked(args []string) (int, error) {
	at := slices.Index(args, "--")
	if at < 2 || at+1 == len(args) {
		return 2, errors.New("usage: gotests marked <home> <unit>... -- <program> [<argument>...]")
	}
	h, units, command := home(args[0]), args[1:at], args[at+1:]
	// What this program itself reads while the test runs would count as the test's. Where a file stays open, the record names it.
	holdLimits()
	mark(units, "begin")
	if err := h.make(); err != nil {
		return 2, err
	}
	if err := takeOrphans(); err != nil {
		return 2, err
	}
	// A test that starts this plug-in itself makes no mark in the name of the one outside.
	env := slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, markVariable+"=") })
	if dir, watched := os.LookupEnv(markVariable); watched {
		ready := make([]string, len(units))
		for i, unit := range units {
			ready[i] = markAt(dir, "ready", unit)
		}
		env = append(env, readyVariable+"="+strings.Join(ready, "\n"))
	}
	number, err := startsBuilt(command, env)
	if err != nil {
		return 2, err
	}
	if err := os.WriteFile(h.number(), fmt.Append(nil, number), 0o644); err != nil {
		return 2, err
	}
	ended, err := waitFor(number)
	if err != nil {
		return 2, err
	}
	mark(units, "end")
	if ended.Exited() {
		return ended.ExitStatus(), nil
	}
	signal := "signal: " + ended.Signal().String()
	return 2, errors.Join(errors.New("the test process: "+signal), os.WriteFile(h.signal(), []byte(signal), 0o644))
}

// startsBuilt starts a program that a go command has just built, and gives the number of the process. A process that this go command starts
// at the moment has the file open for writing until it is another program, and until then the kernel refuses to run it
// (go.dev/issue/22315). go test tries again too.
func startsBuilt(command, env []string) (number int, err error) {
	for {
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Stdout, cmd.Stderr, cmd.SysProcAttr, cmd.Env = os.Stdout, os.Stderr, endWithUs(), env
		if err = cmd.Start(); err == nil {
			return cmd.Process.Pid, nil
		} else if !errors.Is(err, syscall.ETXTBSY) {
			return 0, err
		}
		time.Sleep(time.Millisecond)
	}
}

// takeOrphans makes this process the parent of each one below it whose own parent ends first. Whose work such a process does
// is known by the processes above it. Without that the engine would count what it does for every unit of the run.
func takeOrphans() error {
	const setChildSubreaper = 36
	if _, _, err := syscall.RawSyscall(syscall.SYS_PRCTL, setChildSubreaper, 1, 0); err != 0 {
		return os.NewSyscallError("prctl", err)
	}
	return nil
}

// waitFor waits until this process ends. It takes away each orphan that ends before, as init does: a test can wait until
// a process that it stopped is gone.
func waitFor(number int) (syscall.WaitStatus, error) {
	for {
		var ended syscall.WaitStatus
		one, err := syscall.Wait4(-1, &ended, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return ended, os.NewSyscallError("wait4", err)
		case one == number:
			return ended, nil
		}
	}
}

// mark looks at the place that says where these units begin or end. Nothing is there: the look is what counts.
func mark(units []string, end string) {
	for _, unit := range units {
		_, _ = os.Lstat(markAt(os.Getenv(markVariable), end, unit))
	}
}

// markAt is that place below the engine's directory. Each byte of the unit's name that is no letter, no digit and none
// of ". _ -" is written as %XX.
func markAt(dir, end, unit string) string {
	var name strings.Builder
	for _, b := range []byte(unit) {
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || strings.IndexByte("._-", b) >= 0 {
			name.WriteByte(b)
		} else {
			fmt.Fprintf(&name, "%%%02X", b)
		}
	}
	return filepath.Join(dir, end, name.String())
}
