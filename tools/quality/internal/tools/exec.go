// Package tools holds one adapter for each linter of the quality report: how it is installed,
// which files or units it reads, the command it runs and how its output becomes findings.
package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/process"
)

// output is what a finished command printed, and its exit status.
type output struct {
	Stdout, Stderr []byte
	Exit           int
}

// command runs name with args in dir, with env added to this process's environment. A command
// that exits with any status is a result; one that cannot start is an error. One that the context
// ends is an error that wraps the error Run returned (the context's own error, joined with the
// failure to stop the command's session where that cleanup failed) and names the command, its
// directory and the last lines of its standard error and non-empty standard output (ended).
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
	cmd := process.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return output{}, ended(cmd.Cmd, err, stdout, stderr)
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

// ended wraps ctxErr, the error Run returned once the context ended, and names the command, its
// directory and the last 20 lines available in each output capture. Empty standard output adds no
// text to the error.
func ended(cmd *exec.Cmd, ctxErr error, stdout, stderr *os.File) error {
	if cmd.Process == nil {
		return fmt.Errorf("%s in %s did not start: %w", cmd, cmd.Dir, ctxErr)
	}
	tail, err := readCaptureTail(stderr, 20)
	var failure error
	switch {
	case err != nil:
		failure = fmt.Errorf("%s in %s: %w; its standard error could not be read: %v", cmd, cmd.Dir, ctxErr, err)
	case tail == "":
		failure = fmt.Errorf("%s in %s: %w; its standard error is empty", cmd, cmd.Dir, ctxErr)
	default:
		failure = fmt.Errorf("%s in %s: %w; the last lines of its standard error: %s", cmd, cmd.Dir, ctxErr, tail)
	}
	tail, err = readCaptureTail(stdout, 20)
	if err != nil {
		return fmt.Errorf("%w; its standard output could not be read: %v", failure, err)
	}
	if tail == "" {
		return failure
	}
	return fmt.Errorf("%w; the last lines of its standard output: %s", failure, tail)
}

// readCaptureTail applies lastLines to the capture at its size when read, for positive n.
// It scans backward to find the suffix, with no byte cap on a line. ReadAt leaves the shared
// file position unchanged: a surviving descendant can still write after the command ends.
func readCaptureTail(f *os.File, n int) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	end := info.Size()
	start := int64(0)
	position := end
	lines := 0
	trailing := true
	var buffer [4096]byte
	for position > 0 && lines < n {
		size := min(position, int64(len(buffer)))
		position -= size
		block := buffer[:size]
		if _, err := f.ReadAt(block, position); err != nil {
			return "", err
		}
		for i := len(block) - 1; i >= 0; i-- {
			if trailing && block[i] == '\n' {
				end--
				continue
			}
			trailing = false
			if block[i] == '\n' {
				lines++
				if lines == n {
					start = position + int64(i) + 1
					break
				}
			}
		}
	}
	if end == 0 {
		return "", nil
	}
	text := make([]byte, end-start)
	if _, err := f.ReadAt(text, start); err != nil {
		return "", err
	}
	return lastLines(text, n), nil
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

// lastLines returns the last n lines of text, without trailing newlines: the part of a tool's
// output a failure names.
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
