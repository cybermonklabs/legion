package onesource

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Process is a program that the run starts beside itself. What it writes stays in a file of the
// pod, since a server's log can quote a row.
type Process struct {
	name Word
	cmd  *exec.Cmd
	over chan struct{}
	end  error
}

const (
	stopWithin = 45 * time.Second
	lookEvery  = 200 * time.Millisecond
)

// Start runs a program with this environment alone and its output in dir.
func Start(name Word, dir, path string, env []string, args ...string) (*Process, error) {
	out, err := os.OpenFile(filepath.Join(dir, string(name)+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, Fail("the file for the output of "+name, err)
	}
	cmd := exec.Command(path, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, Fail("starting "+name, errors.Join(err, out.Close()))
	}
	p := &Process{name: name, cmd: cmd, over: make(chan struct{})}
	go func() {
		p.end = errors.Join(cmd.Wait(), out.Close())
		close(p.over)
	}()
	return p, nil
}

// Wait waits for the end of the program.
func (p *Process) Wait(ctx context.Context) error {
	select {
	case <-p.over:
		if p.end != nil {
			return Fail(p.name, p.end)
		}
		return nil
	case <-ctx.Done():
		return errors.Join(Fail(p.name, ctx.Err()), p.Stop())
	}
}

// Until waits until ready says yes, and stops where the program ends or the time runs out first.
func (p *Process) Until(ctx context.Context, within time.Duration, ready func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for !ready(ctx) {
		select {
		case <-p.over:
			return Fail(p.name+" ended before it was ready", errors.Join(p.end, Refuse("it ended")))
		case <-ctx.Done():
			return Fail(p.name+" was not ready in time", ctx.Err())
		case <-tick.C:
		}
	}
	return nil
}

// Stop asks the program to end, and ends it where it does not.
func (p *Process) Stop() error {
	if p == nil {
		return nil
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.over:
		return nil
	case <-time.After(stopWithin):
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	<-p.over
	return Refuse(p.name + " did not end by itself")
}
