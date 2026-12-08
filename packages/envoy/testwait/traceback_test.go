package testwait

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
)

// update makes TestTracebackFixtures capture its fixtures again from this Go's runtime.
var update = flag.Bool("update", false, "capture the traceback fixtures of TestTracebackFixtures again")

const (
	// tracebackStackEnv marks a child of TestTracebackFixtures -update that dumps its goroutines
	// with runtime.Stack, and names the file it writes what it captured to.
	tracebackStackEnv = "TESTWAIT_TRACEBACK_STACK_CHILD"
	// tracebackCrashEnv marks a child of TestTracebackFixtures -update that ends in a panic, and
	// names the file it writes the ids of its goroutines to before it panics.
	tracebackCrashEnv = "TESTWAIT_TRACEBACK_CRASH_CHILD"
	// tracebackCommand is the command that captures the fixtures, which each fixture's first line
	// names.
	tracebackCommand = "go test -run '^TestTracebackFixtures$' ./testwait/ -update"
	// tracebackDir holds one fixture for each shape of a goroutine's trace.
	tracebackDir = "testdata/traceback"
	// parkedDepth is how deep recursesThenParks calls itself, past the 100 frames the runtime
	// prints of one goroutine.
	parkedDepth = 150
)

// stackLevels are the GOTRACEBACK levels a capture runs a runtime.Stack child under; none prints
// no trace. runtime.Stack writes every one of them at level 1 (a comment in its body:
// "GOTRACEBACK is only about crash dumps"), so the header that names gp and m comes only from a
// crash dump, which the capture takes under GOTRACEBACK=system alone: crash would also abort the
// child and could leave a core file behind.
var stackLevels = []string{"single", "all", "system", "crash"}

// tracebackRole is a goroutine a capture's child parks or runs, as readTrace and stackKey must read
// it: the state its key opens with, a frame the key holds, and the function that started it, where
// that is not the child's own (dumpTheShapes, or crashWithTheStacks for a crash dump).
type tracebackRole struct {
	state, frame, starter string
}

// thisPackage begins the name of each function of this package.
const thisPackage = "github.com/sjawhar/envoy/testwait."

var tracebackRoles = map[string]tracebackRole{
	"plain":           {"chan receive", thisPackage + "parkedOnAChannel()", ""},
	"wait":            {"select", thisPackage + "parkedInASelect()", ""},
	"running":         {"running", "github.com/sjawhar/envoy/internal/goroutinetest.Traces()", ""},
	"locked":          {"chan receive, locked to thread", thisPackage + "parkedLockedToAThread()", ""},
	"created":         {"chan receive", thisPackage + "parkedByAnotherGoroutine()", "startsAParkedGoroutine"},
	"elided":          {"chan receive", thisPackage + "recursesThenParks()", ""},
	"panicking":       {"running", thisPackage + "panicsWithTheStacks()", ""},
	"labelled":        {"chan receive", thisPackage + "parkedUnderLabels()", ""},
	"labelled-pairs":  {"chan receive", thisPackage + "parkedUnderLabels()", ""},
	"labelled-quoted": {"chan receive", thisPackage + "parkedUnderLabels()", ""},
}

// tracebackShape is one shape of a trace the runtime writes: the fixture that holds it, whether it
// comes from a crash dump or from runtime.Stack, the levels and goroutines it is captured from, and
// what each of their raw traces shows of it.
type tracebackShape struct {
	file   string
	crash  bool
	levels []string
	roles  []string
	shows  string
	holds  func(trace string, creator int) bool
}

var (
	plainHeader  = regexp.MustCompile(`\Agoroutine \d+ \[chan receive\]:\n`)
	waitTime     = regexp.MustCompile(`\Agoroutine \d+ \[select, \d+ minutes?\]:\n`)
	runningState = regexp.MustCompile(`\Agoroutine \d+ \[running\]:\n`)
	lockedState  = regexp.MustCompile(`\Agoroutine \d+ \[chan receive, locked to thread\]:\n`)
	systemHeader = regexp.MustCompile(`\Agoroutine \d+ gp=0x[0-9a-f]+ m=(?:nil|\d+ mp=0x[0-9a-f]+) \[[^\n]*\]:\n`)
	labelHeader  = regexp.MustCompile(`\Agoroutine \d+ \[chan receive\] \{[^\n]+\}:\n`)
	elidedFrames = regexp.MustCompile(`(?m)^\.\.\.\d+ frames elided\.\.\.$`)
	firstLine    = regexp.MustCompile(`^captured by ` + regexp.QuoteMeta("`"+tracebackCommand+"`") + ` from go\d+\.\d+(?:\.\d+)? \w+/\w+, `)
)

var tracebackShapes = []tracebackShape{
	{"plain-header.txt", false, stackLevels, []string{"plain"}, "a header of the id and the state alone",
		func(trace string, _ int) bool { return plainHeader.MatchString(trace) }},
	{"wait-time.txt", false, stackLevels, []string{"wait"}, "a header with the minutes the goroutine has waited",
		func(trace string, _ int) bool { return waitTime.MatchString(trace) }},
	{"running.txt", false, stackLevels, []string{"running"}, "a header of the running goroutine",
		func(trace string, _ int) bool { return runningState.MatchString(trace) }},
	{"locked-to-thread.txt", false, stackLevels, []string{"locked"}, "a header that says the goroutine is locked to its thread",
		func(trace string, _ int) bool { return lockedState.MatchString(trace) }},
	{"created-by.txt", false, stackLevels, []string{"created"}, "a creator line naming the goroutine that started it",
		func(trace string, creator int) bool {
			return strings.Contains(trace, "\ncreated by "+thisPackage+"startsAParkedGoroutine in goroutine "+strconv.Itoa(creator)+"\n")
		}},
	{"frames-elided.txt", false, stackLevels, []string{"elided"}, "a line that counts the frames left out",
		func(trace string, _ int) bool { return elidedFrames.MatchString(trace) }},
	{"system-header.txt", true, []string{"system"}, []string{"plain", "panicking"}, "a header naming gp and m before the state",
		func(trace string, _ int) bool { return systemHeader.MatchString(trace) }},
	{"labelled.txt", false, stackLevels, []string{"labelled", "labelled-pairs", "labelled-quoted"}, "a header with the goroutine's labels after its state",
		func(trace string, _ int) bool { return labelHeader.MatchString(trace) }},
}

// The goroutine dump parser reads each shape of trace Go's runtime writes, as captured from it in
// one fixture per shape: a header of an id and a state alone, one with the minutes waited, one of
// the running goroutine, one locked to its thread, a creator line, the line that counts elided
// frames, the header that names gp and m, and one with the goroutine's labels after its state (one
// pair, several pairs, and a quoted value that holds ] and }). Each fixture holds, for each
// GOTRACEBACK level it was captured under, the trace of each of its goroutines (system-header.txt
// two, labelled.txt three), whose id, creator, state and frames the capture knew; readTrace and
// stackKey must read each the same, with the frames keyed free of arguments, offsets and frame
// pointers. With -update, the test first captures the fixtures again: it runs a child under each
// level but none, which parks a goroutine in each shape and dumps them all with runtime.Stack, and
// one under GOTRACEBACK=system that ends in a panic, whose dump names gp and m.
func TestTracebackFixtures(t *testing.T) {
	if *update {
		captureTracebacks(t)
	}
	for _, shape := range tracebackShapes {
		t.Run(shape.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(tracebackDir, shape.file))
			if err != nil {
				t.Fatalf("read the fixture: %v (capture it with %s)", err, tracebackCommand)
			}
			first, rest, _ := strings.Cut(string(data), "\n")
			if !firstLine.MatchString(first) {
				t.Errorf("the fixture's first line names no capture command and Go version: %s", first)
			}
			var seen []string
			for section := range strings.SplitSeq(strings.TrimPrefix(rest, "\n=== "), "\n\n=== ") {
				label, trace, _ := strings.Cut(section, "\n")
				var level, role string
				var id, creator int
				if _, err := fmt.Sscanf(label, "GOTRACEBACK=%s goroutine=%s id=%d creator=%d", &level, &role, &id, &creator); err != nil {
					t.Errorf("a section's label %q: %v", label, err)
					continue
				}
				seen = append(seen, level+" "+role)
				checkTrace(t, shape, level, role, id, creator, strings.TrimSuffix(trace, "\n"))
			}
			var want []string
			for _, level := range shape.levels {
				for _, role := range shape.roles {
					want = append(want, level+" "+role)
				}
			}
			if !slices.Equal(seen, want) {
				t.Errorf("the fixture holds the traces %q, want %q", seen, want)
			}
		})
	}
}

// checkTrace fails t unless trace, the trace of the goroutine role under GOTRACEBACK=level, shows
// shape's form, readTrace reads its id and its creator from it, and stackKey its role's state and
// frames, with no argument, offset or frame pointer left in the key.
func checkTrace(t *testing.T, shape tracebackShape, level, role string, id, creator int, trace string) {
	t.Helper()
	want, ok := tracebackRoles[role]
	if !ok {
		t.Errorf("GOTRACEBACK=%s: no goroutine %q", level, role)
		return
	}
	if !shape.holds(trace, creator) {
		t.Errorf("GOTRACEBACK=%s %s: the trace shows no %s:\n%s", level, role, shape.shows, trace)
	}
	g := readTrace(trace)
	stack := g.stackKey()
	key := strings.Split(stack, "\n")
	if g.id != id || g.creator != creator || key[0] != want.state {
		t.Errorf("GOTRACEBACK=%s %s: readTrace read id %d, creator %d and state %q, want %d, %d and %q:\n%s",
			level, role, g.id, g.creator, key[0], id, creator, want.state, trace)
	}
	starter := want.starter
	switch {
	case starter != "":
	case shape.crash:
		starter = "crashWithTheStacks"
	default:
		starter = "dumpTheShapes"
	}
	createdBy := "created by " + thisPackage + starter
	if !slices.Contains(key[1:], want.frame) || !slices.Contains(key[1:], createdBy) {
		t.Errorf("GOTRACEBACK=%s %s: readTrace's frames hold no %q or no %q:\n%s", level, role, want.frame, createdBy, stack)
	}
	for _, frame := range key[1:] {
		if strings.Contains(frame, "(0x") || strings.Contains(frame, " +0x") || strings.Contains(frame, " fp=") {
			t.Errorf("GOTRACEBACK=%s %s: readTrace kept an argument, offset or frame pointer in the frame %q", level, role, frame)
		}
	}
}

// capturedGoroutine is one goroutine a capture's child knew: its id, the id of the goroutine that
// started it, and its trace in the child's dump.
type capturedGoroutine struct {
	ID, Creator int
	Trace       string
}

// captureTracebacks runs a runtime.Stack child under each of stackLevels and the crash child, all
// at once, and writes each shape's fixture from what they captured.
func captureTracebacks(t *testing.T) {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Minute)
	}
	timeout := time.Until(deadline) - time.Second
	stacks := make([]map[string]capturedGoroutine, len(stackLevels))
	failures := make([]error, len(stackLevels)+1)
	var crash map[string]capturedGoroutine
	var children sync.WaitGroup
	for i, level := range stackLevels {
		children.Go(func() { stacks[i], failures[i] = captureStacks(t.TempDir(), level, timeout) })
	}
	children.Go(func() { crash, failures[len(stackLevels)] = captureCrash(t.TempDir(), timeout) })
	children.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	trim := pathTrimmer()
	if err := os.MkdirAll(tracebackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, shape := range tracebackShapes {
		var out strings.Builder
		from := "from the goroutines runtime.Stack dumped"
		if shape.crash {
			from = "from the dump an unrecovered panic printed"
		}
		fmt.Fprintf(&out, "captured by `%s` from %s %s/%s, %s; file paths are written as -trimpath writes them\n",
			tracebackCommand, runtime.Version(), runtime.GOOS, runtime.GOARCH, from)
		for _, level := range shape.levels {
			captured := crash
			if !shape.crash {
				captured = stacks[slices.Index(stackLevels, level)]
			}
			for _, role := range shape.roles {
				g := captured[role]
				fmt.Fprintf(&out, "\n=== GOTRACEBACK=%s goroutine=%s id=%d creator=%d\n%s\n", level, role, g.ID, g.Creator, trim.Replace(g.Trace))
			}
		}
		if err := os.WriteFile(filepath.Join(tracebackDir, shape.file), []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// captureStacks runs the runtime.Stack child under GOTRACEBACK=level and returns the goroutines it
// captured, by role.
func captureStacks(dir, level string, timeout time.Duration) (map[string]capturedGoroutine, error) {
	file := filepath.Join(dir, "capture.json")
	child := exec.Command(os.Args[0], "-test.run=^TestTracebackFixturesChild$", "-test.timeout="+timeout.String())
	child.Env = append(os.Environ(), tracebackStackEnv+"="+file, "GOTRACEBACK="+level)
	if out, err := child.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("the GOTRACEBACK=%s child: %v\n%s", level, err, out)
	}
	return readCapture(file)
}

// captureCrash runs the crash child under GOTRACEBACK=system and returns its goroutines, by role,
// with their traces in the dump its panic printed.
func captureCrash(dir string, timeout time.Duration) (map[string]capturedGoroutine, error) {
	file := filepath.Join(dir, "capture.json")
	child := exec.Command(os.Args[0], "-test.run=^TestTracebackFixturesChild$", "-test.timeout="+timeout.String())
	child.Env = append(os.Environ(), tracebackCrashEnv+"="+file, "GOTRACEBACK=system")
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "panic: the traceback fixtures' crash") {
		return nil, fmt.Errorf("the crash child = %v, want exit status 2 from its panic:\n%s", err, out)
	}
	captured, err := readCapture(file)
	if err != nil {
		return nil, err
	}
	traces := strings.Split(string(out), "\n\n")
	for role, g := range captured {
		if g.Trace, err = traceOf(traces, g.ID); err != nil {
			return nil, fmt.Errorf("the crash child's %s goroutine: %w\n%s", role, err, out)
		}
		captured[role] = g
	}
	return captured, nil
}

// readCapture reads the goroutines a child wrote to file, by role.
func readCapture(file string) (map[string]capturedGoroutine, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("a child's capture: %w", err)
	}
	var captured map[string]capturedGoroutine
	if err := json.Unmarshal(data, &captured); err != nil {
		return nil, fmt.Errorf("a child's capture %s: %w", file, err)
	}
	return captured, nil
}

// traceOf is the trace of the goroutine id among traces.
func traceOf(traces []string, id int) (string, error) {
	header := "goroutine " + strconv.Itoa(id) + " "
	at := slices.IndexFunc(traces, func(trace string) bool { return strings.HasPrefix(trace, header) })
	if at < 0 {
		return "", fmt.Errorf("the dump holds no trace of goroutine %d", id)
	}
	return strings.TrimRight(traces[at], "\n"), nil
}

// pathTrimmer writes a trace's file paths as -trimpath writes them: the standard library's from its
// package directory, and this module's from its module path. It reads both roots from the frames
// of the test that calls it.
func pathTrimmer() *strings.Replacer {
	_, self, _, _ := runtime.Caller(0)
	module := filepath.Dir(filepath.Dir(self))
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	std := ""
	for {
		frame, more := frames.Next()
		if dir, _, found := strings.Cut(frame.File, "/testing/testing.go"); found {
			std = dir + "/"
		}
		if !more {
			break
		}
	}
	return strings.NewReplacer(module+"/", "github.com/sjawhar/envoy/", std, "")
}

// TestTracebackFixturesChild is the child of TestTracebackFixtures -update: with tracebackStackEnv
// set it dumps its goroutines with runtime.Stack (dumpTheShapes), and with tracebackCrashEnv set it
// ends in a panic (crashWithTheStacks). It runs only when the parent re-executes this binary.
func TestTracebackFixturesChild(t *testing.T) {
	switch stack, crash := os.Getenv(tracebackStackEnv), os.Getenv(tracebackCrashEnv); {
	case stack != "":
		dumpTheShapes(t, stack)
	case crash != "":
		crashWithTheStacks(t, crash)
	default:
		t.Skip(tracebackStackEnv + " and " + tracebackCrashEnv + " are not set: this test is the child of TestTracebackFixtures -update")
	}
}

// dumpTheShapes parks a goroutine in each shape of trace, the first a minute before the rest so its
// header shows the minutes it waited, dumps every goroutine with runtime.Stack from one of its own,
// and writes each one's id, creator and trace to file.
func dumpTheShapes(t *testing.T, file string) {
	release := make(chan struct{})
	defer close(release)
	self := int(goroutinetest.ID())
	started := make(chan uint64)
	captured := map[string]capturedGoroutine{}
	park := func(role, state string) {
		id := <-started
		waitParked(id, state)
		captured[role] = capturedGoroutine{ID: int(id), Creator: self}
	}

	go parkedInASelect(started, release)
	park("wait", "select")
	// The runtime notes when a parked goroutine began to wait as a collection marks its stack, as
	// the moment the collection before it ended, and prints the minutes since only from a minute on:
	// a span of real time is what this shape shows. The collection after the minute moves that
	// moment on, so a goroutine parked after it shows no minutes when a later collection marks it.
	runtime.GC()
	time.Sleep(61 * time.Second)
	runtime.GC()

	go parkedOnAChannel(started, release)
	park("plain", "chan receive")
	go parkedLockedToAThread(started, release)
	park("locked", "chan receive, locked to thread")
	go recursesThenParks(parkedDepth, started, release)
	park("elided", "chan receive")
	pair := make(chan [2]uint64)
	go startsAParkedGoroutine(pair, release)
	ids := <-pair
	waitParked(ids[0], "chan receive")
	captured["created"] = capturedGoroutine{ID: int(ids[0]), Creator: int(ids[1])}
	go parkedUnderLabels(started, release, "role", "probe")
	park("labelled", "chan receive")
	go parkedUnderLabels(started, release, "type", "consumer", "account", "envoy", "stream", "ENVOY_NOTIFICATIONS", "consumer", "session_1")
	park("labelled-pairs", "chan receive")
	go parkedUnderLabels(started, release, "role", "held ]} by [{ brackets")
	park("labelled-quoted", "chan receive")

	dumped := make(chan []string)
	go dumpsTheStacks(started, dumped)
	captured["running"] = capturedGoroutine{ID: int(<-started), Creator: self}
	traces := <-dumped

	for role, g := range captured {
		trace, err := traceOf(traces, g.ID)
		if err != nil {
			t.Fatalf("the %s goroutine: %v", role, err)
		}
		g.Trace = trace
		captured[role] = g
	}
	writeCapture(t, file, captured)
}

// crashWithTheStacks parks a goroutine on a channel, writes its id and that of the goroutine that
// will panic to file, and then has that goroutine panic, so the runtime prints every goroutine's
// trace at the GOTRACEBACK level the parent set and ends the process.
func crashWithTheStacks(t *testing.T, file string) {
	release := make(chan struct{})
	self := int(goroutinetest.ID())
	started := make(chan uint64)
	go parkedOnAChannel(started, release)
	plain := <-started
	waitParked(plain, "chan receive")
	now := make(chan struct{})
	go panicsWithTheStacks(started, now)
	writeCapture(t, file, map[string]capturedGoroutine{
		"plain":     {ID: int(plain), Creator: self},
		"panicking": {ID: int(<-started), Creator: self},
	})
	close(now)
	<-release
}

// writeCapture writes captured to file for the parent.
func writeCapture(t *testing.T, file string, captured map[string]capturedGoroutine) {
	t.Helper()
	data, err := json.Marshal(captured)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// waitParked returns once the goroutine id is parked in state, as its trace's header says. Its
// trace then shows that state however soon the child dumps it.
func waitParked(id uint64, state string) {
	header := "goroutine " + strconv.FormatUint(id, 10) + " [" + state
	for !slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool { return strings.HasPrefix(trace, header) }) {
		runtime.Gosched()
	}
}

// parkedOnAChannel tells started its id and waits on release.
func parkedOnAChannel(started chan<- uint64, release <-chan struct{}) {
	started <- goroutinetest.ID()
	<-release
}

// parkedInASelect tells started its id and waits in a select until release.
func parkedInASelect(started chan<- uint64, release <-chan struct{}) {
	started <- goroutinetest.ID()
	never := make(chan struct{})
	select {
	case <-release:
	case <-never:
	}
}

// parkedLockedToAThread locks itself to its thread, tells started its id and waits on release.
func parkedLockedToAThread(started chan<- uint64, release <-chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	started <- goroutinetest.ID()
	<-release
}

// startsAParkedGoroutine starts parkedByAnotherGoroutine, tells started that goroutine's id and its
// own, and waits on release.
func startsAParkedGoroutine(started chan<- [2]uint64, release <-chan struct{}) {
	child := make(chan uint64)
	go parkedByAnotherGoroutine(child, release)
	started <- [2]uint64{<-child, goroutinetest.ID()}
	<-release
}

// parkedByAnotherGoroutine tells started its id and waits on release.
func parkedByAnotherGoroutine(started chan<- uint64, release <-chan struct{}) {
	started <- goroutinetest.ID()
	<-release
}

// parkedUnderLabels runs with labels, key and value pairs, as its goroutine's labels (pprof.Do),
// tells started its id and waits on release.
func parkedUnderLabels(started chan<- uint64, release <-chan struct{}, labels ...string) {
	pprof.Do(context.Background(), pprof.Labels(labels...), func(context.Context) {
		started <- goroutinetest.ID()
		<-release
	})
}

// recursesThenParks calls itself depth times, then tells started its id and waits on release.
//
//go:noinline
func recursesThenParks(depth int, started chan<- uint64, release <-chan struct{}) {
	if depth > 0 {
		recursesThenParks(depth-1, started, release)
		return
	}
	started <- goroutinetest.ID()
	<-release
}

// dumpsTheStacks tells started its id, then sends dumped the trace of every goroutine, its own
// first, running.
func dumpsTheStacks(started chan<- uint64, dumped chan<- []string) {
	started <- goroutinetest.ID()
	dumped <- goroutinetest.Traces()
}

// panicsWithTheStacks tells started its id and panics once now is closed.
func panicsWithTheStacks(started chan<- uint64, now <-chan struct{}) {
	started <- goroutinetest.ID()
	<-now
	panic("the traceback fixtures' crash")
}
