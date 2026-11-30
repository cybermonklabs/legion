// Package checker runs a checker in a separate process group and captures its output.
package checker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const Timeout = 10 * time.Minute

type Output struct {
	Text, Stderr, Problem string
	Code                  int
	Elapsed               *time.Duration
}

func (o Output) Incomplete() bool { return o.Problem != "" || o.Code < 0 }

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// Lines reads LF, CRLF and CR lines without their terminators.
func Lines(text string) iter.Seq[string] {
	if strings.Contains(text, "\r") {
		text = lineEndings.Replace(text)
	}
	return func(yield func(string) bool) {
		for line := range strings.Lines(text) {
			if !yield(strings.TrimSuffix(line, "\n")) {
				return
			}
		}
	}
}

type Command struct {
	Args        []string
	Dir         string
	Env         Env
	Timeout     time.Duration // zero uses Timeout
	SplitStderr bool
}

type Run func(context.Context, Command) Output

type Env map[string]string

func Environment() Env {
	env := make(Env)
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	return env
}

func (env Env) PrependPath(dir string) {
	path, ok := env["PATH"]
	if !ok {
		path = "/bin:/usr/bin"
	}
	env["PATH"] = dir + string(os.PathListSeparator) + path
}

// LookPath uses the child's PATH, including tools installed for just this run.
func (env Env) LookPath(name string) (string, error) {
	if env == nil || env["PATH"] == os.Getenv("PATH") || strings.ContainsRune(name, filepath.Separator) {
		return exec.LookPath(name)
	}
	for _, dir := range filepath.SplitList(env["PATH"]) {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			if !filepath.IsAbs(p) {
				return "", &exec.Error{Name: name, Err: exec.ErrDot}
			}
			return p, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func Capture(ctx context.Context, command Command) Output {
	if ctx.Err() != nil {
		return Output{Code: -1, Problem: "interrupted"}
	}
	// Files, not pipes: a descendant holding an output descriptor cannot delay Wait.
	stdout, err := outputFile()
	if err != nil {
		return Output{Code: -1, Problem: err.Error()}
	}
	defer stdout.Close()
	stderr := stdout
	if command.SplitStderr {
		stderr, err = outputFile()
		if err != nil {
			return Output{Code: -1, Problem: err.Error()}
		}
		defer stderr.Close()
	}
	path := command.Args[0]
	if !strings.ContainsRune(path, filepath.Separator) {
		path, err = command.Env.LookPath(path)
		if err != nil {
			return Output{Code: -1, Problem: err.Error()}
		}
	}
	timeout := command.Timeout
	if timeout == 0 {
		timeout = Timeout
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(deadline, path, command.Args[1:]...)
	cmd.Args[0], cmd.Dir = command.Args[0], command.Dir
	if command.Env != nil {
		cmd.Env = make([]string, 0, len(command.Env))
		for key, value := range command.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	problem := make(chan string, 1)
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if ctx.Err() != nil {
			problem <- "interrupted"
		} else {
			problem <- fmt.Sprintf("timed out after %gs", timeout.Seconds())
		}
		return err
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Output{Code: -1, Problem: err.Error()}
	}
	err = cmd.Wait()
	elapsed := time.Since(started)
	out := Output{Code: cmd.ProcessState.ExitCode(), Elapsed: &elapsed}
	select {
	case out.Problem = <-problem:
	default:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			out.Problem = err.Error()
		}
	}
	out.Text, err = readOutput(stdout)
	if err == nil && command.SplitStderr {
		out.Stderr, err = readOutput(stderr)
	}
	if err != nil {
		out.Text, out.Stderr, out.Problem = "", "", err.Error()
	}
	return out
}

func outputFile() (*os.File, error) {
	file, err := os.CreateTemp("", "models-checker-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func readOutput(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	// Read only what was written by the time the checker exited.
	var data strings.Builder
	data.Grow(int(info.Size()))
	if _, err := io.CopyN(&data, io.NewSectionReader(file, 0, info.Size()), info.Size()); err != nil {
		return "", err
	}
	text := data.String()
	if !utf8.ValidString(text) {
		return "", errors.New("checker output is not UTF-8")
	}
	return text, nil
}

func Elapsed(outputs ...Output) *time.Duration {
	var total time.Duration
	var timed bool
	for _, output := range outputs {
		if output.Elapsed != nil {
			timed = true
			total += *output.Elapsed
		}
	}
	if !timed {
		return nil
	}
	return &total
}
