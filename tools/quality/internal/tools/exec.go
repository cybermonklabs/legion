// Package tools holds one adapter for each linter of the quality report: how it is installed,
// which files or units it reads, the command it runs and how its output becomes findings.
package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// output is what a finished command printed, and its exit status.
type output struct {
	Stdout, Stderr []byte
	Exit           int
}

// command runs name with args in dir, with env added to this process's environment, through
// proc.RunCommand: in a process group of its own, its stdout and stderr written into regular
// files. A command that exits with any status is a result; one that cannot start, or that the
// context ends, is an error (the context's own error when the context ended), and the context's
// end ends every process the command started.
//
// The child's PWD names dir, as exec gives a child that inherits this process's environment:
// RunCommand passes the environment it is given as it is. A program that is not on PATH is exec's
// own lookup error, exec.ErrNotFound, where RunCommand's Incomplete names it only as text.
func command(ctx context.Context, dir string, env []string, name string, args ...string) (output, error) {
	environ := os.Environ()
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return output{}, fmt.Errorf("%s: directory %s: %w", name, dir, err)
		}
		environ = append(environ, "PWD="+abs)
	}
	environ = append(environ, env...)
	r, err := proc.RunCommand(ctx, proc.Command{ID: name, Dir: dir, Env: environ, Args: append([]string{name}, args...)})
	if err != nil {
		return output{}, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return output{}, ctxErr
	}
	if r.Incomplete != "" {
		if filepath.Base(name) == name {
			if _, lookErr := exec.LookPath(name); lookErr != nil {
				return output{}, lookErr
			}
		}
		return output{}, fmt.Errorf("%s: %s", name, r.Incomplete)
	}
	return output{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr), Exit: r.ExitCode}, nil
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
