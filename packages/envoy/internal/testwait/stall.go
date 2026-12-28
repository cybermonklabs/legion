package testwait

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// CleanupShare is a third of Margin: what a test's cleanup gives one process or goroutine to end
// after the test stopped it.
func CleanupShare() time.Duration { return Margin() / 3 }

// CleanupWait is how long t's cleanup waits for what it stopped to end: until t's give-up while t
// passes, and failed once t has failed, since the cleanup of a failed test can start at the give-up.
// It is never less than failed.
func CleanupWait(t testing.TB, failed time.Duration) time.Duration {
	if t.Failed() {
		return failed
	}
	end, bounded := GiveUpAt(t)
	if !bounded {
		return PastTheRun
	}
	return max(failed, time.Until(end))
}

func UntilGiveUp(t *testing.T) time.Duration {
	return Bounded(t, 24*time.Hour, Margin())
}

func NoteGaveUp(t *testing.T) {
	_, _ = fmt.Fprintf(os.Stderr, "testwait: %s: gave up waiting %s before the test binary's deadline\n", t.Name(), Margin())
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

func (m *StallMeter) sleepingLocked(now time.Time) (stall, bool) {
	if now.Sub(m.lastWake) <= stallTick {
		return stall{}, false
	}
	return stall{start: m.lastWake.Add(stallTick), end: now}, true
}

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

const markWindow = 2 * stallTick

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

const LateSlack = time.Second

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

func EndsByItsDeadline[T any](t *testing.T, meter *StallMeter, what string, start time.Time, deadline time.Duration, ch <-chan T) T {
	t.Helper()
	v, ok := Received(t, ch)
	if !ok {
		t.Fatalf("%s had not ended %s after it started, past its %s deadline, %s before the test binary's deadline", what, time.Since(start).Round(time.Millisecond), deadline, Margin())
	}
	OnTimeWithin(t, meter, what, start, deadline, LateSlack)
	return v
}
