package process

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const CleanupWait = 3 * time.Second

const PipeWait = time.Second

const pollInterval = 10 * time.Millisecond

type Command struct {
	*exec.Cmd
	ctx        context.Context
	cleanupErr error
}

func CommandContext(ctx context.Context, name string, args ...string) *Command {
	c := &Command{Cmd: exec.CommandContext(ctx, name, args...), ctx: ctx}
	configure(c)
	c.WaitDelay = PipeWait
	return c
}

func (c *Command) Run() error {
	start := time.Now()
	err := c.Cmd.Run()
	Row154Child(start, time.Now(), c.Cmd, err, 2)
	if c.cleanupErr != nil {
		log.Printf("quality: command %s: %v", c.Path, c.cleanupErr)
		return errors.Join(c.ctx.Err(), c.cleanupErr)
	}
	if ctxErr := c.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

var row154Mu sync.Mutex

// Row154On turns the measurement lines on; TestMain sets it from -row154.trace, which only the
// main test binary gets, so a helper copy of the binary writes none into the output its test reads.
var Row154On bool

// Row154Line writes one tab-separated measurement line to standard error, which Bazel keeps in
// the label's test.log.
func Row154Line(fields ...string) {
	if !Row154On {
		return
	}
	row154Mu.Lock()
	defer row154Mu.Unlock()
	fmt.Fprintln(os.Stderr, "ROW154\t"+strings.Join(fields, "\t"))
}

func row154Stamp(t time.Time) string {
	return fmt.Sprintf("%.6f", float64(t.UnixMicro())/1e6)
}

// Row154Child records one finished child: its start and end, wall and CPU milliseconds, exit,
// directory, argument list and the quality frames that started it.
func Row154Child(start, end time.Time, cmd *exec.Cmd, runErr error, skip int) {
	if !Row154On {
		return
	}
	exit, user, sys := "-", "-", "-"
	if s := cmd.ProcessState; s != nil {
		exit = fmt.Sprint(s.ExitCode())
		user = fmt.Sprintf("%.1f", float64(s.UserTime().Microseconds())/1e3)
		sys = fmt.Sprintf("%.1f", float64(s.SystemTime().Microseconds())/1e3)
	} else if runErr != nil {
		exit = "err:" + runErr.Error()
	}
	args := make([]string, 0, len(cmd.Args))
	for i, a := range cmd.Args {
		switch {
		case strings.HasSuffix(a, "/node_modules/typescript/lib/tsc.js"):
			a = "tsc.js"
		case i > 0 && cmd.Args[i-1] == "-e":
			a = "<script>"
		case len(a) > 120:
			a = a[:120] + "…"
		}
		args = append(args, a)
	}
	if len(args) > 12 {
		args = append(args[:12], fmt.Sprintf("…(%d args)", len(cmd.Args)))
	}
	var pcs [32]uintptr
	n := runtime.Callers(skip+1, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var chain []string
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "tools/quality/internal/") && !strings.Contains(f.Function, "internal/process.") {
			chain = append(chain, fmt.Sprintf("%s@%s:%d", f.Function[strings.LastIndex(f.Function, "/")+1:], filepath.Base(f.File), f.Line))
		}
		if !more {
			break
		}
	}
	Row154Line("child", row154Stamp(start), row154Stamp(end), fmt.Sprintf("%.1f", float64(end.Sub(start).Microseconds())/1e3),
		user, sys, exit, cmd.Dir, strings.Join(args, " "), strings.Join(chain, " < "))
}
