// Package checker runs a checker in a separate process group and captures its output.
package checker

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	Started               time.Time
	Timeout               time.Duration
	// The process's user and system CPU time, with that of each child it waited for (wait4's
	// rusage); nil when it never started or the wait for it failed. A descendant the process did
	// not wait for, as one a timeout's kill of the group ends, is not in it.
	CPU *time.Duration
}

func (o Output) Incomplete() bool { return o.Problem != "" || o.Code < 0 }

// TimedOutAfter is the problem of a command that its own timeout stopped.
func TimedOutAfter(timeout time.Duration) string {
	return fmt.Sprintf("timed out after %gs", timeout.Seconds())
}

// TimedOut reports a command that its own timeout stopped, not its context.
func (o Output) TimedOut() bool { return o.Timeout > 0 }

type Command struct {
	Args    []string
	Dir     string
	Env     Env
	Timeout time.Duration
	// Deadline, when set, stops the command then, in place of Timeout after its start: the end of a
	// bound that began before the command did. Timeout is then that bound, which a stopped command
	// reports; a command whose deadline has passed does not start.
	Deadline    time.Time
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

// Interrupted is the Problem of a command the interrupt stopped or kept from
// starting. A command whose exit Capture collected before the interrupt came
// reports its own outcome, so a caller reads from the outcome, not from the
// context, whether the interrupt cut the command short.
const Interrupted = "interrupted"

func stopReason(ctx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return context.Cause(ctx).Error()
	}
	return Interrupted
}

func Capture(ctx context.Context, command Command) Output {
	return captureWithDeadline(ctx, command, context.WithDeadline)
}

func captureWithDeadline(ctx context.Context, command Command, withDeadline func(context.Context, time.Time) (context.Context, context.CancelFunc)) Output {
	if ctx.Err() != nil {
		return Output{Code: -1, Problem: stopReason(ctx)}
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
	end := command.Deadline
	if end.IsZero() {
		end = time.Now().Add(timeout)
	}
	deadline, cancel := withDeadline(ctx, end)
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
	// What stopped the command, and the command's own timeout where that is what stopped it.
	type stopped struct {
		problem string
		timeout time.Duration
	}
	problem := make(chan stopped, 1)
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if ctx.Err() != nil {
			problem <- stopped{problem: stopReason(ctx)}
		} else {
			problem <- stopped{problem: TimedOutAfter(timeout), timeout: timeout}
		}
		return err
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		switch {
		case ctx.Err() != nil:
			return Output{Code: -1, Problem: stopReason(ctx)}
		case errors.Is(err, context.DeadlineExceeded): // Start refuses a command whose deadline has passed.
			return Output{Code: -1, Problem: TimedOutAfter(timeout), Timeout: timeout}
		}
		return Output{Code: -1, Problem: err.Error()}
	}
	err = cmd.Wait()
	elapsed := time.Since(started)
	out := Output{Code: cmd.ProcessState.ExitCode(), Elapsed: &elapsed, Started: started}
	if state := cmd.ProcessState; state != nil { // A wait that failed left none; its error is the problem.
		cpu := state.UserTime() + state.SystemTime()
		out.CPU = &cpu
	}
	select {
	case stop := <-problem:
		out.Problem, out.Timeout = stop.problem, stop.timeout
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
		out.Text, out.Stderr = "", ""
		if out.Problem == "" {
			out.Problem = err.Error()
		}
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
