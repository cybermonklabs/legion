package checker

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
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

func TestCaptureStopsACommandAtItsDeadline(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "checker-ready")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	ready, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	watchdog, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	latest, _ := watchdog.Deadline()
	if err := ready.SetReadDeadline(latest); err != nil {
		t.Fatal(err)
	}

	command := Command{
		Args:     []string{"sh", "-c", `printf x > "$1"; exec sleep 600`, "sh", gate},
		Timeout:  time.Hour,
		Deadline: time.Now().Add(time.Minute),
	}
	// Trigger the selected command deadline after the real child has started.
	deadline, expire := context.WithCancel(watchdog)
	defer expire()
	observed := make(chan time.Time, 1)
	ended := make(chan struct{})
	var out Output
	go func() {
		defer close(ended)
		out = captureWithDeadline(watchdog, command, func(_ context.Context, end time.Time) (context.Context, context.CancelFunc) {
			observed <- end
			return deadline, expire
		})
	}()
	defer func() {
		stop()
		<-ended
	}()

	var marker [1]byte
	if _, err := io.ReadFull(ready, marker[:]); err != nil || marker[0] != 'x' {
		t.Fatalf("checker did not acknowledge startup: %v", err)
	}
	select {
	case got := <-observed:
		if !got.Equal(command.Deadline) {
			t.Errorf("scheduled deadline %v, want the explicit deadline %v", got, command.Deadline)
		}
	default:
		t.Error("checker started without scheduling the command deadline")
	}
	expire()
	<-ended
	if out.Problem != "timed out after 3600s" || out.Timeout != time.Hour || !out.TimedOut() || out.Started.IsZero() {
		t.Fatalf("a deadline that ends a running child: %+v", out)
	}
}

// slowDeadline is a context whose Deadline takes a second: context.WithDeadline asks for it when
// Capture makes the command's context, so on the fake clock the command's own deadline passes
// after Capture took it and before exec's Start, which then refuses the command.
type slowDeadline struct{ context.Context }

func (c slowDeadline) Deadline() (time.Time, bool) {
	time.Sleep(time.Second)
	return c.Context.Deadline()
}

// A command whose deadline passes while Capture prepares its start, so that exec's Start refuses
// it, reports the deadline as a command whose deadline had already passed does: its Timeout, the
// bound the deadline closes, and no start.
func TestCaptureReportsADeadlineThatPassedBeforeTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := Capture(slowDeadline{context.Background()}, Command{Args: []string{"true"}, Timeout: time.Hour, Deadline: time.Now().Add(500 * time.Millisecond)})
		if out.Code != -1 || out.Problem != "timed out after 3600s" || !out.TimedOut() || out.Timeout != time.Hour || !out.Started.IsZero() || out.Elapsed != nil {
			t.Fatalf("a deadline that passed before the start: %+v", out)
		}
	})
}

// waitedFor is a shell that runs its first argument as a child, waits for it, and prints from /proc
// the clock ticks of CPU the kernel charged to the shell itself and to the children it waited for.
const waitedFor = `sh -c "$1"; read -r s < /proc/$$/stat; set -- $s; echo $((${14} + ${15})) $((${16} + ${17}))`

// spinFiveTicks spins until the kernel has charged it five clock ticks of CPU, however fast the
// host is.
const spinFiveTicks = `while :; do read -r s < /proc/$$/stat; set -- $s; [ $((${14} + ${15})) -ge 5 ] && exit; done`

// clockTick is the unit of the CPU times /proc gives.
func clockTick(t *testing.T) time.Duration {
	t.Helper()
	hz, err := exec.Command("getconf", "CLK_TCK").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(hz)))
	if err != nil || n <= 0 {
		t.Fatalf("CLK_TCK %q: %v", hz, err)
	}
	return time.Second / time.Duration(n)
}

// A checker's CPU time holds what the children it waited for used: more than the checker alone
// could have used.
func TestCaptureCountsTheCPUOfTheChildrenWaitedFor(t *testing.T) {
	tick := clockTick(t)
	out := Capture(t.Context(), Command{Args: []string{"sh", "-c", waitedFor, "sh", spinFiveTicks}})
	var own, children int64
	if _, err := fmt.Sscan(out.Text, &own, &children); err != nil || out.Incomplete() || out.CPU == nil || children < 5 {
		t.Fatalf("checker: %+v (%v)", out, err)
	}
	// /proc rounds down, and the shell did next to nothing after it read its own ticks, so alone it
	// used less than own+2 of them; with its child it used at least own+5.
	if alone := time.Duration(own+2) * tick; *out.CPU <= alone {
		t.Fatalf("cpu %v, no more than the %v the shell alone could have used; /proc: own %d, children %d ticks", *out.CPU, alone, own, children)
	}
	if missing := Capture(t.Context(), Command{Args: []string{filepath.Join(t.TempDir(), "not-a-checker")}}); missing.CPU != nil {
		t.Fatalf("a checker that never started has CPU %v", *missing.CPU)
	}
}

// A wait that fails leaves no process state, so Capture reads no CPU and keeps the wait's error as
// the problem. With SIGCHLD ignored the kernel reaps the child itself, and the wait finds none; the
// test runs in a process of its own so that no other test loses its children's exit status. It pins
// no errno, only that the problem is the wait's own syscall error ("wait: ..." or "waitid: ..."):
// Linux gives ECHILD, and gVisor at times ESRCH.
func TestCaptureKeepsAFailedWaitAsTheProblem(t *testing.T) {
	if os.Getenv("CHECKER_TEST_FAILED_WAIT") == "1" {
		signal.Ignore(syscall.SIGCHLD)
		out := Capture(t.Context(), Command{Args: []string{"true"}})
		call, errno, _ := strings.Cut(out.Problem, ": ")
		if out.CPU != nil || out.Code != -1 || !strings.HasPrefix(call, "wait") || errno == "" || out.Elapsed == nil {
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
	if out.Problem != "timed out after 0.02s" || !out.Incomplete() || !out.TimedOut() || out.Timeout != 20*time.Millisecond {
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
	const holder = "LEGION_CHECKER_TEST_OUTPUT_HOLDER"
	if addr := os.Getenv(holder); addr != "" {
		conn, err := net.Dial("tcp4", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}
		return
	}

	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(holder, listener.Addr().String())

	// The checker exits, but its descendant retains stdout and stderr until we close the
	// connection after Capture returns. The test checks the result, not how fast it arrives.
	result := make(chan Output, 1)
	go func() {
		result <- Capture(t.Context(), Command{
			Args: []string{"sh", "-c", `"$1" -test.run='^TestCaptureDoesNotWaitOnOpenDescendantDescriptors$' &
printf 'checker finished\n'`, "sh", exe},
		})
	}()
	if err := listener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("descendant did not connect: %v", err)
	}
	defer conn.Close()

	select {
	case out := <-result:
		if out.Incomplete() || out.Code != 0 || out.Text != "checker finished\n" {
			t.Fatalf("checker did not finish independently of its descendant: %+v", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Capture did not return while the descendant held its output open")
	}
}
