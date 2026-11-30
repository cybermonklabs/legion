package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runOK(t *testing.T, c Command) CommandResult {
	t.Helper()
	r, err := RunCommand(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Incomplete != "" {
		t.Fatalf("RunCommand(%+v) is incomplete: %s", c, r.Incomplete)
	}
	return r
}

func TestRunCommandRunsArgsInDirWithExactEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("QUALITY_RUN_INHERITED", "leaked")
	r := runOK(t, Command{ID: "env", Dir: dir, Args: []string{"sh", "-c", `pwd; echo "[$QUALITY_RUN_INHERITED][$ONLY]"; echo err >&2; exit 3`}, Env: []string{"ONLY=this", "PATH=" + os.Getenv("PATH")}})
	if r.ExitCode != 3 {
		t.Fatalf("exit %d, want 3", r.ExitCode)
	}
	want := dir + "\n[][this]\n"
	if r.Stdout != want || r.Stderr != "err\n" {
		t.Fatalf("stdout %q stderr %q, want %q and err", r.Stdout, r.Stderr, want)
	}
	if r.Started.IsZero() || r.Finished.Before(r.Started) {
		t.Fatalf("started %v finished %v", r.Started, r.Finished)
	}
}

func TestRunCommandNilEnvInheritsThisProcess(t *testing.T) {
	t.Setenv("QUALITY_RUN_INHERITED", "kept")
	r := runOK(t, Command{ID: "inherit", Args: []string{"sh", "-c", `echo "$QUALITY_RUN_INHERITED"`}})
	if r.Stdout != "kept\n" {
		t.Fatalf("stdout %q, want kept", r.Stdout)
	}
}

// GitHub's shells: `bash` is bash --noprofile --norc -eo pipefail {0}; an unspecified shell is
// bash -e {0}, which has no pipefail; sh is sh -e {0}; and any other is a template holding {0}.
func TestRunCommandShellsAreGitHubs(t *testing.T) {
	for _, c := range []struct {
		shell string
		want  int
	}{
		{"bash", 1},
		{"", 0},
		{"sh", 0},
		{"bash --noprofile --norc -eo pipefail {0}", 1},
	} {
		r := runOK(t, Command{ID: "pipefail", Shell: c.shell, Body: "false | true\n"})
		if r.ExitCode != c.want {
			t.Errorf("shell %q: `false | true` exited %d, want %d", c.shell, r.ExitCode, c.want)
		}
	}
	// -e: a failing command stops the script.
	r := runOK(t, Command{ID: "errexit", Shell: "bash", Body: "false\necho after\n"})
	if r.ExitCode != 1 || r.Stdout != "" {
		t.Fatalf("errexit: exit %d stdout %q", r.ExitCode, r.Stdout)
	}
	if _, err := RunCommand(context.Background(), Command{ID: "template", Shell: "bash -x", Body: "true\n"}); err == nil {
		t.Fatal("a custom shell without {0} is accepted")
	}
}

func TestRunCommandTimeoutEndsTheWholeGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "grandchild")
	start := time.Now()
	r, err := RunCommand(context.Background(), Command{
		ID:      "timeout",
		Shell:   "bash",
		Body:    "(sleep 30; touch " + marker + ") &\nsleep 30\n",
		Timeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Incomplete, "did not end within 500ms") {
		t.Fatalf("incomplete %q, want the timeout", r.Incomplete)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("the timeout took %v", time.Since(start))
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the grandchild outlived the timeout")
	}
}

func TestRunCommandCancelIsIncomplete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	r, err := RunCommand(ctx, Command{ID: "cancel", Args: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Incomplete, "cancelled") {
		t.Fatalf("incomplete %q, want cancelled", r.Incomplete)
	}
}

func TestRunCommandThatCannotStartIsIncomplete(t *testing.T) {
	r, err := RunCommand(context.Background(), Command{ID: "missing", Args: []string{"/nonexistent/quality-run-tool"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Incomplete, "could not start") || r.ExitCode != -1 {
		t.Fatalf("incomplete %q exit %d", r.Incomplete, r.ExitCode)
	}
}

// A background child that keeps the step's standard output open does not hold the step: its
// result is the shell's, as a runner's step is, and the child lives on for a later step to join.
func TestRunCommandBackgroundChildOutlivesTheStep(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "later")
	start := time.Now()
	r := runOK(t, Command{ID: "background", Shell: "bash", Body: "(sleep 1; touch " + marker + ") &\necho started\n"})
	if r.ExitCode != 0 || r.Stdout != "started\n" {
		t.Fatalf("exit %d stdout %q", r.ExitCode, r.Stdout)
	}
	if time.Since(start) > 900*time.Millisecond {
		t.Fatalf("the step waited %v for its background child", time.Since(start))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the background child did not live on")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Everything a child wrote before it exited is read, also when it exits right after a write
// that a pipe would still hold.
func TestRunCommandReadsEveryByteWritten(t *testing.T) {
	r := runOK(t, Command{ID: "bytes", Args: []string{"sh", "-c", `i=0; while [ $i -lt 20000 ]; do echo line$i; i=$((i+1)); done`}})
	if n := strings.Count(r.Stdout, "\n"); n != 20000 {
		t.Fatalf("read %d lines, want 20000", n)
	}
}

func TestRunCommandRefusesNoProgram(t *testing.T) {
	if _, err := RunCommand(context.Background(), Command{ID: "empty"}); err == nil {
		t.Fatal("a command with neither Args nor Body is accepted")
	}
}

// Wrap runs before the program, which becomes its arguments: a secret broker that execs it.
func TestRunCommandWrapRunsTheProgramUnderAPrefix(t *testing.T) {
	r := runOK(t, Command{ID: "wrap", Wrap: []string{"env", "WRAPPED=yes"}, Shell: "bash", Body: `echo "[$WRAPPED]"`, Env: []string{"PATH=" + os.Getenv("PATH")}})
	if r.Stdout != "[yes]\n" {
		t.Fatalf("stdout %q, want [yes]", r.Stdout)
	}
	r = runOK(t, Command{ID: "wrap-args", Wrap: []string{"env", "WRAPPED=args"}, Args: []string{"sh", "-c", `echo "[$WRAPPED]"`}})
	if r.Stdout != "[args]\n" {
		t.Fatalf("stdout %q, want [args]", r.Stdout)
	}
}

// The result names the command's process group, which a background child it left still holds.
func TestRunCommandNamesItsProcessGroup(t *testing.T) {
	r := runOK(t, Command{ID: "group", Shell: "bash", Body: "sleep 2 &\n"})
	if r.PID <= 0 {
		t.Fatalf("PID %d", r.PID)
	}
	if !GroupAlive(r.PID) {
		t.Fatal("the group of a command whose background child still runs reads as gone")
	}
	EndGroup(r.PID)
	deadline := time.Now().Add(5 * time.Second)
	for GroupAlive(r.PID) {
		if time.Now().After(deadline) {
			t.Fatal("EndGroup left the group running")
		}
		time.Sleep(20 * time.Millisecond)
	}
	done := runOK(t, Command{ID: "nothing-left", Args: []string{"true"}})
	if GroupAlive(done.PID) {
		t.Fatal("a command that left nothing running reads as alive")
	}
}

// A program named without a directory is found on the PATH of the command's own environment, as
// a shell started with that environment finds it, not on this process's.
func TestRunCommandFindsItsProgramOnItsOwnPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bash"), []byte("#!/bin/sh\necho stand-in\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runOK(t, Command{ID: "own-path", Shell: "bash", Body: "echo real\n", Env: []string{"PATH=" + dir + ":/usr/bin:/bin"}})
	if r.Stdout != "stand-in\n" {
		t.Fatalf("stdout %q: the command ran the bash of this process's PATH, not its own", r.Stdout)
	}
	missing, err := RunCommand(context.Background(), Command{ID: "nowhere", Args: []string{"quality-no-such-program"}, Env: []string{"PATH=" + dir}})
	if err != nil || !strings.HasPrefix(missing.Incomplete, "could not start") {
		t.Fatalf("a program on no directory of its PATH: %+v, %v", missing, err)
	}
}

// Started hears the command's process group as it starts, before the command ends.
func TestRunCommandStartedHearsTheGroup(t *testing.T) {
	heard := make(chan int, 1)
	r := runOK(t, Command{ID: "started", Args: []string{"sleep", "0.2"}, Started: func(pgid int) { heard <- pgid }})
	select {
	case pgid := <-heard:
		if pgid != r.PID {
			t.Fatalf("Started heard %d, the command's group is %d", pgid, r.PID)
		}
	default:
		t.Fatal("Started was not called")
	}
}

// A command runs in a session of its own, with no controlling terminal, as on a GitHub runner: a
// program that would prompt on the terminal fails at once instead of stopping in the background.
func TestRunCommandHasASessionOfItsOwn(t *testing.T) {
	r := runOK(t, Command{ID: "session", Shell: "bash", Body: `set -- $(sed 's/.*) //' /proc/$$/stat); test "$4" = "$$"`})
	if r.ExitCode != 0 {
		t.Fatalf("the command's session is not its own: exit %d %s", r.ExitCode, r.Stderr)
	}
}

// A command reads Stdin as its standard input.
func TestRunCommandReadsItsStdin(t *testing.T) {
	r := runOK(t, Command{ID: "stdin", Args: []string{"cat"}, Stdin: strings.NewReader("from the caller\n")})
	if r.Stdout != "from the caller\n" {
		t.Fatalf("stdout %q", r.Stdout)
	}
}

// A program that cannot start is told by its typed error, not by the words of Incomplete.
func TestAStartFailureIsTyped(t *testing.T) {
	r, err := RunCommand(context.Background(), Command{ID: "absent", Args: []string{"no-such-program-anywhere"}, Env: []string{"PATH=" + t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(r.StartErr, exec.ErrNotFound) {
		t.Fatalf("the start error is %v, want exec.ErrNotFound", r.StartErr)
	}
}

// Output is a command's standard output, or one error for any command that did not run to exit
// 0: it could not start (errors.Is finds why), it was ended, or it exited non-zero.
func TestOutputIsStdoutOrOneError(t *testing.T) {
	out, err := Output(context.Background(), Command{ID: "ok", Shell: "bash", Body: "echo out"})
	if err != nil || out != "out\n" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	_, err = Output(context.Background(), Command{ID: "exit3", Shell: "bash", Body: "echo why >&2; exit 3"})
	if err == nil || !strings.Contains(err.Error(), "exit3") || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "why") {
		t.Fatalf("a non-zero exit gives %v", err)
	}
	_, err = Output(context.Background(), Command{ID: "absent", Args: []string{"no-such-program-anywhere"}, Env: []string{"PATH=" + t.TempDir()}})
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("a program that cannot start gives %v, want exec.ErrNotFound", err)
	}
	_, err = Output(context.Background(), Command{ID: "slow", Shell: "bash", Body: "sleep 5", Timeout: 100 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Fatalf("a timed-out command gives %v", err)
	}
}

// A command's captured output and script files go to its TempDir when it names one, not to this
// process's TMPDIR.
func TestRunCommandKeepsItsFilesInTempDir(t *testing.T) {
	dir := t.TempDir()
	r := runOK(t, Command{ID: "temp", Shell: "bash", Body: `ls "$D"`, TempDir: dir, Env: append(os.Environ(), "D="+dir)})
	if !strings.Contains(r.Stdout, "quality-stdout-") || !strings.Contains(r.Stdout, "quality-step-") {
		t.Fatalf("TempDir holds %q, want the command's captures and script", r.Stdout)
	}
}
