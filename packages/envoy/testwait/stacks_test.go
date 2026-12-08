package testwait

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// spentChildEnv marks the child run of TestTheFirstSpentGiveUpPrintsTheStacksAndALaterOneItsLineAlone.
const spentChildEnv = "TESTWAIT_SPENT_CHILD"

// In a test binary whose waits have printed no goroutine stacks yet, the first give-up of a wait
// that began after its own end prints its collateral line and then the stacks, the waiting
// goroutine's first, so a binary whose deadline a wait outside testwait used up still prints them
// once; a second such give-up prints its collateral line alone. The child's two tests each give up
// a spent wait, the first from givesUpSpent while a goroutine it started waits in
// holdsTheSpentFactBack.
func TestTheFirstSpentGiveUpPrintsTheStacksAndALaterOneItsLineAlone(t *testing.T) {
	stdout, stderr := runChild(t, "TestSpentGiveUpsChild", spentChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: the first test's wait began a second after its end") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	if n := strings.Count(stdout, "the goroutine stacks as the wait gave up: "); n != 1 {
		t.Errorf("the child printed the goroutine stacks %d times, want once, after its first spent give-up", n)
	}
	lines := strings.Split(stdout, "\n")
	first := "TestSpentGiveUpsChild/first"
	failure := lineFrom(lines, 0, "testwait: "+first+": the first spent give-up")
	line := lineFrom(lines, failure, "testwait: "+first+": this give-up is collateral: ")
	header := lineFrom(lines, line, "testwait: "+first+": the goroutine stacks as the wait gave up: ")
	end := lineFrom(lines, header, "testwait: "+first+": end of the goroutine stacks: ")
	failed := lineFrom(lines, end, "--- FAIL: "+first+" (")
	if failed < 0 {
		t.Fatalf("the first spent give-up printed no failure line, collateral line, stacks and --- FAIL in that order: at lines %d, %d, %d to %d, %d",
			failure, line, header, end, failed)
	}
	waiting, _, _ := strings.Cut(strings.Join(lines[header+1:end], "\n"), "\n    \n")
	if !strings.Contains(waiting, ".givesUpSpent(") || !strings.Contains(strings.Join(lines[header:end], "\n"), ".holdsTheSpentFactBack(") {
		t.Errorf("the first spent give-up's stacks name no givesUpSpent first or no holdsTheSpentFactBack:\n%s", strings.Join(lines[header:end], "\n"))
	}
	second := "TestSpentGiveUpsChild/second"
	failure = lineFrom(lines, 0, "testwait: "+second+": the second spent give-up")
	line = lineFrom(lines, failure, "testwait: "+second+": this give-up is collateral: ")
	failed = lineFrom(lines, line, "--- FAIL: "+second+" (")
	if failed < 0 {
		t.Fatalf("the second spent give-up printed no failure line, collateral line and --- FAIL in that order: at lines %d, %d, %d", failure, line, failed)
	}
	if slices.ContainsFunc(lines[line:failed], func(line string) bool { return strings.Contains(line, "the goroutine stacks") }) {
		t.Errorf("the second spent give-up printed stacks after its collateral line:\n%s", strings.Join(lines[line:failed], "\n"))
	}
}

// lineFrom is the index of the first of lines, from index from on, that holds part, and -1 where
// none does or from is -1, so a chain of calls finds lines in order and fails at the first missing.
func lineFrom(lines []string, from int, part string) int {
	if from < 0 {
		return -1
	}
	if i := slices.IndexFunc(lines[from:], func(line string) bool { return strings.Contains(line, part) }); i >= 0 {
		return from + i
	}
	return -1
}

// runChild runs test, a test of this binary that runs only as the child of another, with env set
// to 1 and a -timeout a second short of t's deadline, and returns what it wrote to stdout and to
// stderr. It fails t unless t has a deadline, the child exited with status 1, from its own tests
// that fail, and it reported no data race; that failure holds the child's whole output.
func runChild(t *testing.T, test, env string) (stdout, stderr string) {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^"+test+"$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), env+"=1")
	var out, errOut bytes.Buffer
	child.Stdout, child.Stderr = &out, &errOut
	err := child.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child %s = %v, want exit status 1 from its tests that fail; its output:\n%s\nits stderr:\n%s", test, err, &out, &errOut)
	}
	if strings.Contains(out.String()+errOut.String(), "WARNING: DATA RACE") {
		t.Fatalf("the child %s reported a data race:\n%s\nits stderr:\n%s", test, &out, &errOut)
	}
	return out.String(), errOut.String()
}

// TestSpentGiveUpsChild is the child of TestTheFirstSpentGiveUpPrintsTheStacksAndALaterOneItsLineAlone:
// each of its two tests gives up a wait that began a second after its end. It runs only when the
// parent re-executes this binary.
func TestSpentGiveUpsChild(t *testing.T) {
	if os.Getenv(spentChildEnv) == "" {
		t.Skip(spentChildEnv + " is not set: this test is the child of TestTheFirstSpentGiveUpPrintsTheStacksAndALaterOneItsLineAlone")
	}
	t.Run("first", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(release) })
		go holdsTheSpentFactBack(started, release)
		<-started
		t.Log("forcing fired: the first test's wait began a second after its end")
		givesUpSpent(t, "the first spent give-up")
	})
	t.Run("second", func(t *testing.T) {
		givesUpSpent(t, "the second spent give-up")
	})
}

// givesUpSpent fails t as a wait that began a second after its end gives up.
func givesUpSpent(t *testing.T, what string) {
	t.Helper()
	now := time.Now()
	Fail(t, "testwait: "+t.Name()+": "+what, Wait{What: what, Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the planted end"})
}

// holdsTheSpentFactBack is the goroutine the child's first test starts, which waits until the
// test ends. It closes started once it runs, inside this function.
func holdsTheSpentFactBack(started chan<- struct{}, release <-chan struct{}) {
	close(started)
	<-release
}

// A crash dump at GOTRACEBACK=system or crash names gp and m before a goroutine's state; a
// runtime.Stack trace names neither. readTrace keeps the goroutine id, and stackKey removes the
// machine-specific arguments and frame fields from the grouping key.
func TestReadTraceParsesSystemHeader(t *testing.T) {
	trace := "goroutine 7 gp=0x123 m=0 [select, 2 minutes]:\n" +
		"example.wait(0x1)\n\t/src/example.go:12 +0x5 fp=0x1 sp=0x2 pc=0x3\n" +
		"created by example.start in goroutine 1\n\t/src/start.go:3 +0x2"
	got := readTrace(trace)
	if got.id != 7 || got.creator != 1 {
		t.Fatalf("the system traceback read id %d and creator %d, want 7 and 1", got.id, got.creator)
	}
	if key := got.stackKey(); strings.Contains(key, "0x1") || strings.Contains(key, "fp=") || strings.Contains(key, "2 minutes") {
		t.Errorf("the stack key keeps machine-specific text:\n%s", key)
	}
}

// endOfStacks is the last line of the dump TestDumpStacksStopsAtTheBound reads: the stacks and the
// goroutines it printed, the bytes it printed after the waiting stack, and the stacks and the
// goroutines it cut.
var endOfStacks = regexp.MustCompile(`testwait: TestWait: end of the goroutine stacks: (\d+) stacks of (\d+) goroutines printed, (\d+) bytes after the waiting one's; (\d+) stacks of (\d+) goroutines not printed, past the \d+ KiB bound`)

// A dump of a test and many goroutines, each of a stack of its own, prints stacks after the waiting
// one up to stackBound, rather than producing a package-sized alarm dump, and its last line says
// what it printed and what it cut: it cut some stacks and goroutines, its printed and cut stacks
// and goroutines each add up to the dump's, every stack here being a single goroutine's, and the
// bytes it says it printed after the waiting stack are those the row counts there, at most
// stackBound.
func TestDumpStacksStopsAtTheBound(t *testing.T) {
	traces := []string{"goroutine 5 [running]:\nexample.wait()\n\ttest.go:1\ntesting.tRunner()\n\ttesting.go:1\ncreated by testing.(*T).Run in goroutine 1\n\ttesting.go:1"}
	traces = append(traces, "goroutine 1 [chan receive]:\ntesting.runTests()\n\ttesting.go:1")
	for id := 6; id < 1000; id++ {
		traces = append(traces, "goroutine "+strconv.Itoa(id)+" [select]:\nexample.worker"+strconv.Itoa(id)+"()\n\ttest.go:2\ncreated by example.start in goroutine 5\n\ttest.go:1")
	}
	got := dumpStacks("TestWait", "as the wait gave up", traces)
	if !strings.Contains(got, "end of the goroutine stacks") || len(got) > stackBound+4096 {
		t.Errorf("the bounded dump is %d bytes and has end line %t", len(got), strings.Contains(got, "end of the goroutine stacks"))
	}
	end := endOfStacks.FindStringSubmatch(got)
	waiting := strings.Index(got, traces[0]+"\n\n")
	if end == nil || waiting < 0 {
		t.Fatalf("the dump holds no waiting stack followed by a blank line (at %d), or no last line %q; it ends:\n%s", waiting, endOfStacks, got[max(0, len(got)-300):])
	}
	var counts [5]int
	for i := range counts {
		counts[i], _ = strconv.Atoi(end[i+1])
	}
	printed, printedGoroutines, size, cut, cutGoroutines := counts[0], counts[1], counts[2], counts[3], counts[4]
	if cut <= 0 || cutGoroutines <= 0 {
		t.Errorf("the last line says %d stacks of %d goroutines were cut, want more than 0 of each, as %d goroutines of stacks of their own pass the %d-byte bound: %s", cut, cutGoroutines, len(traces), stackBound, end[0])
	}
	if printed+cut != len(traces) || printedGoroutines+cutGoroutines != len(traces) {
		t.Errorf("the last line counts %d printed and %d cut stacks, and %d printed and %d cut goroutines, want each pair to add up to the dump's %d: %s",
			printed, cut, printedGoroutines, cutGoroutines, len(traces), end[0])
	}
	counted := strings.Index(got, end[0]) - (waiting + len(traces[0]) + len("\n\n"))
	if counted != size || counted > stackBound {
		t.Errorf("the row counts %d bytes printed after the waiting stack and the last line says %d, want the same figure, at most %d: %s", counted, size, stackBound, end[0])
	}
}

// trace is a goroutine's trace as runtime.Stack writes it: its header, a frame per function, and
// the line naming its creator when creator is not 0.
func trace(id int, state string, creator int, functions ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "goroutine %d [%s]:\n", id, state)
	for i, function := range functions {
		fmt.Fprintf(&out, "%s(0x%x, 0x%x)\n\t/src/example.go:%d +0x%x\n", function, 0xc000+id, i, 10+i, 0x20+id)
	}
	if creator != 0 {
		fmt.Fprintf(&out, "created by example.start in goroutine %d\n\t/src/start.go:7 +0x%x", creator, 0x40+id)
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// A dump whose goroutines belong to the waiting test, to another test, to the binary and to a
// creator that has ended prints the waiting goroutine's trace first, then the test's own, then the
// ended creator's, then the binary's, and counts the other test's without printing them. The
// waiting goroutine is a subtest's, so its parent test's goroutines, and its sibling subtest's, are
// the test's too.
func TestTheStacksPrintTheWaitingTestsGoroutinesFirstAndNoOtherTests(t *testing.T) {
	dump := []string{
		trace(12, "running", 10, "example.awaitTheFact", "testing.tRunner"),
		trace(1, "chan receive", 0, "testing.tRunner", "testing.runTests", "main.main"),
		trace(40, "select", 1, "example.poolHealthCheck"),
		trace(10, "chan receive", 1, "example.TestWaits", "testing.tRunner"),
		trace(11, "IO wait", 10, "example.listenForTheFact"),
		trace(13, "chan receive", 10, "example.TestWaitsSibling", "testing.tRunner"),
		trace(14, "select", 13, "example.siblingWorker"),
		trace(15, "select", 11, "example.relayTheFact"),
		trace(20, "chan receive", 1, "example.TestOther", "testing.tRunner"),
		trace(21, "select", 20, "example.otherTestsWorker"),
		trace(30, "select", 99, "example.leftByAnEndedRequest"),
	}
	got := dumpStacks("TestWaits/sub", "as the wait gave up", dump)
	if want := "testwait: TestWaits/sub: the goroutine stacks as the wait gave up: 11 goroutines: the waiting one, 5 this test started, 1 whose creator is no longer running, 2 of the test binary, and 2 other running tests started, which are not printed\n"; !strings.HasPrefix(got, want) {
		t.Errorf("the stacks open\n%.300s\nwant the line\n%s", got, want)
	}
	order := []string{"example.awaitTheFact(", "example.TestWaits(", "example.listenForTheFact(", "example.TestWaitsSibling(", "example.siblingWorker(", "example.relayTheFact(", "example.leftByAnEndedRequest(", "main.main(", "example.poolHealthCheck("}
	last := -1
	for _, frame := range order {
		at := strings.Index(got, frame)
		if at < 0 || at < last {
			t.Errorf("the frame %s is at %d of the stacks, want after %d, in the order %q:\n%s", frame, at, last, order, got)
		}
		last = at
	}
	for _, frame := range []string{"example.TestOther(", "example.otherTestsWorker("} {
		if strings.Contains(got, frame) {
			t.Errorf("the stacks print %s, another running test's goroutine:\n%s", frame, got)
		}
	}
	if !strings.Contains(got, trace(12, "running", 10, "example.awaitTheFact", "testing.tRunner")+"\n") {
		t.Errorf("the stacks do not hold the waiting goroutine's trace whole:\n%s", got)
	}
	if want := "testwait: TestWaits/sub: end of the goroutine stacks: 9 stacks of 9 goroutines printed, "; !strings.Contains(got, want) {
		t.Errorf("the stacks hold no last line %q:\n%s", want, got)
	}
}

// Goroutines whose stacks differ only in argument values, offsets and how long each has waited
// print one stack, under a line that counts them and names their ids.
func TestGoroutinesOfOneStackPrintItOnce(t *testing.T) {
	dump := []string{trace(5, "running", 1, "example.awaitTheFact", "testing.tRunner"), trace(1, "chan receive", 0, "testing.runTests")}
	for id := 6; id < 9; id++ {
		dump = append(dump, trace(id, fmt.Sprintf("select, %d minutes", id), 5, "example.worker"))
	}
	got := dumpStacks("TestWaits", "as the wait gave up", dump)
	if n := strings.Count(got, "example.worker("); n != 1 {
		t.Errorf("the stacks print the worker's frame %d times, want once:\n%s", n, got)
	}
	if want := "testwait: the stack below is that of 3 goroutines: 6 7 8\n" + trace(6, "select, 6 minutes", 5, "example.worker") + "\n"; !strings.Contains(got, want) {
		t.Errorf("the stacks hold no\n%s\n:\n%s", want, got)
	}
}
