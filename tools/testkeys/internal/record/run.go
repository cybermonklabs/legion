package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

func straceFlags(marks bool) []string {
	calls := "trace=%file,clone,clone3,fork,vfork,execve,execveat,connect,bind,getsockname,getdents64"
	if !marks {
		calls += ",write"
	}
	return []string{"-f", "-qq", "-y", "-e", "abbrev=!execve", "-I", "3", "-s", "65536", "--seccomp-bpf", "-e", calls}
}

// Options is one recording run of a Go test binary: strace, the binary with its arguments and
// environment (nil for the recorder's own), where record paths are named from (Layout, whose Dir
// the binary starts in), and Work, the directory for the traces. With Marks, the binary is one
// rules_go built with Legion's patch, which stats a marker path under MarkDir as each top-level
// test starts and ends; strace then needs no stop at every write to see the test-status lines,
// and a subtest takes its top-level test's record.
type Options struct {
	Strace string
	Binary string
	Args   []string
	Env    []string
	Layout Layout
	Work   string
	Marks  bool
	Stdout io.Writer
	Stderr io.Writer
}

// RecordsPath is where, under a Bazel test's undeclared outputs, its recorder writes the records.
const RecordsPath = "testkeys/records.json"

// Records is what one recording run wrote: each test's inputs by name, and the run's own outside
// any test. Mode is "normal" for one run of the binary's tests and "alone" for one process for
// each top-level test. Seconds is the wall time of the traced runs, Reduce the time spent reading
// the traces and the files they name, and Calls the calls strace stopped the run at, by name,
// with TraceBytes the size of what it printed: where the cost of a record goes.
type Records struct {
	Format     int                `json:"format"`
	Mode       string             `json:"mode"`
	Exit       int                `json:"exit"`
	Seconds    float64            `json:"seconds"`
	Reduce     float64            `json:"reduce_seconds"`
	TraceBytes int64              `json:"trace_bytes"`
	Calls      map[string]int     `json:"calls"`
	Tests      map[string]*Inputs `json:"tests"`
	Base       *Inputs            `json:"base,omitempty"`
}

// For returns the record of a test or subtest. A subtest the run marked no start of, as a run
// with Marks does not, takes its top-level test's record, which holds all the subtest did.
func (r *Records) For(name string) *Inputs {
	if in := r.Tests[name]; in != nil {
		return in
	}
	if top, _, ok := strings.Cut(name, "/"); ok {
		return r.Tests[top]
	}
	return nil
}

// Read reads a records file.
func Read(path string) (*Records, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := Decode(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// Decode reads records as Write writes them.
func Decode(rd io.Reader) (*Records, error) {
	var r Records
	if err := json.NewDecoder(rd).Decode(&r); err != nil {
		return nil, err
	}
	if r.Format != Format {
		return nil, fmt.Errorf("records of format %d, not %d", r.Format, Format)
	}
	return &r, nil
}

// Write writes a records file.
func (r *Records) Write(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Normal runs the binary once with its arguments under strace and records each test it runs.
// The error is about the recording; the binary's own exit status is in Exit.
func Normal(ctx context.Context, o Options) (*Records, error) {
	out := &Records{Format: Format, Mode: "normal", Tests: map[string]*Inputs{}, Calls: map[string]int{}}
	red, seconds, exit, err := o.traced(ctx, o.Args, "normal")
	out.Seconds, out.Exit = seconds, exit
	if err != nil {
		return out, err
	}
	start := time.Now()
	reduced := red()
	out.Reduce = time.Since(start).Seconds()
	out.Tests, out.Base = reduced.Tests, reduced.Base
	out.add(reduced)
	return out, nil
}

// Alone runs each named top-level test in a process of its own under strace, with the binary's
// other arguments, and records it and its subtests.
func Alone(ctx context.Context, o Options, names []string) (*Records, error) {
	out := &Records{Format: Format, Mode: "alone", Tests: map[string]*Inputs{}, Calls: map[string]int{}}
	var reduceSeconds float64
	for i, name := range names {
		args := append([]string{"-test.run", "^" + regexp.QuoteMeta(name) + "$"}, o.Args...)
		red, seconds, exit, err := o.traced(ctx, args, fmt.Sprintf("alone-%d", i))
		out.Seconds += seconds
		if exit != 0 {
			out.Exit = exit
		}
		if err != nil {
			return out, err
		}
		start := time.Now()
		reduced := red()
		reduceSeconds += time.Since(start).Seconds()
		out.add(reduced)
		for test, in := range reduced.Tests {
			if test == name || strings.HasPrefix(test, name+"/") {
				out.Tests[test] = in
			}
		}
	}
	out.Reduce = reduceSeconds
	return out, nil
}

func (r *Records) add(red *Reduced) {
	r.TraceBytes += red.traceBytes
	for name, n := range red.calls {
		r.Calls[name] += n
	}
}

// List returns the binary's top-level tests, as its own -test.list prints them.
func List(ctx context.Context, o Options) ([]string, error) {
	cmd := exec.CommandContext(ctx, o.Binary, "-test.list", "^(Test|Example|Fuzz)")
	cmd.Env = o.Env
	cmd.Dir = o.Layout.Dir
	cmd.Stderr = o.Stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s -test.list: %w", o.Binary, err)
	}
	return strings.Fields(string(b)), nil
}

// TracePath is where a traced run of the given name writes its trace: "normal" for Normal's
// run, and "alone-<n>" for Alone's n-th process.
func (o Options) TracePath(name string) string {
	return filepath.Join(o.Work, name+".strace")
}

func (o Options) traced(ctx context.Context, args []string, name string) (func() *Reduced, float64, int, error) {
	if err := os.MkdirAll(o.Work, 0o755); err != nil {
		return nil, 0, 0, err
	}
	tracePath := o.TracePath(name)
	cmdArgs := append(append(append([]string(nil), straceFlags(o.Marks)...), "-o", tracePath, "--", o.Binary), args...)
	cmd := exec.CommandContext(ctx, o.Strace, cmdArgs...)
	cmd.Env = o.Env
	if o.Marks {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(slices.Clone(cmd.Env), "TESTKEYS_MARKS=1")
	}
	cmd.Dir = o.Layout.Dir
	cmd.Stdout, cmd.Stderr = o.Stdout, o.Stderr
	start := time.Now()
	err := cmd.Run()
	seconds := time.Since(start).Seconds()
	exit := 0
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		exit = exitErr.ExitCode()
	case err != nil:
		return nil, seconds, -1, fmt.Errorf("start strace: %w", err)
	}
	read := func() *Reduced {
		f, err := os.Open(tracePath)
		if err != nil {
			return lostRun(fmt.Sprintf("read the trace: %v", err))
		}
		defer f.Close()
		t, err := parseTrace(f)
		if err != nil {
			return lostRun(fmt.Sprintf("read the trace: %v", err))
		}
		red := reduce(t, o.Layout)
		red.calls = map[string]int{}
		for _, c := range t.calls {
			red.calls[c.name]++
		}
		if info, err := f.Stat(); err == nil {
			red.traceBytes = info.Size()
		}
		return red
	}
	return read, seconds, exit, nil
}

// Started reports whether a trace shows the traced binary running: strace printed its first
// call, an exec that succeeded.
func Started(tracePath string) bool {
	f, err := os.Open(tracePath)
	if err != nil {
		return false
	}
	defer f.Close()
	t, err := parseTrace(io.LimitReader(f, 1<<20))
	if err != nil || len(t.calls) == 0 {
		return false
	}
	c := t.calls[0]
	return (c.name == "execve" || c.name == "execveat") && c.ret == "0"
}

func lostRun(why string) *Reduced {
	return &Reduced{Tests: map[string]*Inputs{}, Base: &Inputs{Format: Format, Reason: why}}
}
