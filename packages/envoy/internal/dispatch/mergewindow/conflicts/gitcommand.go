package conflicts

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

var gitWaitDelay = 10 * time.Second

const gitStderrBytes = 64 << 10

// GitCommand is where and how a git command runs: Config goes before the subcommand, Env is the
// whole environment, a nil Stdin gives git none, and a non-nil Stdout takes what git writes to
// stdout as git writes it, in place of Run's answer.
type GitCommand struct {
	Dir         string
	Env, Config []string
	Stdin       []byte
	Stdout      io.Writer
}

// Run answers what git wrote to stdout, also beside an error: git merge-tree prints its conflicts
// and exits 1. The error is ctx's once ctx has ended, else a *GitError. git runs in a process group
// of its own, which ends whole with ctx: so no child of git, such as the https helper that holds its
// connection, outlives a git command that ctx ended.
func (c GitCommand) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(c.Config), args...)...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.WaitDelay = gitWaitDelay
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	var stdout bytes.Buffer
	var stderr stderrHead
	cmd.Stdout = &stdout
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		return stdout.Bytes(), &GitError{Args: args, Cause: err, Message: strings.TrimSpace(stderr.text())}
	}
	return stdout.Bytes(), nil
}

type stderrHead struct {
	kept []byte
	cut  bool
}

func (h *stderrHead) Write(p []byte) (int, error) {
	n := min(len(p), gitStderrBytes-len(h.kept))
	h.kept = append(h.kept, p[:n]...)
	h.cut = h.cut || n < len(p)
	return len(p), nil
}

func (h *stderrHead) text() string {
	if end := bytes.LastIndexByte(h.kept, '\n'); h.cut && end >= 0 {
		return string(h.kept[:end])
	}
	return string(h.kept)
}

func killGroup(leader int) error {
	if err := syscall.Kill(-leader, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return os.ErrProcessDone
}

// GitError is a git command that failed. Its text names Args' subcommand, or no command where Args
// is empty. Message is what git wrote to stderr; of more than 64 KiB, the whole lines of its first
// 64 KiB.
type GitError struct {
	Args    []string
	Cause   error
	Message string
}

func (e *GitError) Error() string {
	said := cmp.Or(e.Message, e.Cause.Error())
	if len(e.Args) == 0 {
		return "git: " + said
	}
	return "git " + e.Args[0] + " " + said
}

func (e *GitError) Unwrap() error { return e.Cause }

// ExitedOne reports whether git exited 1, how several of its commands answer no.
func ExitedOne(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && exit.ExitCode() == 1
}
