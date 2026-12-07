package testwait

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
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
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestSpentGiveUpsChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), spentChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its two give-ups", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "WARNING: DATA RACE") {
		t.Fatal("the child reported a data race")
	}
	if !strings.Contains(stdout.String(), "forcing fired: the first test's wait began a second after its end") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	if n := strings.Count(stdout.String(), "the goroutine stacks as the wait gave up: "); n != 1 {
		t.Errorf("the child printed the goroutine stacks %d times, want once, after its first spent give-up", n)
	}
	lines := strings.Split(stdout.String(), "\n")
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

// A traceback at GOTRACEBACK=system or crash names gp and m before its state. The parser keeps the
// goroutine id and removes the machine-specific arguments and frame fields from its grouping key.
func TestReadTraceParsesSystemHeader(t *testing.T) {
	trace := "goroutine 7 gp=0x123 m=0 [select, 2 minutes]:\n" +
		"example.wait(0x1)\n\t/src/example.go:12 +0x5 fp=0x1 sp=0x2 pc=0x3\n" +
		"created by example.start in goroutine 1\n\t/src/start.go:3 +0x2"
	got := readTrace(trace)
	if got.id != 7 || got.creator != 1 {
		t.Fatalf("the system traceback read id %d and creator %d, want 7 and 1", got.id, got.creator)
	}
	if strings.Contains(got.key, "0x1") || strings.Contains(got.key, "fp=") || strings.Contains(got.key, "2 minutes") {
		t.Errorf("the stack key keeps machine-specific text:\n%s", got.key)
	}
}

// A dump of a test and many identical goroutines stays under stackBound after the waiting stack and
// says what it cut, rather than producing a package-sized alarm dump.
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
}
