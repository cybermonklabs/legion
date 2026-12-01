package checker

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCaptureMeasuresStartedProcesses(t *testing.T) {
	dir := t.TempDir()
	out := Capture(t.Context(), Command{Args: []string{"sh", "-c", "printf 'checked\\n'"}, Dir: dir})
	if out.Text != "checked\n" || out.Elapsed == nil || *out.Elapsed <= 0 || out.Incomplete() {
		t.Fatalf("capture: %+v", out)
	}
	out = Capture(t.Context(), Command{Args: []string{filepath.Join(dir, "not-a-checker")}, Dir: dir})
	if !out.Incomplete() || out.Elapsed != nil {
		t.Fatalf("missing checker: %+v", out)
	}
}

// A checker's CPU time holds what its children used once it waited for them, and a checker that
// waits on nothing but the clock uses next to none: the CPU time splits a check's time into work
// and waiting.
func TestCaptureMeasuresCPUTimeWithTheChildrenWaitedFor(t *testing.T) {
	const busy = `i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done`
	worked := Capture(t.Context(), Command{Args: []string{"sh", "-c", "sh -c '" + busy + "'; wait"}})
	slept := Capture(t.Context(), Command{Args: []string{"sh", "-c", "sleep 0.5"}})
	if worked.CPU == nil || slept.CPU == nil || *worked.CPU < 100*time.Millisecond || *slept.CPU > 100*time.Millisecond || *slept.Elapsed < 500*time.Millisecond {
		t.Fatalf("worked: cpu %v of %v; slept: cpu %v of %v", worked.CPU, worked.Elapsed, slept.CPU, slept.Elapsed)
	}
	if missing := Capture(t.Context(), Command{Args: []string{filepath.Join(t.TempDir(), "not-a-checker")}}); missing.CPU != nil {
		t.Fatalf("a checker that never started has CPU %v", *missing.CPU)
	}
}

// A wait that fails leaves no process state, so Capture reads no CPU and keeps the wait's error as
// the problem. With SIGCHLD ignored the kernel reaps the child itself, and the wait finds none; the
// test runs in a process of its own so that no other test loses its children's exit status.
func TestCaptureKeepsAFailedWaitAsTheProblem(t *testing.T) {
	if os.Getenv("CHECKER_TEST_FAILED_WAIT") == "1" {
		signal.Ignore(syscall.SIGCHLD)
		out := Capture(t.Context(), Command{Args: []string{"true"}})
		if out.CPU != nil || out.Code != -1 || !strings.Contains(out.Problem, "no child processes") || out.Elapsed == nil {
			t.Fatalf("failed wait: %+v", out)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCaptureKeepsAFailedWaitAsTheProblem$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CHECKER_TEST_FAILED_WAIT=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

func TestCaptureStderrAndUTF8(t *testing.T) {
	for _, tc := range []struct {
		name, script, stdout, stderr, problem string
		split                                 bool
	}{
		{"combined", "printf a; printf b >&2", "ab", "", "", false},
		{"split", "printf a; printf b >&2", "a", "b", "", true},
		{"invalid stdout", `printf '\377'`, "", "", "checker output is not UTF-8", false},
		{"invalid stderr", `printf valid; printf '\377' >&2`, "", "", "checker output is not UTF-8", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := Capture(t.Context(), Command{Args: []string{"sh", "-c", tc.script}, SplitStderr: tc.split})
			if out.Text != tc.stdout || out.Stderr != tc.stderr || out.Problem != tc.problem || out.Elapsed == nil || out.Code != 0 {
				t.Fatalf("capture: %+v", out)
			}
		})
	}
}

func TestCaptureTimeout(t *testing.T) {
	out := Capture(t.Context(), Command{Args: []string{"sh", "-c", "exec sleep 30"}, Timeout: 20 * time.Millisecond})
	if out.Problem != "timed out after 0.02s" || out.Elapsed == nil || !out.Incomplete() || !out.TimedOut() || out.Timeout != 20*time.Millisecond {
		t.Fatalf("timeout: %+v", out)
	}
}

// A command that its own timeout stopped is the one Capture records a timeout for: the problem
// text decides nothing, so a checker that writes a timeout of its own is not one.
func TestTimedOutReadsTheRecordedTimeout(t *testing.T) {
	if (Output{Problem: TimedOutAfter(30 * time.Second), Code: -1}).TimedOut() {
		t.Fatal("an output with no timeout of its own reads as timed out")
	}
	if !(Output{Problem: TimedOutAfter(time.Second), Timeout: time.Second, Code: -1}).TimedOut() {
		t.Fatal("a recorded timeout does not read as one")
	}
}

func TestCaptureCancellationStopsLiveProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	result := make(chan Output, 1)
	go func() {
		result <- Capture(ctx, Command{Args: []string{"sh", "-c", `sleep 30 & printf '%s\n' "$!" > ready; wait`}, Dir: dir, Timeout: 10 * time.Second})
	}()
	pid := 0
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for pid == 0 {
		select {
		case out := <-result:
			t.Fatalf("checker ended before cancellation: %+v", out)
		case <-deadline.C:
			t.Fatal("checker did not announce its child")
		case <-tick.C:
			data, _ := os.ReadFile(ready)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case out := <-result:
		if out.Problem != "interrupted" || out.Elapsed == nil || out.TimedOut() || out.Timeout != 0 {
			t.Fatalf("cancellation: %+v", out)
		}
	case <-deadline.C:
		t.Fatal("checker did not stop")
	}
	// A killed descendant can remain a zombie until its new parent waits for it.
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		_, state, _ := strings.Cut(string(stat), ") ")
		if os.IsNotExist(err) || strings.HasPrefix(state, "Z ") {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("checker child %d survived: %s (%v)", pid, stat, err)
		case <-tick.C:
		}
	}
}

func TestCaptureDoesNotWaitOnOpenDescendantDescriptors(t *testing.T) {
	out := Capture(t.Context(), Command{Args: []string{"sh", "-c", `sleep 30 & printf '%s\n' "$!"`}, Timeout: 2 * time.Second})
	if pid, err := strconv.Atoi(strings.TrimSpace(out.Text)); err == nil {
		defer syscall.Kill(pid, syscall.SIGKILL)
	}
	if out.Incomplete() || out.Elapsed == nil || *out.Elapsed > 2*time.Second {
		t.Fatalf("capture waited on a descendant: %+v", out)
	}
}
