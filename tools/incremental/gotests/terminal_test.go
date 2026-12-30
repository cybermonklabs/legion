package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// terminal opens a new terminal. What is written to there is read all the time, and end closes both ends and gives all of it.
func terminal(t *testing.T) (there *os.File, end func() string) {
	t.Helper()
	const unlock, number = 0x40045431, 0x80045430 // TIOCSPTLCK and TIOCGPTN
	ours, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("UNKNOWN: this machine gives no terminal: %v", err)
	}
	var no, n int32
	for request, at := range map[uintptr]*int32{unlock: &no, number: &n} {
		if _, _, gone := syscall.Syscall(syscall.SYS_IOCTL, ours.Fd(), request, uintptr(unsafe.Pointer(at))); gone != 0 {
			t.Fatalf("UNKNOWN: this machine gives no terminal: %v", gone)
		}
	}
	there, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("UNKNOWN: this machine gives no terminal: %v", err)
	}
	asks := exec.Command("sh", "-c", "test -t 2")
	asks.Stderr = there
	if err := asks.Run(); err != nil {
		t.Fatalf("UNKNOWN: a program does not take this for a terminal: %v", err)
	}
	said := make(chan string)
	go func() {
		// It ends with an error, once nobody has the other end any more.
		all, _ := io.ReadAll(ours)
		said <- string(all)
	}()
	return there, func() string {
		_ = there.Close()
		all := <-said
		_ = ours.Close()
		return all
	}
}

// The engine notes for each unit whether the standard error of the plug-in is a terminal, since no program has to ask for that in a
// way that shows. No test sees it here: it gets a pipe, as under go test. So a caller can leave that out, and what was recorded in a
// Job, which has no terminal, holds for a person at one.
func TestWhatRanWithoutATerminalHoldsAtOne(t *testing.T) {
	t.Parallel()
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"os/exec"
	"testing"
)

// The package testing sets os.Stderr to os.Stdout before the first test, and this is what the process was given.
var given = os.Stderr

func TestAsks(t *testing.T) {
	for _, there := range []*os.File{os.Stdout, os.Stderr, given} {
		if info, err := there.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			t.Errorf("%s of a test is %v (%v)", there.Name(), info.Mode(), err)
		}
	}
	asks := exec.Command("sh", "-c", "test -t 2")
	asks.Stderr = given
	if asks.Run() == nil {
		t.Error("a program that the test starts is at a terminal")
	}
}
`})
	h.accepts = []string{"host: terminal"}
	for _, one := range []struct {
		what             string
		terminal, forced bool
		want             string
	}{
		{"the first run, without a terminal", false, false, "ran"},
		{"nothing changed, at a terminal", true, false, "kept"},
		// The kept result has to be the one that a new run gives there.
		{"a run of all tests at a terminal", true, true, "ran"},
		{"nothing changed, without a terminal", false, false, "kept"},
	} {
		h.terminal, h.forced = one.terminal, one.forced
		lines, said, err := h.try("run", engine, store)
		if err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], one.want+" ") {
			t.Errorf("%s: the engine says %q and ends with %v, want %s\n%s", one.what, lines, err, one.want, said)
		}
	}
}

// A pipe hides no terminal from a test that opens it by its name. A Job has none to open. A person has one, also where the standard
// error of the engine goes to a file. So what such a test did at the one place does not hold at the other.
func TestATestThatOpensTheTerminalItselfHoldsOnlyWhereItIsTheSame(t *testing.T) {
	t.Parallel()
	const none, all, noErrors = "without a terminal", "at a terminal", "at a terminal, with the standard error in a file"
	engine := program(t)
	for _, at := range []string{all, noErrors} {
		h, store := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"testing"
)

func opens() bool {
	there, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err == nil {
		there.Close()
	}
	return err == nil
}

func TestHasNone(t *testing.T) {
	if opens() {
		t.Error("there is a terminal")
	}
}

func TestNeedsOne(t *testing.T) {
	if !opens() {
		t.Error("there is no terminal")
	}
}

func TestOther(t *testing.T) {}
`}), t.TempDir()
		h.accepts = []string{"host: terminal"}
		for i, one := range []struct {
			at     string
			forced bool
			// Each test ends so, and one that passes may be kept.
			fails, passes string
			// kept has to be kept: else nothing shows that a record of it is there for the next step.
			kept string
		}{
			{none, false, "TestNeedsOne", "TestHasNone", ""},
			{none, false, "TestNeedsOne", "TestHasNone", "TestHasNone"},
			{at, false, "TestHasNone", "TestNeedsOne", ""},
			{at, false, "TestHasNone", "TestNeedsOne", "TestNeedsOne"},
			{none, false, "TestNeedsOne", "TestHasNone", ""},
			// Without any record the tests end so there: what the steps before want is what is true.
			{at, true, "TestHasNone", "TestNeedsOne", ""},
			{none, true, "TestNeedsOne", "TestHasNone", ""},
		} {
			h.terminal, h.quiet, h.forced = one.at != none, one.at == noErrors, one.forced
			lines, said, _ := h.try("run", engine, store)
			got := endsOf(lines)
			t.Logf("%s, step %d, %s: %q", at, i+1, one.at, got)
			if !slices.Contains(got, "failed "+one.fails) || !slices.Contains(got, "ran "+one.passes) && !slices.Contains(got, "kept "+one.passes) {
				t.Errorf("step %d, %s: the engine says %q, and there %s fails and %s passes\n%s", i+1, one.at, got, one.fails, one.passes, said)
			}
			if one.kept != "" && !slices.Contains(got, "kept "+one.kept) {
				t.Errorf("step %d, %s: UNKNOWN: the engine says %q, and without a record of %s the next step shows nothing\n%s", i+1, one.at, got, one.kept, said)
			}
		}
	}
}
