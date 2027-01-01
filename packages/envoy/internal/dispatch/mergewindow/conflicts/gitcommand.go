package conflicts

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"
)

var gitWaitDelay = 10 * time.Second

// GitCommand is where and how a git command runs: Config goes before the subcommand, Env is the
// whole environment, and a nil Stdin gives git none.
type GitCommand struct {
	Dir         string
	Env, Config []string
	Stdin       []byte
}

// Run answers what git wrote to stdout, also beside an error: git merge-tree prints its conflicts
// and exits 1. The error is ctx's once ctx has ended, else a *GitError.
func (c GitCommand) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(c.Config), args...)...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	cmd.WaitDelay = gitWaitDelay
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		return stdout.Bytes(), &GitError{Args: args, Cause: err, Message: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

// GitError is a git command that failed. Its text names Args' subcommand, or no command where Args
// is empty. Message is what git wrote to stderr.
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
