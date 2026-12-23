package modelreplay

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/testwait"
)

// TraceCacheEnv names a per-run trace directory shared by replay packages and fault trees.
// Run keys an entry by the pinned tools' versions and contents, the run options, the inherited
// QUINT_ variables and the sources the pinned parser resolves (traceKey). Unset, every call
// generates its own traces. The LEGION_TEST_ prefix lets this test input survive the daemon
// tests' fixtureenv.Guard environment cleanup.
const TraceCacheEnv = "LEGION_TEST_MODEL_TRACE_CACHE"

func (q QuintRunner) cached(t testing.TB, cache string, opts RunOptions) []Trace {
	t.Helper()
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("model replay unavailable: trace cache: %v", err)
	}
	key, err := q.traceKey(t, cache, opts)
	if err != nil {
		t.Fatalf("model replay unavailable: key the cached traces of %s: %v", opts.Main, err)
	}
	dir := filepath.Join(cache, key)
	if hasTraces(dir) {
		t.Logf("Quint traces of %s %s (seed %s) reused from %s", opts.Main, opts.Module, opts.Seed, dir)
		return loadTraces(t, opts.Main, dir)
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

func lockTraceCache(t testing.TB, lock *os.File) error {
	t.Helper()
	caller := t.Context()
	ctx := caller
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound, cancel := context.WithDeadline(caller, end)
		defer cancel()
		ctx = bound
	}
	ended := func() error {
		if errors.Is(caller.Err(), context.Canceled) {
			return caller.Err()
		}
		return fmt.Errorf("gave up waiting for the holder of %s to release it, before the test binary's deadline", lock.Name())
	}
	var retry *time.Ticker
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	for {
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
		if ctx.Err() != nil {
			return ended()
		}
		if retry == nil {
			t.Logf("waiting for trace cache lock %s", lock.Name())
			retry = time.NewTicker(10 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return ended()
		case <-retry.C:
		}
	}
}

func hasTraces(dir string) bool {
	files, err := traceFiles(dir)
	return err == nil && len(files) > 0
}

func (q QuintRunner) traceKey(t testing.TB, cache string, opts RunOptions) (string, error) {
	t.Helper()
	q, err := q.withToolDigests()
	if err != nil {
		return "", err
	}
	sources, err := q.resolvedSources(t, cache, opts.Main)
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
	for _, file := range sources {
		fmt.Fprintf(h, "file %s %s\n", file.rel, file.digest)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type source struct{ rel, digest string }

const sourcesSuffix = ".sources"

func (q QuintRunner) resolvedSources(t testing.TB, cache, main string) ([]source, error) {
	t.Helper()
	path := filepath.Join(q.root, main)
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	memo := ""
	if cache != "" {
		memo = filepath.Join(cache, q.sourcesMemo(main, content))
		if remembered, ok := q.rememberedSources(memo); ok {
			return remembered, nil
		}
	}
	files, err := q.quintSources(t, path)
	if err != nil {
		return nil, err
	}
	sources := make([]source, 0, len(files))
	for _, file := range files {
		rel, err := filepath.Rel(q.root, file)
		if err != nil {
			return nil, err
		}
		digest, err := fileDigest(file)
		if err != nil {
			return nil, err
		}
		sources = append(sources, source{rel: filepath.ToSlash(rel), digest: digest})
	}
	if memo != "" {
		if err := writeSourcesMemo(memo, sources); err != nil {
			return nil, err
		}
	}
	return sources, nil
}

func (q QuintRunner) sourcesMemo(main string, content []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "quint %s\nquint executable %s\nmain %s %d\n", q.version, q.binaryDigest, main, len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil)) + sourcesSuffix
}

func (q QuintRunner) rememberedSources(memo string) ([]source, bool) {
	content, err := os.ReadFile(memo)
	if err != nil || len(content) == 0 {
		return nil, false
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	sources := make([]source, 0, len(lines))
	for _, line := range lines {
		digest, rel, written := strings.Cut(line, " ")
		if !written {
			return nil, false
		}
		again, err := fileDigest(filepath.Join(q.root, filepath.FromSlash(rel)))
		if err != nil || again != digest {
			return nil, false
		}
		sources = append(sources, source{rel: rel, digest: digest})
	}
	return sources, true
}

func writeSourcesMemo(memo string, sources []source) error {
	var text strings.Builder
	for _, file := range sources {
		fmt.Fprintf(&text, "%s %s\n", file.digest, file.rel)
	}
	staged, err := os.CreateTemp(filepath.Dir(memo), filepath.Base(memo)+".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	if _, err := staged.WriteString(text.String()); err != nil {
		staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	return os.Rename(staged.Name(), memo)
}

func fileDigest(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:]), nil
}

func (q QuintRunner) quintSources(t testing.TB, main string) ([]string, error) {
	t.Helper()
	sourceMap := filepath.Join(t.TempDir(), "sources.json")
	cmd := exec.CommandContext(t.Context(), q.binary, "parse", main, "--source-map="+sourceMap)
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
