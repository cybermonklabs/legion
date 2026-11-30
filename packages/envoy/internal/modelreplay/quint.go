package modelreplay

//ci:reads .github/ci-tools.yaml readPin reads the Quint and evaluator versions when the installer environment is absent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const pinsPath = ".github/ci-tools.yaml"
const installHint = "Install with `bash .github/actions/install-model-tools/install.sh <tools dir>`. " +
	"Add the directory of the printed QUINT to PATH. Export the printed QUINT_HOME."

// QuintRunner runs the pinned Quint in the repository containing the test package.
type QuintRunner struct {
	root, binary, home string
}

// Quint finds and checks the pinned CLI and evaluator. Missing tools are test failures.
func Quint(t testing.TB) QuintRunner {
	t.Helper()
	runner, err := findQuint(t.Context())
	if err != nil {
		t.Fatalf("model replay unavailable: %v. %s", err, installHint)
	}
	return runner
}

func findQuint(ctx context.Context) (QuintRunner, error) {
	binary, err := exec.LookPath("quint")
	if err != nil {
		return QuintRunner{}, fmt.Errorf("pinned quint not on PATH: %w", err)
	}
	root, err := repoRoot()
	if err != nil {
		return QuintRunner{}, err
	}
	pins := toolPins{path: filepath.Join(root, pinsPath)}
	version, err := pins.readPin("QUINT_VERSION", "quint")
	if err != nil {
		return QuintRunner{}, err
	}
	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	got := strings.TrimSpace(string(out))
	if err != nil {
		return QuintRunner{}, fmt.Errorf("%s --version: %w: %q", binary, err, got)
	}
	if got != version {
		return QuintRunner{}, fmt.Errorf("%s --version gave %q, want pinned Quint %s", binary, got, version)
	}
	home := os.Getenv("QUINT_HOME")
	if home == "" {
		return QuintRunner{}, errors.New("QUINT_HOME is unset")
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return QuintRunner{}, fmt.Errorf("resolve QUINT_HOME: %w", err)
	}
	evaluator, err := pins.readPin("QUINT_EVALUATOR_VERSION", "quint-evaluator")
	if err != nil {
		return QuintRunner{}, err
	}
	path := filepath.Join(home, "rust-evaluator-v"+evaluator, "quint_evaluator")
	if _, err := exec.LookPath(path); err != nil {
		return QuintRunner{}, fmt.Errorf("QUINT_HOME lacks the executable pinned evaluator %s: %w", path, err)
	}
	return QuintRunner{root: root, binary: binary, home: home}, nil
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, pinsPath)); err == nil {
			return dir, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("cannot find %s above the test package", pinsPath)
		}
		dir = parent
	}
}

type toolPins struct {
	path  string
	Tools []struct{ Name, Version string }
}

// readPin uses the installer's version when set, or loads ci-tools.yaml on first use.
func (pins *toolPins) readPin(env, row string) (string, error) {
	if version := os.Getenv(env); version != "" {
		return version, nil
	}
	if pins.Tools == nil {
		content, err := os.ReadFile(pins.path)
		if err != nil {
			return "", err
		}
		if err := yaml.Unmarshal(content, pins); err != nil {
			return "", fmt.Errorf("read %s: %w", pins.path, err)
		}
	}
	for _, tool := range pins.Tools {
		if tool.Name == row && tool.Version != "" {
			return tool.Version, nil
		}
	}
	return "", fmt.Errorf("%s has no version for %s", pins.path, row)
}

// RunOptions sets the seed and bounds of a single-threaded Quint simulation.
type RunOptions struct {
	Main            string // File path relative to the repository root.
	Module          string // Optional main module name.
	Seed            string
	Traces, Samples int
	Steps           int
}

// Run simulates a repository model and reads each ITF file it writes, in file name order.
func (q QuintRunner) Run(t testing.TB, opts RunOptions) []Trace {
	t.Helper()
	if !filepath.IsLocal(opts.Main) || opts.Traces < 1 || opts.Samples < 1 || opts.Steps < 1 || opts.Seed == "" {
		t.Fatalf("model replay unavailable: invalid Quint run options: %+v", opts)
	}
	scratch := t.TempDir()
	file := filepath.Join(q.root, opts.Main)
	args := []string{"run", file, "--mbt", "--out-itf=" + filepath.Join(scratch, "trace_{seq}.itf.json"),
		"--n-traces=" + strconv.Itoa(opts.Traces), "--max-samples=" + strconv.Itoa(opts.Samples),
		"--max-steps=" + strconv.Itoa(opts.Steps), "--seed=" + opts.Seed,
		"--n-threads=1", "--backend=rust", "--verbosity=1"}
	if opts.Module != "" {
		args = append(args, "--main="+opts.Module)
	}
	cmd := exec.CommandContext(t.Context(), q.binary, args...)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(cmd.Environ(), "QUINT_HOME="+q.home, "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	if text := string(out); strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		t.Fatalf("model replay unavailable: Quint tried to download a tool; %s\n%s", installHint, out)
	}
	if err != nil {
		t.Fatalf("model replay unavailable: quint run %s: %v\n%s", opts.Main, err, out)
	}
	files, err := filepath.Glob(filepath.Join(scratch, "trace_*.itf.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("model replay unavailable: quint run %s wrote no ITF traces (%v)\n%s", opts.Main, err, out)
	}
	traces := make([]Trace, 0, len(files))
	for _, path := range files {
		trace, err := readTraceFile(path)
		if err != nil {
			t.Fatalf("model replay unavailable: %s: %v", filepath.Base(path), err)
		}
		t.Logf("read %s: %d states", trace.Name, len(trace.States))
		traces = append(traces, trace)
	}
	return traces
}

func readTraceFile(path string) (Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return Trace{}, err
	}
	defer f.Close()
	trace, err := ReadITF(f)
	trace.Name = filepath.Base(path)
	return trace, err
}
