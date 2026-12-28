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
	"syscall"

	"github.com/cybermonklabs/legion/tools/quality/internal/process"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
)

type output struct {
	Stdout, Stderr []byte
	Exit           int
}

func command(ctx context.Context, work run.Work, dir string, env []string, name string, args ...string) (output, error) {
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
	trace := run.TraceCommand(ctx, work, dir)
	err = cmd.Run()
	ctxErr := ctx.Err()
	if ctxErr != nil && errors.Is(err, ctxErr) {
		trace.End(commandEnd(cmd.Cmd, ctxErr))
		return output{}, ended(cmd.Cmd, err, stdout, stderr)
	}
	trace.End(commandEnd(cmd.Cmd, nil))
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

func commandEnd(cmd *exec.Cmd, ctxErr error) run.CommandEnd {
	end := run.CommandEnd{Started: cmd.Process != nil, Exit: -1, ContextErr: ctxErr}
	if state := cmd.ProcessState; state != nil {
		end.Exit = state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			end.Signal = int(status.Signal())
		}
	}
	return end
}

func ended(cmd *exec.Cmd, runErr error, stdout, stderr *os.File) error {
	if cmd.Process == nil {
		return fmt.Errorf("%s in %s did not start: %w", cmd, cmd.Dir, runErr)
	}
	tail, err := readCaptureTail(stderr, 20)
	var failure error
	switch {
	case err != nil:
		failure = fmt.Errorf("%s in %s: %w; its standard error could not be read: %v", cmd, cmd.Dir, runErr, err)
	case tail == "":
		failure = fmt.Errorf("%s in %s: %w; its standard error is empty", cmd, cmd.Dir, runErr)
	default:
		failure = fmt.Errorf("%s in %s: %w; the last lines of its standard error: %s", cmd, cmd.Dir, runErr, tail)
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

func readCapture(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

func removeCapture(f *os.File) {
	if err := f.Close(); err != nil {
		log.Printf("quality: close %s: %v", f.Name(), err)
	}
	if err := os.Remove(f.Name()); err != nil {
		log.Printf("quality: remove %s: %v", f.Name(), err)
	}
}

func lastLines(text []byte, n int) string {
	lines := strings.Split(strings.TrimRight(string(text), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func onPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func DockerMount(src, dst string) string {
	return "type=bind," + csvField("src="+src) + "," + csvField("dst="+dst)
}

func csvField(s string) string {
	if !strings.ContainsAny(s, ",\"\n") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
