package modelreplay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TraceCacheEnv names a per-run trace directory shared by replay packages and fault trees.
// Run keys an entry by the pinned tools' versions and contents, the run options, the inherited
// QUINT_ variables and the sources the pinned parser resolves (traceKey). Unset, every call
// generates its own traces. The LEGION_TEST_ prefix lets this test input survive the daemon
// tests' fixtureenv.Guard environment cleanup.
const TraceCacheEnv = "LEGION_TEST_MODEL_TRACE_CACHE"

// cached serializes producers across processes and publishes, by rename, only a run whose
// every trace decoded.
func (q QuintRunner) cached(t testing.TB, cache string, opts RunOptions) []Trace {
	t.Helper()
	key, err := q.traceKey(t, opts)
	if err != nil {
		t.Fatalf("model replay unavailable: key the cached traces of %s: %v", opts.Main, err)
	}
	dir := filepath.Join(cache, key)
	if hasTraces(dir) {
		t.Logf("Quint traces of %s %s (seed %s) reused from %s", opts.Main, opts.Module, opts.Seed, dir)
		return loadTraces(t, opts.Main, dir)
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("model replay unavailable: trace cache: %v", err)
	}
	lock, err := os.OpenFile(filepath.Join(cache, key+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("model replay unavailable: trace cache lock: %v", err)
	}
	defer lock.Close()
	if err := lockTraceCache(t, lock); err != nil {
		t.Fatalf("model replay unavailable: trace cache lock: %v", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if hasTraces(dir) {
		t.Logf("Quint traces of %s %s (seed %s) reused from %s", opts.Main, opts.Module, opts.Seed, dir)
		return loadTraces(t, opts.Main, dir)
	}
	scratch, err := os.MkdirTemp(cache, key+".tmp-")
	if err != nil {
		t.Fatalf("model replay unavailable: trace cache: %v", err)
	}
	defer os.RemoveAll(scratch)
	traces := q.generate(t, opts, scratch)
	if err := os.Rename(scratch, dir); err != nil {
		t.Fatalf("model replay unavailable: publish the cached traces: %v", err)
	}
	return traces
}

// The lock file is stable: unlinking it would let callers lock different inodes. The wait ends
// with the caller's test context, so a cancelled caller leaves it rather than waiting on a
// producer that is still alive.
func lockTraceCache(t testing.TB, lock *os.File) error {
	t.Helper()
	ctx := t.Context()
	var retry *time.Ticker
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if retry == nil {
			t.Logf("waiting for trace cache lock %s", lock.Name())
			retry = time.NewTicker(10 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
	}
}

func hasTraces(dir string) bool {
	files, err := filepath.Glob(filepath.Join(dir, "trace_*.itf.json"))
	return err == nil && len(files) > 0
}

// traceKey uses repository-relative paths so identical fault trees share an entry.
func (q QuintRunner) traceKey(t testing.TB, opts RunOptions) (string, error) {
	t.Helper()
	files, err := q.quintSources(t, filepath.Join(q.root, opts.Main))
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "quint %s\nevaluator %s\nmain %s\nmodule %s\nseed %s\ntraces %d\nsamples %d\nsteps %d\n",
		q.version, q.evaluator, opts.Main, opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	fmt.Fprintf(h, "quint executable %s\nevaluator executable %s\n", q.binaryDigest, q.evaluatorDigest)
	var quintEnv []string
	for _, value := range q.environment() {
		if strings.HasPrefix(value, "QUINT_") {
			quintEnv = append(quintEnv, value)
		}
	}
	slices.Sort(quintEnv)
	for _, value := range quintEnv {
		fmt.Fprintf(h, "env %d:%s\n", len(value), value)
	}
	for _, file := range files {
		rel, err := filepath.Rel(q.root, file)
		if err != nil {
			return "", err
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "file %s %d\n", filepath.ToSlash(rel), len(content))
		h.Write(content)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// quintSources reads the pinned parser's source map, not a second implementation of
// Quint's comment, string, import, instance, and path-resolution grammar.
func (q QuintRunner) quintSources(t testing.TB, main string) ([]string, error) {
	t.Helper()
	scratch := t.TempDir()
	sourceMap := filepath.Join(scratch, "sources.json")
	cmd := exec.CommandContext(t.Context(), q.binary, "parse", main,
		"--out="+filepath.Join(scratch, "parsed.json"), "--source-map="+sourceMap)
	cmd.Dir = filepath.Dir(main)
	cmd.Env = append(q.environment(), "PWD="+cmd.Dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("resolve Quint sources: %w\n%s", err, out)
	}
	content, err := os.ReadFile(sourceMap)
	if err != nil {
		return nil, err
	}
	var resolved struct {
		SourceIndex map[string]string `json:"sourceIndex"`
	}
	if err := json.Unmarshal(content, &resolved); err != nil {
		return nil, fmt.Errorf("read Quint source map: %w", err)
	}
	if len(resolved.SourceIndex) == 0 {
		return nil, fmt.Errorf("Quint source map contains no sources for %s", main)
	}
	seen := make(map[string]bool, len(resolved.SourceIndex))
	files := make([]string, 0, len(resolved.SourceIndex))
	for _, file := range resolved.SourceIndex {
		if !seen[file] {
			seen[file] = true
			files = append(files, file)
		}
	}
	slices.Sort(files)
	return files, nil
}
