package modelreplay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"testing"
)

// TraceCacheEnv names a per-run trace directory shared by replay packages and fault trees.
// Run keys entries by the pinned tools, run options, and transitive model source contents.
// Unset, every call generates its own traces. The LEGION_TEST_ prefix lets this test
// input survive the daemon tests' fixtureenv.Guard environment cleanup.
const TraceCacheEnv = "LEGION_TEST_MODEL_TRACE_CACHE"

// cached serializes producers across processes and publishes only complete runs by rename.
func (q QuintRunner) cached(t testing.TB, cache string, opts RunOptions) string {
	t.Helper()
	key, err := q.traceKey(opts)
	if err != nil {
		t.Fatalf("model replay unavailable: key the cached traces of %s: %v", opts.Main, err)
	}
	dir := filepath.Join(cache, key)
	if hasTraces(dir) {
		t.Logf("Quint traces of %s %s (seed %s) reused from %s", opts.Main, opts.Module, opts.Seed, dir)
		return dir
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("model replay unavailable: trace cache: %v", err)
	}
	lock, err := os.OpenFile(filepath.Join(cache, key+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("model replay unavailable: trace cache lock: %v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("model replay unavailable: trace cache lock: %v", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if hasTraces(dir) {
		t.Logf("Quint traces of %s %s (seed %s) reused from %s", opts.Main, opts.Module, opts.Seed, dir)
		return dir
	}
	scratch, err := os.MkdirTemp(cache, key+".tmp-")
	if err != nil {
		t.Fatalf("model replay unavailable: trace cache: %v", err)
	}
	defer os.RemoveAll(scratch)
	q.generate(t, opts, scratch)
	if err := os.Rename(scratch, dir); err != nil {
		t.Fatalf("model replay unavailable: publish the cached traces: %v", err)
	}
	return dir
}

func hasTraces(dir string) bool {
	files, err := filepath.Glob(filepath.Join(dir, "trace_*.itf.json"))
	return err == nil && len(files) > 0
}

// traceKey uses repository-relative paths so identical fault trees share an entry.
func (q QuintRunner) traceKey(opts RunOptions) (string, error) {
	files, err := quintSources(filepath.Join(q.root, opts.Main))
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "quint %s\nevaluator %s\nmain %s\nmodule %s\nseed %s\ntraces %d\nsamples %d\nsteps %d\n",
		q.version, q.evaluator, opts.Main, opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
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

var quintImport = regexp.MustCompile(`\bfrom\s+"([^"]+)"`)

// quintSources returns the main file and its transitive imports in name order.
// Imports are relative to their importing file, with or without the .qnt suffix.
func quintSources(main string) ([]string, error) {
	seen := map[string]bool{}
	queue := []string{filepath.Clean(main)}
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		content, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		for _, match := range quintImport.FindAllSubmatch(content, -1) {
			imported := filepath.Join(filepath.Dir(file), string(match[1]))
			if filepath.Ext(imported) != ".qnt" {
				imported += ".qnt"
			}
			queue = append(queue, imported)
		}
	}
	files := make([]string, 0, len(seen))
	for file := range seen {
		files = append(files, file)
	}
	slices.Sort(files)
	return files, nil
}
