//go:build linux

package procgroup

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPrepareStartsASupervisorOrTheChildWithSIGKILL: a child that can be found starts this
// binary, through /proc/self/exe, as its supervisor, with the child's arguments unchanged, the
// child's path in supervisorEnv and SIGTERM as the supervisor's parent-death signal; the row reads
// that signal, and drives neither it nor the group kill the supervisor answers it with, which
// cmd/cipher's TestGcloudEndsWhenAgentSecretsIsKilled drives. One that cannot be found is left to
// Start's own answer, and starts, should it ever, with SIGKILL as its own parent-death signal,
// since a child may handle SIGTERM and live on.
func TestPrepareStartsASupervisorOrTheChildWithSIGKILL(t *testing.T) {
	t.Parallel()
	found := exec.CommandContext(context.Background(), "/bin/true", "auth", "list")
	Prepare(found)
	if want := []string{"/bin/true", "auth", "list"}; found.Path != selfExe || !slices.Equal(found.Args, want) || !slices.Contains(found.Env, supervisorEnv+"=/bin/true") {
		t.Errorf("the prepared command runs %q %q with %s in its environment %t; want %q %q with %s=/bin/true", found.Path, found.Args, supervisorEnv, slices.Contains(found.Env, supervisorEnv+"=/bin/true"), selfExe, want, supervisorEnv)
	}
	if attr := found.SysProcAttr; !attr.Setpgid || attr.Pdeathsig != syscall.SIGTERM {
		t.Errorf("the supervisor starts with %+v; want its own group and SIGTERM as its parent-death signal", attr)
	}
	missing := exec.CommandContext(context.Background(), "procgroup-test-no-such-command")
	if missing.Err == nil {
		t.Fatal("control: exec.Command found procgroup-test-no-such-command")
	}
	path := missing.Path
	Prepare(missing)
	if missing.Path != path || missing.Env != nil {
		t.Errorf("Prepare supervised a command that cannot be found: path %q, environment %q", missing.Path, missing.Env)
	}
	if attr := missing.SysProcAttr; !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL {
		t.Errorf("an unsupervised child starts with %+v; want its own group and SIGKILL as its parent-death signal", attr)
	}
}

// TestTheSupervisorMarkerActsOnlyInAGroupLeader: a run of this binary with supervisorEnv set is a
// supervisor only where it leads its own process group, as Prepare starts one; elsewhere, the
// marker strayed into its environment, it runs as itself. A supervisor answers 128 plus the
// number of the signal that ended its child, here SIGUSR1, which a supervisor that raised the
// signal again would have handled in its own runtime instead of ending by it.
func TestTheSupervisorMarkerActsOnlyInAGroupLeader(t *testing.T) {
	t.Parallel()
	stray := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^$", "-test.count=1")
	stray.Env = append(os.Environ(), supervisorEnv+"=/bin/sh")
	out, err := stray.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("PASS")) {
		t.Errorf("this test binary, with the marker set and not leading its group, ended %v, saying %q; want it ran as a test binary, PASS", err, out)
	}
	leader := exec.CommandContext(testwait.Context(t), os.Args[0])
	leader.Args = []string{"sh", "-c", "kill -USR1 $$"}
	leader.Env = append(os.Environ(), supervisorEnv+"=/bin/sh")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err = leader.CombinedOutput()
	if want := 128 + int(syscall.SIGUSR1); leader.ProcessState == nil || leader.ProcessState.ExitCode() != want {
		t.Errorf("this test binary, with the marker set and leading its group, ended %v, saying %q; want a supervisor's status %d for a child ended by SIGUSR1", err, out, want)
	}
}

// TestASupervisedChildKeepsItsArgumentsStreamsAndStatus: a child Prepare starts under its
// supervisor runs with the arguments the command gave it, reads the command's standard input,
// writes its standard output, and its exit status is the command's; the supervisor's own marker
// is not in its environment.
func TestASupervisedChildKeepsItsArgumentsStreamsAndStatus(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", `echo "$0 $1"; read line; echo "$line ${`+supervisorEnv+`:-unset}"; exit 3`, "named", "one")
	Prepare(cmd)
	if cmd.Path != selfExe {
		t.Fatalf("control: Prepare left the command at %q, unsupervised", cmd.Path)
	}
	cmd.Stdin = strings.NewReader("typed\n")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	if want := "named one\ntyped unset\n"; stdout.String() != want || cmd.ProcessState.ExitCode() != 3 {
		t.Errorf("the supervised child wrote %q and ended %v; want %q and exit status 3", stdout.String(), err, want)
	}
}
