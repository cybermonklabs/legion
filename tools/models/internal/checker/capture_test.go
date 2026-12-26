package checker

import (
	"context"
	"encoding/json"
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

type slowDeadline struct{ context.Context }

func (c slowDeadline) Deadline() (time.Time, bool) {
	time.Sleep(time.Second)
	return c.Context.Deadline()
}

func TestCaptureReportsADeadlineThatPassedBeforeTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		out := Capture(slowDeadline{context.Background()}, Command{
			Args:     []string{"sh", "-c", `touch "$1"`, "sh", marker},
			Timeout:  time.Hour,
			Deadline: time.Now().Add(500 * time.Millisecond),
		})
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("the checker ran after its deadline: stat = %v", err)
		}
		if out.Code != -1 || !out.TimedOut() || out.Timeout != time.Hour || !out.Started.IsZero() || out.Elapsed != nil {
			t.Fatalf("a deadline that passed before the start: %+v", out)
		}
	})
}

const waitedFor = `sh -c "$1"; read -r s < /proc/$$/stat; set -- $s; echo $((${14} + ${15})) $((${16} + ${17}))`

const spinFiveTicks = `while :; do read -r s < /proc/$$/stat; set -- $s; [ $((${14} + ${15})) -ge 5 ] && exit; done`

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

func TestCaptureCountsTheCPUOfTheChildrenWaitedFor(t *testing.T) {
	tick := clockTick(t)
	out := Capture(t.Context(), Command{Args: []string{"sh", "-c", waitedFor, "sh", spinFiveTicks}})
	var own, children int64
	if _, err := fmt.Sscan(out.Text, &own, &children); err != nil || out.Incomplete() || out.CPU == nil || children < 5 {
		t.Fatalf("checker: %+v (%v)", out, err)
	}
	if alone := time.Duration(own+2) * tick; *out.CPU <= alone {
		t.Fatalf("cpu %v, no more than the %v the shell alone could have used; /proc: own %d, children %d ticks", *out.CPU, alone, own, children)
	}
	if missing := Capture(t.Context(), Command{Args: []string{filepath.Join(t.TempDir(), "not-a-checker")}}); missing.CPU != nil {
		t.Fatalf("a checker that never started has CPU %v", *missing.CPU)
	}
}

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

func TestTimedOutReadsTheRecordedTimeout(t *testing.T) {
	if (Output{Problem: TimedOutAfter(30 * time.Second), Code: -1}).TimedOut() {
		t.Fatal("an output with no timeout of its own reads as timed out")
	}
	if !(Output{Problem: TimedOutAfter(time.Second), Timeout: time.Second, Code: -1}).TimedOut() {
		t.Fatal("a recorded timeout does not read as one")
	}
}

func TestCaptureCancellationStopsLiveProcessGroup(t *testing.T) {
	listener, exe := captureHolder(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan Output, 1)
	go func() {
		result <- Capture(ctx, Command{
			Args: []string{"sh", "-c", `"$1" -test.run='^TestCaptureOutputHolder$' & wait`, "sh", exe},
		})
	}()
	conn := acceptCaptureHolder(t, listener)
	defer conn.Close()
	cancel()
	select {
	case out := <-result:
		if out.Problem != Interrupted || out.Elapsed == nil || out.TimedOut() || out.Timeout != 0 {
			t.Fatalf("cancellation: %+v", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("checker did not stop")
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("checker descendant did not exit: read %d bytes, %v", n, err)
	}
}

const captureHolderAddr = "LEGION_CHECKER_TEST_OUTPUT_HOLDER"

func TestCaptureOutputHolder(t *testing.T) {
	if addr := os.Getenv(captureHolderAddr); addr != "" {
		conn, err := net.Dial("tcp4", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}
	}
}

func captureHolder(t *testing.T) (*net.TCPListener, string) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(captureHolderAddr, listener.Addr().String())
	return listener, exe
}

func acceptCaptureHolder(t *testing.T, listener *net.TCPListener) net.Conn {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("descendant did not connect: %v", err)
	}
	return conn
}

func TestCaptureDoesNotWaitOnOpenDescendantDescriptors(t *testing.T) {
	listener, exe := captureHolder(t)

	result := make(chan Output, 1)
	go func() {
		result <- Capture(t.Context(), Command{
			Args: []string{"sh", "-c", `"$1" -test.run='^TestCaptureOutputHolder$' &
printf 'checker finished\n'`, "sh", exe},
		})
	}()
	conn := acceptCaptureHolder(t, listener)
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

func TestCaptureRetainsLiveOutputAcrossCancellation(t *testing.T) {
	listener, exe := captureHolder(t)
	retained := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan Output, 1)
	go func() {
		result <- Capture(ctx, Command{
			Args:      []string{"sh", "-c", `printf 'before cancel\n'; printf 'before cancel stderr\n' >&2; "$1" -test.run='^TestCaptureOutputHolder$' & wait`, "sh", exe},
			RetainDir: retained,
		})
	}()
	conn := acceptCaptureHolder(t, listener)
	defer conn.Close()
	dirs, err := filepath.Glob(filepath.Join(retained, "checker-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("retained commands: %v, %v", dirs, err)
	}
	path := filepath.Join(dirs[0], "stdout-stderr.raw")
	want := "before cancel\nbefore cancel stderr\n"
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("output while the child runs: %q, %v", data, err)
	}
	cancel()
	out := <-result
	if out.Text != want || out.Problem != Interrupted || out.Elapsed == nil || out.CPU == nil {
		t.Fatalf("cancelled output: %+v", out)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("descendant did not end: %d, %v", n, err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("retained cancelled output: %q, %v", data, err)
	}
	file, err := os.Open(filepath.Join(dirs[0], "lifecycle.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var events []string
	decoder := json.NewDecoder(file)
	for {
		var event struct {
			Event   string
			Problem string
			CPU     *time.Duration
		}
		if err := decoder.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		events = append(events, event.Event)
		if event.Event == "end" && (event.Problem != Interrupted || event.CPU == nil) {
			t.Fatalf("terminal evidence: %+v", event)
		}
	}
	if strings.Join(events, ",") != "requested,start,cancel,end" {
		t.Fatalf("lifecycle events: %v", events)
	}
}

func TestCaptureRetainsSplitAndInvalidOutput(t *testing.T) {
	for _, tc := range []struct {
		name, script, stdout, stderr, problem string
	}{
		{"split", "printf a; printf b >&2", "a", "b", ""},
		{"invalid", `printf '\377'; printf b >&2`, "\xff", "b", "checker output is not UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retained := t.TempDir()
			input := filepath.Join(t.TempDir(), "source.qnt")
			if err := os.WriteFile(input, []byte("exact input\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out := Capture(t.Context(), Command{
				Args:      []string{"sh", "-c", tc.script},
				RetainDir: retained, SplitStderr: true, Inputs: []string{input},
			})
			if out.Problem != tc.problem || out.Code != 0 {
				t.Fatalf("capture: %+v", out)
			}
			dirs, err := filepath.Glob(filepath.Join(retained, "checker-*"))
			if err != nil || len(dirs) != 1 {
				t.Fatalf("retained commands: %v, %v", dirs, err)
			}
			for name, want := range map[string]string{
				"stdout.raw": tc.stdout, "stderr.raw": tc.stderr, "input-0-source.qnt": "exact input\n",
			} {
				data, err := os.ReadFile(filepath.Join(dirs[0], name))
				if err != nil || string(data) != want {
					t.Errorf("%s: %q, %v", name, data, err)
				}
			}
			if tc.problem == "" && (out.Text != tc.stdout || out.Stderr != tc.stderr) {
				t.Fatalf("completed output: %+v", out)
			}
		})
	}
}

func TestCaptureRetainsACommandThatCannotStart(t *testing.T) {
	retained := t.TempDir()
	command := Command{Args: []string{filepath.Join(t.TempDir(), "missing")}, RetainDir: retained}
	out := Capture(t.Context(), command)
	if !out.Incomplete() || !out.Started.IsZero() || out.Elapsed != nil || out.CPU != nil {
		t.Fatalf("unstarted command: %+v", out)
	}
	dirs, err := filepath.Glob(filepath.Join(retained, "checker-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("retained commands: %v, %v", dirs, err)
	}
	data, err := os.ReadFile(filepath.Join(dirs[0], "command.json"))
	var got Command
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &got); err != nil || len(got.Args) != 1 || got.Args[0] != command.Args[0] {
		t.Fatalf("command identity: %+v, %v", got, err)
	}
	data, err = os.ReadFile(filepath.Join(dirs[0], "lifecycle.jsonl"))
	if err != nil || !strings.Contains(string(data), `"Event":"end"`) || strings.Contains(string(data), `"Event":"start"`) {
		t.Fatalf("unstarted lifecycle: %s, %v", data, err)
	}
}

func TestCaptureRetentionParent(t *testing.T) {
	retained := os.Getenv("LEGION_CHECKER_TEST_RETAIN_DIR")
	if retained == "" {
		return
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]int{"pid": os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retained, "parent.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment()
	delete(env, "TESTBRIDGE_TEST_ONLY")
	delete(env, "LEGION_CHECKER_TEST_RETAIN_DIR")
	out := Capture(ctx, Command{
		Args:      []string{"sh", "-c", `printf 'parent-before-cancel\n'; printf 'parent-before-cancel-stderr\n' >&2; "$1" -test.run='^TestCaptureRetentionDescendant$' & wait`, "sh", exe},
		RetainDir: retained, SplitStderr: true, Env: env,
	})
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureRetentionDescendant(t *testing.T) {
	addr := os.Getenv("LEGION_CHECKER_TEST_RETAIN_ADDR")
	if addr == "" {
		return
	}
	conn, err := net.Dial("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintln(os.Stdout, "descendant-before-cancel")
	fmt.Fprintln(os.Stderr, "descendant-before-cancel-stderr")
	if err := json.NewEncoder(conn).Encode(map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	var marker [1]byte
	if _, err := io.ReadFull(conn, marker[:]); err == nil {
		fmt.Fprintln(os.Stdout, "forbidden-after-parent")
		fmt.Fprintln(conn, "forbidden-after-parent")
	}
}
