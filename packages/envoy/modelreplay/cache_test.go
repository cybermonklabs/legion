package modelreplay

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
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

// fakeQuint copies real test ITF to --out-itf, counts its runs, and fails after writing
// a partial trace when fail exists. A failed producer must not publish that partial result.
func fakeQuint(t *testing.T) (binary, count, fail string) {
	t.Helper()
	pinned, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	itf, err := filepath.Abs("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	count, fail = filepath.Join(dir, "count"), filepath.Join(dir, "fail")
	binary = filepath.Join(dir, "quint")
	write(t, binary, fmt.Sprintf(`#!/bin/sh
if [ "$1" = parse ]; then exec %q "$@"; fi
for a in "$@"; do case "$a" in --out-itf=*) out="${a#--out-itf=}";; esac; done
echo run >> %q
sleep 0.2
cp %q "$(printf '%%s' "$out" | sed 's/{seq}/0/')"
[ ! -e %q ]
`, pinned, count, itf, fail))
	if err := os.Chmod(binary, 0o755); err != nil {
		t.Fatal(err)
	}
	return binary, count, fail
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

func TestCachedTracesAreGeneratedOnceForCallsThatMissTogether(t *testing.T) {
	binary, count, _ := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: binary, home: t.TempDir()}
	t.Setenv("LEGION_TEST_MODEL_TRACE_CACHE", t.TempDir())
	var wg sync.WaitGroup
	got := make([][]Trace, 3)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = q.Run(t, cacheOpts)
		}()
	}
	wg.Wait()
	if n := runs(t, count); n != 1 {
		t.Fatalf("three calls that missed together ran Quint %d times, want once", n)
	}
	for i, traces := range got {
		if len(traces) != 1 || len(traces[0].States) != 3 {
			t.Fatalf("call %d decoded %+v, want the one test trace of 3 states", i, traces)
		}
	}
	other := cacheOpts
	other.Seed = "0x2"
	q.Run(t, other)
	if n := runs(t, count); n != 2 {
		t.Fatalf("a call with another seed ran Quint %d times in all, want 2", n)
	}
}

// failingTB records a fatal failure and ends the goroutine, as testing.T does.
type failingTB struct {
	testing.TB
	t      *testing.T
	failed string
}

func (f *failingTB) Helper()                  {}
func (f *failingTB) Logf(string, ...any)      {}
func (f *failingTB) TempDir() string          { return f.t.TempDir() }
func (f *failingTB) Context() context.Context { return context.Background() }
func (f *failingTB) Fatalf(format string, args ...any) {
	f.failed = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestAFailedRunPublishesNoTraces(t *testing.T) {
	binary, count, fail := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv("LEGION_TEST_MODEL_TRACE_CACHE", cache)
	write(t, fail, "")
	tb := &failingTB{t: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(tb, cacheOpts)
	}()
	<-done
	if !strings.Contains(tb.failed, "model replay unavailable: quint run") {
		t.Fatalf("the failed run reported %q", tb.failed)
	}
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".lock") {
		t.Fatalf("the failed run left %v (%v), want its lock file alone", entries, err)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if traces := q.Run(t, cacheOpts); len(traces) != 1 || runs(t, count) != 2 {
		t.Fatalf("after a failure the next call decoded %d traces in %d runs, want 1 trace from a second run", len(traces), runs(t, count))
	}
}

// Separate Go test binaries model the workflow and daemon packages running together.
// Their content-identical roots model the baseline and a Go-only fault's private tree.
func TestCachedTracesAreSharedAcrossProcessesAndFaultTrees(t *testing.T) {
	if os.Getenv("MODELREPLAY_CACHE_CHILD") != "" {
		q := QuintRunner{root: os.Getenv("MODELREPLAY_CACHE_ROOT"), binary: os.Getenv("MODELREPLAY_CACHE_BINARY"), home: os.Getenv("QUINT_HOME")}
		if traces := q.Run(t, cacheOpts); len(traces) != 1 || len(traces[0].States) != 3 {
			t.Fatalf("child decoded %+v, want one trace of 3 states", traces)
		}
		return
	}
	binary, count, _ := fakeQuint(t)
	t.Setenv("LEGION_TEST_MODEL_TRACE_CACHE", t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var children []*exec.Cmd
	for range 3 {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestCachedTracesAreSharedAcrossProcessesAndFaultTrees$", "-test.v")
		cmd.Env = append(os.Environ(), "MODELREPLAY_CACHE_CHILD=1", "MODELREPLAY_CACHE_ROOT="+cacheRoot(t), "MODELREPLAY_CACHE_BINARY="+binary)
		children = append(children, cmd)
	}
	var wg sync.WaitGroup
	for _, cmd := range children {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("cache child: %v\n%s", err, out)
			}
		}()
	}
	wg.Wait()
	if n := runs(t, count); n != 1 {
		t.Fatalf("three package processes in identical fault trees ran Quint %d times, want once", n)
	}
}
