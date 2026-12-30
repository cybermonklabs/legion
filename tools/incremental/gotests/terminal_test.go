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

// terminal opens a new terminal. What is written to there goes to said, and end closes both ends and gives all of it.
func terminal(t *testing.T, said *strings.Builder) (there *os.File, end func() string) {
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
	read := make(chan struct{})
	go func() {
		defer close(read)
		// It ends with an error, once nobody has the other end any more.
		_, _ = io.Copy(said, ours)
	}()
	return there, func() string {
		_ = there.Close()
		<-read
		_ = ours.Close()
		return said.String()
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

func TestAsks(t *testing.T) {
	for _, there := range []*os.File{os.Stdout, os.Stderr} {
		if info, err := there.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			t.Errorf("%s of a test is %v (%v)", there.Name(), info.Mode(), err)
		}
	}
	asks := exec.Command("sh", "-c", "test -t 2")
	asks.Stderr = os.Stderr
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
