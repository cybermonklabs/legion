// Package proc runs every child process of the quality command, the one primitive each frontend
// starts, captures, times out and cancels a process with.
package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Command is one child process: Args run as they are, or Body run by Shell as a GitHub Actions
// step runs its `run:`. Env is the child's whole environment; nil is this process's own. Wrap, when
// set, runs first with the program and its arguments as its own arguments: a secret broker that
// hands the program one secret and execs it.
type Command struct {
	ID, Dir, Shell, Body string
	Args, Env, Wrap      []string
	// Timeout of 0 is none.
	Timeout time.Duration
	// Started, when set, is called with the command's process group as it starts, so a caller
	// can record a group that outlives this process.
	Started func(pgid int)
	// Stdin is the command's standard input; nil is none.
	Stdin io.Reader
	// TempDir holds the command's captured output and script files; "" is this process's TMPDIR.
	TempDir string
}

// CommandResult is what a Command did. Incomplete names why it has no verdict of its own: it
// could not start, its timeout or its context ended it, or its output could not be read. A
// command that ran to its end, with any status, has an empty Incomplete.
type CommandResult struct {
	ExitCode          int
	Started, Finished time.Time
	Stdout, Stderr    string
	Incomplete        string
	// PID is the command's process id, which is also its process group's, or 0 when it did not
	// start.
	PID int
	// StartErr is why the command could not start (errors.Is finds exec.ErrNotFound for a
	// program on no directory of its PATH), or nil.
	StartErr error
}

// Output runs command and returns its standard output, or one error, naming the command, for a
// command that did not run to exit 0: it could not start (the error wraps StartErr), its timeout
// or its context ended it, or it exited non-zero (with its standard error).
func Output(ctx context.Context, command Command) (string, error) {
	r, err := RunCommand(ctx, command)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", command.ID, err)
	case r.StartErr != nil:
		return "", fmt.Errorf("%s: could not start: %w", command.ID, r.StartErr)
	case r.Incomplete != "":
		return "", fmt.Errorf("%s: %s: %s", command.ID, r.Incomplete, strings.TrimSpace(r.Stderr))
	case r.ExitCode != 0:
		return "", fmt.Errorf("%s: exit status %d: %s", command.ID, r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	return r.Stdout, nil
}

// GroupAlive reports whether any process of the process group pgid still runs: a background
// child a command left behind.
func GroupAlive(pgid int) bool {
	return pgid > 0 && syscall.Kill(-pgid, 0) == nil
}

// EndGroup ends the process group pgid, SIGTERM and then SIGKILL after stopGrace, as a runner
// ends what a job left running.
func EndGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	deadline := time.Now().Add(stopGrace)
	for GroupAlive(pgid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// stopGrace is how long a command ended by its timeout or its context has, after SIGTERM to its
// process group, before SIGKILL.
var stopGrace = 10 * time.Second

// RunCommand runs command, in a process group of its own, and waits for its process to end.
//
// The child writes its standard output and error into regular files, never into pipes: Bun drops
// what it has not flushed to a pipe when a script exits, so a pipe can return an exact prefix of
// tsc's file list or diagnostics with exit 0, and a background child that keeps a pipe open
// would hold the step until it ends, where a runner's step ends with its own process. Such a
// child lives on, as on a runner, for a later step to join; the timeout and the context end the
// whole group. A child a signal ended exits 128 plus the signal, as a shell reports it.
//
// The error is for a command that names no program, or a shell this function cannot read; every
// other failure is the result's Incomplete.
func RunCommand(ctx context.Context, command Command) (CommandResult, error) {
	argv, cleanup, err := command.argv()
	if err != nil {
		return CommandResult{}, err
	}
	defer cleanup()
	stdout, err := os.CreateTemp(command.TempDir, "quality-stdout-*")
	if err != nil {
		return CommandResult{}, err
	}
	defer removeCapture(stdout)
	stderr, err := os.CreateTemp(command.TempDir, "quality-stderr-*")
	if err != nil {
		return CommandResult{}, err
	}
	defer removeCapture(stderr)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = command.Dir
	cmd.Env = command.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	} else if path, ok := EnvValue(command.Env, "PATH"); ok && !strings.Contains(argv[0], "/") {
		// exec.Command looked argv[0] up on this process's PATH; the command runs with its own.
		cmd.Path, cmd.Err = lookPathIn(argv[0], path)
	}
	cmd.Stdin = command.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// A session of its own, as on a runner: a new process group, and no controlling terminal, so a
	// program that would prompt fails at once instead of stopping in the background.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	r := CommandResult{ExitCode: -1, Started: time.Now()}
	if err := ctx.Err(); err != nil {
		r.Finished = time.Now()
		r.Incomplete = "cancelled: " + context.Cause(ctx).Error()
		return r, nil
	}
	if err := cmd.Start(); err != nil {
		r.Finished = time.Now()
		r.Incomplete, r.StartErr = "could not start: "+err.Error(), err
		return r, nil
	}
	r.PID = cmd.Process.Pid
	if command.Started != nil {
		command.Started(r.PID)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timeout <-chan time.Time
	if command.Timeout > 0 {
		timer := time.NewTimer(command.Timeout)
		defer timer.Stop()
		timeout = timer.C
	}
	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		r.Incomplete = "cancelled: " + context.Cause(ctx).Error()
		waitErr = stopGroup(cmd.Process.Pid, done)
	case <-timeout:
		r.Incomplete = "did not end within " + command.Timeout.String()
		waitErr = stopGroup(cmd.Process.Pid, done)
	}
	r.Finished = time.Now()
	r.ExitCode = exitCode(cmd, waitErr)

	out, outErr := readCapture(stdout)
	errOut, errErr := readCapture(stderr)
	r.Stdout, r.Stderr = string(out), string(errOut)
	if readErr := errors.Join(outErr, errErr); readErr != nil && r.Incomplete == "" {
		r.Incomplete = "its output could not be read: " + readErr.Error()
	}
	return r, nil
}

// argv is the program and arguments the command runs, and a function that removes the script
// file a Body was written to.
func (c Command) argv() ([]string, func(), error) {
	none := func() {}
	if c.Body == "" {
		if len(c.Args) == 0 {
			return nil, none, fmt.Errorf("command %s names no program", c.ID)
		}
		return append(slices.Clone(c.Wrap), c.Args...), none, nil
	}
	if len(c.Args) != 0 {
		return nil, none, fmt.Errorf("command %s has both a body and arguments", c.ID)
	}
	template, ext, err := shellTemplate(c.Shell)
	if err != nil {
		return nil, none, fmt.Errorf("command %s: %w", c.ID, err)
	}
	dir, err := os.MkdirTemp(c.TempDir, "quality-step-*")
	if err != nil {
		return nil, none, err
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("quality: remove %s: %v", dir, err)
		}
	}
	script := filepath.Join(dir, "step"+ext)
	if err := os.WriteFile(script, []byte(c.Body), 0o700); err != nil {
		cleanup()
		return nil, none, err
	}
	argv := slices.Clone(c.Wrap)
	for _, f := range template {
		argv = append(argv, strings.ReplaceAll(f, "{0}", script))
	}
	return argv, cleanup, nil
}

// shellTemplate is the command line GitHub's runner runs a `run:` body with on Linux, its script
// file at {0}, and the script's extension: https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#defaultsrunshell.
func shellTemplate(shell string) ([]string, string, error) {
	switch shell {
	case "":
		if _, err := exec.LookPath("bash"); err == nil {
			return []string{"bash", "-e", "{0}"}, ".sh", nil
		}
		return []string{"sh", "-e", "{0}"}, ".sh", nil
	case "bash":
		return []string{"bash", "--noprofile", "--norc", "-eo", "pipefail", "{0}"}, ".sh", nil
	case "sh":
		return []string{"sh", "-e", "{0}"}, ".sh", nil
	case "python":
		return []string{"python", "{0}"}, ".py", nil
	}
	fields := strings.Fields(shell)
	if !strings.Contains(shell, "{0}") || len(fields) == 0 {
		return nil, "", fmt.Errorf("the shell %q is none GitHub names and holds no {0}", shell)
	}
	return fields, ".sh", nil
}

// stopGroup ends the process group of pid: SIGTERM, then SIGKILL after stopGrace, and returns
// the process's wait error.
func stopGroup(pid int, done <-chan error) error {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case err := <-done:
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return err
	case <-time.After(stopGrace):
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return <-done
}

// exitCode is the process's exit status, or 128 plus the signal that ended it.
func exitCode(cmd *exec.Cmd, waitErr error) int {
	if cmd.ProcessState == nil {
		return -1
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// readCapture reads a capture file from its start.
func readCapture(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// removeCapture closes and removes a capture file; a failure to remove it changes no result, and
// is logged.
func removeCapture(f *os.File) {
	if err := f.Close(); err != nil {
		log.Printf("quality: close %s: %v", f.Name(), err)
	}
	if err := os.Remove(f.Name()); err != nil {
		log.Printf("quality: remove %s: %v", f.Name(), err)
	}
}

// EnvValue is the last value env gives name.
func EnvValue(env []string, name string) (string, bool) {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// lookPathIn is the first executable file named name in the directories of path.
func lookPathIn(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is on no directory of the command's PATH %s: %w", name, path, exec.ErrNotFound)
}

// GroupHoldsEnv reports whether a process of the process group pgid holds kv (NAME=value) in its
// environment: the proof that a group under a recorded number is still the one a run started,
// and not another program's that the kernel has given the number since.
func GroupHoldsEnv(pgid int, kv string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid pgrp ...: comm may hold spaces and parentheses, so read after the
		// last ')'.
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) < 3 || fields[2] != strconv.Itoa(pgid) {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		if err != nil {
			continue
		}
		for _, v := range bytes.Split(environ, []byte{0}) {
			if string(v) == kv {
				return true
			}
		}
	}
	return false
}

// LastLines is the last n lines of text, without the final newline: the part of a command's
// standard error a failure names.
func LastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
