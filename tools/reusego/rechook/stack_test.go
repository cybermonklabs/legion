package rechook

import (
	"context"
	"os"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"
)

// herePath is the path the runtime names the functions of this file under.
const herePath = "github.com/sjawhar/legion/tools/reusego/rechook"

// here registers the functions of this file that a goroutine of a test below runs, as the
// rewritten form of this file would, but for unnamed, which stands for code no table names.
func here(t *testing.T) *Pkg {
	t.Helper()
	decls := []string{
		"TestMain", "(worker).loop", "entered", "runs", "genericLoop", "literal", "dropLabel", "startWorker",
		"TestWhatAWorkerStillRunsAsItsTestEndsCountsForEveryTest",
		"TestAWorkerThatLeftBeforeItsTestEndedCountsForThatTestAlone",
		"TestAGoroutineOnItsWayOutCountsForItsTestAlone",
		"TestWhatAnOpenRecordsGoroutineRunsStaysItsOwn",
		"TestTheStackOfTheEndingTestIsItsOwn",
		"TestAFrameNoTableNamesSharesAllTheTestRan",
	}
	for at := range decls {
		decls[at] = herePath + "." + decls[at]
	}
	p := Package(herePath, decls, make([]string, len(decls)), 0)
	if p == nil {
		t.Fatal("Package gave no handle while the process records")
	}
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		p.path = "closed " + p.path
		clear(resolved)
	})
	return p
}

// markHere marks a declaration of this file by its name.
func markHere(p *Pkg, name string) {
	p.F(slices.Index(p.decls, herePath+"."+name))
}

// shared are the names of p's declarations that count for every test of the file, but for TestMain,
// which the main goroutine waits in while any test runs.
func shared(t *testing.T, p *Pkg, lines []map[string]any) []string {
	t.Helper()
	var names []string
	for _, line := range lines {
		if line["kind"] != "unattributed" {
			continue
		}
		for _, id := range decodeIDs(t, line["ids"].(string)) {
			if name := strings.TrimPrefix(p.decls[id-p.base], herePath+"."); name != "TestMain" {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// worker is a goroutine that a test started. It says when it runs its loop, and leaves on stop.
type worker struct {
	p       *Pkg
	running chan struct{}
	stop    chan struct{}
}

func startWorker(t *testing.T, p *Pkg, body func(*worker)) {
	t.Helper()
	w := &worker{p: p, running: make(chan struct{}), stop: make(chan struct{})}
	left := make(chan struct{})
	go func() {
		defer close(left)
		body(w)
	}()
	<-w.running
	t.Cleanup(func() {
		close(w.stop)
		<-left
	})
}

func (w *worker) loop() {
	markHere(w.p, "(worker).loop")
	entered(w.p)
	close(w.running)
	<-w.stop
}

func entered(p *Pkg) { markHere(p, "entered") }

func genericLoop[T any](w *worker, _ T) {
	markHere(w.p, "genericLoop")
	close(w.running)
	<-w.stop
}

func literal(w *worker) {
	markHere(w.p, "literal")
	func() {
		close(w.running)
		<-w.stop
	}()
}

// dropLabel loses the label of its test and stays, as a goroutine that calls pprof.Do with another
// context does, so that nothing of the goroutine says which test started it.
func dropLabel(w *worker) {
	markHere(w.p, "dropLabel")
	pprof.SetGoroutineLabels(context.Background())
	close(w.running)
	<-w.stop
}

// unnamed is code of a package variable, which no table names.
var unnamed = func(w *worker) {
	close(w.running)
	<-w.stop
}

// A worker that loops on in one function marks it once, in the record of the test that started
// the worker, and can serve a later test. What the worker entered and left is that test's alone.
// This test itself waits in t.Run with no record, so it is on a stack that counts too.
func TestWhatAWorkerStillRunsAsItsTestEndsCountsForEveryTest(t *testing.T) {
	for name, tc := range map[string]struct {
		body func(*worker)
		want string
	}{
		"a method":                      {(*worker).loop, "(worker).loop"},
		"a generic function":            {func(w *worker) { genericLoop(w, "") }, "genericLoop"},
		"a literal inside a function":   {literal, "literal"},
		"a worker that dropped a label": {dropLabel, "dropLabel"},
	} {
		t.Run(name, func(t *testing.T) {
			read := recordInto(t)
			p := here(t)
			done := Enter(p, "TestStarts", pass)
			startWorker(t, p, tc.body)
			done()
			Enter(p, "TestLater", pass)()

			want := []string{tc.want, "TestWhatAWorkerStillRunsAsItsTestEndsCountsForEveryTest", "startWorker"}
			slices.Sort(want)
			if got := shared(t, p, read()); !slices.Equal(got, want) {
				t.Fatalf("%v count for every test, and what still runs is %v", got, want)
			}
		})
	}
}

// runs runs a goroutine that enters a declaration and leaves it, and returns once it has.
func runs(p *Pkg) {
	left := make(chan struct{})
	go func() {
		entered(p)
		close(left)
	}()
	<-left
}

func TestAWorkerThatLeftBeforeItsTestEndedCountsForThatTestAlone(t *testing.T) {
	read := recordInto(t)
	p := here(t)
	done := Enter(p, "TestStarts", pass)
	runs(p)
	done()

	if got := shared(t, p, read()); len(got) != 0 {
		t.Fatalf("%v count for every test, and the worker had left", got)
	}
}

// A goroutine that told its test it was done, and has not yet returned, is the usual end of one.
// This one stays until its record is closed, so the first look at the stacks can find it.
func TestAGoroutineOnItsWayOutCountsForItsTestAlone(t *testing.T) {
	read := recordInto(t)
	p := here(t)
	done := Enter(p, "TestStarts", pass)
	told := make(chan struct{})
	go func() {
		held := &ownLabels(getProfLabel()).held
		close(told)
		for held.Load() != nil {
			runtime.Gosched()
		}
		time.Sleep(leaving)
	}()
	<-told
	done()

	if got := shared(t, p, read()); len(got) != 0 {
		t.Fatalf("%v count for every test, and the goroutine was on its way out", got)
	}
}

// A test that runs beside the ending one holds its own open record, so what it runs is its own.
func TestWhatAnOpenRecordsGoroutineRunsStaysItsOwn(t *testing.T) {
	read := recordInto(t)
	p := here(t)
	startWorker(t, p, func(w *worker) {
		defer Enter(p, "TestBeside", pass)()
		w.loop()
	})
	done := Enter(p, "TestEnds", pass)
	runs(p)
	done()

	if got := shared(t, p, read()); len(got) != 0 {
		t.Fatalf("%v count for every test, and the worker's own record is open", got)
	}
}

// The end of a test that calls Skip or FailNow runs with the test's body still on the stack. That
// goroutine ends with the test, so its stack counts for no other.
func TestTheStackOfTheEndingTestIsItsOwn(t *testing.T) {
	read := recordInto(t)
	p := here(t)
	done := Enter(p, "TestSkips", pass)
	runs(p)
	done()

	if got := shared(t, p, read()); len(got) != 0 {
		t.Fatalf("%v count for every test, and only the ending test's own goroutine runs that", got)
	}
}

// A frame of a registered package that the table does not name is code some declaration of the
// test mentions, so everything the test ran counts for every test.
func TestAFrameNoTableNamesSharesAllTheTestRan(t *testing.T) {
	read := recordInto(t)
	p := here(t)
	done := Enter(p, "TestStarts", pass)
	entered(p)
	startWorker(t, p, unnamed)
	done()

	want := []string{"entered", "startWorker"}
	if got := shared(t, p, read()); !slices.Equal(got, want) {
		t.Fatalf("%v count for every test, want %v: the worker runs a literal of a package variable", got, want)
	}
}

// A library and the test files compiled into it register apart under one path.
func TestAFrameIsNamedByEitherRegistrationOfItsPath(t *testing.T) {
	recordInto(t)
	library := here(t)
	tests := Package(herePath, []string{herePath + ".inATestFile"}, []string{"h"}, 0)
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		tests.path = "closed " + tests.path
	})
	for function, want := range map[string]string{
		".(*worker).loop":         "(worker).loop",
		".worker.loop":            "(worker).loop",
		".(*worker).loop-fm":      "(worker).loop",
		".(*worker).loop.func1.2": "(worker).loop",
		".genericLoop[...]":       "genericLoop",
		".genericLoop[...].func1": "genericLoop",
		".literal.gowrap1":        "literal",
		".literal-range1":         "literal",
		".inATestFile.func1":      "inATestFile",
	} {
		raw.mu.Lock()
		p, at, known := declarationOf(herePath + function)
		raw.mu.Unlock()
		if !known || p.decls[at] != herePath+"."+want {
			t.Errorf("%s is no code of %s", function, want)
		}
	}
	for function, registered := range map[string]bool{
		herePath + ".init.func1":                     true,
		herePath + ".init.func2.1":                   true,
		herePath + ".init.0.func1":                   false,
		"github.com/sjawhar/legion/tools/other.loop": false,
		"runtime.gopark":                             false,
	} {
		raw.mu.Lock()
		p, _, known := declarationOf(function)
		raw.mu.Unlock()
		if known || (p == library || p == tests) != registered {
			t.Errorf("%s is code of %v (known: %t), and no table names it", function, p, known)
		}
	}
}

// BenchmarkATestThatStartedAGoroutine is what the end of a test costs where it reads the stacks of
// a process with a hundred idle goroutines, and BenchmarkATestThatStartedNone where it need not.
func BenchmarkATestThatStartedAGoroutine(b *testing.B) { benchmarkEnd(b, true) }

func BenchmarkATestThatStartedNone(b *testing.B) { benchmarkEnd(b, false) }

func benchmarkEnd(b *testing.B, starts bool) {
	p := benchPackage(b)
	stop := make(chan struct{})
	b.Cleanup(func() { close(stop) })
	for range 100 {
		go func() { <-stop }()
	}
	for b.Loop() {
		done := Enter(p, "BenchmarkEnd", pass)
		if starts {
			left := make(chan struct{})
			go close(left)
			<-left
		}
		done()
	}
	if raw.stopped {
		b.Fatal(os.ErrClosed)
	}
}
