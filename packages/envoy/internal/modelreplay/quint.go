package modelreplay

//ci:reads .github/ci-tools.yaml readPin reads the Quint and evaluator versions when the installer environment is absent

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const pinsPath = ".github/ci-tools.yaml"
const installHint = "run python3 tests/models/models.py run <model> --depth ci (or use .github/actions/install-model-tools/install.sh <tools dir>)"

// QuintRunner runs the pinned Quint in the repository containing the test package.
type QuintRunner struct {
	root, binary, home string
}

// Quint finds and checks the pinned CLI and evaluator. Missing tools are test failures.
func Quint(t testing.TB) QuintRunner {
	t.Helper()
	binary, err := exec.LookPath("quint")
	if err != nil {
		t.Fatalf("model replay unavailable: pinned quint not on PATH: %v; %s", err, installHint)
	}
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("model replay unavailable: %v; %s", err, installHint)
	}
	version, err := readPin(root, "LEGION_MODELS_QUINT_VERSION", "quint")
	if err != nil {
		t.Fatalf("model replay unavailable: %v; %s", err, installHint)
	}
	out, err := exec.CommandContext(t.Context(), binary, "--version").CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || got != version {
		t.Fatalf("model replay unavailable: %s --version gave %q (%v), want pinned Quint %s; %s", binary, got, err, version, installHint)
	}
	home := os.Getenv("QUINT_HOME")
	if home == "" {
		t.Fatalf("model replay unavailable: QUINT_HOME is unset; %s", installHint)
	}
	home, err = filepath.Abs(home)
	if err != nil {
		t.Fatalf("model replay unavailable: resolve QUINT_HOME: %v; %s", err, installHint)
	}
	evaluator, err := readPin(root, "QUINT_EVALUATOR_VERSION", "quint-evaluator")
	if err != nil {
		t.Fatalf("model replay unavailable: %v; %s", err, installHint)
	}
	path := filepath.Join(home, "rust-evaluator-v"+evaluator, "quint_evaluator")
	if _, err := exec.LookPath(path); err != nil {
		t.Fatalf("model replay unavailable: QUINT_HOME lacks the executable pinned evaluator %s: %v; %s", path, err, installHint)
	}
	return QuintRunner{root: root, binary: binary, home: home}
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

// readPin reads the simple row shape of ci-tools.yaml, not arbitrary YAML.
func readPin(root, env, row string) (string, error) {
	if version := os.Getenv(env); version != "" {
		return version, nil
	}
	path := filepath.Join(root, pinsPath)
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scan := bufio.NewScanner(file)
	inRow := false
	for scan.Scan() {
		line := scan.Text()
		if name, ok := strings.CutPrefix(line, "  - name: "); ok {
			if inRow {
				break
			}
			inRow = name == row
		}
		if version, ok := strings.CutPrefix(line, "    version: "); inRow && ok && version != "" {
			return strings.TrimSpace(version), nil
		}
	}
	if err := scan.Err(); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return "", fmt.Errorf("%s has no version for %s", path, row)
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
