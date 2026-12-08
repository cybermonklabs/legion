package testwait

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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
	stdout, stderr := runChild(t, "TestReadLabelChild", readLabelChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: the test fails a second after its bound ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	header, ended := readHeader.FindStringSubmatch(stdout), endedLine.FindStringSubmatch(stdout)
	if header == nil || ended == nil {
		t.Fatalf("the child printed no stacks header %q or no line after them %q", readHeader, endedLine)
	}
	read, readErr := time.Parse("15:04:05.000Z", header[1])
	sinceEnd, sinceEndErr := time.ParseDuration(header[2])
	end, endErr := time.Parse("15:04:05.000Z", ended[1])
	sinceRead, sinceReadErr := time.ParseDuration(ended[2])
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
	stdout, stderr := runChild(t, "TestSpentBoundChild", spentBoundChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	lines := strings.Split(stdout, "\n")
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
	out, stderr := runChild(t, "TestEndedBoundChild", endedBoundChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", out, stderr)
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
	stdout, stderr := runChild(t, "TestLateBoundChild", lateBoundChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: the ended test's deadline bound, taken after its test ended, has ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	lines := strings.Split(stdout, "\n")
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

// dumpHeaders is each line of out that opens a dump of the goroutine stacks of the test named name,
// a give-up's or a watch's.
func dumpHeaders(out, name string) []string {
	var headers []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, "testwait: "+name+": the goroutine stacks ") {
			headers = append(headers, strings.TrimSpace(line))
		}
	}
	return headers
}

// spanAfterBodyChildEnv marks the child run of TestASpanAfterItsTestsBodyIsNotWatched.
const spanAfterBodyChildEnv = "TESTWAIT_SPAN_AFTER_BODY_CHILD"

// A span that a cleanup takes once its test's body has ended is not watched, though a deadline
// bound it takes is: testing has canceled the test's Context by then, and only the test's own
// goroutine may ask Failed whether the test had failed before the span began. The child's cleanup,
// registered before the body's first bound, so run after the watch's own, takes a span and then a
// deadline bound that ends before it, waits for both to end and fails the test; its one dump names
// the deadline bound, not the span that ended later.
func TestASpanAfterItsTestsBodyIsNotWatched(t *testing.T) {
	stdout, stderr := runChild(t, "TestSpanAfterBodyChild", spanAfterBodyChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: the cleanup's span and deadline bound have ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	headers := dumpHeaders(stdout, "TestSpanAfterBodyChild")
	if len(headers) != 1 {
		t.Fatalf("the child printed %d dumps of the goroutine stacks, want one, under its cleanup's deadline bound:\n%s", len(headers), strings.Join(headers, "\n"))
	}
	if !strings.Contains(headers[0], "testwait.CleanupsDeadline gave at ") || strings.Contains(headers[0], "CleanupsSpan") {
		t.Errorf("the dump's header names the cleanup's span, or not its deadline bound; want the deadline bound alone: %s", headers[0])
	}
}

// TestSpanAfterBodyChild is the child of TestASpanAfterItsTestsBodyIsNotWatched. It registers a
// cleanup, then takes a deadline bound that ends an hour on, its body's first bound. The cleanup,
// which runs after the watch's own, takes a span of 5 ms and a deadline bound of 1 ms, waits for
// both to end, and fails the test. It runs only when the parent re-executes this binary.
func TestSpanAfterBodyChild(t *testing.T) {
	if os.Getenv(spanAfterBodyChildEnv) == "" {
		t.Skip(spanAfterBodyChildEnv + " is not set: this test is the child of TestASpanAfterItsTestsBodyIsNotWatched")
	}
	t.Cleanup(func() {
		began := time.Now()
		spanEnd, deadlineEnd := began.Add(5*time.Millisecond), began.Add(time.Millisecond)
		Watch(t, Bound{Function: "CleanupsSpan", Began: began, End: spanEnd, Span: true, EndDescription: "the cleanup's span"})
		Watch(t, Bound{Function: "CleanupsDeadline", Began: began, End: deadlineEnd, EndDescription: "the cleanup's deadline"})
		// A span of real time is this row's subject: both bounds must have ended when the test
		// fails, the span last, so a watch that kept the span would name it.
		<-time.After(time.Until(spanEnd) + time.Millisecond)
		t.Log("forcing fired: the cleanup's span and deadline bound have ended")
		t.Error("the test fails in its cleanup once its span and deadline bound have ended")
	})
	Watch(t, Bound{Function: "BodysDeadline", End: time.Now().Add(time.Hour), EndDescription: "the body's deadline"})
}

// wrapperChildEnv marks the child run of TestAWrapperOfATestSharesItsWatch.
const wrapperChildEnv = "TESTWAIT_WRAPPER_CHILD"

// A test and each wrapper that embeds it are one test to its watch, which prints one dump of the
// goroutine stacks for them: where the test takes a bound and a wrapper's give-up then fails it,
// where two wrappers of different types each take a bound and the test fails, and where two
// wrappers that differ only in the deadline they name each take the same bound and the test fails.
// A synctest inner test, which has its parent's name, is a test of its own: the child's synctest
// test and the inner test it runs each take a bound that has ended and fail, and each prints one
// dump, under its own bound.
func TestAWrapperOfATestSharesItsWatch(t *testing.T) {
	stdout, stderr := runChild(t, "TestWrapperChild", wrapperChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	for _, row := range []string{"explicit", "two_wrappers", "deadlines"} {
		name := "TestWrapperChild/" + row
		if !strings.Contains(stdout, "--- FAIL: "+name+" (") {
			t.Errorf("the %s test did not fail", row)
		}
		if headers := dumpHeaders(stdout, name); len(headers) != 1 {
			t.Errorf("the %s test printed %d dumps of the goroutine stacks, want one for the test and its wrappers:\n%s", row, len(headers), strings.Join(headers, "\n"))
		}
	}
	headers := dumpHeaders(stdout, "TestWrapperChild/synctest")
	outer := slices.IndexFunc(headers, func(header string) bool { return strings.Contains(header, "testwait.OuterBound gave at ") })
	inner := slices.IndexFunc(headers, func(header string) bool { return strings.Contains(header, "testwait.InnerBound gave at ") })
	if len(headers) != 2 || outer < 0 || inner < 0 {
		t.Errorf("the synctest test and its inner test printed %d dumps of the goroutine stacks, want two, one under each test's own bound (testwait.OuterBound and testwait.InnerBound):\n%s", len(headers), strings.Join(headers, "\n"))
	}
}

// TestWrapperChild is the child of TestAWrapperOfATestSharesItsWatch. Each of its tests takes
// deadline bounds that ended a second before and fails: "explicit" takes its bound itself and gives
// up through a wrapper (Fail); "two_wrappers" takes one bound through a wrapper and one through a
// wrapper of another type, then fails; "deadlines" takes one bound through two wrappers that name
// different deadlines, then fails; "synctest" takes a bound, then runs an inner test in a
// testing/synctest bubble, which takes a bound on the bubble's clock and fails, so its parent fails
// too. It runs only when the parent re-executes this binary.
func TestWrapperChild(t *testing.T) {
	if os.Getenv(wrapperChildEnv) == "" {
		t.Skip(wrapperChildEnv + " is not set: this test is the child of TestAWrapperOfATestSharesItsWatch")
	}
	t.Run("explicit", func(t *testing.T) {
		now := time.Now()
		Watch(t, endedDeadline("TestsBound", now))
		Fail(wrapper{T: t, at: now}, "testwait: "+t.Name()+": the wrapper's wait gave up",
			Wait{What: "a fact the wrapper's test never sees", Began: now.Add(-2 * time.Second), End: now.Add(-time.Second), GaveUp: now, EndDescription: "the planted end"})
	})
	t.Run("two_wrappers", func(t *testing.T) {
		now := time.Now()
		Watch(wrapper{T: t, at: now}, endedDeadline("WrappersBound", now))
		Watch(secondWrapper{T: t}, endedDeadline("SecondWrappersBound", now))
		t.Error("the test fails after two wrappers of different types each took a bound that ended")
	})
	t.Run("deadlines", func(t *testing.T) {
		now := time.Now()
		bound := endedDeadline("WrappersBound", now)
		Watch(wrapper{T: t, at: now}, bound)
		Watch(wrapper{T: t, at: now.Add(time.Hour)}, bound)
		t.Error("the test fails after two wrappers that name different deadlines took one bound that ended")
	})
	t.Run("synctest", func(t *testing.T) {
		Watch(t, endedDeadline("OuterBound", time.Now()))
		synctest.Test(t, func(t *testing.T) {
			Watch(t, endedDeadline("InnerBound", time.Now()))
			t.Error("the inner test fails after its bound ended on its bubble's clock")
		})
	})
}

// endedDeadline is a deadline bound of function's that began two seconds before now and ended a
// second before it.
func endedDeadline(function string, now time.Time) Bound {
	return Bound{Function: function, Began: now.Add(-2 * time.Second), End: now.Add(-time.Second), EndDescription: "the planted end"}
}

// secondWrapper embeds a *testing.T and keeps every method of it: a wrapper of another type than
// wrapper, which names a deadline of its own.
type secondWrapper struct {
	*testing.T
}

// lateCleanupChildEnv marks the child run of TestALateCleanupBoundPrintsNoSecondDump.
const lateCleanupChildEnv = "TESTWAIT_LATE_CLEANUP_CHILD"

// A test whose give-up printed its dump prints no second one for a deadline bound that a cleanup
// registered before the body's first bound takes and sees end: cleanups run last in, first out, so
// the watch's own cleanup runs before that cleanup does. The child's body takes a bound and gives up
// through Fail; its earlier cleanup then takes a deadline bound of 1 ms, waits for it to end and
// fails the test.
func TestALateCleanupBoundPrintsNoSecondDump(t *testing.T) {
	stdout, stderr := runChild(t, "TestLateCleanupBoundChild", lateCleanupChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: the cleanup's deadline bound has ended") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	if headers := dumpHeaders(stdout, "TestLateCleanupBoundChild"); len(headers) != 1 {
		t.Errorf("the child printed %d dumps of the goroutine stacks, want one, its give-up's:\n%s", len(headers), strings.Join(headers, "\n"))
	}
}

// TestLateCleanupBoundChild is the child of TestALateCleanupBoundPrintsNoSecondDump. It registers a
// cleanup, takes a deadline bound that has just ended, and gives up a wait through Fail. The
// cleanup, which runs after the watch's own, takes a deadline bound of 1 ms, waits for it to end,
// and fails the test. It runs only when the parent re-executes this binary.
func TestLateCleanupBoundChild(t *testing.T) {
	if os.Getenv(lateCleanupChildEnv) == "" {
		t.Skip(lateCleanupChildEnv + " is not set: this test is the child of TestALateCleanupBoundPrintsNoSecondDump")
	}
	t.Cleanup(func() {
		began := time.Now()
		end := began.Add(time.Millisecond)
		Watch(t, Bound{Function: "CleanupsDeadline", Began: began, End: end, EndDescription: "the cleanup's deadline"})
		// A span of real time is this row's subject: the cleanup's deadline bound must have ended
		// when the test fails, so a watch that kept it would print a dump under it.
		<-time.After(time.Until(end) + time.Millisecond)
		t.Log("forcing fired: the cleanup's deadline bound has ended")
		t.Error("the test fails in its cleanup once its deadline bound has ended")
	})
	now := time.Now()
	Watch(t, Bound{Function: "BodysDeadline", Began: now.Add(-time.Millisecond), End: now, EndDescription: "the body's deadline"})
	Fail(t, "testwait: "+t.Name()+": the body's wait gave up",
		Wait{What: "a fact the body never sees", Began: now.Add(-time.Millisecond), End: now, GaveUp: now, EndDescription: "the planted end"})
}

// earlierCleanupChildEnv marks the child run of TestAFailureAfterTheWatchsCleanupIsOutsideIt.
const earlierCleanupChildEnv = "TESTWAIT_EARLIER_CLEANUP_CHILD"

// A failure that a cleanup makes after the watch's own cleanup has run is outside the watch:
// cleanups run last in, first out, so a cleanup registered before the body's first bound runs after
// the watch's, and Go's testing has no hook that runs after every cleanup. The child's body takes a
// deadline bound that has ended and passes, and its earlier cleanup then fails the test. The child
// prints no dump of the goroutine stacks and no line of the watch's: nothing in its output claims
// the watch saw that failure.
func TestAFailureAfterTheWatchsCleanupIsOutsideIt(t *testing.T) {
	stdout, stderr := runChild(t, "TestEarlierCleanupFailsChild", earlierCleanupChildEnv)
	t.Logf("the child's output:\n%s\nits stderr:\n%s", stdout, stderr)
	if !strings.Contains(stdout, "forcing fired: a cleanup registered before the body's first bound fails the test") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	if !strings.Contains(stdout, "--- FAIL: TestEarlierCleanupFailsChild (") {
		t.Error("the child's test did not fail")
	}
	for line := range strings.Lines(stdout + stderr) {
		if strings.Contains(line, "testwait: TestEarlierCleanupFailsChild") || strings.Contains(line, "testwait.BodysDeadline") {
			t.Errorf("the child's output holds a line of the watch, which a failure after the watch's cleanup is outside of; want none: %s", strings.TrimSpace(line))
		}
	}
}

// TestEarlierCleanupFailsChild is the child of TestAFailureAfterTheWatchsCleanupIsOutsideIt. It
// registers a cleanup that fails the test, then takes a deadline bound that has just ended. It runs
// only when the parent re-executes this binary.
func TestEarlierCleanupFailsChild(t *testing.T) {
	if os.Getenv(earlierCleanupChildEnv) == "" {
		t.Skip(earlierCleanupChildEnv + " is not set: this test is the child of TestAFailureAfterTheWatchsCleanupIsOutsideIt")
	}
	t.Cleanup(func() {
		t.Log("forcing fired: a cleanup registered before the body's first bound fails the test")
		t.Error("the test fails in a cleanup registered before the body's first bound, after the watch's own cleanup")
	})
	now := time.Now()
	Watch(t, Bound{Function: "BodysDeadline", Began: now.Add(-time.Millisecond), End: now, EndDescription: "the body's deadline"})
}
