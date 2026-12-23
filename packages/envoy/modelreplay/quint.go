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
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"gopkg.in/yaml.v3"
)

var pinFiles = []string{
	filepath.Join("packages", "envoy", "modelreplay", "quint_rows.yaml"),
	filepath.Join(".github", "ci-tools.yaml"),
}

const installHint = "Install with `bash .github/actions/install-model-tools/install.sh <tools dir>`. " +
	"Add the directory of the printed QUINT to PATH. Export the printed QUINT_HOME."

// QuintRunner runs the pinned Quint in the repository containing the test package.
type QuintRunner struct {
	root, binary, home, version, evaluator string
	evaluatorPath                          string
	env                                    []string
	binaryDigest, evaluatorDigest          string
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
	root, pins, err := RepoRoot()
	if err != nil {
		return QuintRunner{}, err
	}
	version, evaluator, err := readQuintPins(pins)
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

// RepoRoot is the repository's root, the first directory walking up from the test's working
// directory that holds one of pinFiles, and the path of the first of them it holds. Under Bazel,
// whose go_test starts in its runfiles (TEST_SRCDIR), the walk stops at their root: above it, a
// test run outside the sandbox reaches the execroot's links into the live checkout, whose manifest
// no target declares, so a target whose data lost :quint_rows fails by name rather than read it. A
// test whose working directory is outside the runfiles walks up to the file system's root: a plain
// go test, and one a program starts in a tree of its own while TEST_SRCDIR is still set, as the
// models command starts a model's Go test in its scratch tree, which holds the manifest.
func RepoRoot() (root, pins string, err error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	dir = filepath.Clean(dir)
	top := runfilesRoot(dir)
	for {
		for _, candidate := range pinFiles {
			path := filepath.Join(dir, candidate)
			if _, err := os.Stat(path); err == nil {
				return dir, path, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", "", err
			}
		}
		parent := filepath.Dir(dir)
		if dir == top {
			return "", "", fmt.Errorf("cannot find any of %s above the test package up to the root of its runfiles, TEST_SRCDIR %s: a Bazel test that links this package holds //packages/envoy/modelreplay:quint_rows through the package's data", strings.Join(pinFiles, ", "), top)
		}
		if parent == dir {
			return "", "", fmt.Errorf("cannot find any of %s above the test package", strings.Join(pinFiles, ", "))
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

func readQuintPins(path string) (version, evaluator string, err error) {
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
	if version == "" {
		return "", "", fmt.Errorf("%s has no version for quint", path)
	}
	if evaluator == "" {
		return "", "", fmt.Errorf("%s has no version for quint-evaluator", path)
	}
	return version, evaluator, nil
}

// RunOptions sets the seed and bounds of a single-threaded Quint simulation.
type RunOptions struct {
	Main            string
	Module          string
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
	q.env = q.environment()
	if cache := os.Getenv(TraceCacheEnv); cache != "" {
		return q.cached(t, cache, opts)
	}
	return q.generate(t, opts, t.TempDir())
}

func traceFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, "trace_") && strings.HasSuffix(name, ".itf.json") {
			files = append(files, filepath.Join(dir, name))
		}
	}
	return files, nil
}

func loadTraces(t testing.TB, main, dir string) []Trace {
	t.Helper()
	files, err := traceFiles(dir)
	if err != nil || len(files) == 0 {
		t.Fatalf("model replay unavailable: quint run %s left no ITF traces in %s (%v)", main, dir, err)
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

func (q QuintRunner) generate(t testing.TB, opts RunOptions, dir string) []Trace {
	t.Helper()
	file := filepath.Join(q.root, opts.Main)
	args := []string{"run", file, "--mbt", "--out-itf=" + filepath.Join(dir, "trace_{seq}.itf.json"),
		"--n-traces=" + strconv.Itoa(opts.Traces), "--max-samples=" + strconv.Itoa(opts.Samples),
		"--max-steps=" + strconv.Itoa(opts.Steps), "--seed=" + opts.Seed,
		"--n-threads=1", "--backend=rust", "--verbosity=1"}
	if opts.Module != "" {
		args = append(args, "--main="+opts.Module)
	}
	cmd := exec.CommandContext(t.Context(), q.binary, args...)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(q.environment(), "PWD="+cmd.Dir)
	out, err := cmd.CombinedOutput()
	if text := string(out); strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		t.Fatalf("model replay unavailable: Quint tried to download a tool; %s\n%s", installHint, out)
	}
	if err != nil {
		t.Fatalf("model replay unavailable: quint run %s: %v\n%s", opts.Main, err, out)
	}
	if files, err := traceFiles(dir); err != nil || len(files) == 0 {
		t.Fatalf("model replay unavailable: quint run %s wrote no ITF traces (%v)\n%s", opts.Main, err, out)
	}
	return loadTraces(t, opts.Main, dir)
}

func (q QuintRunner) environment() []string {
	if q.env != nil {
		return q.env
	}
	env := os.Environ()
	env = slices.DeleteFunc(env, func(value string) bool { return strings.HasPrefix(value, "QUINT_HOME=") })
	return append(env, "QUINT_HOME="+q.home, "NO_COLOR=1", "FORCE_COLOR=0")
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
