//go:build ignore

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

type goRun struct {
	mod            module
	build          goBuild
	prefix         string
	problem        string
	env, args      []string
	done           chan struct{}
	stdout, stderr []byte
	exit           int
}

func (r *runner) runAhead(runs []*goRun, workers int) func() {
	ctx, cancel := context.WithCancel(r.ctx)
	runs = slices.DeleteFunc(slices.Clone(runs), func(run *goRun) bool { return run.problem != "" })
	for _, run := range runs {
		run.done = make(chan struct{})
	}
	var next atomic.Int64
	var running sync.WaitGroup
	for range min(workers, len(runs)) {
		running.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(runs)) && ctx.Err() == nil; i = next.Add(1) - 1 {
				run := runs[i]
				run.stdout, run.stderr, run.exit = execute(r.command(ctx, run.mod, run.env, "go", run.args))
				close(run.done)
			}
		})
	}
	return func() {
		cancel()
		running.Wait()
	}
}

func (r *runner) checkStopped() {
	if r.ctx.Err() != nil {
		defect("a signal stopped the run")
	}
}

func (r *runner) output(run *goRun) ([]byte, int) {
	if run.done == nil {
		return r.runLogged(run.mod, run.prefix, run.env, "go", run.args)
	}
	select {
	case <-run.done:
	case <-r.ctx.Done():
	}
	r.checkStopped()
	stdout, stderr := run.stdout, run.stderr
	run.stdout, run.stderr = nil, nil
	r.writeRun(run.mod, run.prefix, run.env, "go", run.args, stdout, stderr, run.exit)
	return stdout, run.exit
}

func (r *runner) runLogged(mod module, prefix string, env []string, name string, args []string) ([]byte, int) {
	stdout, stderr, exit := execute(r.command(r.ctx, mod, env, name, args))
	r.checkStopped()
	r.writeRun(mod, prefix, env, name, args, stdout, stderr, exit)
	return stdout, exit
}

func (r *runner) writeRun(mod module, prefix string, env []string, name string, args []string, stdout, stderr []byte, exit int) {
	shown := strings.ReplaceAll(fmt.Sprintf("cd %s && %s %s %s\n", mod.dir, strings.Join(env, " "), name, strings.Join(args, " ")), r.headTree, r.treeMark)
	r.writeLog(r.logName(prefix, mod, "args"), []byte(shown))
	r.writeLog(r.logName(prefix, mod, "out"), stdout)
	r.writeLog(r.logName(prefix, mod, "err"), stderr)
	r.writeLog(r.logName(prefix, mod, "exit"), []byte(strconv.Itoa(exit)+"\n"))
}

func (r *runner) command(ctx context.Context, mod module, env []string, name string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = filepath.Join(r.headTree, filepath.FromSlash(mod.dir))
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return cmd
}

func execute(cmd *exec.Cmd) ([]byte, []byte, int) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			fmt.Fprintf(&stderr, "\nrole-proof-inventory: %s did not run: %v\n", cmd.Args[0], err)
			exit = -1
		} else {
			exit = exitErr.ExitCode()
		}
	}
	return stdout.Bytes(), stderr.Bytes(), exit
}
