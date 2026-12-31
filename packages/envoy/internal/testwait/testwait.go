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

const marginCeiling = 30 * time.Second

const pace = 10 * time.Millisecond

var started = time.Now()

const eventuallySpare = time.Second

const repeatCostCase = "TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden"

// RepeatCostSpan measures one operation in the hidden-project repeat diagnostic.
type RepeatCostSpan struct {
	t          testing.TB
	kind       string
	start      time.Time
	predicates int
	reading    time.Duration
}

// RepeatCost starts an observation scoped to the named repeat case and its leaves.
func RepeatCost(t testing.TB, kind string) *RepeatCostSpan {
	name := t.Name()
	if name != repeatCostCase && !strings.HasPrefix(name, repeatCostCase+"/") {
		return nil
	}
	return &RepeatCostSpan{t: t, kind: kind, start: time.Now()}
}

// End records the observation with its original scope and elapsed time.
func (span *RepeatCostSpan) End() {
	if span == nil {
		return
	}
	elapsed := time.Since(span.start).Nanoseconds()
	span.t.Logf("REPEAT_COST %s %s %d %d %d %d",
		span.kind, span.t.Name(), span.start.UnixNano(), elapsed, span.predicates, span.reading.Nanoseconds())
}

func (span *RepeatCostSpan) read(holds func() bool) bool {
	start := time.Now()
	ready := holds()
	span.predicates++
	span.reading += time.Since(start)
	return ready
}

func Eventually(t testing.TB, what string, holds func() bool) {
	t.Helper()
	span := RepeatCost(t, "eventually")
	if span != nil {
		defer span.End()
		read := holds
		holds = func() bool { return span.read(read) }
	}
	began := time.Now()
	end, when, description := eventuallyEnd(t, began)
	if !askedBy(end, holds) {
		shared.Fail(t, announce(t.Name(), what, when, nil), shared.Wait{What: what, Began: began, End: end, GaveUp: time.Now(), EndDescription: description})
	}
}

// BeforeDeadline is the end of a wait that must still report before go test's alarm: the test
// binary's deadline less the second that Eventually keeps for its report, and the words that name
// that end. With no deadline (-test.timeout 0), bounded is false and there is no end.
func BeforeDeadline(t testing.TB) (end time.Time, description string, bounded bool) {
	deadline, bounded := deadlineOf(t)
	if !bounded {
		return time.Time{}, "", false
	}
	return deadline.Add(-eventuallySpare), shared.DeadlineLess(eventuallySpare), true
}

func eventuallyEnd(t testing.TB, now time.Time) (end time.Time, when, description string) {
	end, when, description = now.Add(time.Minute), afterTheMinute, "Eventually's one minute"
	if last, lastDescription, bounded := BeforeDeadline(t); bounded && last.Before(end) {
		end, when, description = last, aSecondBeforeTheDeadline, lastDescription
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
	span := RepeatCost(t, "change-wait")
	if span != nil {
		defer span.End()
	}
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	var expired <-chan time.Time
	over := false
	for {
		var start time.Time
		if span != nil {
			start = time.Now()
		}
		value, holds, changed := read()
		if span != nil {
			span.predicates++
			span.reading += time.Since(start)
		}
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
	return receive(t, what, ch, nil)
}

// ReceiveReading is Receive whose give-up reports a last reading, as Until's does: it calls read
// once, at the give-up, and describes what read returns as Until describes its own reading. The
// wait begins when ReceiveReading is called, so the give-up is the wait's own and not collateral.
func ReceiveReading[T, R any](t testing.TB, what string, ch <-chan T, read func() R) T {
	t.Helper()
	return receive(t, what, ch, func() string { return shared.Describe(read()) })
}

func receive[T any](t testing.TB, what string, ch <-chan T, reading func() string) T {
	t.Helper()
	defer RepeatCost(t, "receive").End()
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	expired, stop := expiryAt(end, bounded)
	defer stop()
	value, ok := received(ch, expired)
	if !ok {
		gaveUp(t, what, began, end, reading)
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
	defer RepeatCost(t, "stream-wait").End()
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
	if b, ok := t.(bubbled); ok {
		return b.giveUp, b.bounded
	}
	return lessMargin(deadlineOf(t))
}

func deadlineOf(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return named.Deadline()
	}
	return flagDeadline()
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
	ctx, cancel := context.WithDeadline(context.Background(), end.Add(CleanupShare()))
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
	return context.WithDeadline(context.Background(), end.Add(CleanupShare()))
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
	span := RepeatCost(t, "poll")
	if span != nil {
		defer span.End()
		read := holds
		holds = func() bool { return span.read(read) }
	}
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
	if !flag.Parsed() {
		flag.Parse()
	}
	return lessMargin(flagDeadline())
}

func MainDeadline() (time.Time, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	return shared.ByOuterDeadline(flagDeadline())
}

func DeadlineGivingUpAt(end time.Time) time.Time {
	return end.Add(Margin())
}

func lessMargin(deadline time.Time, bounded bool) (time.Time, bool) {
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-Margin()), true
}

// Margin is how long before the test binary's deadline a wait gives up, and so what its test keeps
// for its cleanup to end and report: 30 s, or a quarter of the binary's -test.timeout where that is
// shorter, so a 60-second test's binary keeps three quarters of its time for its waits.
func Margin() time.Duration {
	return marginOf(timeoutFlag())
}

func marginOf(span time.Duration, bounded bool) time.Duration {
	if bounded && span/4 < marginCeiling {
		return span / 4
	}
	return marginCeiling
}

func flagDeadline() (time.Time, bool) {
	if at, set := shared.AlarmDeadline(); set {
		return at, true
	}
	span, ok := timeoutFlag()
	if !ok {
		return time.Time{}, false
	}
	return started.Add(span), true
}

func timeoutFlag() (time.Duration, bool) {
	timeout := flag.Lookup("test.timeout")
	if timeout == nil {
		return 0, false
	}
	getter, ok := timeout.Value.(flag.Getter)
	if !ok {
		return 0, false
	}
	span, ok := getter.Get().(time.Duration)
	if !ok || span <= 0 {
		return 0, false
	}
	return span, true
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
	when := beforeTheDeadline()
	if b, ok := t.(bubbled); ok {
		when = fmt.Sprintf("%s before its bubble's deadline", b.deadline.Sub(b.giveUp))
	}
	text := announce(t.Name(), what, when, reading)
	shared.Fail(t, text, shared.Wait{What: what, Began: began, End: end, GaveUp: time.Now(), EndDescription: shared.DeadlineLess(Margin())})
}
