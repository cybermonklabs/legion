package modelreplay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// cacheRoot is a repository root holding a model whose main file imports a second file.
func cacheRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "models/m/main.qnt"), "module main {\n  import dep.* from \"./lib/dep\"\n}\n")
	write(t, filepath.Join(root, "models/m/lib/dep.qnt"), "module dep {\n  val x = 1\n}\n")
	write(t, filepath.Join(root, "models/m/unrelated.qnt"), "module unrelated {}\n")
	return root
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeProgram writes a file the test then runs. These tests start commands from goroutines of
// their own and run beside others that do, so a write by package os could meet a fork that holds
// its descriptor until its exec, and the run then fails with ETXTBSY; testexec.WriteFile holds
// the fork lock while the file is open (docs/testing.md, "A file a test runs").
func writeProgram(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

var cacheOpts = RunOptions{Main: "models/m/main.qnt", Module: "main", Seed: "0x1", Traces: 2, Samples: 3, Steps: 4}

// lockWaitLog is the line lockTraceCache logs once, when a caller blocks on a lock another
// producer holds. It is how a test observes that a caller has reached that lock.
const lockWaitLog = "waiting for trace cache lock"

// standIn is a Quint stand-in: it answers parse with the pinned CLI, so a cache key still reads
// the sources Quint resolves, and a run copies one real ITF trace to --out-itf. It writes one
// line per call to its count file, which says which of the two the call was.
type standIn struct {
	binary string // the executable the runner is given as Quint
	count  string // one "parse" or "run" line per call of the stand-in
	fail   string // while this file exists, a run writes a partial trace and then fails
	gate   string // while this path is a fifo, a run waits for one line on it before writing
}

func fakeQuint(t *testing.T) standIn {
	t.Helper()
	pinned, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	quint := standIn{
		binary: filepath.Join(dir, "quint"),
		count:  filepath.Join(dir, "count"),
		fail:   filepath.Join(dir, "fail"),
		gate:   filepath.Join(dir, "gate"),
	}
	itf, err := filepath.Abs("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	writeProgram(t, quint.binary, fmt.Sprintf(`#!/bin/sh
if [ "$1" = parse ]; then echo parse >> %q; exec %q "$@"; fi
for a in "$@"; do case "$a" in --out-itf=*) out="${a#--out-itf=}";; esac; done
echo run >> %q
if [ -p %q ]; then read gate < %q || exit 1; fi
cp %q "$(printf '%%s' "$out" | sed 's/{seq}/0/')"
[ ! -e %q ]
`, quint.count, pinned, quint.count, quint.gate, quint.gate, itf, quint.fail))
	return quint
}

// openGate makes the stand-in's gate a fifo and holds both of its ends, so a test releases one
// generation by writing one line, and a release never waits for a reader to arrive.
func openGate(t *testing.T, path string) *os.File {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A row that failed leaves its producers at the gate: let every one of them go.
		gate.WriteString("\n\n\n")
		gate.Close()
	})
	return gate
}

// release lets generations past the gate, one line each.
func release(t *testing.T, gate *os.File, generations int) {
	t.Helper()
	if _, err := gate.WriteString(strings.Repeat("go\n", generations)); err != nil {
		t.Fatal(err)
	}
}

// counted is how many lines of the stand-in's count file say word: "run" for a generation,
// "parse" for a resolution of the model's sources.
func counted(t *testing.T, count, word string) int {
	t.Helper()
	content, err := os.ReadFile(count)
	if os.IsNotExist(err) {
		return 0
	} else if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(content), word+"\n")
}

func runs(t *testing.T, count string) int {
	t.Helper()
	return counted(t, count, "run")
}

// published are the entries of a cache directory that a run left: its lock files and the
// memos of resolved sources belong to no entry.
func published(t *testing.T, cache string) []string {
	t.Helper()
	entries, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if name := entry.Name(); !strings.HasSuffix(name, ".lock") && !strings.HasSuffix(name, sourcesSuffix) {
			left = append(left, name)
		}
	}
	return left
}

func TestCachedTracesAreGeneratedOnceForCallsThatMissTogether(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	gate := openGate(t, quint.gate)
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	t.Setenv(TraceCacheEnv, t.TempDir())
	waiting := make(chan string, 3)
	got := make([][]Trace, 3)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tb := &waiterTB{succeedingTB: &succeedingTB{failingTB: newFailingTB(t)}, waiting: waiting}
			got[i] = q.Run(tb, cacheOpts)
		}()
	}
	// The producer holds the lock until the gate opens, so the other two callers reach that
	// lock while no traces exist: they miss together by event order, not by elapsed time.
	testwait.Receive(t, "the second caller reaches the held cache lock", waiting)
	testwait.Receive(t, "the third caller reaches the held cache lock", waiting)
	release(t, gate, 1)
	testwait.Returns(t, "three cache callers that missed together", wg.Wait)
	if n := runs(t, quint.count); n != 1 {
		t.Fatalf("three calls that missed together ran Quint %d times, want once", n)
	}
	for i, traces := range got {
		if len(traces) != 1 || len(traces[0].States) != 3 {
			t.Fatalf("call %d decoded %+v, want the one test trace of 3 states", i, traces)
		}
	}
	other := cacheOpts
	other.Seed = "0x2"
	release(t, gate, 1)
	cachedRun(t, q, other, "a cache call with another seed")
	if n := runs(t, quint.count); n != 2 {
		t.Fatalf("a call with another seed ran Quint %d times in all, want 2", n)
	}
}

// failingTB records a fatal failure and ends the goroutine, as testing.T does. Its context is
// the owning test's, bounded by the test binary's deadline, so a call it makes ends with that
// test rather than running on into another test's time.
type failingTB struct {
	testing.TB
	t      *testing.T
	ctx    context.Context
	failed string
}

func newFailingTB(t *testing.T) *failingTB {
	t.Helper()
	return &failingTB{t: t, ctx: testwait.Context(t)}
}

func (f *failingTB) Helper()                  {}
func (f *failingTB) Logf(string, ...any)      {}
func (f *failingTB) TempDir() string          { return f.t.TempDir() }
func (f *failingTB) Context() context.Context { return f.ctx }
func (f *failingTB) Fatalf(format string, args ...any) {
	f.failed = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// The adapter stands in for a test whose call must fail rather than hang, so its context ends
// when the owning test does; context.Background() would leave a held producer running past it.
func TestTheFailureAdapterTakesTheOwningTestsContext(t *testing.T) {
	t.Parallel()
	var adapted context.Context
	t.Run("owning test", func(t *testing.T) {
		adapted = newFailingTB(t).Context()
		if err := adapted.Err(); err != nil {
			t.Fatalf("the failure adapter's context is already %v", err)
		}
		if _, bounded := adapted.Deadline(); !bounded {
			if _, timed := t.Deadline(); timed {
				t.Fatal("the failure adapter's context has no deadline under a timed test binary")
			}
		}
	})
	if !errors.Is(adapted.Err(), context.Canceled) {
		t.Fatalf("the owning test ended and the failure adapter's context is %v, want cancelled", adapted.Err())
	}
}

// succeedingTB stands in for a test whose call must succeed, so a failure it reports is the
// owning test's. The call runs off the test goroutine, where a wait it makes ends at the test
// binary's deadline (failingTB) rather than at go test's alarm.
type succeedingTB struct{ *failingTB }

func (s *succeedingTB) Fatalf(format string, args ...any) {
	s.t.Errorf(format, args...)
	runtime.Goexit()
}

// waiterTB reports, on waiting, the moment its caller blocks on a lock another producer holds.
type waiterTB struct {
	*succeedingTB
	waiting chan<- string
}

func (w *waiterTB) Logf(format string, args ...any) {
	if message := fmt.Sprintf(format, args...); strings.Contains(message, lockWaitLog) {
		w.waiting <- message
	}
}

// cachedRun makes a call that must succeed off the test goroutine: a lock a defect leaks then
// fails naming the call the test waited for, where the same call on the test goroutine would
// wait on into go test's timeout panic.
func cachedRun(t *testing.T, q QuintRunner, opts RunOptions, what string) []Trace {
	t.Helper()
	var traces []Trace
	tb := &succeedingTB{failingTB: newFailingTB(t)}
	testwait.Returns(t, what, func() { traces = q.Run(tb, opts) })
	return traces
}

// runFailure runs a call that must fail off the test goroutine and returns what it reported.
func runFailure(t *testing.T, q QuintRunner, opts RunOptions) string {
	t.Helper()
	tb := newFailingTB(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(tb, opts)
	}()
	testwait.Receive(t, "model replay result", done)
	return tb.failed
}

func TestAFailedRunPublishesNoTraces(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	write(t, quint.fail, "")
	failure := runFailure(t, q, cacheOpts)
	if !strings.Contains(failure, "model replay unavailable: quint run") {
		t.Fatalf("the failed run reported %q", failure)
	}
	if left := published(t, cache); len(left) != 0 {
		t.Fatalf("the failed run left %v, want no entry beside its lock file", left)
	}
	if err := os.Remove(quint.fail); err != nil {
		t.Fatal(err)
	}
	traces := cachedRun(t, q, cacheOpts, "the cache call after a failed run")
	if len(traces) != 1 || runs(t, quint.count) != 2 {
		t.Fatalf("after a failure the next call decoded %d traces in %d runs, want 1 trace from a second run", len(traces), runs(t, quint.count))
	}
}

// lockWaitWatch keeps a child's output and reports the first line saying that the child waits
// for a lock another producer holds.
type lockWaitWatch struct {
	mu       sync.Mutex
	out      strings.Builder
	reported bool
	waiting  chan<- string
}

func (w *lockWaitWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Write(p)
	if !w.reported && strings.Contains(w.out.String(), lockWaitLog) {
		w.reported = true
		w.waiting <- lockWaitLog
	}
	return len(p), nil
}

func (w *lockWaitWatch) text() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.String()
}

// Separate Go test binaries model the workflow and daemon packages running together.
// Their content-identical roots model the baseline and a Go-only fault's private tree.
func TestCachedTracesAreSharedAcrossProcessesAndFaultTrees(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input (t.Setenv below).
	if os.Getenv("MODELREPLAY_CACHE_CHILD") != "" {
		q := QuintRunner{root: os.Getenv("MODELREPLAY_CACHE_ROOT"), binary: os.Getenv("MODELREPLAY_CACHE_BINARY"), home: os.Getenv("QUINT_HOME")}
		if traces := q.Run(t, cacheOpts); len(traces) != 1 || len(traces[0].States) != 3 {
			t.Fatalf("child decoded %+v, want one trace of 3 states", traces)
		}
		return
	}
	quint := fakeQuint(t)
	gate := openGate(t, quint.gate)
	t.Setenv(TraceCacheEnv, t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The children outlive no wait of this test: their context ends with its give-up moment.
	ctx := testwait.Context(t)
	waiting := make(chan string, 3)
	var wg sync.WaitGroup
	for range 3 {
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCachedTracesAreSharedAcrossProcessesAndFaultTrees$", "-test.v")
		cmd.Env = append(os.Environ(), "MODELREPLAY_CACHE_CHILD=1", "MODELREPLAY_CACHE_ROOT="+cacheRoot(t), "MODELREPLAY_CACHE_BINARY="+quint.binary)
		watch := &lockWaitWatch{waiting: waiting}
		cmd.Stdout, cmd.Stderr = watch, watch
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cmd.Run(); err != nil {
				t.Errorf("cache child: %v\n%s", err, watch.text())
			}
		}()
	}
	// As above: the two children that did not win the lock are at it before any traces exist.
	testwait.Receive(t, "the second cache child reaches the held cache lock", waiting)
	testwait.Receive(t, "the third cache child reaches the held cache lock", waiting)
	release(t, gate, 1)
	testwait.Returns(t, "three cache children in identical fault trees", wg.Wait)
	if n := runs(t, quint.count); n != 1 {
		t.Fatalf("three package processes in identical fault trees ran Quint %d times, want once", n)
	}
}

var literalTraceRoots = []struct{ name, root, sibling string }{
	{"unmatched bracket", "r[case", ""},
	{"backslash character", `r\case`, ""},
	{"bracket beside sibling", "r[x]", "rx"},
	{"backslash beside sibling", `r\case`, "rcase"},
	{"ordinary", "root", ""},
}

const siblingTrace = `{"vars":[],"states":[{"#meta":{"index":0},"mbt::actionTaken":"sibling","mbt::nondetPicks":{}}]}`

// nonTraceNames are names beside a trace that are no ITF trace: one without the `trace_` prefix,
// and temporary files a writer could leave. Each holds siblingTrace, so a read of one changes what
// a run decodes.
var nonTraceNames = []string{"trace.itf.json", "trace_1.itf.json.tmp", ".trace_1.itf.json"}

func TestCachedTracesUnderALiteralRootAreGeneratedOnceAndReused(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input.
	for _, tc := range literalTraceRoots {
		t.Run(tc.name, func(t *testing.T) {
			quint := fakeQuint(t)
			q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
			parent := t.TempDir()
			cache := filepath.Join(parent, tc.root)
			if err := os.MkdirAll(cache, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv(TraceCacheEnv, cache)
			key, err := q.traceKey(t, cache, cacheOpts)
			if err != nil {
				t.Fatal(err)
			}
			sibling := ""
			if tc.sibling != "" {
				sibling = filepath.Join(parent, tc.sibling, key, "trace_0.itf.json")
				write(t, sibling, siblingTrace)
			}
			// The entry is not there yet: a missing directory is a miss, which generates.
			entry := filepath.Join(cache, key)
			if _, err := os.Lstat(entry); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the cache entry %s before any call: %v, want it missing", entry, err)
			}
			for call := range 2 {
				traces := cachedRun(t, q, cacheOpts, "a cached run under a literal root")
				if len(traces) != 1 || len(traces[0].States) != 3 || traces[0].States[0].Action != "init" {
					t.Fatalf("decoded %+v, want the generated trace's three states, not the sibling's", traces)
				}
				if call == 0 {
					// The reuse reads the published trace alone, not the names put beside it.
					for _, name := range nonTraceNames {
						write(t, filepath.Join(entry, name), siblingTrace)
					}
				}
			}
			if n := runs(t, quint.count); n != 1 {
				t.Fatalf("two calls ran Quint %d times, want once", n)
			}
			if entries := published(t, cache); len(entries) != 1 {
				t.Fatalf("cache holds %q, want one published entry", entries)
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != siblingTrace {
					t.Errorf("the sibling's trace = %q (%v), want it unchanged", body, err)
				}
			}
			for _, name := range nonTraceNames {
				if body, err := os.ReadFile(filepath.Join(entry, name)); err != nil || string(body) != siblingTrace {
					t.Errorf("%s beside the published trace = %q (%v), want it unchanged", name, body, err)
				}
			}
		})
	}
}

// traceDirectoryTB supplies the uncached Run's output directory without moving
// its model, executable, evaluator home or logs under that directory.
type traceDirectoryTB struct {
	testing.TB
	dir string
}

func (t traceDirectoryTB) TempDir() string { return t.dir }

func TestUncachedTracesUnderALiteralRootAreRead(t *testing.T) {
	// Not parallel: the cache directory is a process-wide test input.
	t.Setenv(TraceCacheEnv, "")
	for _, tc := range literalTraceRoots {
		t.Run(tc.name, func(t *testing.T) {
			quint := fakeQuint(t)
			q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
			parent := t.TempDir()
			dir := filepath.Join(parent, tc.root)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			sibling := ""
			if tc.sibling != "" {
				sibling = filepath.Join(parent, tc.sibling, "trace_0.itf.json")
				write(t, sibling, siblingTrace)
			}
			for _, name := range nonTraceNames {
				write(t, filepath.Join(dir, name), siblingTrace)
			}
			traces := q.Run(traceDirectoryTB{TB: t, dir: dir}, cacheOpts)
			if len(traces) != 1 || len(traces[0].States) != 3 || traces[0].States[0].Action != "init" {
				t.Fatalf("decoded %+v, want the generated trace's three states, not the sibling's", traces)
			}
			if n := runs(t, quint.count); n != 1 {
				t.Fatalf("the uncached call ran Quint %d times, want once", n)
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != siblingTrace {
					t.Errorf("the sibling's trace = %q (%v), want it unchanged", body, err)
				}
			}
			for _, name := range nonTraceNames {
				if body, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(body) != siblingTrace {
					t.Errorf("%s beside the generated trace = %q (%v), want it unchanged", name, body, err)
				}
			}
		})
	}
}
