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

var cacheOpts = RunOptions{Main: "models/m/main.qnt", Module: "main", Seed: "0x1", Traces: 2, Samples: 3, Steps: 4}

// lockWaitLog is the line lockTraceCache logs once, when a caller blocks on a lock another
// producer holds. It is how a test observes that a caller has reached that lock.
const lockWaitLog = "waiting for trace cache lock"

// standIn is a Quint stand-in: it answers parse with the pinned CLI, so a cache key still reads
// the sources Quint resolves, and a run copies one real ITF trace to --out-itf.
type standIn struct {
	binary string // the executable the runner is given as Quint
	count  string // one "run" line per run of the stand-in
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
	write(t, quint.binary, fmt.Sprintf(`#!/bin/sh
if [ "$1" = parse ]; then exec %q "$@"; fi
for a in "$@"; do case "$a" in --out-itf=*) out="${a#--out-itf=}";; esac; done
echo run >> %q
if [ -p %q ]; then read gate < %q || exit 1; fi
cp %q "$(printf '%%s' "$out" | sed 's/{seq}/0/')"
[ ! -e %q ]
`, pinned, quint.count, quint.gate, quint.gate, itf, quint.fail))
	if err := os.Chmod(quint.binary, 0o755); err != nil {
		t.Fatal(err)
	}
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

func runs(t *testing.T, count string) int {
	t.Helper()
	content, err := os.ReadFile(count)
	if os.IsNotExist(err) {
		return 0
	} else if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(content), "run\n")
}

// Not parallel: the cache directory is a process-wide test input.
func TestCachedTracesAreGeneratedOnceForCallsThatMissTogether(t *testing.T) {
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
			got[i] = q.Run(&waiterTB{failingTB: newFailingTB(t), waiting: waiting}, cacheOpts)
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
	q.Run(t, other)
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

// waiterTB reports, on waiting, the moment its caller blocks on a lock another producer holds.
type waiterTB struct {
	*failingTB
	waiting chan<- string
}

func (w *waiterTB) Logf(format string, args ...any) {
	if message := fmt.Sprintf(format, args...); strings.Contains(message, lockWaitLog) {
		w.waiting <- message
	}
}

// A caller of this adapter is expected to succeed, so a failure is the owning test's.
func (w *waiterTB) Fatalf(format string, args ...any) {
	w.t.Errorf(format, args...)
	runtime.Goexit()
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

// Not parallel: the cache directory is a process-wide test input.
func TestAFailedRunPublishesNoTraces(t *testing.T) {
	quint := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	write(t, quint.fail, "")
	failure := runFailure(t, q, cacheOpts)
	if !strings.Contains(failure, "model replay unavailable: quint run") {
		t.Fatalf("the failed run reported %q", failure)
	}
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".lock") {
		t.Fatalf("the failed run left %v (%v), want its lock file alone", entries, err)
	}
	if err := os.Remove(quint.fail); err != nil {
		t.Fatal(err)
	}
	if traces := q.Run(t, cacheOpts); len(traces) != 1 || runs(t, quint.count) != 2 {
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
// Not parallel: the cache directory is a process-wide test input.
func TestCachedTracesAreSharedAcrossProcessesAndFaultTrees(t *testing.T) {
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
