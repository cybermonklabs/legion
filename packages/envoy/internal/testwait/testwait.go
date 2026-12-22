// Package testwait holds the one wait Envoy's tests share, packages/envoy/infra's among them
// (that module imports Envoy's packages through its replace). The daemon's tests have a wait of
// their own, packages/daemon/internal/testwait, since Go's internal rule keeps the daemon's module
// from importing this one. That package is not a copy of this one: its waits take a bound of
// their own (WithinPolling, Bounded).
//
// A test that drives real processes, a real database or a real socket waits for something it
// cannot make happen on its own: a delivery, the transaction that answers it, a line in a log. Such
// a wait goes through this package, and docs/testing/the-fixtures-a-test-takes-rather-than-copies.md, in "The fixtures a test takes rather than
// copies", says why it takes no bound of the caller's.
//
// # The bound
//
// Every wait here but Eventually gives up 30 s (margin) before the test binary's deadline, the one
// that go test's -timeout sets, and at no other moment. None of them takes a bound from its caller
// or has a cap of its own: any span a caller chose would either be too long to ever end a wait or
// too short for the day the machine is loaded. A step that is merely slow fails no such wait, and a
// fact that never comes fails it naming what it waited for. Under -timeout 0 there is no deadline,
// and such a wait has no end. Once the margin has passed, such a wait asks its question once and
// then fails, a wait in a cleanup included, so the cleanups keep the margin to run in.
//
// Eventually gives up a minute after it began, or a second before the test binary's deadline when
// that is sooner, and a minute after it began under -timeout 0. A step slower than a minute fails
// it, so a row whose fact can take longer waits with Until. Under a -timeout of 30 s or less it
// still waits, up to a second before the deadline, where every other wait asks once and fails.
//
// The pace at which a condition is asked is the package's own (10 ms), and no wait here takes one;
// UntilChanged asks at each change its reading's source signals, not at a pace.
// legacy.go is the exception to this and to the bound above: UntilPolling, WithinPolling, Holds
// and Bounded take a pace, a bound or both from their caller, for callers not yet moved off them,
// and HoldsOnChange, Holds for a condition whose source signals its changes, takes a pace and a
// bound from its caller too.
//
// A wait that gives up writes "testwait: <test>: gave up waiting for <what> 30s before the test
// binary's deadline; last read: <reading>" to stderr at once, then fails the test with the same
// text (InMain, which has no test to fail, returns it as an error); "last read" is there only for
// a wait that has a reading. An Eventually writes "testwait: <test>: gave up waiting for <what>
// after Eventually's one minute", or "... 1s before the test binary's deadline" when the deadline
// came first, the same way. The direct write is there because Go's alarm panics without printing a
// running test's log, so a cleanup that outlasted the margin would otherwise take the message with
// it. The text is one line: a newline in what or in the reading is written as \n. The reading
// prints as %+v prints it at its top level; below the top it reads a basic value or calls a Format,
// Error or String method behind a pointer of an exported field, which prints <nil> where it is nil
// and its address otherwise, and it reads nothing behind an unexported field, an anonymous
// embedding of an unexported type among them, or behind any value below one, that embedding's
// exported fields included (it calls no method of such a value and follows no pointer it holds,
// which prints as its address), and no struct, slice or map behind any pointer below the top
// (shared.Describe). A reading that holds such an exported pointer to a value a goroutine still
// writes must be a snapshot its caller takes, copied under that value's lock. After the failure of
// a test's wait that gave up, at the margin (gaveUp) or at Eventually's own end, the test's output
// carries the goroutine stacks as the wait gave up, the dump Go's alarm would print had the wait
// not given up before it: the waiting goroutine's, then those its test started, those whose creator
// is no longer running and the test binary's own, up to a bound; the goroutines other running tests
// started are counted, not printed (shared.Fail). A wait that began past its end did not wait;
// where it began on a clock that is no synctest bubble's, its failure is collateral: it prints a
// line that says so and names the longest completed testwait wait recorded so far, or says none is
// recorded yet, and the stacks after that line only where no give-up of the binary has printed
// them yet (shared.Fail). A wait with a failure text of its own
// that takes its bound from Remaining, Left or Context gets the same stacks: the watch's
// cleanup reads and prints them when the test has failed after that bound ended by the time that
// cleanup runs (shared.Watch). Cleanups run last in, first out, and Go's testing has no hook that
// runs after every cleanup, so a failure that a cleanup makes after the watch's cleanup has run
// gets no dump of the bounds taken before it. A watcher first made after its test's body ended
// keeps no span, but still watches deadline bounds.
//
// # The waits
//
// Eventually waits until a condition holds. Until waits until a reading holds and returns it, and
// its failure prints the last value it read, so a condition that can say what it saw returns that.
// UntilChanged is Until for a reading whose source signals each change of what it reads, such as
// clocktest's fake: it reads again at each change rather than at the package's pace, so it returns
// at the change itself. UntilBeforeAnswer is Until for a fact that a call made on a goroutine of
// its own must bring about before it can answer: it fails the test where the call answers first.
// Receive waits for one receive from a channel. Next waits for an item of a Stream, such as a line
// of a captured log, and reads a stream in order: the items before the one it returns, which did
// not match, are passed over, and no later Next reads them, so two calls prove their two items came
// in that order. A test that waits for two items in either order matches both in its first Next
// and waits for the other in its second. Returns waits for a call, run on a goroutine of its own,
// to return: a call that waits on what the code under test holds, such as a database pool's Close,
// which returns only once every connection in use has come back. Context gives a call that takes
// a context the same bound, and GiveUpAt names its moment for a call that takes a deadline or a
// span instead (a socket's SetDeadline, a client's timeout option). InMain waits until a condition
// holds, as Eventually does, under the bound of every other wait, for a wait in TestMain, which has
// no t: it takes its deadline from the -timeout flag and the process's start, and returns an error
// where the others fail the test; MainGiveUpAt names that moment, as GiveUpAt names a test's.
// InHelper and ReceiveInHelper are InMain and Receive for a helper whose callers hand it no t, such
// as clocktest's fake, and name that helper where InMain names TestMain. A wait inside a
// testing/synctest bubble takes the t Bubble hands its function, since the bubble's own t refuses
// to name a deadline: Bubble names what was left of the test's deadline as the bubble began, past
// the bubble's start on its clock.
// BoundArm gives Context's bound to each call a product would bound itself, for a product that
// takes an arm in place of its own bound (oidc.WithWaitArm).
//
// A condition runs on the test goroutine, so a condition that reads a report which makes its fact
// impossible (a process that exited, a daemon whose run returned) calls t.Fatalf itself and ends
// the wait at once.
//
// # Proving an absence
//
// A wait proves that something happened. That something did not happen needs a proof of its own,
// taken from the first of these that reaches the code: read the state that would make it happen;
// under testing/synctest, where the code does no real network I/O, call synctest.Wait and then
// read, or, where a timer of the code's own may let it act late, call Idle with a span past that
// timer and then read; or wait for the effect of a later action (send a marker after the thing,
// wait for the marker's effect, then read). Only when none of the three reaches the code does a
// test hold a span, through Span or Quiet, whose why says which of them does not reach it and why.
// Idle's why names the timer its span outlasts. Idle, Span and Quiet refuse an empty why, and
// none of them holds a span of its own: the caller passes it.
//
// # A child that gives up
//
// A row that reads how a wait gives up, or what a fixture does once it has, runs the test that
// does it as a child of the test binary (RunChild, which runs the binary the row's own test file
// names), once, under a -timeout that is a hang guard only. The child runs its setup on the wall
// clock, under the shared wait's own bound, and then takes the give-up as a step of its own
// (SetUpDone): from then on its waits read a clock that stands where they give up, so what the
// child reports follows from what its waits did, not from how long a loaded machine took over the
// setup.
//
// A fixture that keeps a span or a deadline of its own, a hang guard on a request or a stand-in's
// latency, reads it on the same clock (Now, Within, Pause, Stepped): on the wall clock it is what
// it was, and in a child that took the step it passes on the step clock, in its moment's order, and
// one that would end past the binary's deadline there ends the binary as go test's alarm would.
// None of them is a wait of a test's own.
package testwait

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// margin is how long before the test binary's deadline a wait gives up: the time the failing
// test's cleanups and the failure itself have to run in before Go's alarm panics the binary.
const margin = 30 * time.Second

// pace is how often a condition is asked. It is short enough that a test which passes in
// milliseconds still does, and long enough that a waiting test costs a loaded machine little.
const pace = 10 * time.Millisecond

// started is when this process began, for a testing.TB that cannot name its deadline: testing
// arms its alarm at the -timeout flag's span from a moment later than this one, so the deadline
// read from here is a little early and never late.
var started = time.Now()

// eventuallySpare is how long before the test binary's deadline Eventually gives up when that comes
// before its minute, so a -timeout shorter than a minute still reports the wait rather than go
// test's alarm.
const eventuallySpare = time.Second

// Eventually waits until holds reports true. On the clock the waits read, it gives up a minute
// after it began, or a second before the test binary's deadline (eventuallySpare) when that is
// sooner, and a minute after it began under -timeout 0. It is the one wait here that does not give
// up at the margin. Its failure names the end that came
// ("testwait: <test>: gave up waiting for <what> after Eventually's one minute", or "... 1s before
// the test binary's deadline"), and fails t through the shared tail (shared.Fail), as each wait the
// margin ends does (gaveUp), so the goroutine stacks as it gave up follow that line. A row whose
// fact can take longer than a minute calls Until, which has no minute.
func Eventually(t testing.TB, what string, holds func() bool) {
	t.Helper()
	waits := currentClock()
	began := waits.Now()
	end, when, description := eventuallyEnd(t, began)
	if !askedBy(waits, end, holds) {
		shared.Fail(t, announce(t.Name(), what, when, nil), shared.Wait{What: what, Began: began, End: end, GaveUp: waits.Now(), EndDescription: description})
	}
}

// eventuallyEnd is the moment an Eventually of t that began at now gives up, how its failure says
// that moment (afterTheMinute, aSecondBeforeTheDeadline), and what that moment is, for the line of
// a wait that began past it (shared.Fail): a minute past now, or the test binary's deadline less
// eventuallySpare when that is sooner.
func eventuallyEnd(t testing.TB, now time.Time) (end time.Time, when, description string) {
	end, when, description = now.Add(time.Minute), afterTheMinute, "Eventually's one minute"
	if deadline, bounded := deadlineOf(t); bounded && deadline.Add(-eventuallySpare).Before(end) {
		end, when, description = deadline.Add(-eventuallySpare), aSecondBeforeTheDeadline, shared.DeadlineLess(eventuallySpare)
	}
	return end, when, description
}

// Until waits until read reports true, and returns what it read then. The failure prints the last
// value read.
func Until[T any](t testing.TB, what string, read func() (T, bool)) T {
	t.Helper()
	var value T
	poll(t, what, func() bool {
		var holds bool
		value, holds = read()
		return holds
	}, func() string { return shared.Describe(value) })
	return value
}

// UntilBeforeAnswer is Until for a fact that call, the call a test made on a goroutine of its own,
// must bring about before it can answer on answered, as a request must reach the server before its
// reply can come: it fails the test where call answers first. Such an answer makes the fact
// impossible, so a wait that could not see it would run to the give-up and fail every test after
// it in the binary. answered must be buffered: the wait reads that an answer is queued (len)
// without taking it, so the test still reads an answer that came after the fact. Where an answer is
// queued and the fact is not read, read is asked once more, since the fact may have come just
// before the answer; the failure is made after the wait, so it names the caller's line, and it
// prints the answer with %v.
func UntilBeforeAnswer[T, A any](t testing.TB, fact, call string, answered <-chan A, read func() (T, bool)) T {
	t.Helper()
	early := false
	value := Until(t, fact, func() (T, bool) {
		value, holds := read()
		if !holds && len(answered) > 0 {
			value, holds = read()
			early = !holds
		}
		return value, holds || early
	})
	if early {
		t.Fatalf("%s answered %v before %s", call, <-answered, fact)
	}
	return value
}

// UntilChanged is Until for a reading whose source signals each change of what it reads: read
// returns the reading, whether it holds, and a channel the next change closes. The wait reads again
// each time that channel closes, and not at the package's pace, so it returns at the change that
// makes the reading hold. read takes the channel under the same hold of the source's lock as the
// reading, or before it, so a change that comes after the reading closes the channel the wait then
// waits on; a channel taken after the reading misses a change that came between the two, and the
// wait then waits for the next change or its end. It gives up where Until does: once the moment
// GiveUpAt names has passed it reads once more, or once in all when it began past that moment, and
// fails with Until's text and the last value read. Under -timeout 0 it waits for a change that
// makes the reading hold, with no end.
func UntilChanged[T any](t testing.TB, what string, read func() (T, bool, <-chan struct{})) T {
	t.Helper()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	var expired <-chan time.Time
	over := false
	for {
		value, holds, changed := read()
		if holds {
			return value
		}
		if over || bounded && !currentClock().Now().Before(end) {
			gaveUp(t, what, began, end, func() string { return shared.Describe(value) })
			return value
		}
		// The end's timer is armed once, only once a reading before the end did not hold, as an
		// Eventually's is (askedBy), released when the wait returns, and waited on in received,
		// whose select a step clock fires its timers for (waitFrame).
		if bounded && expired == nil {
			var stop func() bool
			expired, stop = currentClock().Timer(end)
			defer stop()
		}
		if _, woke := received(changed, expired); !woke {
			// The end has come with no change beside it: the loop reads once more, then gives up.
			over = true
		}
	}
}

// Receive waits for one receive from ch (a value, or the close of ch, which gives the zero value).
func Receive[T any](t testing.TB, what string, ch <-chan T) T {
	t.Helper()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	expired, stop := expiryAt(end, bounded)
	defer stop()
	value, ok := received(ch, expired)
	if !ok {
		gaveUp(t, what, began, end, nil)
	}
	return value
}

// received waits for one receive from ch until expired receives, then takes a value that came
// beside the timer, and reports whether it received one.
func received[T any](ch <-chan T, expired <-chan time.Time) (T, bool) {
	select {
	case value := <-ch:
		return value, true
	case <-expired:
	}
	// The margin has passed: ask once more, so a value that came beside the timer is taken.
	select {
	case value := <-ch:
		return value, true
	default:
	}
	var zero T
	return zero, false
}

// Returns runs fn on a goroutine of its own and waits for it to return. It is for a call that
// waits on what the code under test holds or does, which a row that failed, or the defect it
// caught, can leave held for good (a pool's Close waits for every connection in use to come back):
// the wait then fails naming what, where the call made on the test goroutine would hang the test
// binary to its timeout. What fn writes is the caller's to read once Returns has returned. fn
// runs off the test goroutine, so it calls no method of t that ends the test.
func Returns(t testing.TB, what string, fn func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		fn()
	}()
	Receive(t, what, returned)
}

// Stream holds items a producer adds (log lines, observed events); Next waits for the first unread
// item that matches. Its zero value is ready. Add may be called from any goroutine, and wakes a
// Next that waits; Next is the test goroutine's, which holds the stream's one read cursor.
type Stream[T any] struct {
	mu    sync.Mutex
	items []T
	// read is the index of the first item no Next has returned or passed over.
	read int
	// changed is closed by the next Add; nil until a Next asks for it.
	changed chan struct{}
}

// Add appends item to the stream.
func (s *Stream[T]) Add(item T) {
	s.mu.Lock()
	s.items = append(s.items, item)
	changed := s.changed
	s.changed = nil
	s.mu.Unlock()
	if changed != nil {
		close(changed)
	}
}

// unread returns the items at index from and after, or at the read cursor and after when that is
// later, with the index of the first of them and the channel the next Add closes. The slice is
// capped at its length, so an Add after the call never writes into what the caller reads.
func (s *Stream[T]) unread(from int) ([]T, int, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from = max(from, s.read)
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.items[from:len(s.items):len(s.items)], from, s.changed
}

// passed moves the read cursor past the item at index.
func (s *Stream[T]) passed(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = index + 1
}

// Next waits for the first unread item of s that matches, moves the read cursor past it and
// returns it. The items before it that did not match are passed over, and no later Next reads
// them. The failure prints the last item that did not match, or none. match runs on the test
// goroutine with no lock held, so it may fail the test itself.
func Next[T any](t testing.TB, what string, s *Stream[T], match func(T) bool) T {
	t.Helper()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	expired, stop := expiryAt(end, bounded)
	defer stop()
	var last T
	seen, next, over := false, 0, false
	for {
		items, first, changed := s.unread(next)
		for i, item := range items {
			if match(item) {
				s.passed(first + i)
				return item
			}
			last, seen = item, true
		}
		next = first + len(items)
		if over {
			break
		}
		select {
		case <-changed:
		case <-expired:
			// The margin has passed: the loop reads what came beside the timer once, then fails.
			over = true
		}
	}
	gaveUp(t, what, began, end, func() string {
		if !seen {
			return "none"
		}
		return shared.Describe(last)
	})
	var zero T
	return zero
}

// GiveUpAt is the moment every wait in t but Eventually gives up: the test binary's deadline less
// the margin, and false when the binary has no deadline (-timeout 0). It is the one reading of that
// moment outside this package for a test, for a call that takes a deadline or a span where Context
// gives a context; MainGiveUpAt is TestMain's.
func GiveUpAt(t testing.TB) (time.Time, bool) {
	return lessMargin(deadlineOf(t))
}

// deadlineOf is the test binary's deadline as t names it, and false when the binary has none
// (-timeout 0). A *testing.T, or any testing.TB with a Deadline method, names it; for another (a
// benchmark) it is the -timeout flag's span from the process's start, which is how testing arms its
// own alarm.
func deadlineOf(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return named.Deadline()
	}
	return flagDeadline()
}

// Context gives a context whose deadline is the binary's deadline less the margin (GiveUpAt),
// cancelled when t ends. Under -timeout 0 it has no deadline. Its deadline is watched
// (shared.Watch): where a test fails after a call under it gave up, the watch's cleanup reads and
// prints the goroutine stacks.
func Context(t testing.TB) context.Context {
	end, bounded := GiveUpAt(t)
	if !bounded {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		return ctx
	}
	shared.Watch(t, shared.Bound{Function: "Context", End: end, EndDescription: shared.DeadlineLess(margin), Caller: packagePrefix})
	ctx, cancel := context.WithDeadline(context.Background(), end)
	t.Cleanup(cancel)
	return ctx
}

// ReadingContext gives the context a wait's readings run under. A wait asks once more after the
// moment it gives up and prints that last reading, so a reading under Context, whose deadline is
// that moment, would fail in the one attempt the give-up prints. This one ends CleanupShare later,
// still inside the binary's own alarm, and bounds no wait; under -timeout 0 it is Context's. It is
// here rather than in one package because the waits of several packages read through it.
func ReadingContext(t testing.TB) context.Context {
	end, bounded := GiveUpAt(t)
	if !bounded {
		return Context(t)
	}
	ctx, cancel := context.WithDeadline(context.Background(), end.Add(CleanupShare))
	t.Cleanup(cancel)
	return ctx
}

// MainReadingContext is ReadingContext for a reading of InHelper's, whose code has no t: it ends
// CleanupShare after MainGiveUpAt, and the caller cancels it once the wait returns.
func MainReadingContext() (context.Context, context.CancelFunc) {
	end, bounded := MainGiveUpAt()
	if !bounded {
		return context.WithCancel(context.Background())
	}
	return context.WithDeadline(context.Background(), end.Add(CleanupShare))
}

// Span holds the test for d, for the reason why. It is the one named span of a wait that proves
// an absence, for code that neither the test's state, synctest.Wait nor a later action's effect
// reaches, and why says which of them does not and why; an empty why fails the test. A span that
// would end past the margin ends there and fails, as a wait does.
func Span(t testing.TB, d time.Duration, why string) {
	t.Helper()
	requireWhy(t, "Span", why, whyNoProofReaches)
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	expired, stop := expiryAt(end, bounded)
	defer stop()
	span := time.NewTimer(d)
	defer span.Stop()
	select {
	case <-span.C:
	case <-expired:
		gaveUp(t, fmt.Sprintf("the end of a %s span (%s)", d, why), began, end, nil)
	}
}

// Quiet fails t if ch yields within d; why says why no proof from state or a later action reaches
// the code, and an empty why fails the test. A close of ch counts as yielding, because a channel
// a test holds quiet is the one the thing that must not happen is reported through, and a done
// channel reports it by its close. A span that would end past the margin ends there and fails, as
// a wait does.
func Quiet[T any](t testing.TB, what string, ch <-chan T, d time.Duration, why string) {
	t.Helper()
	requireWhy(t, "Quiet", why, whyNoProofReaches)
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	expired, stop := expiryAt(end, bounded)
	defer stop()
	span := time.NewTimer(d)
	defer span.Stop()
	select {
	case value, open := <-ch:
		if !open {
			t.Fatalf("testwait: %s: %s was closed within %s, where it was to stay quiet (%s)", t.Name(), what, d, why)
			return
		}
		t.Fatalf("testwait: %s: %s yielded %+v within %s, where it was to stay quiet (%s)", t.Name(), what, value, d, why)
	case <-span.C:
	case <-expired:
		gaveUp(t, fmt.Sprintf("the end of a %s quiet span of %s (%s)", d, what, why), began, end, nil)
	}
}

// InMain waits until holds reports true, for a wait in TestMain, which has no t, and returns nil
// once it does. Its bound is the one every wait here has, the test binary's deadline less the
// margin, read from the -timeout flag and the process's start; under -timeout 0 it has no end.
// Once the margin has passed it asks once more, then writes "testwait: TestMain: gave up waiting
// for <what> 30s before the test binary's deadline" to stderr and returns an error with the same
// text. Before m.Run the command line is not parsed yet, so InMain parses it, as testing asks of a
// TestMain that reads a flag and as m.Run would.
func InMain(what string, holds func() bool) error {
	return InHelper("TestMain", what, holds)
}

// InHelper is InMain for a wait in a helper that has no t because its callers hand it none: its
// give-up text names helper where InMain's names TestMain ("testwait: <helper>: gave up waiting
// for <what> …"), and its bound and its parse of the command line are InMain's.
func InHelper(helper, what string, holds func() bool) error {
	end, bounded := MainGiveUpAt()
	if asked(end, bounded, holds) {
		return nil
	}
	return errors.New(announce(helper, what, beforeTheDeadline, nil))
}

// ReceiveInHelper is Receive for a helper that has no t because its callers hand it none, as
// InHelper is InMain for one: it waits for one receive from ch and returns what it received and
// nil. Its bound and its parse of the command line are InMain's. Once the margin has passed it
// takes a value that came beside the timer, or writes "testwait: <helper>: gave up waiting for
// <what> …" to stderr and returns the zero value and an error with the same text.
func ReceiveInHelper[T any](helper, what string, ch <-chan T) (T, error) {
	expired, stop := expiryAt(MainGiveUpAt())
	defer stop()
	value, ok := received(ch, expired)
	if !ok {
		return value, errors.New(announce(helper, what, beforeTheDeadline, nil))
	}
	return value, nil
}

// whyNoProofReaches is what Span's and Quiet's why says.
const whyNoProofReaches = "which of the test's state, synctest.Wait and a later action's effect does not reach the code, and why"

// requireWhy fails t when why says nothing: a span with no reason is a sleep. says is what
// function's why must say, for the failure to name.
func requireWhy(t testing.TB, function, why, says string) {
	t.Helper()
	if strings.TrimSpace(why) == "" {
		t.Fatalf("testwait: %s: %s needs a why: %s", t.Name(), function, says)
	}
}

// poll asks holds at the package's pace until it reports true. Once the moment GiveUpAt names has
// passed and holds still reports false, gaveUp fails t, with reading's text when the wait has one.
func poll(t testing.TB, what string, holds func() bool, reading func() string) {
	t.Helper()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	if !asked(end, bounded, holds) {
		gaveUp(t, what, began, end, reading)
	}
}

// asked asks holds at the package's pace until it reports true, and reports whether it did. Once
// end has passed a false answer ends the asking, so the question is asked once after end; with no
// end (bounded false) it asks until holds reports true.
func asked(end time.Time, bounded bool, holds func() bool) bool {
	for !holds() {
		if bounded && !currentClock().Now().Before(end) {
			return false
		}
		time.Sleep(pace)
	}
	return true
}

// askedBy asks holds until it reports true, and reports whether it did, for an Eventually that
// gives up at end on waits, the clock it read as it began. Once end has passed a false answer ends
// the asking, so the question is asked once after end. Between two questions it waits for the
// package's pace, or for end when that comes first; it arms end's timer on waits only once its
// first question was answered false before end.
func askedBy(waits waitsClock, end time.Time, holds func() bool) bool {
	if holds() {
		return true
	}
	if !waits.Now().Before(end) {
		return false
	}
	expired, stop := waits.Timer(end)
	defer stop()
	pacer := time.NewTimer(pace)
	defer pacer.Stop()
	for {
		select {
		case <-pacer.C:
		case <-expired:
		}
		if holds() {
			return true
		}
		if !waits.Now().Before(end) {
			return false
		}
		pacer.Reset(pace)
	}
}

// beganAt is when a wait began; a wait with no end reads no start, since it cannot give up.
func beganAt(bounded bool) time.Time {
	if !bounded {
		return time.Time{}
	}
	return currentClock().Now()
}

// expiryAt is a channel that receives once end has passed, nil (which never receives) when there
// is no end (bounded false), and the function that releases its timer.
func expiryAt(end time.Time, bounded bool) (<-chan time.Time, func() bool) {
	if !bounded {
		return nil, func() bool { return false }
	}
	return currentClock().Timer(end)
}

// MainGiveUpAt is the moment a wait in TestMain gives up (InMain): the -timeout flag's deadline,
// counted from the process's start, less the margin, and false under -timeout 0. It is GiveUpAt for
// code that has no t, a TestMain or a helper it calls, which hands the moment to a call that takes
// a deadline or a span (storetest's RunEager bounds its connects by it). It is no later than a
// test's GiveUpAt, since testing counts the -timeout from when m.Run starts its alarm. Before m.Run
// the command line is not parsed yet, so it parses it when nothing has yet, as m.Run would; a
// TestMain that sets a flag's default does so before the first call.
func MainGiveUpAt() (time.Time, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	return lessMargin(flagDeadline())
}

// MainDeadline is the test binary's deadline as a TestMain counts it: when go test's alarm rings
// (flagDeadline), or the end of bazel/sh/deadline.sh's budget where that comes first
// (shared.ByOuterDeadline), and false when there is neither. Code that runs after m.Run, which turns
// testing's alarm off once the tests have run, has no use for MainGiveUpAt's margin and may wait up
// to it. The budget's end is LEGION_DEADLINE_END, which deadline.sh exports for a target given a
// deadline, its lead before the TERM it sends the target (5 s, or less for a deadline under 6 s,
// whose budget it floors at 1 s; the end is rounded down to the second), and a runner that starts
// the binary late, such as the services a service test starts first, does not move it. It parses
// the command line as MainGiveUpAt does.
func MainDeadline() (time.Time, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	return shared.ByOuterDeadline(flagDeadline())
}

// DeadlineGivingUpAt is the deadline a stand-in for a test reports, through its Deadline method,
// for GiveUpAt to answer end, and so for every wait that gives up there (each but Eventually,
// which keeps its own limit): end plus the margin GiveUpAt takes off.
func DeadlineGivingUpAt(end time.Time) time.Time {
	return end.Add(margin)
}

// lessMargin is deadline less margin, and false when there is no deadline.
func lessMargin(deadline time.Time, bounded bool) (time.Time, bool) {
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-margin), true
}

// flagDeadline is when go test's alarm rings as Run recorded it (shared.AlarmDeadline), once the
// TestMain has run its tests through Run; before that, or in a binary whose TestMain does not, the
// -timeout flag's span from the process's start. It is false when the flag is absent or 0.
func flagDeadline() (time.Time, bool) {
	if at, set := shared.AlarmDeadline(); set {
		return at, true
	}
	timeout := flag.Lookup("test.timeout")
	if timeout == nil {
		return time.Time{}, false
	}
	getter, ok := timeout.Value.(flag.Getter)
	if !ok {
		return time.Time{}, false
	}
	span, ok := getter.Get().(time.Duration)
	if !ok || span <= 0 {
		return time.Time{}, false
	}
	return started.Add(span), true
}

// oneLine writes a newline or a carriage return as its escape, so a failure text is one line.
var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

// beforeTheDeadline is when a wait the margin ended gave up, as its failure says it.
var beforeTheDeadline = fmt.Sprintf("%s before the test binary's deadline", margin)

// afterTheMinute is when an Eventually its minute ended gave up, as its failure says it.
const afterTheMinute = "after Eventually's one minute"

// aSecondBeforeTheDeadline is when an Eventually the test binary's deadline ended, before its
// minute, gave up, as its failure says it.
var aSecondBeforeTheDeadline = fmt.Sprintf("%s before the test binary's deadline", eventuallySpare)

// announce is the text of a wait that gave up when (beforeTheDeadline, afterTheMinute,
// aSecondBeforeTheDeadline), in the test named name: it writes the text to stderr at once, in one
// write, and returns it. reading is the wait's last reading, or nil for a wait that has none.
func announce(name, what, when string, reading func() string) string {
	text := fmt.Sprintf("testwait: %s: gave up waiting for %s %s", name, what, when)
	if reading != nil {
		text += "; last read: " + reading()
	}
	text = oneLine.Replace(text)
	_, _ = os.Stderr.WriteString(text + "\n")
	return text
}

// gaveUp ends a wait in t that the margin ended: it announces the failure, then fails t with the
// same text through the shared tail (shared.Fail), which, once t has failed, prints the wait's
// diagnostics after that line. began is when the wait began on the waits' clock and end the
// moment it gave up at (GiveUpAt); the wait is spent where began was not before end. Each caller
// gives up only when it has an end (bounded). The diagnostics take the moment it gave up from the
// same clock, now, so the spans they print are that clock's. reading is the wait's last reading,
// or nil for a wait that has none.
func gaveUp(t testing.TB, what string, began, end time.Time, reading func() string) {
	t.Helper()
	text := announce(t.Name(), what, beforeTheDeadline, reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end, GaveUp: currentClock().Now(), EndDescription: shared.DeadlineLess(margin)})
}
