// Package insncount counts the instructions a test's call executes, for the tests in this module
// that hold a call's work to a growth bound where a busy machine must not move the reading. A
// clock, wall or CPU, stretches with the load beside it; the number of instructions the same work
// executes does not.
//
// The count comes from QEMU's user mode with the insnwin plugin (//bazel/qemu): QEMU translates
// the guest's code and the plugin adds each translated block's instruction count to its thread's
// counter as the block starts. A test asks for it in two halves. Its first half, run by go test,
// calls Run, which starts the test's own binary again under QEMU with the plugin, the tests
// matching a -test.run pattern selected, and fails the test with the child's failure. Its second
// half runs in that child (Child reports it) and measures each call with Count, which marks the
// call's start and end on the calling thread and reads that window's count from the plugin's log.
//
// The counter is named by two variables, which a Bazel test gets from the qemu_counter tool
// (bazel/tools/defs.bzl) and a remote test's pod from its runner: LEGION_TEST_QEMU, the qemu-user
// of the machine's own architecture, and LEGION_TEST_INSNWIN, the plugin. A test that cannot find
// either, or whose plugin does not load, fails: it does not skip, and nothing here falls back to a
// clock.
package insncount

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// QEMUVariable names the qemu-user program of the machine's own architecture: qemu-x86_64 on
	// x86_64, qemu-aarch64 on arm64.
	QEMUVariable = "LEGION_TEST_QEMU"
	// PluginVariable names the insnwin plugin, a shared library QEMU loads (-plugin).
	PluginVariable = "LEGION_TEST_INSNWIN"
	// logVariable names, in a child Run started, the file the plugin writes each window's count to
	// (QEMU's -D). Its presence is what makes the process a child.
	logVariable = "LEGION_INSNCOUNT_LOG"
)

// childWait is how much of the parent's time Run keeps back from the child's -test.timeout, so the
// child's own timeout panic, which names the test that ran out, ends it before the parent's does.
const childWait = time.Minute

// T is what Run and Count need of a test: *testing.T is one.
type T interface {
	Helper()
	Logf(format string, args ...any)
	Fatalf(format string, args ...any)
	TempDir() string
	Deadline() (time.Time, bool)
}

// Window is one counted call: the instructions the call's own thread executed between its marks,
// and those every thread of the process executed in that time, the call's thread included.
type Window struct {
	Thread uint64
	All    uint64
}

// Others is the instructions the process's other threads executed while the window was open.
func (w Window) Others() uint64 { return w.All - w.Thread }

// Child reports whether this process is a child Run started under the counter.
func Child() bool { return os.Getenv(logVariable) != "" }

// Run starts this test binary again under the counter, with -test.run run, and fails t when the
// counter is not named or not there, when the plugin does not load, when the child fails or runs
// no test, or when the child counted no window. It logs the child's whole output to t, so a
// failure the child reports is in t's output with its own words.
func Run(t T, run string) {
	t.Helper()
	qemu, plugin := counter(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("find this test binary to run it under the counter: %v", err)
	}
	log := t.TempDir() + "/insnwin.log"
	args := []string{"-U", "LD_LIBRARY_PATH", "-cpu", "max", "-plugin", plugin, "-d", "plugin", "-D", log,
		binary, "-test.run", run, "-test.count=1", "-test.v"}
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		args = append(args, "-test.timeout", max(time.Until(deadline)-childWait, time.Second).String())
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	command := exec.CommandContext(ctx, qemu, args...)
	// QEMU's own libraries (the wrapper's LD_LIBRARY_PATH) stay QEMU's: -U keeps the variable out
	// of the child's environment.
	command.Env = append(os.Environ(), logVariable+"="+log)
	output, err := command.CombinedOutput()
	t.Logf("the counted run of %s under %s with %s:\n%s", run, qemu, plugin, output)
	written, readErr := os.ReadFile(log)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatalf("read the counter's log %s: %v", log, readErr)
	}
	if !strings.Contains(string(written), "insnwin: installed\n") {
		t.Fatalf("the insnwin plugin %s did not load into %s (%v): the count has no other source", plugin, qemu, err)
	}
	if err != nil {
		t.Fatalf("the counted run of %s failed under %s: %v", run, qemu, err)
	}
	if strings.Contains(string(output), "testing: warning: no tests to run") {
		t.Fatalf("the counted run of %s ran no test", run)
	}
	if !strings.Contains(string(written), " thread=") {
		t.Fatalf("the counted run of %s counted no window", run)
	}
}

// counter answers the two programs the variables name, or fails t.
func counter(t T) (qemu, plugin string) {
	t.Helper()
	for _, named := range []struct {
		variable string
		path     *string
	}{{QEMUVariable, &qemu}, {PluginVariable, &plugin}} {
		*named.path = os.Getenv(named.variable)
		if *named.path == "" {
			t.Fatalf("%s is unset: this test counts instructions under QEMU with the insnwin plugin, named by %s and %s (the qemu_counter tool), and has no other measure",
				named.variable, QEMUVariable, PluginVariable)
		}
		if _, err := os.Stat(*named.path); err != nil {
			t.Fatalf("%s names %s, which is not there: %v", named.variable, *named.path, err)
		}
	}
	return qemu, plugin
}

var windows atomic.Uint64

// windowHeadroom is how much a window may allocate before the collector runs inside it. A save
// that grows linearly allocates far less, so its count holds no collection; a save whose
// allocation grows with the square of its input is collected once it reaches this, rather than
// taking the process's memory, and its count then holds that collection too.
const windowHeadroom = 2 << 30

// Count runs call on the calling goroutine, locked to its OS thread, between a start and an end
// mark on that thread, with the garbage collector collected before and held off inside until the
// window has allocated windowHeadroom, and answers the window's count from the plugin's log. It
// runs only in a child Run started, and fails t elsewhere, or when the log holds no count for the
// window. call must do its work on its own goroutine for Thread to count it; All counts every
// thread.
func Count(t T, call func()) Window {
	t.Helper()
	log := os.Getenv(logVariable)
	if log == "" {
		t.Fatalf("insncount.Count counts only in a child that insncount.Run started under the counter")
	}
	id := windows.Add(1)
	runtime.GC()
	collection := debug.SetGCPercent(-1)
	limit := debug.SetMemoryLimit(inUse() + windowHeadroom)
	runtime.LockOSThread()
	mark(id, 0)
	call()
	mark(id, 1)
	runtime.UnlockOSThread()
	debug.SetMemoryLimit(limit)
	debug.SetGCPercent(collection)
	window, err := readWindow(log, id)
	if err != nil {
		t.Fatalf("count window %d: %v", id, err)
	}
	return window
}

// inUse is the memory the runtime's memory limit is held against: all it has mapped, less what it
// has given back to the operating system.
func inUse() int64 {
	samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(samples)
	return int64(samples[0].Value.Uint64() - samples[1].Value.Uint64())
}

// readWindow answers the count the plugin wrote for window id. The plugin writes it as the end
// mark's system call returns, through QEMU's log, which flushes each line.
func readWindow(log string, id uint64) (Window, error) {
	file, err := os.Open(log)
	if err != nil {
		return Window{}, fmt.Errorf("open the counter's log: %w", err)
	}
	defer file.Close()
	prefix := fmt.Sprintf("insnwin: id=%d ", id)
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		fields := map[string]string{}
		for _, field := range strings.Fields(strings.TrimPrefix(line, "insnwin: ")) {
			if name, value, ok := strings.Cut(field, "="); ok {
				fields[name] = value
			}
		}
		thread, threadErr := strconv.ParseUint(fields["thread"], 10, 64)
		all, allErr := strconv.ParseUint(fields["all"], 10, 64)
		if threadErr != nil || allErr != nil {
			return Window{}, fmt.Errorf("the counter wrote %q", line)
		}
		return Window{Thread: thread, All: all}, nil
	}
	if err := lines.Err(); err != nil {
		return Window{}, fmt.Errorf("read the counter's log: %w", err)
	}
	return Window{}, errors.New("the counter's log holds no count for it: this process does not run under the insnwin plugin")
}
