package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/internal/shell"
)

const defaultBazelVersion = "8.9.0"

type command struct {
	dir    string
	keep   []string
	env    []string
	args   []string
	stdout string
}

func (c command) environ() []string {
	if c.keep == nil {
		return append(os.Environ(), c.env...)
	}
	var env []string
	for _, name := range c.keep {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, c.env...)
}

// String is the command as a shell line, for command.txt.
func (c command) String() string {
	var b strings.Builder
	b.WriteString("(cd ")
	b.WriteString(shell.Quote(c.dir))
	b.WriteString(" && ")
	if c.keep != nil {
		b.WriteString("env -i ")
		for _, name := range c.keep {
			if _, ok := os.LookupEnv(name); ok {
				fmt.Fprintf(&b, "%s=\"$%s\" ", name, name)
			}
		}
	}
	for _, e := range c.env {
		name, value, _ := strings.Cut(e, "=")
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(shell.Quote(value))
		b.WriteString(" ")
	}
	for i, a := range c.args {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(shell.Quote(a))
	}
	if c.stdout != "" {
		b.WriteString(" > ")
		b.WriteString(shell.Quote(c.stdout))
	}
	b.WriteString(")")
	return b.String()
}

type recorder struct {
	stderr io.Writer
	lines  []string
}

func (r *recorder) note(format string, args ...any) {
	line := "# " + fmt.Sprintf(format, args...)
	r.lines = append(r.lines, line)
	fmt.Fprintln(r.stderr, line)
}

func (r *recorder) run(ctx context.Context, c command) (int, error) {
	line := c.String()
	r.lines = append(r.lines, line)
	fmt.Fprintf(r.stderr, "+ %s\n", line)
	cmd := exec.CommandContext(ctx, c.args[0], c.args[1:]...)
	cmd.Dir = c.dir
	cmd.Env = c.environ()
	cmd.Stderr = r.stderr
	cmd.Stdout = r.stderr
	if c.stdout != "" {
		f, err := os.Create(c.stdout)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		cmd.Stdout = f
	}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", line, err)
	}
	return 0, nil
}

func (r *recorder) expect(ctx context.Context, c command, status int) error {
	got, err := r.run(ctx, c)
	if err != nil {
		return err
	}
	if got != status {
		return fmt.Errorf("%s exited %d, and the capture expects %d", c.String(), got, status)
	}
	return nil
}

func (r *recorder) write(dir, header string) error {
	text := "# " + strings.ReplaceAll(strings.TrimSpace(header), "\n", "\n# ") + "\n" + strings.Join(r.lines, "\n") + "\n"
	return os.WriteFile(filepath.Join(dir, "command.txt"), []byte(text), 0o644)
}

func freshDir(dir string) error {
	if err := removeAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

func removeAll(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return os.Chmod(path, 0o755)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		default:
			return copyFile(path, target)
		}
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
