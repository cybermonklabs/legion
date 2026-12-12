//go:build unix

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
)

// TestCancelOfAGroupGoneAlreadyAnswersProcessDone: the kill at the end of a child's context
// (Prepare) answers os.ErrProcessDone where the kernel says the group is gone already (ESRCH), as
// exec.Cmd's own kill does for a process that is done, so a child that ended by itself keeps its
// own exit status; any other answer is returned as it came. signalGroup is replaced, so no signal
// reaches any process: a real kill of a reaped child's pid could reach another process given that
// pid since. The CLI's gcloud tests drive the real kill.
//
//nolint:paralleltest // it sets a package variable the package's other tests read (signalGroup).
func TestCancelOfAGroupGoneAlreadyAnswersProcessDone(t *testing.T) {
	restore := signalGroup
	t.Cleanup(func() { signalGroup = restore })
	for _, row := range []struct{ answer, want error }{
		{syscall.ESRCH, os.ErrProcessDone},
		{syscall.EPERM, syscall.EPERM},
		{nil, nil},
	} {
		var sent []string
		signalGroup = func(pgid int, sig syscall.Signal) error {
			sent = append(sent, fmt.Sprintf("%d %v", pgid, sig))
			return row.answer
		}
		cmd := exec.CommandContext(context.Background(), "gcloud")
		Prepare(cmd)
		cmd.Process = &os.Process{Pid: 4242}
		if err := cmd.Cancel(); !errors.Is(err, row.want) || (row.want == nil && err != nil) {
			t.Errorf("Cancel() with the kernel answering %v = %v; want %v", row.answer, err, row.want)
		}
		if want := []string{"4242 " + syscall.SIGKILL.String()}; !slices.Equal(sent, want) {
			t.Errorf("Cancel() sent %q; want %q, the group's SIGKILL alone", sent, want)
		}
	}
}

// TestPrepareStartsTheChildInAGroupOfItsOwn: a child Prepare readies runs as the leader of a
// process group of its own, so the group a kill names holds it and nothing of its parent's.
// Control: the test process's own group is not the child's.
func TestPrepareStartsTheChildInAGroupOfItsOwn(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(context.Background(), "sleep", "60")
	Prepare(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Kill(cmd.Process.Pid)
		_ = cmd.Wait()
	})
	group, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if group != cmd.Process.Pid {
		t.Errorf("the child %d is in group %d, want a group of its own", cmd.Process.Pid, group)
	}
	if group == syscall.Getpgrp() {
		t.Errorf("control: the child shares the test process's group %d", group)
	}
}
