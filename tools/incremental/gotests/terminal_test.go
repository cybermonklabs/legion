package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// terminal opens a new terminal with so many rows. What is written to there is read all the time, and end closes both ends and gives all
// of it.
func terminal(t *testing.T, rows uint16) (there *os.File, end func() string) {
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
	size := [4]uint16{rows, 80}
	if _, _, gone := syscall.Syscall(syscall.SYS_IOCTL, ours.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&size))); gone != 0 {
		t.Fatalf("UNKNOWN: this terminal takes no size: %v", gone)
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
// error of the engine goes to a file. So what such a test did at the one place does not hold at the other, nor at one of another size.
// And what somebody types is known to nobody, so a test that opens it for reading runs each time there.
func TestATestThatOpensTheTerminalItselfHoldsOnlyWhereItIsTheSame(t *testing.T) {
	const none, all, noErrors = "without a terminal", "at a terminal", "at a terminal, with the standard error in a file"
	engine := program(t)
	for _, at := range []string{all, noErrors} {
		h, store := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func opens(how int) (size [4]uint16, is bool) {
	there, err := os.OpenFile("/dev/tty", how, 0)
	if err != nil {
		return size, false
	}
	defer there.Close()
	_, _, gone := syscall.Syscall(syscall.SYS_IOCTL, there.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return size, gone == 0
}

func TestHasNone(t *testing.T) {
	if _, is := opens(os.O_WRONLY); is {
		t.Error("there is a terminal")
	}
}

func TestNeedsOne(t *testing.T) {
	if _, is := opens(os.O_WRONLY); !is {
		t.Error("there is no terminal")
	}
}

func TestIsNotLarge(t *testing.T) {
	if size, _ := opens(os.O_WRONLY); size[0] > 40 {
		t.Errorf("the terminal has %d rows", size[0])
	}
}

func TestReads(t *testing.T) { opens(os.O_RDONLY) }

func TestOther(t *testing.T) {}
`}), t.TempDir()
		h.accepts = []string{"host: terminal"}
		for i, one := range []struct {
			at     string
			rows   uint16
			forced bool
			want   string
		}{
			{none, 0, false, "failed TestNeedsOne, ran TestHasNone, ran TestIsNotLarge, ran TestOther, ran TestReads"},
			{none, 0, false, "failed TestNeedsOne, kept TestHasNone, kept TestIsNotLarge, kept TestOther, kept TestReads"},
			{at, 24, false, "failed TestHasNone, kept TestOther, ran TestIsNotLarge, ran TestNeedsOne, ran TestReads"},
			{at, 24, false, "failed TestHasNone, kept TestIsNotLarge, kept TestNeedsOne, kept TestOther, ran TestReads"},
			{at, 50, false, "failed TestHasNone, failed TestIsNotLarge, kept TestOther, ran TestNeedsOne, ran TestReads"},
			{none, 0, false, "failed TestNeedsOne, kept TestOther, ran TestHasNone, ran TestIsNotLarge, ran TestReads"},
			// Without any record the tests end so there: what the steps before want is what is true.
			{at, 50, true, "failed TestHasNone, failed TestIsNotLarge, ran TestNeedsOne, ran TestOther, ran TestReads"},
			{none, 0, true, "failed TestNeedsOne, ran TestHasNone, ran TestIsNotLarge, ran TestOther, ran TestReads"},
		} {
			h.terminal, h.quiet, h.rows, h.forced = one.at != none, one.at == noErrors, one.rows, one.forced
			lines, said, _ := h.try("run", engine, store)
			if got := strings.Join(endsOf(lines), ", "); got != one.want {
				t.Errorf("%s, step %d, %s, %d rows: the engine says\n%s, want\n%s\n%s", at, i+1, one.at, one.rows, got, one.want, said)
			}
		}
	}
}
