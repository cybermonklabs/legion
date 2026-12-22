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
// the fork lock while the file is open (docs/testing/a-file-a-test-runs.md, "A file a test runs").
func writeProgram(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// replaceProgram puts content at path as a new file, written beside it and renamed over it. A
// program the test ran can still be running from path, as an evaluator Quint started can be after
// the Quint call returns, and the kernel refuses to open a running program for writing (ETXTBSY);
// a rename replaces only the name.
func replaceProgram(t *testing.T, path, content string) {
	t.Helper()
	next := path + ".next"
	writeProgram(t, next, content)
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceProgramReplacesARunningProgram(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tool")
	copyExecutable(t, sleep, path)
	running := exec.Command(path, "60")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = running.Process.Kill()
		_ = running.Wait()
	})
	// The replacement can meet ETXTBSY only where the kernel refuses to open a running program for
	// writing; gVisor, for one, lets it open.
	if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_ = file.Close()
		t.Skip("this kernel opens a running program for writing, so no replacement here can meet ETXTBSY")
	} else if !errors.Is(err, syscall.ETXTBSY) {
		t.Fatal(err)
	}
	const replacement = "#!/bin/sh\nexit 29\n"
	replaceProgram(t, path, replacement)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != replacement {
		t.Fatalf("%s holds %d bytes after the replacement, want the %d-byte script", path, len(got), len(replacement))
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
	}
	itf, err := filepath.Abs("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	writeProgram(t, quint.binary, fmt.Sprintf(`#!/bin/sh
if [ "$1" = parse ]; then echo parse >> %q; exec %q "$@"; fi
for a in "$@"; do case "$a" in --out-itf=*) out="${a#--out-itf=}";; esac; done
echo run >> %q
cp %q "$(printf '%%s' "$out" | sed 's/{seq}/0/')"
`, quint.count, pinned, quint.count, itf))
	return quint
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

// succeedingTB stands in for a test whose call must succeed, so a failure it reports is the
// owning test's. The call runs off the test goroutine, where a wait it makes ends at the test
// binary's deadline (failingTB) rather than at go test's alarm.
type succeedingTB struct{ *failingTB }

func (s *succeedingTB) Fatalf(format string, args ...any) {
	s.t.Errorf(format, args...)
	runtime.Goexit()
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
