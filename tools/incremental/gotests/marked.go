package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// markVariable tells where the marks of the engine's recorder are (tools/incremental/engine/README.md). It is not set
// where the engine does not watch this run. Then a look at a mark is a look at a path that is not there.
const markVariable = "INCREMENTAL_MARK"

// readyVariable tells the test binary where to look once code of the project is about to run (early.go.txt). What the binary
// used before that, it used only to start.
const readyVariable = "LEGION_RECORD_READY"

// home is a directory that one test process has for itself. It stands right below the directory for temporary files. So
// no directory above it is one that is gone after the run, and a test that looks at each of them, as
// filepath.EvalSymlinks(t.TempDir()) does, finds the same the next time.
type home string

func newHome() home { return home(filepath.Join(os.TempDir(), "gotest-"+rand.Text()[:12])) }

// temp is empty as the tests start.
func (h home) temp() string { return filepath.Join(string(h), "tmp") }

// marks is where the recorder's hook writes, which makes it.
func (h home) marks() string { return filepath.Join(string(h), "marks") }

// number is the file with the number of the test process, where another program started it.
func (h home) number() string { return filepath.Join(string(h), "number") }

func (h home) make() error {
	return errors.Join(os.Mkdir(string(h), 0o755), os.Mkdir(h.temp(), 0o755))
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
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = os.Stdout, os.Stderr, endWithUs()
	// A test that starts this plug-in itself makes no mark in the name of the one outside.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, markVariable+"=") })
	if dir, watched := os.LookupEnv(markVariable); watched {
		ready := make([]string, len(units))
		for i, unit := range units {
			ready[i] = markAt(dir, "ready", unit)
		}
		cmd.Env = append(cmd.Env, readyVariable+"="+strings.Join(ready, "\n"))
	}
	if err := cmd.Start(); err != nil {
		return 2, err
	}
	if err := os.WriteFile(h.number(), fmt.Append(nil, cmd.Process.Pid), 0o644); err != nil {
		return 2, err
	}
	var failed *exec.ExitError
	if err := cmd.Wait(); err != nil && !errors.As(err, &failed) {
		return 2, err
	}
	mark(units, "end")
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		return code, nil
	}
	return 2, fmt.Errorf("the test process: %s", cmd.ProcessState)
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
