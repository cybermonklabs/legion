package testwait

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// childEnv tells the re-executed test binary to run the helpers below, which skip in an ordinary
// run. Some give up on purpose and one reads the deadline and waits under -timeout 0, and the
// parent names each flag, so each runs in a binary of its own.
const childEnv = "TESTWAIT_CHILD"

// childGiveUpAt is the moment the waits of a child give up (GiveUpAt), failing t when the child has
// no deadline: a child's -timeout is the one its parent gives it.
func childGiveUpAt(t *testing.T) time.Time {
	t.Helper()
	end, bounded := GiveUpAt(t)
	if !bounded {
		t.Fatal("the child has no deadline: it needs the -timeout its parent gives it")
	}
	return end
}

// childTimeout is the -timeout a parent gives its child: what the parent's own deadline leaves less
// the margin, so the parent has the margin to fail in when the child runs into its alarm, which only
// a wait that never gives up does.
func childTimeout(t *testing.T) time.Duration {
	t.Helper()
	return Remaining(t, margin)
}

// A wait whose condition holds returns from its first question: it asks once and never sleeps
// at the pace first.
func TestAWaitThatHoldsReturnsAtOnce(t *testing.T) {
	asks := 0
	Eventually(t, "a condition that holds", func() bool { asks++; return true })
	if asks != 1 {
		t.Fatalf("Eventually asked a condition that holds %d times, want 1", asks)
	}
	asks = 0
	if got := Until(t, "a reading that holds", func() (string, bool) { asks++; return "the reading", true }); got != "the reading" {
		t.Fatalf("Until returned %q, want the reading that held", got)
	}
	if asks != 1 {
		t.Fatalf("Until asked a reading that holds %d times, want 1", asks)
	}
	sent := make(chan int, 1)
	sent <- 7
	if got := Receive(t, "a value already sent", sent); got != 7 {
		t.Fatalf("Receive returned %d, want the 7 sent", got)
	}
	var stream Stream[string]
	stream.Add("already there")
	if got := Next(t, "an item already added", &stream, func(string) bool { return true }); got != "already there" {
		t.Fatalf("Next returned %q, want the item already added", got)
	}
}

// Until returns the reading that held, not one it read before it.
func TestUntilReturnsTheReadingThatHeld(t *testing.T) {
	asks := 0
	got := Until(t, "the third reading", func() (int, bool) { asks++; return asks, asks == 3 })
	if got != 3 {
		t.Fatalf("Until returned %d, want the third reading, the one that held", got)
	}
}

// UntilPolling asks at the caller's pace: two false readings before the one that holds cost it at
// least two of its polls. Sleep never ends early, so the bound below is a floor no load can push
// the row under.
func TestUntilPollingAsksAtItsPace(t *testing.T) {
	const poll = 50 * time.Millisecond
	asks := 0
	started := time.Now()
	got := UntilPolling(t, poll, "the third reading", func() (int, bool) { asks++; return asks, asks == 3 })
	if elapsed := time.Since(started); got != 3 || elapsed < 2*poll {
		t.Fatalf("UntilPolling returned %d after %s, want the third reading after at least two polls of %s", got, elapsed, poll)
	}
}

// changeSource is a value a row changes and the channel each change closes, as the source of a
// HoldsOnChange caller's condition keeps them: next answers the channel the next change closes,
// made once a wait asks for one, and set changes the value and closes that channel.
type changeSource struct {
	mu      sync.Mutex
	value   int
	changed chan struct{}
}

func (s *changeSource) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

// set changes the value to value and signals the change.
func (s *changeSource) set(value int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value = value
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *changeSource) read() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}

// closedNow reports whether ch is closed, without waiting for it.
func closedNow(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// holdsRead is what one question of a row's condition read: the value, and whether the row's
// testing/synctest bubble had been idle by then, every goroutine but the one that marks it blocked
// (synctest.Wait), which a HoldsOnChange that waited between two questions makes it.
type holdsRead struct {
	value int
	idle  bool
}

// HoldsOnChange asks again at a change rather than at its next poll. It takes the source's channel
// before it asks, so a change that comes while the condition answers false closes the channel it
// then waits on: it asks its second question at once, before its bubble was ever idle. A change
// another goroutine makes once HoldsOnChange has blocked in its wait (synctest.Wait) wakes it, and
// it asks again before the bubble is idle once more. A HoldsOnChange that waited for its poll of
// an hour instead would ask its second question only once the bubble had been idle, and read that.
func TestHoldsOnChangeAsksAgainAtAChangeBeforeItsNextPoll(t *testing.T) {
	const poll = time.Hour
	want := []holdsRead{{value: 0}, {value: 1}}
	t.Run("a change while the condition answers false", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var source changeSource
			idle := make(chan struct{})
			go func() {
				synctest.Wait()
				close(idle)
			}()
			var reads []holdsRead
			held := HoldsOnChange(2*poll, poll, func() bool {
				read := holdsRead{value: source.read(), idle: closedNow(idle)}
				reads = append(reads, read)
				if len(reads) == 1 {
					source.set(1)
				}
				return read.value == 1
			}, source.next)
			if !held || !slices.Equal(reads, want) {
				t.Fatalf("HoldsOnChange over a change made during its first, false answer returned %t after the reads %+v, want true after %+v: its second question at the change, before its bubble was idle", held, reads, want)
			}
		})
	})
	t.Run("a change made while HoldsOnChange waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var source changeSource
			idleAgain := make(chan struct{})
			go func() {
				synctest.Wait()
				source.set(1)
				synctest.Wait()
				close(idleAgain)
			}()
			var reads []holdsRead
			held := HoldsOnChange(2*poll, poll, func() bool {
				read := holdsRead{value: source.read(), idle: closedNow(idleAgain)}
				reads = append(reads, read)
				return read.value == 1
			}, source.next)
			if !held || !slices.Equal(reads, want) {
				t.Fatalf("HoldsOnChange over a change made while it waited returned %t after the reads %+v, want true after %+v: its second question at the change, before its bubble was idle again", held, reads, want)
			}
		})
	})
}

// HoldsOnChange still asks at its poll, so a change the source does not signal is read at the next
// poll. The source here never signals: its channel is one nothing closes, or nil, which never
// closes either. The condition changes its value itself at each of its first two answers,
// signalling nothing, and holds once it reads the second change, so HoldsOnChange must ask three
// times within its bound of ten polls: the second and third questions come after a wait, once the
// bubble was idle, and read each change. A HoldsOnChange that asked again at once with no change
// signalled reads its second question before the bubble was idle; one that waited for its bound
// rather than its poll asks a second question only, its last, and reads the first change alone.
func TestHoldsOnChangeAsksAtItsPollAboutAChangeItsSourceDoesNotSignal(t *testing.T) {
	const poll = time.Hour
	want := []holdsRead{{value: 0}, {value: 1, idle: true}, {value: 2, idle: true}}
	for _, row := range []struct {
		name       string
		nilChannel bool
	}{{"a channel nothing closes", false}, {"a nil channel", true}} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var never chan struct{}
				if !row.nilChannel {
					never = make(chan struct{})
				}
				idle := make(chan struct{})
				go func() {
					synctest.Wait()
					close(idle)
				}()
				value := 0
				var reads []holdsRead
				held := HoldsOnChange(10*poll, poll, func() bool {
					read := holdsRead{value: value, idle: closedNow(idle)}
					reads = append(reads, read)
					if value < 2 {
						value++
					}
					return read.value == 2
				}, func() <-chan struct{} { return never })
				if !held || !slices.Equal(reads, want) {
					t.Fatalf("HoldsOnChange over %s returned %t after the reads %+v, want true after %+v: each change read at a poll", row.name, held, reads, want)
				}
			})
		})
	}
}

// HoldsOnChange ends at its bound however its source signalled before, and asks once more there.
// The condition signals a change during each of its first three answers, so HoldsOnChange asks its
// first four questions at once, its bubble never idle; the source then signals no more, and
// HoldsOnChange waits, with a poll longer than its bound, until the bound has passed, and asks a
// fifth and last question, once the bubble was idle. A condition that holds only at that last
// question is reported true, and one that never holds false. A sixth question would be past the
// bound's last and fails the row at once. A timer armed for a nanosecond past the bound closes a
// channel that must still be open at each question: a HoldsOnChange whose last wait ran past its
// bound, for its whole poll of an hour rather than what was left of its minute, asks its fifth
// question once that timer has fired, and fails the row there.
func TestHoldsOnChangeEndsAtItsBoundAfterItsSignalsAndAsksOnceMore(t *testing.T) {
	const bound, poll, signals = time.Minute, time.Hour, 3
	want := []bool{false, false, false, false, true}
	for _, row := range []struct {
		name  string
		holds bool
	}{{"a condition that holds at its last question", true}, {"a condition that never holds", false}} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var source changeSource
				idle := make(chan struct{})
				go func() {
					synctest.Wait()
					close(idle)
				}()
				pastBound := make(chan struct{})
				time.AfterFunc(bound+time.Nanosecond, func() { close(pastBound) })
				var idleAt []bool
				held := HoldsOnChange(bound, poll, func() bool {
					idleAt = append(idleAt, closedNow(idle))
					asked := len(idleAt)
					if asked > len(want) {
						t.Fatalf("HoldsOnChange asked question %d, past the last one its bound gives it, %d", asked, len(want))
					}
					if closedNow(pastBound) {
						t.Fatalf("HoldsOnChange asked question %d once a timer armed for a nanosecond past its bound of %s had fired: its wait ran past its bound", asked, bound)
					}
					if asked <= signals {
						source.set(asked)
					}
					return row.holds && asked == len(want)
				}, source.next)
				if held != row.holds || !slices.Equal(idleAt, want) {
					t.Fatalf("HoldsOnChange over %s returned %t with its bubble idle at its questions %v, want %t with it idle at %v: %d questions before any wait, and the last once its bound had passed",
						row.name, held, idleAt, row.holds, want, len(want)-1)
				}
			})
		})
	}
}

// Next reads a stream in order: it returns the first unread item that matches, and the items
// before it are passed over, so no later Next reads them.
func TestNextAdvancesItsCursor(t *testing.T) {
	var stream Stream[string]
	for _, item := range []string{"a", "b", "c"} {
		stream.Add(item)
	}
	if got := Next(t, "b", &stream, func(item string) bool { return item == "b" }); got != "b" {
		t.Fatalf("Next for b returned %q", got)
	}
	// a came before b, so the Next for b passed it over: a match for a or c finds c.
	if got := Next(t, "a or c", &stream, func(item string) bool { return item == "a" || item == "c" }); got != "c" {
		t.Fatalf("Next for a or c returned %q, want c: a was passed over by the Next for b", got)
	}
	// Every item is read: the next Next waits for an Add, which a producer makes.
	go stream.Add("d")
	if got := Next(t, "an item added after the wait began", &stream, func(string) bool { return true }); got != "d" {
		t.Fatalf("Next for a later item returned %q, want d", got)
	}
}

// Producers on goroutines of their own add while the test goroutine reads: every item arrives
// once, and the race detector sees the stream's lock rather than a race.
func TestNextReadsEveryItemThatConcurrentProducersAdd(t *testing.T) {
	const producers, each = 4, 100
	var stream Stream[string]
	var wrote sync.WaitGroup
	for producer := range producers {
		wrote.Go(func() {
			for item := range each {
				stream.Add(fmt.Sprintf("%d/%d", producer, item))
			}
		})
	}
	read := make([]string, 0, producers*each)
	for range producers * each {
		read = append(read, Next(t, "the next item a producer adds", &stream, func(string) bool { return true }))
	}
	wrote.Wait()
	slices.Sort(read)
	if unique := slices.Compact(slices.Clone(read)); len(unique) != producers*each {
		t.Fatalf("Next read %d distinct items of %d added", len(unique), producers*each)
	}
}

// Receive returns a value already sent and one a sender sends later, and returns on a close with
// the zero value.
func TestReceiveReturnsASentValueAndAClose(t *testing.T) {
	ready := make(chan int, 1)
	ready <- 7
	if got := Receive(t, "a value already sent", ready); got != 7 {
		t.Fatalf("Receive returned %d, want the 7 sent", got)
	}
	sent := make(chan string)
	go func() { sent <- "sent later" }()
	if got := Receive(t, "a value a sender sends later", sent); got != "sent later" {
		t.Fatalf("Receive returned %q, want the value sent", got)
	}
	closed := make(chan string)
	close(closed)
	if got := Receive(t, "the close of a channel", closed); got != "" {
		t.Fatalf("Receive on a closed channel returned %q, want the zero value", got)
	}
}

// ReceiveInHelper returns a value a sender sends later with no error, and returns on a close with
// the zero value and no error.
func TestReceiveInHelperReturnsASentValueAndAClose(t *testing.T) {
	sent := make(chan string)
	go func() { sent <- "sent later" }()
	if got, err := ReceiveInHelper("a helper", "a value a sender sends later", sent); got != "sent later" || err != nil {
		t.Fatalf("ReceiveInHelper returned %q and %v, want the value sent and no error", got, err)
	}
	closed := make(chan string)
	close(closed)
	if got, err := ReceiveInHelper("a helper", "the close of a channel", closed); got != "" || err != nil {
		t.Fatalf("ReceiveInHelper on a closed channel returned %q and %v, want the zero value and no error", got, err)
	}
}

// Returns waits for its function, run on a goroutine of its own, to return, and what the function
// wrote is the caller's to read once it has. A function that never returns fails the test naming
// what, at the margin before the deadline and before Go's alarm, with the same line on stderr: the
// child (TestTheWaitsGiveUpChild's "returns") reads a clock it steps (stepClock), which reaches the
// margin once the Receive that Returns waits in waits for its timer.
func TestReturnsWaitsForItsFunctionAndFailsNamingOneThatNeverReturns(t *testing.T) {
	release := make(chan struct{})
	go close(release)
	wrote := ""
	Returns(t, "a function let go by another goroutine", func() {
		<-release
		wrote = "written"
	})
	if wrote != "written" {
		t.Fatalf("Returns returned before its function did: the function wrote %q, want %q", wrote, "written")
	}

	// The child is waited for through Returns itself, and runs on Context, which ends it where that
	// wait gives up, so this row cannot outlast its own binary's deadline.
	timeout := childTimeout(t)
	child := exec.CommandContext(Context(t), os.Args[0], "-test.run=^TestTheWaitsGiveUpChild$/^returns$", "-test.timeout="+timeout.String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	var ran error
	Returns(t, "the child under -timeout "+timeout.String()+" to exit", func() { ran = child.Run() })
	if ran == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	if strings.Contains(stdout.String(), "panic: test timed out") || strings.Contains(stderr.String(), "panic: test timed out") {
		t.Fatalf("the child's Returns ran into the binary's deadline rather than giving up before it:\n%s\nstderr:\n%s", &stdout, &stderr)
	}
	requireNoRace(t, stdout.String(), stderr.String())
	line := "testwait: TestTheWaitsGiveUpChild/returns: gave up waiting for a function that never returns 30s before the test binary's deadline"
	if !slices.Contains(strings.Split(stderr.String(), "\n"), line) {
		t.Errorf("the child wrote no stderr line %q; its stderr:\n%s", line, &stderr)
	}
	if !strings.Contains(stdout.String(), line+"\n") {
		t.Errorf("the child failed no test with %q; its output:\n%s", line, &stdout)
	}
}

// Context's deadline is the moment a wait gives up, and the context ends with the test that took it.
func TestContextEndsWhereAWaitGivesUpAndWithTheTest(t *testing.T) {
	var taken context.Context
	t.Run("taker", func(t *testing.T) {
		taken = Context(t)
		end, bounded := GiveUpAt(t)
		deadline, has := taken.Deadline()
		if has != bounded || !deadline.Equal(end) {
			t.Fatalf("Context's deadline is %v (%t), want the moment a wait gives up, %v (%t)", deadline, has, end, bounded)
		}
		if err := taken.Err(); err != nil {
			t.Fatalf("Context ended before its test did: %v", err)
		}
	})
	if err := taken.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Context outlived the test that took it: its error is %v, want context.Canceled", err)
	}
}

// A wait gives up the margin before the test binary's deadline, at the moment GiveUpAt names. A
// *testing.T names that deadline; a testing.TB without Deadline, and TestMain, read it from the
// -timeout flag and the process's start, which is no later than testing's own.
func TestAWaitGivesUpTheMarginBeforeTheDeadline(t *testing.T) {
	deadline, bounded := t.Deadline()
	end, ok := GiveUpAt(t)
	if ok != bounded || ok && !end.Equal(deadline.Add(-margin)) {
		t.Fatalf("a wait in a test whose deadline is %v (%t) gives up at %v (%t), want %s before it", deadline, bounded, end, ok, margin)
	}
	fromFlag, ok := GiveUpAt(noDeadline{t})
	if ok != bounded || ok && fromFlag.After(end) {
		t.Fatalf("a wait in a testing.TB without Deadline gives up at %v (%t), want no later than %v (%t)", fromFlag, ok, end, bounded)
	}
	if inMain, ok := MainGiveUpAt(); ok != bounded || !inMain.Equal(fromFlag) {
		t.Fatalf("a wait in TestMain gives up at %v (%t), want where a testing.TB without Deadline does, %v (%t)", inMain, ok, fromFlag, bounded)
	}
}

// lateBound is how long after a wall timer was armed the row below reads it as late. It is a
// third of the margin every wait here leaves, so a timer late by more than it is later than any
// scheduling a test of this package stands: the timer the row arms is due in 50 ms.
const lateBound = margin / 3

// The wall clock's timer fires at the moment it was armed for: not before it, and not lateBound
// after it. The moment it sends is the moment it fired, not when this test reads it (time's
// sendTime takes back how late the send is), so a timer that fired early reads early however late
// the machine lets this test read it. Lateness is read as an order rather than a span: the row
// loses only when lateBound's own timer, armed beside it, has come and the wall timer's channel
// still holds nothing. A machine that stalls this test delays both timers alike and leaves the
// wall timer's tick waiting, which the second read takes, so load fails no run.
func TestTheWallClocksTimerFiresAtItsMoment(t *testing.T) {
	at := time.Now().Add(5 * pace)
	fired, stop := wallClock{}.Timer(at)
	defer stop()
	late := time.NewTimer(lateBound)
	defer late.Stop()
	var moment time.Time
	select {
	case moment = <-fired:
	case <-late.C:
		select {
		case moment = <-fired:
		default:
			t.Fatalf("the wall clock's timer for %v had not fired %s after it was armed, which is %s past its moment", at, lateBound, lateBound-5*pace)
		}
	}
	if moment.Before(at) {
		t.Fatalf("the wall clock's timer for %v fired at %v, before its moment", at, moment)
	}
}

// InMain returns nil from its first question when its condition holds, and once it holds when it
// comes to.
func TestInMainReturnsNilOnceItsConditionHolds(t *testing.T) {
	asks := 0
	if err := InMain("a condition that holds", func() bool { asks++; return true }); err != nil || asks != 1 {
		t.Fatalf("InMain over a condition that holds returned %v after %d questions, want nil after 1", err, asks)
	}
	asks = 0
	if err := InMain("a condition that holds at its third question", func() bool { asks++; return asks == 3 }); err != nil || asks != 3 {
		t.Fatalf("InMain over a condition that holds at its third question returned %v after %d questions, want nil after 3", err, asks)
	}
}

// Span and Quiet hold the test for their span when given a reason, and Quiet passes when nothing
// comes.
func TestSpanAndQuietHoldTheirSpan(t *testing.T) {
	Span(t, time.Millisecond, "the test of Span itself: its span is what it proves")
	Quiet(t, "a channel no one sends on", make(chan int), time.Millisecond, "the test of Quiet itself: its span is what it proves")
}

// Span and Quiet refuse a span with no reason: one is a sleep.
func TestSpanAndQuietRefuseAnEmptyWhy(t *testing.T) {
	for _, why := range []string{"", " \t\n"} {
		failure := failureOf(t, func(tb testing.TB) { Span(tb, time.Hour, why) })
		if want := "testwait: " + t.Name() + ": Span needs a why"; !strings.HasPrefix(failure, want) {
			t.Fatalf("Span with the why %q failed with %q, want a failure that begins %q", why, failure, want)
		}
		failure = failureOf(t, func(tb testing.TB) { Quiet(tb, "a channel", make(chan int), time.Hour, why) })
		if want := "testwait: " + t.Name() + ": Quiet needs a why"; !strings.HasPrefix(failure, want) {
			t.Fatalf("Quiet with the why %q failed with %q, want a failure that begins %q", why, failure, want)
		}
	}
}

// Idle refuses a span with no reason, as Span and Quiet do: one is a sleep on a bubble's clock. The
// refusal comes before Idle's synctest.Wait, so it fails the test outside a bubble too.
func TestIdleRefusesAnEmptyWhy(t *testing.T) {
	for _, why := range []string{"", " \t\n"} {
		failure := failureOf(t, func(tb testing.TB) { Idle(tb, time.Hour, why) })
		if want := "testwait: " + t.Name() + ": Idle needs a why"; !strings.HasPrefix(failure, want) {
			t.Fatalf("Idle with the why %q failed with %q, want a failure that begins %q", why, failure, want)
		}
	}
}

// Idle returns once its span has passed on the bubble's clock and every other goroutine of the
// bubble has blocked again: what a timer due at the very end of the span woke has run by then, and
// a timer due past the span has not fired.
func TestIdleHoldsItsSpanAndWaitsForWhatItsEndWoke(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const span = time.Minute
		atTheEnd, pastTheEnd := make(chan struct{}), make(chan struct{})
		go func() {
			time.Sleep(span)
			close(atTheEnd)
		}()
		go func() {
			time.Sleep(span + time.Nanosecond)
			close(pastTheEnd)
		}()
		began := time.Now()
		Idle(t, span, "the test of Idle itself: its span is what it proves")
		if held := time.Since(began); held != span {
			t.Errorf("Idle held the bubble's clock for %v, want its span of %v", held, span)
		}
		select {
		case <-atTheEnd:
		default:
			t.Error("a goroutine woken at the end of Idle's span had not run when Idle returned")
		}
		select {
		case <-pastTheEnd:
			t.Error("a timer due past Idle's span fired before Idle returned")
		default:
		}
		<-pastTheEnd
	})
}

// Bubble hands its function a t whose deadline is what was left of the test's deadline as the
// bubble began, that far past the bubble's start on the bubble's clock, so a wait in the bubble
// gives up the margin before that moment (GiveUpAt). What was left is read on the real clock just
// before Bubble and just after it returns, and the span the bubble's t names lies between the two.
// Under -timeout 0 the test names no deadline, and neither does the bubble's t.
func TestBubbleNamesWhatWasLeftOfTheDeadlinePastItsStart(t *testing.T) {
	deadline, bounded := t.Deadline()
	before := time.Until(deadline)
	var named time.Duration
	var has bool
	Bubble(t, func(t testing.TB) {
		end, ok := GiveUpAt(t)
		named, has = end.Add(margin).Sub(time.Now()), ok
	})
	after := time.Until(deadline)
	switch {
	case has != bounded:
		t.Fatalf("a wait in a bubble names a deadline: %t, want %t, as the test that started the bubble does", has, bounded)
	case bounded && (named > before || named < after):
		t.Fatalf("a wait in a bubble gives up the margin before %v past the bubble's start, want what was left of the test's deadline as the bubble began, between %v and %v", named, after, before)
	}
}

// Quiet fails naming what yielded and the value, and a close counts as yielding.
func TestQuietFailsWhenItsChannelYields(t *testing.T) {
	sent := make(chan string, 1)
	sent <- "an early stop"
	failure := failureOf(t, func(tb testing.TB) { Quiet(tb, "the stop", sent, time.Hour, "the stop is reported nowhere else") })
	if want := "the stop yielded an early stop within 1h0m0s"; !strings.Contains(failure, want) {
		t.Fatalf("Quiet over a channel holding a value failed with %q, want it to say %q", failure, want)
	}
	closed := make(chan string)
	close(closed)
	failure = failureOf(t, func(tb testing.TB) { Quiet(tb, "the stop", closed, time.Hour, "the stop is reported nowhere else") })
	if want := "the stop was closed within 1h0m0s"; !strings.Contains(failure, want) {
		t.Fatalf("Quiet over a closed channel failed with %q, want it to say %q", failure, want)
	}
}

// The stall meter credits code timed from a start to an end, which OnTimeWithin reads, only with
// the stalls between the two (heldWithinLocked): each stall it kept, and that of the sleep it is in, cut
// to that span. A stall wholly before the start or after the end counts nothing, and neither does
// one that only touches either, so the second-long stall of a row's setup before the window
// excuses none of the 100 ms by which code that ran twice its 100 ms deadline is late. A stall that
// crosses the start or the end counts its part inside: one kept after the end was read among them,
// and the sleep the meter is in, which counts once it has overrun its tick. Every moment is fixed,
// and the meter has no goroutine: each row's meter is a value with the stalls it kept, the moment
// its goroutine last woke and the moment the sleep it is in is read.
func TestStallMeterCountsOnlyTheMeasuredWindow(t *testing.T) {
	origin := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return origin.Add(time.Duration(n) * time.Millisecond) }
	// The window of code under a 100 ms deadline that took twice that.
	start, end := ms(1000), ms(1200)
	for _, row := range []struct {
		name      string
		stalls    []stall
		woke, now time.Time
		want      time.Duration
	}{
		{name: "no stall", woke: ms(1200), now: ms(1200), want: 0},
		{name: "a setup stall a second long, wholly before the start", stalls: []stall{{ms(-100), ms(900)}}, woke: ms(1200), now: ms(1200), want: 0},
		{name: "a stall that ends at the start", stalls: []stall{{ms(500), ms(1000)}}, woke: ms(1200), now: ms(1200), want: 0},
		{name: "a stall that crosses the start", stalls: []stall{{ms(950), ms(1030)}}, woke: ms(1200), now: ms(1200), want: 30 * time.Millisecond},
		{name: "a stall within the window", stalls: []stall{{ms(1050), ms(1080)}}, woke: ms(1200), now: ms(1200), want: 30 * time.Millisecond},
		{name: "a stall over the whole window", stalls: []stall{{ms(900), ms(1300)}}, woke: ms(1300), now: ms(1300), want: 200 * time.Millisecond},
		{name: "a stall kept after the end was read, which crosses it", stalls: []stall{{ms(1180), ms(1250)}}, woke: ms(1250), now: ms(1250), want: 20 * time.Millisecond},
		{name: "a stall that begins at the end", stalls: []stall{{ms(1200), ms(1300)}}, woke: ms(1300), now: ms(1300), want: 0},
		{name: "a stall wholly after the end", stalls: []stall{{ms(1210), ms(1290)}}, woke: ms(1290), now: ms(1290), want: 0},
		{
			name:   "several stalls: the setup's, one across the start, one within, one across the end",
			stalls: []stall{{ms(-100), ms(900)}, {ms(990), ms(1010)}, {ms(1100), ms(1120)}, {ms(1195), ms(1205)}},
			woke:   ms(1205),
			now:    ms(1205),
			want:   35 * time.Millisecond,
		},
		{name: "the sleep in progress, which crosses the end", woke: ms(1170), now: ms(1230), want: 25 * time.Millisecond},
		{name: "the sleep in progress since before the start", woke: ms(900), now: ms(1210), want: 200 * time.Millisecond},
		{name: "the sleep in progress, within its tick", woke: ms(1197), now: ms(1201), want: 0},
		{name: "the sleep in progress, past its tick only after the end", woke: ms(1196), now: ms(1260), want: 0},
		{
			name:   "a kept stall across the start and the sleep in progress across the end",
			stalls: []stall{{ms(980), ms(1040)}},
			woke:   ms(1190),
			now:    ms(1260),
			want:   45 * time.Millisecond,
		},
	} {
		meter := &StallMeter{lastWake: row.woke, stalls: row.stalls}
		if got := meter.heldWithinLocked(start, end, row.now); got != row.want {
			t.Errorf("%s: the meter counted %v held up between %v and %v, want %v", row.name, got, start, end, row.want)
		}
	}
}

// Every wait but Eventually, whose end has a row of its own (TestEventuallyGivesUpAtItsEnd), gives
// up the margin before the test binary's deadline, before Go's alarm, and not before the margin: it
// writes its line to stderr and fails the test with the same text, which carries the wait's last
// reading where it has one. The child's waits read a clock the child moves (stepClock): its Until's
// third reading reaches the margin, a nanosecond after its second, so Until gives up at a step of
// the child, whenever the machine lets the child take it, and an Until that gave up early names its
// second reading and reads twice, and fails this row by name. Every wait after it begins at the
// margin, a wait in a cleanup included, asks once and fails. A wait in a testing/synctest bubble
// (Bubble), whose clock starts in 2000, gives up at what was left of the test's deadline past the
// bubble's start, less the margin, not at the real clock's deadline, decades past the bubble's
// clock: the child moves the clock it reads to the bubble's start, then past that moment, in steps
// of its own. The child ran under -timeout 35s before, so a child stalled 5 s before its first wait
// gave up, or 30 s after it, failed this row on a loaded machine (INFRA-3904).
func TestAWaitGivesUpWithItsLineOnStderrAndTheSameFailure(t *testing.T) {
	stdout, stderr := runChildMeantToFail(t, "TestTheWaitsGiveUpChild")
	name := "TestTheWaitsGiveUpChild/"
	ending := " 30s before the test binary's deadline"
	requireGaveUp(t, stdout, stderr, []string{
		"testwait: " + name + "until: gave up waiting for a reading that never holds" + ending + `; last read: a later\nreading`,
		"testwait: " + name + "until_past_the_margin: gave up waiting for a reading that never holds past the margin" + ending + "; last read: 1",
		"testwait: " + name + "next_on_an_empty_stream: gave up waiting for an item no one adds" + ending + "; last read: none",
		"testwait: " + name + "next_past_unmatched_items: gave up waiting for an item that matches" + ending + `; last read: the latest\nitem`,
		"testwait: " + name + "receive: gave up waiting for a send no one makes" + ending,
		"testwait: " + name + "returns: gave up waiting for a function that never returns" + ending,
		"testwait: " + name + "cleanup: gave up waiting for a reading a cleanup waits for" + ending + "; last read: the cleanup's reading",
		"testwait: " + name + "span: gave up waiting for the end of a 1h0m0s span (a span past the margin)" + ending,
		"testwait: TestMain: gave up waiting for a condition TestMain waits for" + ending,
		"testwait: a helper: gave up waiting for a send no one makes to a helper" + ending,
		"testwait: " + name + "until_in_a_bubble: gave up waiting for a reading in a bubble that never holds" + ending + "; last read: the bubble's reading",
	})
	if !strings.Contains(stdout, "the reading was read 1 time(s)") {
		t.Errorf("a wait that began after the margin did not read exactly once; the child's output:\n%s", stdout)
	}
	for _, row := range []string{"until_read_three_times", "armed_no_timer", "past_the_margin_armed_only_the_margin"} {
		if !strings.Contains(stdout, "--- PASS: "+name+row+" (") {
			t.Errorf("the child's row %s did not pass; its output:\n%s", row, stdout)
		}
	}
}

// Under -timeout 0 there is no deadline: no wait but Eventually has a timer or a moment to give up
// at, in a test or in TestMain, and Context has no deadline. Eventually's one end is its minute:
// the child moves a clock it steps (stepClock) to a minute past an Eventually's start, and that
// Eventually gives up there with the minute's line. So a wait that is not answered at once keeps
// asking rather than giving up at a false reading or an empty channel: Until returns the third
// reading after three asks, Eventually and InMain hold at their third question, two paces in and so
// inside Eventually's minute, and Receive takes a value sent an hour after it began to wait, on a
// synctest bubble's clock, so no span of its own shorter than that passes it. The child has no
// deadline, so a wait of its that never returns, or a Receive that never blocks and so holds the
// bubble's clock still, would hold it for good: the child runs under this test's Context, which
// ends the margin before this binary's deadline, and a child still running then is killed and fails
// the row by name, with the child's output up to the wait it hung in, rather than go test's alarm
// with none of it.
func TestUnderNoTimeoutAWaitHasNoEnd(t *testing.T) {
	ctx := Context(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNoDeadlineChild$", "-test.timeout=0", "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	output, err := child.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the child under -timeout 0 was still running %s before this test's deadline, so it was killed: a wait in it never returned (%v)\n%s", margin, err, output)
	}
	if err != nil || !strings.Contains(string(output), "--- PASS: TestNoDeadlineChild (") {
		t.Fatalf("under -timeout 0 the child did not pass: %v\n%s", err, output)
	}
}

// TestTheWaitsGiveUpChild is the child of TestAWaitGivesUpWithItsLineOnStderrAndTheSameFailure. Its
// waits read a stepClock an hour before the margin. Until reads three times: the first at that hour,
// the second moves the clock to a nanosecond before the margin, the third to the margin, so Until
// gives up on the third reading and names it ("a later\nreading"), and two rows then read that
// there were exactly three and that Until armed no timer. An Until that gave up any time before the
// margin, a nanosecond early or an hour, gives up on the second reading instead: it names that
// reading, which the parent finds no line for, and the count row fails. Every later wait but the
// last then begins at the margin, a wait in a cleanup included, and asks once, and a row reads that
// each timer they armed was for the margin or before it (ReceiveInHelper's is TestMain's moment,
// MainGiveUpAt, which is no later), fired once its wait waited on it, and had its tick taken, so
// no wait waited for a later moment of its own. Eventually, which gives up a second before the
// deadline, is not among them. The last wait runs in a testing/synctest bubble (Bubble), whose
// clock the child moves its stepClock to. It runs only when the parent re-executes this binary.
func TestTheWaitsGiveUpChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestAWaitGivesUpWithItsLineOnStderrAndTheSameFailure")
	}
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	asks := 0
	t.Run("until", func(t *testing.T) {
		Until(t, "a reading that never holds", func() (string, bool) {
			asks++
			switch asks {
			case 1:
				return "the first reading", false
			case 2:
				stepped.set(end.Add(-time.Nanosecond))
				return "a reading a nanosecond before the margin", false
			}
			stepped.set(end)
			return "a later\nreading", false
		})
	})
	t.Run("until read three times", func(t *testing.T) {
		if asks != 3 {
			t.Errorf("Until read %d times, want 3: it gives up at the margin, which the third reading reaches, and not before", asks)
		}
	})
	t.Run("armed no timer", func(t *testing.T) {
		if armed := stepped.armed(); len(armed) != 0 {
			t.Errorf("Until armed timers for %v, want none: it reads the clock", armed)
		}
	})
	t.Run("until past the margin", func(t *testing.T) {
		reads := 0
		t.Cleanup(func() { t.Logf("the reading was read %d time(s)", reads) })
		Until(t, "a reading that never holds past the margin", func() (int, bool) { reads++; return reads, false })
	})
	t.Run("next on an empty stream", func(t *testing.T) {
		var stream Stream[string]
		Next(t, "an item no one adds", &stream, func(string) bool { return true })
	})
	t.Run("next past unmatched items", func(t *testing.T) {
		var stream Stream[string]
		stream.Add("an earlier item")
		stream.Add("the latest\nitem")
		Next(t, "an item that matches", &stream, func(string) bool { return false })
	})
	t.Run("receive", func(t *testing.T) {
		Receive(t, "a send no one makes", make(chan int))
	})
	t.Run("returns", func(t *testing.T) {
		never := make(chan struct{})
		Returns(t, "a function that never returns", func() { <-never })
	})
	t.Run("cleanup", func(t *testing.T) {
		t.Cleanup(func() {
			Until(t, "a reading a cleanup waits for", func() (string, bool) { return "the cleanup's reading", false })
		})
	})
	t.Run("span", func(t *testing.T) {
		Span(t, time.Hour, "a span past the margin")
	})
	t.Run("in main", func(t *testing.T) {
		if err := InMain("a condition TestMain waits for", func() bool { return false }); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("receive in helper", func(t *testing.T) {
		if _, err := ReceiveInHelper("a helper", "a send no one makes to a helper", make(chan int)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("past the margin armed only the margin", func(t *testing.T) {
		for _, timer := range stepped.armedTimers() {
			if timer.at.After(end) || !timer.sent || timer.untaken {
				t.Errorf("a wait begun at the margin, %v, armed a timer for %v (fired %t, tick left untaken %t), want one for the margin or before it that fired once the wait waited on it and whose tick the wait took: past the margin a wait asks once", end, timer.at, timer.sent, timer.untaken)
			}
		}
	})
	t.Run("until in a bubble", func(t *testing.T) {
		// The bubble's clock starts in 2000, and the wait in the bubble reads the stepClock moved
		// there: its first reading is at the bubble's start, and its second moves the clock by what
		// was left of this child's give-up just before the bubble began. A wait in a bubble gives up
		// the margin before what was left of the test's deadline as the bubble began, past the
		// bubble's start (Bubble), which is no later, so the second reading is the last: a wait that
		// gave up at the bubble's start names the first, and one that gave up at the real clock's
		// moment, decades past the bubble's, reads a third time, which fails the row.
		left := time.Until(end)
		Bubble(t, func(t testing.TB) {
			began := time.Now()
			stepped.set(began)
			asks := 0
			Until(t, "a reading in a bubble that never holds", func() (string, bool) {
				asks++
				switch asks {
				case 1:
					return "the bubble's first reading", false
				case 2:
					stepped.set(began.Add(left))
					return "the bubble's reading", false
				}
				t.Errorf("the wait in the bubble had not given up %v past the bubble's start, what was left of the child's give-up as the bubble began: it gives up at a moment past the bubble's", left)
				return "a reading past the bubble's give-up", true
			})
		})
	})
}

// Receive gives up when the margin passes and not before, and a Receive that starts past the
// margin takes only a value already sent and otherwise fails at once. The child's Receives read a
// clock the child moves (stepClock), which fires a timer they arm only once the Receive waits on
// it, and the child reads which timers they armed: the Receive begun before the margin must arm
// one, for the margin, and take its tick, and the Receives begun past the margin must arm theirs
// for the margin too, which has come, so the one with no value fails at its first wait. A Receive
// that armed its timer for a fixed span instead, of any length, arms it for another moment than
// the margin, and a Receive that gave up before the margin never waited for its tick: each fails a
// row by name, at whatever speed the machine runs the child. The child ran under -timeout 45s
// before, so a child stalled 30 s after its first Receive gave up ran into its alarm on a loaded
// machine (INFRA-3904).
func TestReceiveGivesUpAtTheMargin(t *testing.T) {
	stdout, stderr := runChildMeantToFail(t, "TestReceiveGivesUpAtTheMarginChild")
	name := "TestReceiveGivesUpAtTheMarginChild/"
	ending := " 30s before the test binary's deadline"
	want := []string{
		"testwait: " + name + "before_the_margin: gave up waiting for a send no one makes" + ending,
		"testwait: " + name + "no_value_past_the_margin: gave up waiting for a later send no one makes" + ending,
	}
	requireGaveUp(t, stdout, stderr, want)
	for _, row := range []string{"the_margin_ended_the_wait", "a_value_past_the_margin", "past_the_margin_armed_only_the_margin"} {
		if !strings.Contains(stdout, "--- PASS: "+name+row+" (") {
			t.Errorf("the child's row %s did not pass; its output:\n%s", row, stdout)
		}
	}
}

// runChildMeantToFail re-executes this binary, os.Args[0], to run only the test named child
// (RunChild), under -timeout childTimeout and with childEnv set, and returns what the child wrote
// to stdout and to stderr. It fails t unless the child failed before its deadline and with no
// report of the race detector: a child that passed, one whose waits ran into go test's alarm rather
// than giving up at their end, and one the detector failed, fail t at once.
func runChildMeantToFail(t *testing.T, child string) (stdout, stderr string) {
	t.Helper()
	stdout, stderr, err := RunChild(t, os.Args[0], childTimeout(t), "^"+child+"$", childEnv+"=1")
	if err == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if strings.Contains(stdout, "panic: test timed out") || strings.Contains(stderr, "panic: test timed out") {
		t.Fatalf("the child's waits ran into the binary's deadline rather than giving up at their end:\n%s\nstderr:\n%s", stdout, stderr)
	}
	requireNoRace(t, stdout, stderr)
	return stdout, stderr
}

// requireGaveUp fails t for each give-up line of want that the child did not write to stderr as a
// line of its own, and for each it did not fail a test with on stdout, where testing prints the
// failure's text and a newline.
func requireGaveUp(t *testing.T, stdout, stderr string, want []string) {
	t.Helper()
	written := strings.Split(stderr, "\n")
	for _, line := range want {
		if !slices.Contains(written, line) {
			t.Errorf("the child wrote no stderr line %q; its stderr:\n%s", line, stderr)
		}
		if !strings.Contains(stdout, line+"\n") {
			t.Errorf("the child failed no test with %q; its output:\n%s", line, stdout)
		}
	}
}

// requireNoRace fails t when a child's output holds a report of the race detector: a child meant
// to fail fails whatever the detector finds, so its parent reads the report itself.
func requireNoRace(t *testing.T, output ...string) {
	t.Helper()
	for _, text := range output {
		if strings.Contains(text, "WARNING: DATA RACE") {
			t.Fatalf("the child reported a data race:\n%s", text)
		}
	}
}

// TestReceiveGivesUpAtTheMarginChild is the child of TestReceiveGivesUpAtTheMargin. Its Receives
// read a stepClock an hour before the margin: the first arms its timer, which fires once that
// Receive waits on it and moves the clock to the moment it was armed for, so the Receives after it
// begin past the margin when the first armed it for the margin. It runs only when the parent
// re-executes this binary.
func TestReceiveGivesUpAtTheMarginChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestReceiveGivesUpAtTheMargin")
	}
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	t.Run("before the margin", func(t *testing.T) {
		Receive(t, "a send no one makes", make(chan int))
	})
	t.Run("the margin ended the wait", func(t *testing.T) {
		if armed := stepped.armed(); len(armed) != 1 || !armed[0].Equal(end) {
			t.Fatalf("the Receive begun before the margin armed timers for %v, want one, for the margin at %v", armed, end)
		}
		if timer := stepped.armedTimers()[0]; !timer.sent || timer.untaken {
			t.Errorf("the Receive begun before the margin gave up without waiting for its timer (fired %t, tick left untaken %t): it gave up before the margin at %v", timer.sent, timer.untaken, end)
		}
	})
	before := len(stepped.armed())
	t.Run("a value past the margin", func(t *testing.T) {
		ready := make(chan int, 1)
		ready <- 7
		if got := Receive(t, "a value already sent", ready); got != 7 {
			t.Fatalf("Receive past the margin returned %d, want the 7 sent", got)
		}
	})
	t.Run("no value past the margin", func(t *testing.T) {
		Receive(t, "a later send no one makes", make(chan int))
	})
	t.Run("past the margin armed only the margin", func(t *testing.T) {
		for _, at := range stepped.armed()[before:] {
			if !at.Equal(end) {
				t.Errorf("a Receive begun past the margin at %v armed its timer for %v, want the margin, which had come: past the margin a Receive asks once and waits for no later moment", end, at)
			}
		}
	})
}

// Eventually gives up where main's Eventually did: a minute after it began, or a second before the
// test binary's deadline when that is sooner, and its failure names the end that came and what it
// waited for, on one line, on stderr and as the test's failure. The child's waits read a clock the
// child moves (stepClock), so no row spends a real minute: there an Eventually arms a timer for its
// end, which the clock fires once the wait is blocked on it, so it asks as it begins and once more
// at its end. The child reads the clock at each question and the timers each wait armed, so the
// verdict follows from the moments the waits chose, not from how fast the machine ran the child.
// An Eventually that gave up before its end armed its timer for an earlier moment or did not wait
// on it; one that gave up at the margin, as the other waits do, armed it for the margin and wrote
// the margin's line; one that waited for its minute past the deadline armed a timer the clock's
// deadline refuses, which ends the child as go test's alarm would; and one that asked no question
// at its end fails the row whose condition holds there. The child's last wait begins with a second
// of the deadline left, at its end, and asks once and fails, as main's did.
func TestEventuallyGivesUpAtItsEnd(t *testing.T) {
	stdout, stderr := runChildMeantToFail(t, "TestEventuallyGivesUpAtItsEndChild")
	name := "TestEventuallyGivesUpAtItsEndChild/"
	ending := " 1s before the test binary's deadline"
	requireGaveUp(t, stdout, stderr, []string{
		"testwait: " + name + `never_holds: gave up waiting for a condition that never\nholds after Eventually's one minute`,
		"testwait: " + name + "the_deadline_first: gave up waiting for a condition the deadline ends" + ending,
		"testwait: " + name + "at_its_end: gave up waiting for a condition begun at its end" + ending,
	})
	for _, row := range []string{"holds_at_its_minute", "asked_and_armed_at_each_end"} {
		if !strings.Contains(stdout, "--- PASS: "+name+row+" (") {
			t.Errorf("the child's row %s did not pass; its output:\n%s", row, stdout)
		}
	}
}

// TestEventuallyGivesUpAtItsEndChild is the child of TestEventuallyGivesUpAtItsEnd. Its waits read
// a stepClock an hour before the margin, which holds the test binary's deadline as SetUpDone's
// does, so a timer due past it ends the child as go test's alarm would. The rows move the clock
// only between waits; within a wait only the timer of its end moves it. "never holds" waits from
// the hour before the margin, so its minute comes first. "holds at its minute" is answered true
// once the clock has reached the wait's minute. "the deadline first" begins 31 s before the
// deadline, a second before the margin, so its minute would come 29 s past the deadline, and a
// second before the deadline comes first. "at its end" begins where that wait gave up, a second
// before the deadline. A last row reads where each of the three that gave up asked and which timers
// it armed. It runs only when the parent re-executes this binary.
func TestEventuallyGivesUpAtItsEndChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestEventuallyGivesUpAtItsEnd")
	}
	end := childGiveUpAt(t)
	deadline := end.Add(margin)
	began := end.Add(-time.Hour)
	stepped := useStepClock(t, began)
	stepped.setDeadline(deadline)
	var neverHolds, deadlineFirst, atItsEnd eventuallyRun
	t.Run("never holds", func(t *testing.T) {
		runEventually(t, stepped, "a condition that never\nholds", &neverHolds)
	})
	t.Run("holds at its minute", func(t *testing.T) {
		minute := Now().Add(time.Minute)
		asks := 0
		Eventually(t, "a condition that holds once the clock has reached the wait's minute", func() bool {
			asks++
			if asks > 2 {
				t.Errorf("the wait asked a third time, with the clock at %v: on a step clock it asks once as it begins and once at its end", Now())
				return true
			}
			return !Now().Before(minute)
		})
		if asks != 2 {
			t.Errorf("Eventually returned after %d questions, want 2: one as it began, and one at its minute, which holds", asks)
		}
	})
	t.Run("the deadline first", func(t *testing.T) {
		stepped.set(deadline.Add(-margin - time.Second))
		runEventually(t, stepped, "a condition the deadline ends", &deadlineFirst)
	})
	t.Run("at its end", func(t *testing.T) {
		runEventually(t, stepped, "a condition begun at its end", &atItsEnd)
	})
	t.Run("asked and armed at each end", func(t *testing.T) {
		aSecondBefore := deadline.Add(-time.Second)
		for _, want := range []struct {
			row          string
			run          *eventuallyRun
			asked, armed []time.Time
		}{
			{"never holds", &neverHolds, []time.Time{began, began.Add(time.Minute)}, []time.Time{began.Add(time.Minute)}},
			{"the deadline first", &deadlineFirst, []time.Time{deadline.Add(-margin - time.Second), aSecondBefore}, []time.Time{aSecondBefore}},
			{"at its end", &atItsEnd, []time.Time{aSecondBefore}, nil},
		} {
			if !slices.EqualFunc(want.run.asked, want.asked, time.Time.Equal) {
				t.Errorf("%s: the Eventually asked with the clock at %v, want %v", want.row, want.run.asked, want.asked)
			}
			var armed []time.Time
			for _, timer := range want.run.timers {
				armed = append(armed, timer.at)
				if !timer.sent || timer.untaken {
					t.Errorf("%s: the Eventually gave up without waiting for its timer for %v (fired %t, tick left untaken %t)", want.row, timer.at, timer.sent, timer.untaken)
				}
			}
			if !slices.EqualFunc(armed, want.armed, time.Time.Equal) {
				t.Errorf("%s: the Eventually armed timers for %v, want %v", want.row, armed, want.armed)
			}
		}
	})
}

// eventuallyRun is what one Eventually did on a step clock: the clock at each of its questions,
// and the timers it armed there.
type eventuallyRun struct {
	asked  []time.Time
	timers []armedTimer
}

// runEventually runs, as a wait of t, an Eventually on stepped whose condition never holds, and
// records in run the clock at each question and the timers the wait armed, also when the wait fails
// t. A third question fails t and holds, so a wait that asks past its end ends there and fails its
// row by name rather than hanging: on a step clock an Eventually asks once as it begins and once at
// its end.
func runEventually(t testing.TB, stepped *stepClock, what string, run *eventuallyRun) {
	t.Helper()
	before := len(stepped.armed())
	defer func() { run.timers = stepped.armedTimers()[before:] }()
	Eventually(t, what, func() bool {
		run.asked = append(run.asked, Now())
		if len(run.asked) > 2 {
			t.Errorf("the wait asked a third time, with the clock at %v: on a step clock it asks once as it begins and once at its end", Now())
			return true
		}
		return false
	})
}

// TestNoDeadlineChild is the child of TestUnderNoTimeoutAWaitHasNoEnd, run under -timeout 0. Beside
// the moments and the timer a wait would give up on, which it reads, each wait runs as a subtest of
// its own, so one that gives up hides none of the others: Until reads false twice and true the
// third time, Eventually and InMain are answered true at their third question, and Receive's value
// is sent an hour after Receive began to wait on an empty channel. A wait that gave up on a false
// reading, on the empty channel or after a span of its own fails its subtest. Eventually's minute
// is the one end under -timeout 0: a subtest gives an Eventually that never holds a clock it steps
// (stepClock), moves the clock to the minute at the first question, and reads the minute's failure
// through failureOf, whose Receive has no timer under -timeout 0; an Eventually with no end asks
// again, which fails the subtest.
//
// Receive runs in a synctest bubble, whose clock moves only while every goroutine in it is durably
// blocked. The sender's synctest.Wait returns once the test goroutine is blocked in Receive, and
// at the bubble's start: an idle bubble wakes a goroutine blocked in Wait before it moves its clock
// (Go 1.27.3's runtime/synctest.go, maybeWakeLocked). The sender's hour then passes at once, but
// only once both goroutines are blocked again, and the bubble moves its clock to its earliest
// timer first: a timer of Receive's own shorter than the hour fires before the value is sent, and
// its give-up fails the subtest, as main's send 100 ms on the real clock failed a span under that.
// The sender also ends with the bubble's test (t.Context), so a Receive that gave up leaves no
// goroutine asleep in the bubble, which synctest.Test would end in a panic rather than in the
// subtest's failure. Receive takes the t Bubble hands its function, which names no deadline when
// the test that started the bubble names none. It runs only when the parent re-executes this
// binary.
func TestNoDeadlineChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestUnderNoTimeoutAWaitHasNoEnd")
	}
	if end, ok := GiveUpAt(t); ok {
		t.Errorf("under -timeout 0 a wait gives up at %v, want never", end)
	}
	if end, ok := GiveUpAt(noDeadline{t}); ok {
		t.Errorf("under -timeout 0 a wait in a testing.TB without Deadline gives up at %v, want never", end)
	}
	if end, ok := MainGiveUpAt(); ok {
		t.Errorf("under -timeout 0 a wait in TestMain gives up at %v, want never", end)
	}
	expired, stop := expiry(t)
	stop()
	if expired != nil {
		t.Errorf("under -timeout 0 a wait has a timer to give up on, want none")
	}
	if deadline, ok := Context(t).Deadline(); ok {
		t.Errorf("under -timeout 0 Context has the deadline %v, want none", deadline)
	}
	armed, release := BoundArm(t)(context.Background(), time.Second)
	if deadline, ok := armed.Deadline(); ok {
		t.Errorf("under -timeout 0 BoundArm ends a call at %v, want no end", deadline)
	}
	release()
	t.Run("until", func(t *testing.T) {
		asks := 0
		if got := Until(t, "the third reading", func() (int, bool) { asks++; return asks, asks == 3 }); got != 3 || asks != 3 {
			t.Errorf("under -timeout 0 Until returned %d after %d readings, want the third reading after 3", got, asks)
		}
	})
	t.Run("eventually", func(t *testing.T) {
		asks := 0
		Eventually(t, "a condition that holds at its third question", func() bool { asks++; return asks == 3 })
		if asks != 3 {
			t.Errorf("under -timeout 0 Eventually returned after %d questions, want 3", asks)
		}
	})
	t.Run("eventually after its minute", func(t *testing.T) {
		began := time.Now()
		stepped := useStepClock(t, began)
		asks := 0
		failure := failureOf(t, func(tb testing.TB) {
			Eventually(tb, "a condition that never holds", func() bool {
				asks++
				if asks == 1 {
					stepped.set(began.Add(time.Minute))
					return false
				}
				t.Errorf("under -timeout 0 Eventually asked again once the clock had reached its minute: it has no end")
				return true
			})
		})
		if want := "testwait: " + t.Name() + ": gave up waiting for a condition that never holds after Eventually's one minute"; failure != want || asks != 1 {
			t.Errorf("under -timeout 0 Eventually failed with %q after %d question(s), want %q after 1", failure, asks, want)
		}
	})
	t.Run("in main", func(t *testing.T) {
		asks := 0
		if err := InMain("a condition that holds at its third question", func() bool { asks++; return asks == 3 }); err != nil || asks != 3 {
			t.Errorf("under -timeout 0 InMain returned %v after %d questions, want nil after 3", err, asks)
		}
	})
	t.Run("receive", func(t *testing.T) {
		Bubble(t, func(t testing.TB) {
			sent := make(chan string, 1)
			go func() {
				synctest.Wait()
				select {
				case <-time.After(time.Hour):
					sent <- "the value sent an hour after the wait began"
				case <-t.Context().Done():
				}
			}()
			if got := Receive(t, "a value sent an hour after the wait began", sent); got != "the value sent an hour after the wait began" {
				t.Errorf("under -timeout 0 Receive returned %q, want the value sent an hour after it began to wait", got)
			}
		})
	})
}

// noDeadline is a testing.TB with no Deadline method, as a benchmark's is.
type noDeadline struct{ testing.TB }

// failing is a testing.TB whose Fatalf keeps its text and ends the goroutine, as testing's does,
// so a test reads a failure the function under test raised without failing itself.
type failing struct {
	testing.TB
	text string
}

func (f *failing) Fatalf(format string, args ...any) {
	f.text = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// failureOf runs call on a goroutine of its own with a failing testing.TB, and returns the text it
// failed with, or "" when it returned.
func failureOf(t *testing.T, call func(testing.TB)) string {
	t.Helper()
	tb := &failing{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(tb)
	}()
	Receive(t, "the call to end", done)
	return tb.text
}
