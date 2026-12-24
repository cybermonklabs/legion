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

// Margin is how long before the test binary's deadline a wait of this package gives up
// (GiveUpAt, MainGiveUpAt; Eventually keeps its own end): the time the failing test's cleanups,
// each later wait of the test (which then fails at once) and the test's report have before go
// test's alarm panics the binary, which prints no running test's log. It is a quarter
// (marginShare) of the binary's budget, the span from the process's start to its deadline, and at
// most marginCap, which a binary with no deadline (-timeout 0) takes too. So a short binary keeps
// most of its budget for its waits, while a long one keeps 30 s for its cleanups and its failure.
// A budget already exhausted at the process's start leaves no margin. The deadline
// is the one go test's alarm rings at (Run's, else -test.timeout counted from the process's
// start), or bazel/sh/deadline.sh's outer deadline (LEGION_DEADLINE_END) where that comes first.
// The first call reckons it, parsing the flags if they are not parsed yet, and every later call in
// the binary answers the same.
func Margin() time.Duration { return margin() }

const (
	marginCap   = 30 * time.Second
	marginShare = 4
)

var margin = sync.OnceValue(func() time.Duration {
	if !flag.Parsed() {
		flag.Parse()
	}
	return marginBefore(shared.ByOuterDeadline(flagDeadline()))
})

func marginBefore(deadline time.Time, bounded bool) time.Duration {
	if !bounded {
		return marginCap
	}
	return marginOf(deadline.Sub(started))
}

func marginOf(budget time.Duration) time.Duration {
	return min(marginCap, max(budget, 0)/marginShare)
}

const pace = 10 * time.Millisecond

var started = time.Now()

const eventuallySpare = time.Second

func Eventually(t testing.TB, what string, holds func() bool) {
	t.Helper()
	began := time.Now()
	end, when, description := eventuallyEnd(t, began)
	if !askedBy(end, holds) {
		shared.Fail(t, announce(t.Name(), what, when, nil), shared.Wait{What: what, Began: began, End: end, GaveUp: time.Now(), EndDescription: description})
	}
}

func eventuallyEnd(t testing.TB, now time.Time) (end time.Time, when, description string) {
	end, when, description = now.Add(time.Minute), afterTheMinute, "Eventually's one minute"
	if deadline, bounded := Deadline(t); bounded && deadline.Add(-eventuallySpare).Before(end) {
		end, when, description = deadline.Add(-eventuallySpare), aSecondBeforeTheDeadline, shared.DeadlineLess(eventuallySpare)
	}
	return end, when, description
}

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
		if over || bounded && !time.Now().Before(end) {
			gaveUp(t, what, began, end, func() string { return shared.Describe(value) })
			return value
		}
		if bounded && expired == nil {
			timer := time.NewTimer(time.Until(end))
			expired = timer.C
			defer timer.Stop()
		}
		if _, woke := received(changed, expired); !woke {
			over = true
		}
	}
}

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

func received[T any](ch <-chan T, expired <-chan time.Time) (T, bool) {
	select {
	case value := <-ch:
		return value, true
	case <-expired:
	}
	select {
	case value := <-ch:
		return value, true
	default:
	}
	var zero T
	return zero, false
}

func Returns(t testing.TB, what string, fn func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		fn()
	}()
	Receive(t, what, returned)
}

type Stream[T any] struct {
	mu      sync.Mutex
	items   []T
	read    int
	changed chan struct{}
}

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

func (s *Stream[T]) unread(from int) ([]T, int, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from = max(from, s.read)
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.items[from:len(s.items):len(s.items)], from, s.changed
}

func (s *Stream[T]) passed(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = index + 1
}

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

func GiveUpAt(t testing.TB) (time.Time, bool) {
	return lessMargin(Deadline(t))
}

// Deadline is t's real deadline, with no margin taken off: the earliest of t's own, the one go
// test's alarm rings at and bazel/sh/deadline.sh's outer deadline (LEGION_DEADLINE_END), which
// also bounds a TestMain's setup before Run sets that alarm. A caller that keeps a spare of its own
// counts it back from here, so it cannot wait past the wrapper that ends the binary.
func Deadline(t testing.TB) (time.Time, bool) {
	return shared.ByOuterDeadline(deadlineOf(t))
}

func deadlineOf(t testing.TB) (time.Time, bool) {
	deadline, bounded := flagDeadline()
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if testDeadline, set := named.Deadline(); set && (!bounded || testDeadline.Before(deadline)) {
			return testDeadline, true
		}
	}
	return deadline, bounded
}

func Context(t testing.TB) context.Context {
	end, bounded := GiveUpAt(t)
	if !bounded {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		return ctx
	}
	shared.Watch(t, shared.Bound{Function: "Context", End: end, EndDescription: shared.DeadlineLess(Margin()), Caller: packagePrefix})
	ctx, cancel := context.WithDeadline(context.Background(), end)
	t.Cleanup(cancel)
	return ctx
}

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

func InMain(what string, holds func() bool) error {
	return InHelper("TestMain", what, holds)
}

func InHelper(helper, what string, holds func() bool) error {
	end, bounded := MainGiveUpAt()
	if asked(end, bounded, holds) {
		return nil
	}
	return errors.New(announce(helper, what, beforeTheDeadline(), nil))
}

func ReceiveInHelper[T any](helper, what string, ch <-chan T) (T, error) {
	expired, stop := expiryAt(MainGiveUpAt())
	defer stop()
	value, ok := received(ch, expired)
	if !ok {
		return value, errors.New(announce(helper, what, beforeTheDeadline(), nil))
	}
	return value, nil
}

func ReceiveInCleanup[T any](t testing.TB, what string, ch <-chan T) {
	t.Helper()
	if !t.Failed() {
		Receive(t, what, ch)
		return
	}
	if _, answered := Within(ch, CleanupShare()); !answered {
		t.Errorf("%s: not within %s of the failed test's cleanup", what, CleanupShare())
	}
}

const whyNoProofReaches = "which of the test's state, synctest.Wait and a later action's effect does not reach the code, and why"

func requireWhy(t testing.TB, function, why, says string) {
	t.Helper()
	if strings.TrimSpace(why) == "" {
		t.Fatalf("testwait: %s: %s needs a why: %s", t.Name(), function, says)
	}
}

func poll(t testing.TB, what string, holds func() bool, reading func() string) {
	t.Helper()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	if !asked(end, bounded, holds) {
		gaveUp(t, what, began, end, reading)
	}
}

func asked(end time.Time, bounded bool, holds func() bool) bool {
	for !holds() {
		if bounded && !time.Now().Before(end) {
			return false
		}
		time.Sleep(pace)
	}
	return true
}

func askedBy(end time.Time, holds func() bool) bool {
	if holds() {
		return true
	}
	if !time.Now().Before(end) {
		return false
	}
	expired := time.NewTimer(time.Until(end))
	defer expired.Stop()
	pacer := time.NewTimer(pace)
	defer pacer.Stop()
	for {
		select {
		case <-pacer.C:
		case <-expired.C:
		}
		if holds() {
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
		pacer.Reset(pace)
	}
}

func beganAt(bounded bool) time.Time {
	if !bounded {
		return time.Time{}
	}
	return time.Now()
}

func expiryAt(end time.Time, bounded bool) (<-chan time.Time, func() bool) {
	if !bounded {
		return nil, func() bool { return false }
	}
	timer := time.NewTimer(time.Until(end))
	return timer.C, timer.Stop
}

func MainGiveUpAt() (time.Time, bool) {
	return lessMargin(MainDeadline())
}

func MainDeadline() (time.Time, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	return shared.ByOuterDeadline(flagDeadline())
}

func lessMargin(deadline time.Time, bounded bool) (time.Time, bool) {
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-Margin()), true
}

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

var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

func beforeTheDeadline() string {
	return fmt.Sprintf("%s before the test binary's deadline", Margin())
}

const afterTheMinute = "after Eventually's one minute"

var aSecondBeforeTheDeadline = fmt.Sprintf("%s before the test binary's deadline", eventuallySpare)

func announce(name, what, when string, reading func() string) string {
	text := fmt.Sprintf("testwait: %s: gave up waiting for %s %s", name, what, when)
	if reading != nil {
		text += "; last read: " + reading()
	}
	text = oneLine.Replace(text)
	_, _ = os.Stderr.WriteString(text + "\n")
	return text
}

func gaveUp(t testing.TB, what string, began, end time.Time, reading func() string) {
	t.Helper()
	text := announce(t.Name(), what, beforeTheDeadline(), reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end, GaveUp: time.Now(), EndDescription: shared.DeadlineLess(Margin())})
}
