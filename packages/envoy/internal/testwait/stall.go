package testwait

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// The waits a row reads as true or false rather than failing the test itself, so the caller can
// kill what it started before it fails, and the stall meter that times code against a deadline of
// its own, less the time this process was held up meanwhile. The agent-secrets CLI's tests and the
// secret stores' tests share this one copy.

// CleanupShare is how long a cleanup may wait for what it has just ended (a call it released, a
// helper it interrupted, a process it killed) before it kills or reports it: a third of Margin, so
// two such steps and the test's report still fit before go test's alarm. cmdtest.StartThen waits
// this long at the end of every test that started a process for the exit of the process it killed
// to be reported, afterExit included, kills it again if it has not been, and fails the row only if
// it is still not reported a short wait after that. A stopped NATS server is not one of these:
// its shutdown is a fact testnats.Server.stop waits for, up to the moment every wait for a fact
// gives up.
const CleanupShare = Margin / 3

// InCleanup waits, in a cleanup, for ch to answer what the cleanup has just ended: until the
// test's give-up while the test has not failed, and for CleanupShare once it has, since a failed
// test's waits may have given up already and its report must still fit before go test's alarm. It
// fails t when ch has not answered by then.
func InCleanup[T any](t testing.TB, what string, ch <-chan T) {
	t.Helper()
	if !t.Failed() {
		Receive(t, what, ch)
		return
	}
	if _, answered := Within(ch, CleanupShare); !answered {
		t.Errorf("%s: not within %s of the failed test's cleanup", what, CleanupShare)
	}
}

// UntilGiveUp is how long is left before the moment every wait for a fact gives up: the test
// binary's deadline less Margin, the clamp Bounded gives. The day passed to it stands for no bound
// of the wait's own: Bounded answers what is left before that moment when it is sooner, and the
// day itself where there is no deadline (-timeout 0). It is negative once that moment has passed.
func UntilGiveUp(t *testing.T) time.Duration {
	return Bounded(t, 24*time.Hour, Margin)
}

// NoteGaveUp writes to stderr, at once, that a wait of t gave up at the binary's deadline less
// Margin, as this package's own waits do (gaveUp): without -v a failed subtest's text is printed
// only when its parent test ends, and go test's alarm, should it come first, prints no running
// test's log, so this line is what still names the test whose wait gave up. The caller then fails
// the test with the text that says what it waited for.
func NoteGaveUp(t *testing.T) {
	_, _ = fmt.Fprintf(os.Stderr, "testwait: %s: gave up waiting %s before the test binary's deadline\n", t.Name(), Margin)
}

func HeldBeforeGiveUp(t *testing.T, condition func() bool) bool {
	if Holds(UntilGiveUp(t), Poll, condition) {
		return true
	}
	NoteGaveUp(t)
	return false
}

func Received[T any](t *testing.T, ch <-chan T) (T, bool) {
	t.Helper()
	giveUp := time.NewTimer(UntilGiveUp(t))
	defer giveUp.Stop()
	select {
	case v := <-ch:
		return v, true
	case <-giveUp.C:
		select {
		case v := <-ch:
			return v, true
		default:
			NoteGaveUp(t)
			var zero T
			return zero, false
		}
	}
}

const stallTick = 5 * time.Millisecond

// StallMeter keeps each span this process was held up while it runs, a stall: a goroutine sleeps
// stallTick at a time, and each sleep that took longer than that is a stall from the end of its tick
// to its wake. A loaded machine, a CPU quota or a frozen cgroup holds the whole process up, the code
// a row times with it, and the meter counts that time; code that is late on its own does not move
// it. It cannot account for the machine starving another process alone. Code timed from a start to
// an end of its own (OnTimeWithin) is credited only with the stalls between the two, and a step
// whose timing depends on a moment this process marks only with the stalls near that moment
// (HeldAround), the only stalls that delay the mark.
type StallMeter struct {
	mu       sync.Mutex
	lastWake time.Time
	stalls   []stall
}

type stall struct{ start, end time.Time }

func StartStallMeter(t *testing.T) *StallMeter {
	t.Helper()
	m := &StallMeter{lastWake: time.Now()}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTimer(stallTick)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			m.mu.Lock()
			now := time.Now()
			if over := now.Sub(m.lastWake) - stallTick; over > 0 {
				m.stalls = append(m.stalls, stall{start: now.Add(-over), end: now})
			}
			m.lastWake = now
			m.mu.Unlock()
			tick.Reset(stallTick)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		Receive(t, "the stall meter to stop", stopped)
	})
	return m
}

// sleepingLocked is the stall of the sleep the meter's goroutine is in at now, which it has not kept
// yet, and false while that sleep has not overrun its tick: when a frozen process wakes, the code it
// timed can end before the meter's goroutine has run again. Its caller holds m.mu.
func (m *StallMeter) sleepingLocked(now time.Time) (stall, bool) {
	if now.Sub(m.lastWake) <= stallTick {
		return stall{}, false
	}
	return stall{start: m.lastWake.Add(stallTick), end: now}, true
}

// heldWithinLocked is how long this process was held up between from and to: each stall the meter
// kept, and that of the sleep it is in at now (sleepingLocked), cut to that span. A stall that ends by
// from or begins at to or later counts nothing, and one that crosses either counts only its part
// between the two: to is read before now, and the goroutine can keep a stall in between, which counts
// only up to to. Its caller holds m.mu.
func (m *StallMeter) heldWithinLocked(from, to, now time.Time) time.Duration {
	var held time.Duration
	within := func(s stall) {
		start, end := s.start, s.end
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.After(start) {
			held += end.Sub(start)
		}
	}
	for _, s := range m.stalls {
		within(s)
	}
	if s, ok := m.sleepingLocked(now); ok {
		within(s)
	}
	return held
}

// markWindow is how near a mark a stall must reach to count as holding that mark up (HeldAround):
// two of the meter's ticks, so the stall in progress when the mark is taken, and the one the meter
// ends just before the code that takes the mark runs, both count.
const markWindow = 2 * stallTick

// HeldAround is how long this process was held up in the stalls that reach within markWindow of
// at, the sleep the meter is in now included: the hold that can have made late a moment this
// process marked at at (a fake's mark of a request it got to only once the process ran again). A
// stall elsewhere, while this process only waited, delayed no mark, and is not in it.
func (m *StallMeter) HeldAround(at time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	lo, hi := at.Add(-markWindow), at.Add(markWindow)
	var held time.Duration
	reaches := func(s stall) {
		if s.end.After(lo) && s.start.Before(hi) {
			held += s.end.Sub(s.start)
		}
	}
	for _, s := range m.stalls {
		reaches(s)
	}
	if s, ok := m.sleepingLocked(time.Now()); ok {
		reaches(s)
	}
	return held
}

// LateSlack is how much later than its own deadline code in this process may end, beyond the time
// this process was held up meanwhile (StallMeter). What such code still does once its deadline has
// passed - a cleanup call to a fake in this process, the report of its failure - takes
// milliseconds at the machine's own speed, and the meter counts the time the machine took from it;
// the most lateness a row of the agent-secrets CLI measured beyond that was frozen 16 s after
// every 0.25 s of running at a load of 800. Code whose own deadline ends late, by seconds, is past
// it.
const LateSlack = time.Second

// OnTimeWithin fails t where code in this process started at start under a deadline of its own,
// deadline after start (0 for code that should not wait at all), and ended just now, ended later
// than that deadline by more than slack plus the time meter, started no later than start, counted
// this process held up between start and that end (heldWithinLocked): that is code whose own
// deadline came late, or that waited for something it should not. No stall before start, such as
// one of the row's setup, excuses any of it. It answers how long the code took, and logs how late it
// was. what names the code for the failure's text. Code in this process takes LateSlack. The meter
// cannot time a command in another process, which the machine can starve without holding this
// process up.
func OnTimeWithin(t *testing.T, meter *StallMeter, what string, start time.Time, deadline, slack time.Duration) time.Duration {
	t.Helper()
	end := time.Now()
	took := end.Sub(start)
	meter.mu.Lock()
	held := meter.heldWithinLocked(start, end, time.Now())
	meter.mu.Unlock()
	late := took - deadline - held
	if late > slack {
		t.Fatalf("%s ended %s after it started, past its %s deadline; this process was held up %s of that, so the code was %s late on its own, more than %s",
			what, took.Round(time.Millisecond), deadline, held.Round(time.Millisecond), late.Round(time.Millisecond), slack)
	}
	t.Logf("on time: %s took %s against its %s deadline, %s held up, %s late on its own (slack %s)",
		what, took.Round(time.Millisecond), deadline, held.Round(time.Millisecond), late.Round(time.Millisecond), slack)
	return took
}

// EndsByItsDeadline waits for ch, the end of code in this process started at start under a
// deadline of its own, deadline after start, and answers what ch received. The wait is bounded only
// by the moment every wait for a fact gives up (Received), so a machine that held the code up does
// not fail the row; the row fails where the code was late on its own (OnTimeWithin, with
// LateSlack). what names the code for the failure's text.
func EndsByItsDeadline[T any](t *testing.T, meter *StallMeter, what string, start time.Time, deadline time.Duration, ch <-chan T) T {
	t.Helper()
	v, ok := Received(t, ch)
	if !ok {
		t.Fatalf("%s had not ended %s after it started, past its %s deadline, %s before the test binary's deadline", what, time.Since(start).Round(time.Millisecond), deadline, Margin)
	}
	OnTimeWithin(t, meter, what, start, deadline, LateSlack)
	return v
}
