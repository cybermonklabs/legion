// Package quintrun runs `quint run` for the model replays. It holds the command and its process and
// nothing that reads a trace, so a build action that runs it is keyed on this code, not on the
// decoders in modelreplay.
package quintrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Options name one `quint run`: the model file relative to the repository root, the module to
// run, and the seed and bounds of the run.
type Options struct {
	Main            string
	Module          string
	Seed            string
	Traces, Samples int
	Steps           int
}

// Check refuses options that name no run.
func (o Options) Check() error {
	if !filepath.IsLocal(o.Main) || o.Traces < 1 || o.Samples < 1 || o.Steps < 1 || o.Seed == "" {
		return fmt.Errorf("invalid Quint run options: %+v", o)
	}
	return nil
}

// Flags are the flags of the run that opts names, in the order an archive's record holds them.
func Flags(opts Options) []string {
	var flags []string
	if opts.Module != "" {
		flags = append(flags, "--main="+strings.ToLower(opts.Module))
	}
	return append(flags, "--n-traces="+strconv.Itoa(opts.Traces), "--max-samples="+strconv.Itoa(opts.Samples),
		"--max-steps="+strconv.Itoa(opts.Steps), "--seed="+opts.Seed,
		"--mbt", "--n-threads=1", "--backend=rust", "--verbosity=1")
}

// Record is the model and the flags of the run, the line an archive of its traces records.
func Record(opts Options) string {
	return opts.Main + " " + strings.Join(Flags(opts), " ")
}

// Args are the arguments of `quint run` of the model file, with its traces written to dir.
func Args(file, dir string, opts Options) []string {
	return append([]string{"run", file, "--out-itf=" + filepath.Join(dir, "trace_{seq}.itf.json")}, Flags(opts)...)
}

// ErrDownload says that Quint tried to download a tool rather than use the pinned one.
var ErrDownload = errors.New("Quint tried to download a tool")

// Environment is base with QUINT_HOME set to home and colour turned off.
func Environment(base []string, home string) []string {
	env := slices.DeleteFunc(slices.Clone(base), func(value string) bool { return strings.HasPrefix(value, "QUINT_HOME=") })
	return append(env, "QUINT_HOME="+home, "NO_COLOR=1", "FORCE_COLOR=0")
}

// Run runs binary as `quint run` of root/opts.Main in env, with its traces written to dir, and
// returns its combined output. Quint runs in the model's directory and is given the model's base
// name, wherever the checkout is.
func Run(ctx context.Context, binary string, env []string, root string, opts Options, dir string) ([]byte, error) {
	return RunTo(ctx, nil, binary, env, root, opts, dir)
}

// RunTo is Run that also writes Quint's output to w while Quint runs, so a process that is killed
// before it exits leaves what it printed. A nil w writes it nowhere else.
func RunTo(ctx context.Context, w io.Writer, binary string, env []string, root string, opts Options, dir string) ([]byte, error) {
	if err := opts.Check(); err != nil {
		return nil, err
	}
	file := filepath.Join(root, opts.Main)
	cmd := exec.CommandContext(ctx, binary, Args(filepath.Base(file), dir, opts)...)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(slices.Clip(env), "PWD="+cmd.Dir)
	var buffer bytes.Buffer
	var sink io.Writer = &buffer
	if w != nil {
		sink = io.MultiWriter(&buffer, w)
	}
	cmd.Stdout, cmd.Stderr = sink, sink
	err := cmd.Run()
	out := buffer.Bytes()
	if text := string(out); strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		return out, ErrDownload
	}
	if err != nil {
		return out, fmt.Errorf("quint run %s: %w", opts.Main, err)
	}
	return out, nil
}
