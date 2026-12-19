package insncount

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// fatal is what fakeT's Fatalf panics with, so a test reads the message a helper failed with.
type fatal struct{ message string }

// fakeT stands in for a test whose failure the test reads: Fatalf ends the helper's call as
// testing.T's does, by panicking here rather than ending the goroutine.
type fakeT struct{ dir string }

func (f *fakeT) Helper()                           {}
func (f *fakeT) Logf(string, ...any)               {}
func (f *fakeT) Fatalf(format string, args ...any) { panic(fatal{fmt.Sprintf(format, args...)}) }
func (f *fakeT) TempDir() string                   { return f.dir }
func (f *fakeT) Deadline() (time.Time, bool)       { return time.Time{}, false }

// failureOf runs call and answers the message its Fatalf gave, or "" when it gave none.
func failureOf(t *testing.T, call func()) (message string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			failed, ok := r.(fatal)
			if !ok {
				panic(r)
			}
			message = failed.message
		}
	}()
	call()
	return ""
}

// standIn writes an executable script that runs body, for a counter that is there but is not QEMU.
func standIn(t *testing.T, body string) string {
	t.Helper()
	path := t.TempDir() + "/stand-in"
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write the stand-in: %v", err)
	}
	return path
}

// A test whose counter is not named, or names nothing, or whose plugin does not load, fails, and
// says which: it never skips and never measures by another means.
func TestRunFailsWhenItCannotCount(t *testing.T) {
	// Not parallel: each case sets the counter's variables for the process (t.Setenv).
	there := standIn(t, "exit 0")
	for _, test := range []struct {
		name, qemu, plugin, want string
	}{
		{"no qemu named", "", there, QEMUVariable + " is unset"},
		{"no plugin named", there, "", PluginVariable + " is unset"},
		{"qemu not there", t.TempDir() + "/missing", there, QEMUVariable + " names "},
		{"plugin not there", there, t.TempDir() + "/missing", PluginVariable + " names "},
		{"a plugin that does not load", standIn(t, "exit 1"), there, "did not load"},
		{"a run that loads no plugin", there, there, "did not load"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(QEMUVariable, test.qemu)
			t.Setenv(PluginVariable, test.plugin)
			got := failureOf(t, func() { Run(&fakeT{dir: t.TempDir()}, "^TestNothing$") })
			if !strings.Contains(got, test.want) {
				t.Fatalf("Run failed with %q, want it to say %q", got, test.want)
			}
		})
	}
}

// Count outside a child of Run has no counter to read, and fails rather than answer nothing.
func TestCountFailsOutsideACountedRun(t *testing.T) {
	// Not parallel: it clears the child's variable for the process (t.Setenv).
	t.Setenv(logVariable, "")
	got := failureOf(t, func() { Count(&fakeT{dir: t.TempDir()}, func() {}) })
	if !strings.Contains(got, "counts only in a child") {
		t.Fatalf("Count failed with %q, want it to say it counts only in a child", got)
	}
}

// A call that does eight times the work counts close to eight times the instructions on its own
// thread, under the counter this test runs itself under, and the process's count holds the
// thread's.
func TestCountsTheWorkOfACall(t *testing.T) {
	// Not parallel: its parent half starts this binary again under QEMU, and the child's windows
	// read one process's threads.
	if !Child() {
		Run(t, "^TestCountsTheWorkOfACall$")
		return
	}
	spin := func(n int) func() {
		return func() {
			x := uint64(1)
			for range n {
				x = x*6364136223846793005 + 1442695040888963407
			}
			sink = x
		}
	}
	small, large := Count(t, spin(1_000_000)), Count(t, spin(8_000_000))
	ratio := float64(large.Thread) / float64(small.Thread)
	t.Logf("1,000,000 steps: %d instructions on the thread (%d in all); 8,000,000 steps: %d (%d); %.2f times", small.Thread, small.All, large.Thread, large.All, ratio)
	if ratio < 7.5 || ratio > 8.5 {
		t.Fatalf("eight times the steps counted %.2f times the instructions, want 7.5 to 8.5", ratio)
	}
	for _, window := range []Window{small, large} {
		if window.All < window.Thread {
			t.Fatalf("the process counted %d instructions, fewer than the %d of the window's own thread", window.All, window.Thread)
		}
	}
}

var sink uint64
