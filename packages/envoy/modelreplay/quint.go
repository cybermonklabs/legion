package modelreplay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"gopkg.in/yaml.v3"
)

const rootMarker = ".bazelversion"
const toolHint = "Run the Bazel target that declares Quint and its evaluator."

type QuintRunner struct {
	root, binary, home, version, evaluator string
	evaluatorPath                          string
	env                                    []string
	binaryDigest, evaluatorDigest          string
}

func Quint(t testing.TB) QuintRunner {
	t.Helper()
	runner, err := findQuint(t.Context())
	if err != nil {
		t.Fatalf("model replay unavailable: %v. %s", err, toolHint)
	}
	return runner
}

func (q QuintRunner) WithModelRoot(root string) QuintRunner {
	q.root = root
	return q
}

func findQuint(ctx context.Context) (QuintRunner, error) {
	binary, err := exec.LookPath("quint")
	if err != nil {
		return QuintRunner{}, fmt.Errorf("pinned quint not on PATH: %w", err)
	}
	root, err := RepoRoot()
	if err != nil {
		return QuintRunner{}, err
	}
	version, evaluator, err := readQuintPins(root)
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
	path := filepath.Join(home, "rust-evaluator-v"+evaluator, "quint_evaluator")
	if _, err := exec.LookPath(path); err != nil {
		return QuintRunner{}, fmt.Errorf("QUINT_HOME lacks the executable pinned evaluator %s: %w", path, err)
	}
	return QuintRunner{
		root: root, binary: binary, home: home, version: version, evaluator: evaluator, evaluatorPath: path,
	}, nil
}

func (q QuintRunner) withToolDigests() (QuintRunner, error) {
	var err error
	if q.binaryDigest == "" {
		if q.binaryDigest, err = executableDigest(q.binary); err != nil {
			return q, err
		}
	}
	if q.evaluatorDigest == "" && q.evaluatorPath != "" {
		if q.evaluatorDigest, err = executableDigest(q.evaluatorPath); err != nil {
			return q, err
		}
	}
	return q, nil
}

var executableDigests sync.Map

type executableIdentity struct {
	path          string
	device, inode uint64
	size, changed int64
}

func executableDigest(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("hash executable %s: %w", path, err)
	}
	identity := executableIdentity{path: path, size: info.Size(), changed: info.ModTime().UnixNano()}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		identity.device, identity.inode = uint64(stat.Dev), uint64(stat.Ino)
	}
	if taken, ok := executableDigests.Load(identity); ok {
		return taken.(string), nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("hash executable %s: %w", path, err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("hash executable %s: %w", path, err)
	}
	taken := hex.EncodeToString(digest.Sum(nil))
	executableDigests.Store(identity, taken)
	return taken, nil
}

func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir = filepath.Clean(dir)
	top := runfilesRoot(dir)
	for {
		if _, err := os.Stat(filepath.Join(dir, rootMarker)); err == nil {
			return dir, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if dir == top {
			return "", fmt.Errorf("cannot find %s above the test package up to TEST_SRCDIR %s", rootMarker, top)
		}
		if parent == dir {
			return "", fmt.Errorf("cannot find %s above the test package", rootMarker)
		}
		dir = parent
	}
}

func runfilesRoot(dir string) string {
	root := os.Getenv("TEST_SRCDIR")
	if !filepath.IsAbs(root) {
		return ""
	}
	root = filepath.Clean(root)
	if rel, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return root
}

func readQuintPins(root string) (version, evaluator string, err error) {
	if os.Getenv("QUINT_ROW") == "" && os.Getenv("QUINT_EVALUATOR_ROW") == "" && runfilesRoot(root) == "" {
		return readCheckoutQuintPins(filepath.Join(root, ".github", "ci-tools.yaml"))
	}
	version, err = readQuintRow("QUINT_ROW", "quint")
	if err != nil {
		return "", "", err
	}
	evaluator, err = readQuintRow("QUINT_EVALUATOR_ROW", "quint-evaluator")
	return version, evaluator, err
}

func readCheckoutQuintPins(path string) (version, evaluator string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	var pins struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &pins); err != nil {
		return "", "", fmt.Errorf("read %s: %w", path, err)
	}
	for _, tool := range pins.Tools {
		switch tool.Name {
		case "quint":
			version = tool.Version
		case "quint-evaluator":
			evaluator = tool.Version
		}
	}
	if version == "" || evaluator == "" {
		return "", "", fmt.Errorf("%s must pin quint and quint-evaluator", path)
	}
	return version, evaluator, nil
}

func readQuintRow(env, name string) (string, error) {
	path := os.Getenv(env)
	if path == "" {
		return "", fmt.Errorf("%s is unset", env)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", env, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 || (fields[0] != name && fields[0] != name+"-aarch64") {
		return "", fmt.Errorf("%s (%s) does not name a %s pin row", env, path, name)
	}
	return fields[1], nil
}

type RunOptions struct {
	Main            string
	Module          string
	Seed            string
	Traces, Samples int
	Steps           int
	// Invariant names a definition of Module for the run to check, with Traces 1. The run stops
	// at the first sample that violates it and returns that sample's trace; a run that finds no
	// violation in Samples returns one trace that holds it.
	Invariant string
}

func (q QuintRunner) Run(t testing.TB, opts RunOptions) []Trace {
	t.Helper()
	if !filepath.IsLocal(opts.Main) || opts.Traces < 1 || opts.Samples < 1 || opts.Steps < 1 || opts.Seed == "" ||
		(opts.Invariant != "" && opts.Traces != 1) {
		t.Fatalf("model replay unavailable: invalid Quint run options: %+v", opts)
	}
	return q.traces(t, opts)
}

type traceExport interface {
	main() string
	inputs() string
	export(t testing.TB, q QuintRunner, dir string) []Trace
	load(t testing.TB, dir string) []Trace
}

func (q QuintRunner) traces(t testing.TB, e traceExport) []Trace {
	t.Helper()
	q.env = q.environment()
	if cache := os.Getenv(TraceCacheEnv); cache != "" {
		return q.cached(t, cache, e)
	}
	return e.export(t, q, t.TempDir())
}

func traceFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, tracePrefix) && strings.HasSuffix(name, traceSuffix) {
			files = append(files, filepath.Join(dir, name))
		}
	}
	return files, nil
}

const tracePrefix, traceSuffix = "trace_", ".itf.json"

func loadTraces(t testing.TB, main, dir string, read func(io.Reader) (Trace, error)) []Trace {
	t.Helper()
	files, err := traceFiles(dir)
	if err != nil || len(files) == 0 {
		t.Fatalf("model replay unavailable: quint left no ITF traces of %s in %s (%v)", main, dir, err)
	}
	traces, faults := make([]Trace, len(files)), make([]error, len(files))
	var readers sync.WaitGroup
	free := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i, path := range files {
		readers.Go(func() {
			free <- struct{}{}
			defer func() { <-free }()
			traces[i], faults[i] = readTraceFile(path, read)
		})
	}
	readers.Wait()
	for i, trace := range traces {
		if faults[i] != nil {
			t.Fatalf("model replay unavailable: %s: %v", trace.Name, faults[i])
		}
		t.Logf("read %s: %d states", trace.Name, len(trace.States))
	}
	return traces
}

func (opts RunOptions) main() string { return opts.Main }

func (opts RunOptions) threads() int {
	if opts.Invariant != "" {
		return 1
	}
	return 4
}

func (opts RunOptions) inputs() string {
	return fmt.Sprintf("main %s\nmodule %s\nseed %s\ntraces %d\nsamples %d\nsteps %d\ninvariant %s\n",
		opts.Main, opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps, opts.Invariant)
}

func (opts RunOptions) load(t testing.TB, dir string) []Trace {
	t.Helper()
	return loadTraces(t, opts.Main, dir, ReadITF)
}

func (opts RunOptions) export(t testing.TB, q QuintRunner, dir string) []Trace {
	t.Helper()
	args := []string{"--mbt", "--out-itf=" + filepath.Join(dir, tracePrefix+"{seq}"+traceSuffix),
		"--n-traces=" + strconv.Itoa(opts.Traces), "--max-samples=" + strconv.Itoa(opts.Samples),
		"--max-steps=" + strconv.Itoa(opts.Steps), "--seed=" + opts.Seed,
		"--n-threads=" + strconv.Itoa(opts.threads()), "--backend=rust", "--verbosity=1"}
	if opts.Module != "" {
		args = append(args, "--main="+opts.Module)
	}
	if opts.Invariant != "" {
		args = append(args, "--invariant="+opts.Invariant)
	}
	out, err := q.command(t, "run", opts.Main, args...)
	var exit *exec.ExitError
	violated := opts.Invariant != "" && errors.As(err, &exit) && exit.ExitCode() == 1
	if err != nil && !violated {
		t.Fatalf("model replay unavailable: quint run %s: %v\n%s", opts.Main, err, out)
	}
	if files, err := traceFiles(dir); err != nil || len(files) == 0 {
		t.Fatalf("model replay unavailable: quint run %s wrote no ITF traces (%v)\n%s", opts.Main, err, out)
	}
	traces := opts.load(t, dir)
	if violated && !slices.ContainsFunc(traces, func(trace Trace) bool { return trace.violation }) {
		t.Fatalf("model replay unavailable: quint run %s exited 1 without writing a trace that violates %s\n%s", opts.Main, opts.Invariant, out)
	}
	return traces
}

func (q QuintRunner) command(t testing.TB, subcommand, main string, args ...string) ([]byte, error) {
	t.Helper()
	file := filepath.Join(q.root, main)
	cmd := exec.CommandContext(t.Context(), q.binary, append([]string{subcommand, file}, args...)...)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(q.environment(), "PWD="+cmd.Dir)
	out, err := cmd.CombinedOutput()
	if text := string(out); strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		t.Fatalf("model replay unavailable: Quint tried to download a tool; %s\n%s", toolHint, out)
	}
	return out, err
}

func (q QuintRunner) environment() []string {
	if q.env != nil {
		return q.env
	}
	env := os.Environ()
	env = slices.DeleteFunc(env, func(value string) bool { return strings.HasPrefix(value, "QUINT_HOME=") })
	return append(env, "QUINT_HOME="+q.home, "NO_COLOR=1", "FORCE_COLOR=0")
}

func readTraceFile(path string, read func(io.Reader) (Trace, error)) (Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return Trace{}, err
	}
	defer f.Close()
	trace, err := read(f)
	trace.Name = filepath.Base(path)
	return trace, err
}
