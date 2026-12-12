// Package process runs the programs that build-oci-archive and load-oci-archive call (docker,
// skopeo, runtimeids), each in a process group of its own, as tools/runtimeids runs its tools: a
// cancelled run (an interrupt, Bazel's SIGTERM) kills the program and every process it started,
// rather than leaving a build or a copy running after the action that asked for it.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Output runs program with args in dir, with env added to this process's environment, and returns
// what it wrote on standard output: a query whose answer the caller parses. Its standard error is
// withheld, since a daemon's or a tool's diagnostics may hold private addresses or tokens, so a
// failure names only the program and its exit status.
func Output(ctx context.Context, dir string, env []string, program string, args ...string) ([]byte, error) {
	output, err := command(ctx, dir, env, program, args).Output()
	if err := result(ctx, program, err); err != nil {
		return nil, err
	}
	return output, nil
}

// Run runs program with args in dir, with env added to this process's environment, and writes both
// its standard output and its standard error to log: a build or a copy, whose own account of a
// failure is the one a reader of the log needs.
func Run(ctx context.Context, dir string, env []string, log io.Writer, program string, args ...string) error {
	cmd := command(ctx, dir, env, program, args)
	cmd.Stdout, cmd.Stderr = log, log
	return result(ctx, program, cmd.Run())
}

func command(ctx context.Context, dir string, env []string, program string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		// A later entry of a name wins, so env overrides what this process inherited.
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	return cmd
}

func result(ctx context.Context, program string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%s failed: %w", filepath.Base(program), err)
	}
	return nil
}
