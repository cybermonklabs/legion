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

func TestLeadsSaysWhetherTheChildLeadsAGroupOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		attr *syscall.SysProcAttr
	}{
		{"no attributes", nil},
		{"Setpgid joining the test's group", &syscall.SysProcAttr{Setpgid: true, Pgid: syscall.Getpgrp()}},
		{"Setpgid", &syscall.SysProcAttr{Setpgid: true}},
		{"Setsid", &syscall.SysProcAttr{Setsid: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("sleep", "60")
			cmd.SysProcAttr = row.attr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			group, err := syscall.Getpgid(cmd.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			if leads, own := Leads(cmd), group == cmd.Process.Pid; leads != own {
				t.Errorf("Leads() = %t, but the child %d is in group %d (a group of its own: %t)", leads, cmd.Process.Pid, group, own)
			}
		})
	}
}
