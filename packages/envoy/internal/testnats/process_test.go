//go:build unix

package testnats

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

const (
	processHelperTest         = "TestProcessHelper"
	processTestModeEnv        = "TESTNATS_PROCESS_TEST_MODE"
	processTestReleaseAddrEnv = "TESTNATS_PROCESS_TEST_RELEASE_ADDR"
	processRunnerLogEnv       = "TESTNATS_PROCESS_RUNNER_LOG"
)

// TestProcessHelper is the subprocess helper for process_test.go: it runs only when started by
// StartProcess with processTestModeEnv set and skips otherwise.
func TestProcessHelper(t *testing.T) {
	t.Parallel()
	mode := os.Getenv(processTestModeEnv)
	if mode == "" {
		t.Skip(processTestModeEnv + " is not set: this test is a helper for process_test.go")
	}
	switch mode {
	case "long-and-partial":
		fmt.Println(strings.Repeat("x", 80*1024))
		fmt.Println(ProcessReady + "after-long-line")
		AwaitStop()
		_, _ = fmt.Fprint(os.Stdout, "final-without-newline")
		os.Exit(0)
	case "exit-before-ready":
		_, _ = fmt.Fprint(os.Stdout, "exiting-before-ready-output")
		os.Exit(1)
	case "close-output-before-ready":
		fmt.Println("closing-output-before-ready")
		_ = os.Stdout.Close()
		_ = os.Stderr.Close()
		AwaitStop()
		os.Exit(0)
	case "grandchild-holds-output":
		addr := os.Getenv(processTestReleaseAddrEnv)
		gc := exec.Command(os.Args[0], "-test.run=^"+processHelperTest+"$", "-test.count=1", "-test.timeout=30s")
		gc.Env = append(os.Environ(), processTestModeEnv+"=grandchild-hold", processTestReleaseAddrEnv+"="+addr)
		gc.Stdout = os.Stdout
		gc.Stderr = os.Stderr
		if err := gc.Start(); err != nil {
			t.Fatalf("start grandchild: %v", err)
		}
		fmt.Println("partial-from-child")
		fmt.Println(ProcessReady + "with-grandchild")
		AwaitStop()
		os.Exit(0)
	case "grandchild-hold":
		conn, err := net.Dial("tcp", os.Getenv(processTestReleaseAddrEnv))
		if err != nil {
			os.Exit(2)
		}
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		os.Exit(0)
	case "fail-on-stop":
		fmt.Println(ProcessReady + "will-fail-on-stop")
		AwaitStop()
		time.Sleep(50 * time.Millisecond)
		fmt.Println("failing-on-stop-output")
		os.Exit(1)
	case "ready-and-wait":
		fmt.Println(ProcessReady + "ready-from-helper")
		AwaitStop()
		os.Exit(0)
	default:
		t.Fatalf("unknown process test mode %q", mode)
	}
}

func runStartProcessExpectFatal(t *testing.T, mode string) string {
	t.Helper()
	rec := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		StartProcess(rec, os.Args[0], processHelperTest, processTestModeEnv+"="+mode)
	}()
	<-done
	if rec.message == "" {
		t.Fatalf("StartProcess(%q) succeeded, want fatal failure", mode)
	}
	return rec.message
}

// StartProcess captures output lines longer than bufio.Scanner's 64 KiB token limit and a final
// line with no trailing newline.
func TestStartProcessCapturesLongAndPartialLines(t *testing.T) {
	t.Parallel()
	p, answer := StartProcess(t, os.Args[0], processHelperTest, processTestModeEnv+"=long-and-partial")
	if answer != "after-long-line" {
		t.Fatalf("ready answer = %q, want %q", answer, "after-long-line")
	}
	p.Stop(t)
	got := p.output.String()
	wantLong := strings.Repeat("x", 80*1024)
	if !strings.Contains(got, wantLong) {
		t.Fatalf("captured output (%d bytes) did not contain the 80 KiB line", len(got))
	}
	if !strings.HasSuffix(got, "final-without-newline") {
		tail := got
		if len(tail) > 80 {
			tail = tail[len(tail)-80:]
		}
		t.Fatalf("captured output did not end with partial final line; tail = %q", tail)
	}
}

// StartProcess fails naming the helper, its real exit status, and its captured output when the
// child exits before printing ProcessReady.
func TestStartProcessFailsWhenChildExitsBeforeReady(t *testing.T) {
	t.Parallel()
	msg := runStartProcessExpectFatal(t, "exit-before-ready")
	if !strings.Contains(msg, "ended before it was ready") && !strings.Contains(msg, "closed its output before it was ready") {
		t.Fatalf("failure message %q does not report pre-ready exit/output close", msg)
	}
	for _, want := range []string{processHelperTest, "exit status 1", "exiting-before-ready-output"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("failure message %q does not contain %q", msg, want)
		}
	}
}

// StartProcess fails naming the helper and its captured output when the child closes stdout/stderr
// while staying alive before printing ProcessReady, and shuts the live child down cleanly.
func TestStartProcessFailsWhenChildClosesOutputBeforeReady(t *testing.T) {
	t.Parallel()
	msg := runStartProcessExpectFatal(t, "close-output-before-ready")
	for _, want := range []string{processHelperTest, "closed its output before it was ready (<nil>)", "closing-output-before-ready"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("failure message %q does not contain %q", msg, want)
		}
	}
}

// Stop reports a named "forcibly closed" failure with partial output when a grandchild keeps the
// output pipe write end open after the child exits.
func TestProcessStopFailsWhenGrandchildHoldsOutputOpen(t *testing.T) {
	t.Parallel()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for grandchild release: %v", err)
	}
	defer ln.Close()

	p, answer := StartProcess(t, os.Args[0], processHelperTest,
		processTestModeEnv+"=grandchild-holds-output",
		processTestReleaseAddrEnv+"="+ln.Addr().String(),
	)
	if answer != "with-grandchild" {
		t.Fatalf("ready answer = %q, want %q", answer, "with-grandchild")
	}

	if bound := boundOf(t); bound.bounded {
		_ = ln.(*net.TCPListener).SetDeadline(bound.end)
	}
	holdConn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept grandchild hold connection: %v", err)
	}
	defer func() {
		_, _ = holdConn.Write([]byte{1})
		_, _ = io.ReadAll(holdConn)
		_ = holdConn.Close()
	}()

	rec := &errorRecorder{TB: t}
	rec.endIn(400 * time.Millisecond)
	p.Stop(rec)

	errs := rec.recorded()
	if len(errs) != 1 {
		t.Fatalf("Stop recorded %d errors (%v), want 1", len(errs), errs)
	}
	for _, want := range []string{processHelperTest, "forcibly closed", "partial-from-child"} {
		if !strings.Contains(errs[0], want) {
			t.Fatalf("Stop error %q does not contain %q", errs[0], want)
		}
	}
}

// Overlapping and repeated Stop calls share one shutdown completion and report a failure once.
func TestProcessOverlappingStopReportsOnce(t *testing.T) {
	t.Parallel()
	p, answer := StartProcess(t, os.Args[0], processHelperTest, processTestModeEnv+"=fail-on-stop")
	if answer != "will-fail-on-stop" {
		t.Fatalf("ready answer = %q, want %q", answer, "will-fail-on-stop")
	}

	rec := &errorRecorder{TB: t}
	const callers = 4
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p.Stop(rec)
		}()
	}
	close(start)
	wg.Wait()
	// A subsequent Stop after completion must also not report again.
	p.Stop(rec)

	errs := rec.recorded()
	if len(errs) != 1 {
		t.Fatalf("overlapping Stop calls recorded %d errors (%v), want 1", len(errs), errs)
	}
	for _, want := range []string{processHelperTest, "failed to stop cleanly", "failing-on-stop-output"} {
		if !strings.Contains(errs[0], want) {
			t.Fatalf("Stop error %q does not contain %q", errs[0], want)
		}
	}
}

// StartProcess wraps the helper invocation through TESTNATS_PROCESS_RUNNER when set, passing
// `<helper> <binary> <helper args...>` with the helper's environment.
func TestStartProcessUsesProcessRunnerEnv(t *testing.T) {
	// Not parallel: t.Setenv mutates TESTNATS_PROCESS_RUNNER for the whole process, which concurrent StartProcess calls read.
	dir := t.TempDir()
	logPath := filepath.Join(dir, "runner-argv.txt")
	runnerPath := filepath.Join(dir, "runner.sh")
	script := "#!/bin/sh\nhelper=\"$1\"\nshift\nprintf '%s\\n' \"$helper\" >\"$" + processRunnerLogEnv + "\"\nprintf '%s\\n' \"$@\" >>\"$" + processRunnerLogEnv + "\"\nexec \"$@\"\n"
	if err := os.WriteFile(runnerPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write runner script: %v", err)
	}
	t.Setenv(processRunnerEnv, runnerPath)

	p, answer := StartProcess(t, os.Args[0], processHelperTest,
		processTestModeEnv+"=ready-and-wait",
		processRunnerLogEnv+"="+logPath,
	)
	if answer != "ready-from-helper" {
		t.Fatalf("ready answer = %q, want %q", answer, "ready-from-helper")
	}
	p.Stop(t)

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read runner argv log: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("runner logged %d args (%q), want 6", len(lines), lines)
	}
	wantPrefix := []string{
		processHelperTest,
		os.Args[0],
		"-test.run=^" + processHelperTest + "$",
		"-test.count=1",
		"-test.v",
	}
	for i, want := range wantPrefix {
		if lines[i] != want {
			t.Fatalf("runner arg[%d] = %q, want %q (all args: %q)", i, lines[i], want, lines)
		}
	}
	if !strings.HasPrefix(lines[5], "-test.timeout=") {
		t.Fatalf("runner arg[5] = %q, want -test.timeout=... prefix", lines[5])
	}
}
