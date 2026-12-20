// Package insncounttest counts the instructions a test's call executes, for the tests in this
// module that hold a call's work to a growth bound where a busy machine must not move the reading.
// A clock, wall or CPU, stretches with the load beside it; the number of instructions the same
// work executes stays nearly the same. Not exactly: the runtime's sysmon preempts a goroutine that
// has run 10 ms of wall time, a locked one included, and that path runs on the counted thread, so
// a slower machine adds a little to a long window.
//
// The count comes from QEMU's user mode with the insnwin plugin (//bazel/qemu): QEMU translates
// the guest's code and the plugin adds each translated block's instruction count to its thread's
// counter as the block starts. A test asks for it in two halves. Its first half, run by go test,
// calls Run, which starts the test's own binary again under QEMU with the plugin, the tests
// matching a -test.run pattern selected, and fails the test with the child's failure. Its second
// half runs in that child (Child reports it) and measures each call with Count, which marks the
// call's start and end on the calling thread and reads that window's count from the plugin's log.
// Run fixes what else would differ from run to run: the child's GOMAXPROCS, so the host's CPU
// count does not change the run, and QEMU's random seed (-seed 1), from which the guest's
// AT_RANDOM, and so Go's map hashing, is drawn.
//
// The counter is named by two variables: LEGION_TEST_QEMU, the qemu-user of the machine's own
// architecture, and LEGION_TEST_INSNWIN, the plugin. A Bazel test gets them from the qemu_counter
// tool (bazel/tools/defs.bzl); a remote test's pod is to get them from its runner, at the
// checkout's pins (theorem-labs/agent-infra#13936). A test that cannot find either, or whose
// plugin does not load, fails: it does not skip, and nothing here falls back to a clock.
//
// Every target that runs a counted test sets race = "off" and tools = ["qemu_counter"]. A race
// build's instrumentation would be counted, and on arm64 ThreadSanitizer refuses qemu-aarch64's
// 39-bit address space at start (FATAL: ThreadSanitizer: unsupported VMA range).
package insncounttest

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
	"testing"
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

// childProcs is the child's GOMAXPROCS, whatever the host's CPU count.
const childProcs = "2"

// Window is one counted call: the instructions the call's own thread executed between its marks,
// and those every thread of the process executed in that time, the call's thread included.
type Window struct {
	Thread uint64
	All    uint64
}

// Child reports whether this process is a child Run started under the counter.
func Child() bool { return os.Getenv(logVariable) != "" }

// Run starts this test binary again under the counter, with -test.run run, and fails t when the
// counter is not named or not there, when the plugin does not load, when the child fails, runs no
// test or skips one, or when the child counted no window. It logs the child's whole output to t,
// so a failure the child reports is in t's output with its own words.
func Run(t *testing.T, run string) {
	t.Helper()
	qemu, plugin := counter(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("find this test binary to run it under the counter: %v", err)
	}
	log := t.TempDir() + "/insnwin.log"
	args := []string{"-U", "LD_LIBRARY_PATH", "-seed", "1", "-cpu", "max", "-plugin", plugin, "-d", "plugin", "-D", log,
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
	// of the child's environment. A later entry of a name wins, so the child's GOMAXPROCS is
	// childProcs.
	command.Env = append(os.Environ(), logVariable+"="+log, "GOMAXPROCS="+childProcs)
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
	if strings.Contains(string(output), "--- SKIP:") {
		t.Fatalf("the counted run of %s skipped a test: what a skipped test would have counted is not checked", run)
	}
	if !strings.Contains(string(written), " thread=") {
		t.Fatalf("the counted run of %s counted no window", run)
	}
}

// counter answers the two programs the variables name, or fails t.
func counter(t *testing.T) (qemu, plugin string) {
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

// Count runs call in a counted window (runWindow) and answers the window's count from the plugin's
// log. It runs only in a child Run started, and fails t elsewhere, or when the log holds no count
// for the window. call must do its work on its own goroutine for Thread to count it; All counts
// every thread.
func Count(t *testing.T, call func()) Window {
	t.Helper()
	log := os.Getenv(logVariable)
	if log == "" {
		t.Fatalf("insncounttest.Count counts only in a child that insncounttest.Run started under the counter")
	}
	id := windows.Add(1)
	runWindow(id, call)
	counted, err := readWindow(log, id)
	if err != nil {
		t.Fatalf("count window %d: %v", id, err)
	}
	return counted
}

// runWindow runs call on the calling goroutine, locked to its OS thread, between the marks of
// window id, with the garbage collector collected before and held off inside until the window has
// allocated windowHeadroom. Each restore is deferred, so a call that panics or ends its test
// leaves the thread, the collector and the memory limit as they were.
func runWindow(id uint64, call func()) {
	runtime.GC()
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(inUse() + windowHeadroom))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	mark(id, 0)
	call()
	mark(id, 1)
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
