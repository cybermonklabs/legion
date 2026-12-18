//go:build linux

package procgroup

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSysProcAttrStartsTheChildItselfInAGroupOfItsOwn: a child started with SysProcAttr is its own
// process, with no supervisor, so a signal its caller sends to its pid reaches the child; it leads
// a process group of its own and carries SIGKILL as its parent-death signal. Control: the process
// at the pid of a child Prepare starts is its supervisor, this test binary.
func TestSysProcAttrStartsTheChildItselfInAGroupOfItsOwn(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	sleepFile, err := filepath.EvalSymlinks(sleep)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Readlink(selfExe)
	if err != nil {
		t.Fatal(err)
	}
	start := func(cmd *exec.Cmd) (int, string) {
		t.Helper()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			Kill(cmd.Process.Pid)
			_ = cmd.Wait()
		})
		exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "exe"))
		if err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid, exe
	}

	attr := SysProcAttr()
	if !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL {
		t.Errorf("SysProcAttr() = %+v; want Setpgid and SIGKILL as the parent-death signal", *attr)
	}
	cmd := exec.Command(sleep, "60")
	cmd.SysProcAttr = attr
	pid, exe := start(cmd)
	if exe != sleepFile {
		t.Errorf("the process at the child's pid %d runs %s; want the child itself, %s", pid, exe, sleepFile)
	}
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Errorf("the child %d is in group %d (%v); want a group of its own", pid, group, err)
	}

	supervised := exec.CommandContext(testwait.Context(t), sleep, "60")
	Prepare(supervised)
	if pid, exe := start(supervised); exe != self {
		t.Errorf("control: the process at the pid %d of a child Prepare starts runs %s; want its supervisor, %s", pid, exe, self)
	}
}

// TestTheSupervisorArgumentsActOnlyInAGroupLeader: only a complete private argument prefix in a
// group leader starts a supervisor before the testing package parses flags. Other invocations
// reach the test binary's own flag handling instead of running the child. None is given a
// parent-death signal or sent SIGTERM, so even a broken guard cannot kill the test runner's group.
// A supervisor answers 128 plus the signal that ended its child rather than raising it again.
func TestTheSupervisorArgumentsActOnlyInAGroupLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		args   []string
		leader bool
		status int
	}{
		{"not a group leader", []string{selfExe, supervisorArg, "/bin/sh", "sh", "-c", "exit 42"}, false, 2},
		{"missing child path", []string{selfExe, supervisorArg}, true, 2},
		{"empty child path", []string{selfExe, supervisorArg, "", "sh", "-c", "exit 42"}, true, 2},
		{"missing child argv", []string{selfExe, supervisorArg, "/bin/sh"}, true, 2},
		{"ordinary argv zero", []string{"ordinary", supervisorArg, "/bin/sh", "sh", "-c", "exit 42"}, true, 2},
		{"ordinary arguments", []string{selfExe, "-test.run=^$", "-test.count=1", "--", supervisorArg, "/bin/sh", "sh", "-c", "exit 42"}, true, 0},
		{"signal status", []string{selfExe, supervisorArg, "/bin/sh", "sh", "-c", "kill -USR1 $$"}, true, 128 + int(syscall.SIGUSR1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := exec.CommandContext(testwait.Context(t), os.Args[0])
			cmd.Args = row.args
			cmd.Env = []string{}
			if row.leader {
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != row.status {
				t.Fatalf("the test binary ended %v, saying %q; want exit status %d", err, out, row.status)
			}
		})
	}
}

// TestASupervisedChildKeepsItsArgumentsStreamsAndStatus: a child Prepare starts under its
// supervisor keeps its argv[0], positional arguments, working directory, standard streams and
// exit status. The shell consumes the real arguments and input; no stand-in command runs.
func TestASupervisedChildKeepsItsArgumentsStreamsAndStatus(t *testing.T) {
	t.Parallel()
	const script = `printf '<%s>\n' "$0" "$@"; IFS= read -r line; printf '%s\n' "$line"; pwd -P; printf 'child stderr\n' >&2; exit 3`
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"argv zero", []string{"named shell", "-c", script}, "<named shell>\n"},
		{"positional arguments", []string{"/bin/sh", "-c", script, "named", "one", "two words", ""}, "<named>\n<one>\n<two words>\n<>\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), "/bin/sh")
			cmd.Args = row.args
			cmd.Env = []string{}
			cmd.Dir = dir
			cmd.Stdin = strings.NewReader("typed\n")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			Prepare(cmd)
			err = cmd.Run()
			if want := row.want + "typed\n" + dir + "\n"; stdout.String() != want {
				t.Errorf("the supervised child wrote stdout %q; want %q", stdout.String(), want)
			}
			if want := "child stderr\n"; stderr.String() != want {
				t.Errorf("the supervised child wrote stderr %q; want %q", stderr.String(), want)
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 {
				t.Errorf("the supervised child ended %v; want exit status 3", err)
			}
		})
	}
}

// TestASupervisedChildKeepsItsEnvironment: nil Env inherits at Start, not Prepare, while an
// explicit empty or custom Env inherits neither of the deliberate test variables.
func TestASupervisedChildKeepsItsEnvironment(t *testing.T) {
	// Not parallel: t.Setenv changes the environment inherited by the child.
	t.Setenv("PROCGROUP_TEST_CUSTOM", "inherited custom")
	for _, row := range []struct {
		name string
		env  []string
		want string
	}{
		{"inherited", nil, "after prepare\ninherited custom\n"},
		{"empty", []string{}, "unset\nunset\n"},
		{"custom", []string{"PROCGROUP_TEST_CUSTOM=explicit custom"}, "unset\nexplicit custom\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("PROCGROUP_TEST_INHERITED", "before prepare")
			cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", `printf '%s\n' "${PROCGROUP_TEST_INHERITED-unset}" "${PROCGROUP_TEST_CUSTOM-unset}"`)
			cmd.Env = row.env
			Prepare(cmd)
			t.Setenv("PROCGROUP_TEST_INHERITED", "after prepare")
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != row.want {
				t.Errorf("the supervised child ended %v, saying %q; want %q", err, out, row.want)
			}
		})
	}
}

// TestASupervisedChildWithNoArgumentsUsesItsPath: nil Args keeps exec.Cmd's default argv[0].
// The shell reads its program from stdin and reports the actual name it received.
func TestASupervisedChildWithNoArgumentsUsesItsPath(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh")
	cmd.Args = nil
	cmd.Env = []string{}
	cmd.Stdin = strings.NewReader("printf '%s\\n' \"$0\"; exit 7\n")
	Prepare(cmd)
	out, err := cmd.CombinedOutput()
	if want := "/bin/sh\n"; string(out) != want || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 7 {
		t.Errorf("the supervised shell ended %v, saying %q; want %q and exit status 7", err, out, want)
	}
}

// TestPrepareKeepsMissingCommandErrors: a failed PATH lookup still answers its original error
// without starting a process. A supervisor whose explicit child path is missing answers 127
// and reports that path on stderr.
func TestPrepareKeepsMissingCommandErrors(t *testing.T) {
	// Not parallel: t.Setenv gives the missing command an isolated PATH.
	t.Setenv("PATH", t.TempDir())
	t.Run("lookup error", func(t *testing.T) {
		cmd := exec.CommandContext(testwait.Context(t), "procgroup-test-no-such-command")
		want := cmd.Err
		if !errors.Is(want, exec.ErrNotFound) {
			t.Fatalf("control: command lookup answered %v; want exec.ErrNotFound", want)
		}
		Prepare(cmd)
		if err := cmd.Run(); !errors.Is(err, want) || cmd.ProcessState != nil {
			t.Errorf("the missing command ended %v with process state %v; want its lookup error %v and no process", err, cmd.ProcessState, want)
		}
	})
	t.Run("missing supervised path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "procgroup-test-no-such-command")
		cmd := exec.CommandContext(testwait.Context(t), path)
		cmd.Env = []string{}
		Prepare(cmd)
		out, err := cmd.CombinedOutput()
		var exited *exec.ExitError
		if !errors.As(err, &exited) || exited.ExitCode() != 127 {
			t.Fatalf("the supervisor of the missing command ended %v, saying %q; want exit status 127", err, out)
		}
		if !bytes.Contains(out, []byte(path)) {
			t.Errorf("the supervisor said %q; want the missing child path %q in its error", out, path)
		}
	})
}
