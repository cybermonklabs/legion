// Package tools holds one adapter for each linter of the quality report: how it is installed,
// which files or units it reads, the command it runs and how its output becomes findings.
package tools

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// output is what a finished command printed, and its exit status.
type output struct {
	Stdout, Stderr []byte
	Exit           int
}

// command runs name with args in dir, with env added to this process's environment. A command
// that exits with any status is a result; one that cannot start, or that the context ends, is an
// error (the context's own error when the context ended). A command in a stage of the report
// writes its trace (run.TraceCommand), naming it by ctx's run.Work, with the one reading of ctx's
// end that decides its result.
//
// The child writes its stdout and stderr into regular files, never into pipes: Bun drops what it
// has not flushed to a pipe when a script exits, so a pipe can return an exact prefix of tsc's
// file list or diagnostics with exit 0. A write to a regular file completes before it returns.
func command(ctx context.Context, dir string, env []string, name string, args ...string) (output, error) {
	stdout, err := os.CreateTemp("", "quality-stdout-*")
	if err != nil {
		return output{}, err
	}
	defer removeCapture(stdout)
	stderr, err := os.CreateTemp("", "quality-stderr-*")
	if err != nil {
		return output{}, err
	}
	defer removeCapture(stderr)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	trace := run.TraceCommand(ctx, dir)
	err = cmd.Run()
	ctxErr := ctx.Err()
	var exitErr *exec.ExitError
	exited := err == nil || (errors.As(err, &exitErr) && exitErr.ExitCode() >= 0)
	trace.End(commandEnd(cmd, exited, ctxErr))
	if ctxErr != nil {
		return output{}, ctxErr
	}
	exit := 0
	switch {
	case err == nil:
	case exited:
		exit = exitErr.ExitCode()
	default:
		return output{}, err
	}
	out := output{Exit: exit}
	if out.Stdout, err = readCapture(stdout); err != nil {
		return output{}, err
	}
	if out.Stderr, err = readCapture(stderr); err != nil {
		return output{}, err
	}
	return out, nil
}

// commandEnd is how cmd's child ended, for its trace: whether it started, its exit status, the
// signal that ended it, and ctxErr, the reading of its context that decides command's result;
// exited is whether the child exited with a status of its own.
func commandEnd(cmd *exec.Cmd, exited bool, ctxErr error) run.CommandEnd {
	end := run.CommandEnd{Started: cmd.Process != nil, Exit: -1, Finished: exited && ctxErr == nil, ContextErr: ctxErr}
	if state := cmd.ProcessState; state != nil {
		end.Exit = state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			end.Signal = int(status.Signal())
		}
	}
	return end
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

// lastLines returns the last n lines of text, without the final newline: the part of a tool's
// standard error a failure names.
func lastLines(text []byte, n int) string {
	lines := strings.Split(strings.TrimRight(string(text), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// onPath reports whether a program named name is on PATH.
func onPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// DockerMount is the value of `docker run --mount` that binds the host directory src at dst. Where
// `-v src:dst` splits src at its first colon, --mount reads named CSV fields, so a path holding a
// colon binds as written and one holding a comma or a quote is quoted, its quotes doubled.
func DockerMount(src, dst string) string {
	return "type=bind," + csvField("src="+src) + "," + csvField("dst="+dst)
}

func csvField(s string) string {
	if !strings.ContainsAny(s, ",\"\n") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
