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
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// output is what a finished command printed, and its exit status.
type output struct {
	Stdout, Stderr []byte
	Exit           int
}

// command runs name with args in dir, with env added to this process's environment. A command
// that exits with any status is a result; one that cannot start, or that the context ends, is an
// error (one wrapping the context's own error, with bounded partial output, when it ended).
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
	err = cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		dir, dirErr := filepath.Abs(cmd.Dir)
		if dirErr != nil {
			dir = cmd.Dir
		}
		return output{}, &run.CommandCanceled{
			Args: cmd.Args, Dir: dir, Err: ctxErr,
			Stdout: captureTail(stdout), Stderr: captureTail(stderr),
		}
	}
	var exitErr *exec.ExitError
	exit := 0
	switch {
	case err == nil:
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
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

// readCapture reads a capture file from its start.
func readCapture(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// captureTailBytes bounds both the read and allocation of each canceled command's capture.
const captureTailBytes = 4096

// captureTail reads at most captureTailBytes from the end, then keeps the last twenty lines.
// ReadAt uses the size observed by Stat even if a descendant still holds the capture open.
func captureTail(f *os.File) string {
	info, err := f.Stat()
	if err != nil {
		return "capture unavailable: " + err.Error()
	}
	size := min(info.Size(), int64(captureTailBytes))
	if size == 0 {
		return ""
	}
	tail := make([]byte, int(size))
	n, err := f.ReadAt(tail, info.Size()-size)
	if err != nil && err != io.EOF {
		return "capture unavailable: " + err.Error()
	}
	return lastLines(tail[:n], 20)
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
