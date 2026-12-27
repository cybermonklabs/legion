package checker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
	CPU                   *time.Duration
}

func (o Output) Incomplete() bool { return o.Problem != "" || o.Code < 0 }

func TimedOutAfter(timeout time.Duration) string {
	return fmt.Sprintf("timed out after %gs", timeout.Seconds())
}

func (o Output) TimedOut() bool { return o.Timeout > 0 }

type Command struct {
	Args        []string
	Dir         string
	Env         Env
	Timeout     time.Duration
	Deadline    time.Time
	SplitStderr bool
	RetainDir   string
	SourceRoot  string
	Model       string
	Inputs      []string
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

func captureWithDeadline(ctx context.Context, command Command, withDeadline func(context.Context, time.Time) (context.Context, context.CancelFunc)) (out Output) {
	if ctx.Err() != nil {
		return Output{Code: -1, Problem: stopReason(ctx)}
	}
	retained, err := retainCommand(ctx, command)
	if err != nil {
		return Output{Code: -1, Problem: err.Error()}
	}
	defer retained.close(&out)
	stdout, err := retained.output("stdout", command.SplitStderr)
	if err != nil {
		return Output{Code: -1, Problem: err.Error()}
	}
	defer stdout.Close()
	stderr := stdout
	if command.SplitStderr {
		stderr, err = retained.output("stderr", true)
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
	type stopped struct {
		problem string
		timeout time.Duration
	}
	problem := make(chan stopped, 1)
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			retained.event("cancel", cmd.Process.Pid, Output{Problem: os.ErrProcessDone.Error()})
			return os.ErrProcessDone
		}
		if ctx.Err() != nil {
			retained.event("cancel", cmd.Process.Pid, Output{Problem: stopReason(ctx)})
			problem <- stopped{problem: stopReason(ctx)}
		} else {
			retained.event("cancel", cmd.Process.Pid, Output{Problem: TimedOutAfter(timeout), Timeout: timeout})
			problem <- stopped{problem: TimedOutAfter(timeout), timeout: timeout}
		}
		return err
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		switch {
		case ctx.Err() != nil:
			return Output{Code: -1, Problem: stopReason(ctx)}
		case errors.Is(err, context.DeadlineExceeded):
			return Output{Code: -1, Problem: TimedOutAfter(timeout), Timeout: timeout}
		}
		return Output{Code: -1, Problem: err.Error()}
	}
	retained.event("start", cmd.Process.Pid, Output{Started: started})
	err = cmd.Wait()
	elapsed := time.Since(started)
	out = Output{Code: cmd.ProcessState.ExitCode(), Elapsed: &elapsed, Started: started}
	if state := cmd.ProcessState; state != nil {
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

type retainedCommand struct {
	dir   string
	file  *os.File
	mu    sync.Mutex
	began time.Time
}

func retainCommand(ctx context.Context, command Command) (*retainedCommand, error) {
	if command.RetainDir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(command.RetainDir, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(command.RetainDir, "checker-")
	if err != nil {
		return nil, err
	}
	metadata := struct {
		Command
		ParentDeadline   time.Time
		EffectiveTimeout time.Duration
	}{Command: command, EffectiveTimeout: command.Timeout}
	metadata.Env = nil
	metadata.ParentDeadline, _ = ctx.Deadline()
	if metadata.EffectiveTimeout == 0 {
		metadata.EffectiveTimeout = Timeout
	}
	data, err := json.Marshal(metadata)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "command.json"), append(data, '\n'), 0o600)
	}
	for i, input := range command.Inputs {
		if err != nil {
			break
		}
		source, openErr := os.Open(input)
		if openErr != nil {
			err = openErr
			break
		}
		target, createErr := os.OpenFile(filepath.Join(dir, fmt.Sprintf("input-%d-%s", i, filepath.Base(input))), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		err = createErr
		if err == nil {
			_, err = io.Copy(target, source)
			err = errors.Join(err, target.Close())
		}
		err = errors.Join(err, source.Close())
	}
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "lifecycle.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	retained := &retainedCommand{dir: dir, file: file, began: time.Now()}
	retained.event("requested", 0, Output{})
	return retained, nil
}

func (r *retainedCommand) output(name string, split bool) (*os.File, error) {
	if r == nil {
		return outputFile()
	}
	if !split {
		name = "stdout-stderr"
	}
	return os.OpenFile(filepath.Join(r.dir, name+".raw"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
}

func (r *retainedCommand) event(event string, pid int, out Output) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	err := json.NewEncoder(r.file).Encode(struct {
		Event        string
		UTC          time.Time
		SinceRequest time.Duration
		RunnerPID    int
		ProcessPID   int
		ProcessGroup int
		Output
	}{event, time.Now().UTC(), time.Since(r.began), os.Getpid(), pid, pid, out})
	if err != nil {
		fmt.Fprintf(os.Stderr, "models: cannot retain checker lifecycle: %v\n", err)
	}
}

func (r *retainedCommand) close(out *Output) {
	if r == nil {
		return
	}
	terminal := *out
	terminal.Text, terminal.Stderr = "", ""
	r.event("end", 0, terminal)
	if err := r.file.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "models: cannot close checker lifecycle: %v\n", err)
	}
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
