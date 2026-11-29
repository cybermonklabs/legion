// Package tools holds one adapter for each linter of the quality report: how it is installed,
// which files or units it reads, the command it runs and how its output becomes findings.
package tools

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// output is what a finished command printed, and its exit status.
type output struct {
	Stdout, Stderr []byte
	Exit           int
}

// command runs name with args in dir, with env added to this process's environment. A command
// that exits with any status is a result; one that cannot start, or that the context ends, is an
// error (the context's own error when the context ended).
func command(ctx context.Context, dir string, env []string, name string, args ...string) (output, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return output{}, ctxErr
	}
	out := output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out, nil
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		out.Exit = exitErr.ExitCode()
		return out, nil
	default:
		return output{}, err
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
