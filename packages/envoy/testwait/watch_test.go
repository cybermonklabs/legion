package testwait

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// readLabelChildEnv marks the child run of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead.
const readLabelChildEnv = "TESTWAIT_READ_LABEL_CHILD"

// spentBoundChildEnv marks the child run of TestASpentBoundsLastLineNamesAReadOnlyWhereItPrintedTheStacks.
const spentBoundChildEnv = "TESTWAIT_SPENT_BOUND_CHILD"

var (
	readHeader = regexp.MustCompile(`testwait: TestReadLabelChild: the goroutine stacks read at (\S+), as the test ended, (\S+) after the end of `)
	endedLine  = regexp.MustCompile(`testwait: TestReadLabelChild: the test ended failed at (\S+), (\S+) after those stacks were read`)
)

// The line after a watch's stacks says how long before it they were read: the span from the
// moment its header says they were read to the moment it says the test ended, not the span since
// the bound ended, which the header already names. The child's test fails a second after its
// bound ended, so the two spans differ by that second.
func TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestReadLabelChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), readLabelChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its failing test", err)
	}
	if bytes.Contains(stdout.Bytes(), []byte("WARNING: DATA RACE")) || bytes.Contains(stderr.Bytes(), []byte("WARNING: DATA RACE")) {
		t.Fatal("the child reported a data race")
	}
	if !bytes.Contains(stdout.Bytes(), []byte("forcing fired: the test fails a second after its bound ended")) {
		t.Fatal("the child logged no line that its forcing fired")
	}
	header, ended := readHeader.FindSubmatch(stdout.Bytes()), endedLine.FindSubmatch(stdout.Bytes())
	if header == nil || ended == nil {
		t.Fatalf("the child printed no stacks header %q or no line after them %q", readHeader, endedLine)
	}
	read, readErr := time.Parse("15:04:05.000Z", string(header[1]))
	sinceEnd, sinceEndErr := time.ParseDuration(string(header[2]))
	end, endErr := time.Parse("15:04:05.000Z", string(ended[1]))
	sinceRead, sinceReadErr := time.ParseDuration(string(ended[2]))
	if err := errors.Join(readErr, sinceEndErr, endErr, sinceReadErr); err != nil {
		t.Fatalf("the child's header %q and line %q: %v", header[0], ended[0], err)
	}
	if sinceEnd < time.Second {
		t.Fatalf("the header says the stacks were read %s after the bound ended, want a second or more, as the child fails then: %s", sinceEnd, header[0])
	}
	between := end.Sub(read)
	if between < 0 {
		between += 24 * time.Hour
	}
	// Each clock is cut to the millisecond and the span rounded to it, so they agree within one.
	if gap := sinceRead - between; gap > time.Millisecond || gap < -time.Millisecond {
		t.Errorf("the line after the stacks says they were read %s before the test ended, but its clocks say %s (read at %s, ended at %s); the header says %s after the bound ended:\n%s\n%s",
			sinceRead, between, header[1], ended[1], sinceEnd, header[0], ended[0])
	}
}

// TestReadLabelChild is the child of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead. Its
// test hands Watch a deadline bound that ends 100 ms on, and fails a second after that bound
// ended. It runs only when the parent re-executes this binary.
func TestReadLabelChild(t *testing.T) {
	if os.Getenv(readLabelChildEnv) == "" {
		t.Skip(readLabelChildEnv + " is not set: this test is the child of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead")
	}
	end := time.Now().Add(100 * time.Millisecond)
	Watch(t, Bound{Function: "Plant", End: end, EndDescription: "the planted end"})
	// A span of real time is this row's subject: the test must end a second after its bound
	// ended, so the time since the read and the time since the bound's end differ.
	<-time.After(time.Until(end.Add(time.Second)))
	t.Log("forcing fired: the test fails a second after its bound ended")
	t.Error("the test fails a second after its bound ended")
}

// A test that fails after a wait took a bound already spent prints the collateral line of a spent
// give-up. In a binary whose give-ups have printed no stacks yet, the stacks follow, their header
// naming the spent bound, and the last line says how long before it they were read; where an
// earlier give-up printed them, the last line says the stacks were not read, and names no read.
// The child's two tests each take a bound that ended a second before and fail.
func TestASpentBoundsLastLineNamesAReadOnlyWhereItPrintedTheStacks(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestSpentBoundChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), spentBoundChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its two failing tests", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "WARNING: DATA RACE") {
		t.Fatal("the child reported a data race")
	}
	lines := strings.Split(stdout.String(), "\n")
	first := "TestSpentBoundChild/first"
	line := lineFrom(lines, 0, "testwait: "+first+": this give-up is collateral: ")
	header := lineFrom(lines, line, "testwait: "+first+": the goroutine stacks read at ")
	end := lineFrom(lines, header, "testwait: "+first+": end of the goroutine stacks: ")
	ended := lineFrom(lines, end, "testwait: "+first+": the test ended failed at ")
	failed := lineFrom(lines, ended, "--- FAIL: "+first+" (")
	if failed < 0 {
		t.Fatalf("the first test printed no collateral line, stacks, last line and --- FAIL in that order: at lines %d, %d to %d, %d, %d", line, header, end, ended, failed)
	}
	if !strings.Contains(lines[header], ", as the test ended, after testwait.Plant gave an already-spent bound at ") {
		t.Errorf("the first test's stacks header names no spent bound: %s", lines[header])
	}
	if !strings.Contains(lines[ended], " after those stacks were read") {
		t.Errorf("the first test's last line names no read of the stacks it printed: %s", lines[ended])
	}
	second := "TestSpentBoundChild/second"
	line = lineFrom(lines, 0, "testwait: "+second+": this give-up is collateral: ")
	ended = lineFrom(lines, line, "testwait: "+second+": the test ended failed at ")
	failed = lineFrom(lines, ended, "--- FAIL: "+second+" (")
	if failed < 0 {
		t.Fatalf("the second test printed no collateral line, last line and --- FAIL in that order: at lines %d, %d, %d", line, ended, failed)
	}
	if slices.ContainsFunc(lines[line:failed], func(line string) bool { return strings.Contains(line, "the goroutine stacks") }) {
		t.Errorf("the second test printed stacks, though the first had:\n%s", strings.Join(lines[line:failed], "\n"))
	}
	if strings.Contains(lines[ended], "after those stacks were read") || !strings.Contains(lines[ended], "its stacks were not read, as an earlier give-up of the test binary printed them") {
		t.Errorf("the second test's last line names a read of stacks it did not print, or does not say why it printed none: %s", lines[ended])
	}
}

// TestSpentBoundChild is the child of TestASpentBoundsLastLineNamesAReadOnlyWhereItPrintedTheStacks:
// each of its two tests hands Watch a deadline bound that ended a second before, and fails. It
// runs only when the parent re-executes this binary.
func TestSpentBoundChild(t *testing.T) {
	if os.Getenv(spentBoundChildEnv) == "" {
		t.Skip(spentBoundChildEnv + " is not set: this test is the child of TestASpentBoundsLastLineNamesAReadOnlyWhereItPrintedTheStacks")
	}
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			Watch(t, Bound{Function: "Plant", End: time.Now().Add(-time.Second), EndDescription: "the planted end"})
			t.Error("the test fails after its wait took a bound already spent")
		})
	}
}

// A test that passes reads no stacks for its spans, however its waits end: here ten spans of 5 ms
// each end while the test still runs. The row runs that test as a subtest, so its watch's cleanup
// has run once t.Run returns, and reads the binary's state then: every reading of the stacks marks
// it (diagnostics), and a passing test's spans record no wait either.
func TestAPassingTestReadsNoSpan(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	var passing testing.TB
	if !t.Run("passing", func(t *testing.T) {
		passing = t
		for range 10 {
			end := time.Now().Add(5 * time.Millisecond)
			Watch(t, Bound{Function: "Bounded", End: end, Span: true, EndDescription: "the wait's own span"})
			// A span of real time is this row's subject: each span must end while its test runs, the
			// case in which a failing test's watch reads the stacks under it.
			<-time.After(time.Until(end) + time.Millisecond)
		}
	}) {
		t.Fatal("the passing test failed")
	}
	if _, watched := watchers.Load(watcherKey(passing)); watched {
		t.Error("the passing test's watch outlived its test: its cleanup never ran")
	}
	binary.Lock()
	read, longest := binary.stacksPrinted, binary.longest
	binary.Unlock()
	if read || longest != nil {
		t.Errorf("a passing test's watch read the goroutine stacks (%t) or recorded a wait (%+v), want neither", read, longest)
	}
}

// endedBoundChildEnv marks the child run of TestABoundOfAnEndedTestTouchesNoLaterTest.
const endedBoundChildEnv = "TESTWAIT_ENDED_BOUND_CHILD"

// A goroutine that outlives its test and takes bounds for it after the test ended touches no later
// test: the next test, which fails at the end of a span of its own once those bounds have ended
// too, prints the stacks under its own bound, and its output names neither the ended test nor
// either of its bounds, a span and a deadline bound.
func TestABoundOfAnEndedTestTouchesNoLaterTest(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestEndedBoundChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), endedBoundChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its next test", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "WARNING: DATA RACE") {
		t.Fatal("the child reported a data race")
	}
	out := stdout.String()
	if !strings.Contains(out, "forcing fired: the ended test's goroutine took its bounds after its test ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	if !strings.Contains(out, "--- PASS: TestEndedBoundChild/ended (") {
		t.Error("the ended test did not pass")
	}
	lines := strings.Split(out, "\n")
	next := lineFrom(lines, 0, "=== RUN   TestEndedBoundChild/next")
	header := lineFrom(lines, next, "testwait: TestEndedBoundChild/next: the goroutine stacks read at ")
	failed := lineFrom(lines, header, "--- FAIL: TestEndedBoundChild/next (")
	if failed < 0 {
		t.Fatalf("the next test printed no stacks before its --- FAIL line: at lines %d, %d, %d", next, header, failed)
	}
	if !strings.Contains(lines[header], "testwait.NextTestsSpan gave at ") {
		t.Errorf("the next test's stacks name no bound of its own: %s", lines[header])
	}
	for _, line := range lines[next:failed] {
		if strings.Contains(line, "EndedTests") || strings.Contains(line, "testwait: TestEndedBoundChild/ended") {
			t.Errorf("the next test's output names the ended test or a bound its goroutine took: %s", line)
		}
	}
}

// TestEndedBoundChild is the child of TestABoundOfAnEndedTestTouchesNoLaterTest. Its "ended" test
// starts a goroutine and passes; that goroutine, once the "next" test has begun, takes a span and a
// deadline bound for the ended test, each ending in a millisecond. The "next" test then takes a
// span of 5 ms and fails once it and the ended test's bounds have ended. It runs only when the
// parent re-executes this binary.
func TestEndedBoundChild(t *testing.T) {
	if os.Getenv(endedBoundChildEnv) == "" {
		t.Skip(endedBoundChildEnv + " is not set: this test is the child of TestABoundOfAnEndedTestTouchesNoLaterTest")
	}
	late, taken := make(chan struct{}), make(chan struct{})
	t.Run("ended", func(t *testing.T) {
		go func() {
			defer close(taken)
			<-late
			end := time.Now().Add(time.Millisecond)
			Watch(t, Bound{Function: "EndedTestsSpan", End: end, Span: true, EndDescription: "the ended test's span"})
			Watch(t, Bound{Function: "EndedTestsDeadline", End: end, EndDescription: "the ended test's deadline"})
		}()
	})
	t.Run("next", func(t *testing.T) {
		close(late)
		<-taken
		t.Log("forcing fired: the ended test's goroutine took its bounds after its test ended")
		end := time.Now().Add(5 * time.Millisecond)
		Watch(t, Bound{Function: "NextTestsSpan", End: end, Span: true, EndDescription: "the next test's span"})
		// A span of real time is this row's subject: the test must fail once every bound has ended,
		// when a bound of the ended test that reached this test's watch could be the one it names.
		<-time.After(time.Until(end) + 5*time.Millisecond)
		t.Error("the next test fails after every bound ended")
	})
}

// lateBoundChildEnv marks the child run of TestABoundTakenAfterItsTestEndedIsNoWaitOfARunningTest.
const lateBoundChildEnv = "TESTWAIT_LATE_BOUND_CHILD"

// A deadline bound that a goroutine takes for its test after that test ended is no wait of a test
// still running: once it has ended, a later test's spent give-up, the binary's first, names no
// wait of the ended test, and says no completed give-up is recorded yet.
func TestABoundTakenAfterItsTestEndedIsNoWaitOfARunningTest(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestLateBoundChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), lateBoundChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its spent give-up", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "WARNING: DATA RACE") {
		t.Fatal("the child reported a data race")
	}
	if !strings.Contains(stdout.String(), "forcing fired: the ended test's deadline bound, taken after its test ended, has ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	lines := strings.Split(stdout.String(), "\n")
	at := lineFrom(lines, 0, "testwait: TestLateBoundChild/spent: this give-up is collateral: ")
	if at < 0 {
		t.Fatal("the spent give-up printed no collateral line")
	}
	if line := lines[at]; strings.Contains(line, "TestLateBoundChild/ended") || !strings.Contains(line, "no completed testwait give-up is recorded yet") {
		t.Errorf("the spent give-up's collateral line names a wait of the ended test, or any wait: %s", strings.TrimSpace(line))
	}
}

// TestLateBoundChild is the child of TestABoundTakenAfterItsTestEndedIsNoWaitOfARunningTest. Its
// "ended" test starts a goroutine and passes; once the "spent" test has begun, that goroutine takes
// a deadline bound for the ended test that ends in a millisecond, and "spent", once it has ended,
// gives up a wait that began after its own end. It runs only when the parent re-executes this
// binary.
func TestLateBoundChild(t *testing.T) {
	if os.Getenv(lateBoundChildEnv) == "" {
		t.Skip(lateBoundChildEnv + " is not set: this test is the child of TestABoundTakenAfterItsTestEndedIsNoWaitOfARunningTest")
	}
	late, taken := make(chan struct{}), make(chan time.Time)
	t.Run("ended", func(t *testing.T) {
		go func() {
			<-late
			end := time.Now().Add(time.Millisecond)
			Watch(t, Bound{Function: "EndedTestsDeadline", End: end, EndDescription: "the ended test's deadline"})
			taken <- end
		}()
	})
	t.Run("spent", func(t *testing.T) {
		close(late)
		end := <-taken
		// A span of real time is this row's subject: the late bound must have ended, as a spent give-up
		// names only an ended bound, so the line's silence on it shows it is no running test's wait.
		<-time.After(time.Until(end) + time.Millisecond)
		t.Log("forcing fired: the ended test's deadline bound, taken after its test ended, has ended")
		now := time.Now()
		Fail(t, "testwait: "+t.Name()+": gave up a wait that began a second after its end",
			Wait{What: "a fact after its end", Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the planted end"})
	})
}
