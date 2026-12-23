package docs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type cadenceTick struct {
	start, end time.Time
	read       int64
}

func startRunEvery(t *testing.T, c clock.Clock, interval time.Duration, tick func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		runEvery(ctx, c, interval, tick)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
}

func reportCadenceTick(ticks chan<- cadenceTick, tick cadenceTick) {
	select {
	case ticks <- tick:
	default:
	}
}

func cadenceClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
}

func TestRunEveryReadsAWriteMadeDuringATickWithinOneIntervalOfIt(t *testing.T) {
	t.Parallel()
	const interval, work, writeAt = time.Second, 600 * time.Millisecond, 300 * time.Millisecond
	fake := cadenceClock()
	var value atomic.Int64
	starts := make(chan cadenceTick, 16)
	worked := make(chan struct{})
	first := true
	startRunEvery(t, fake, interval, func(ctx context.Context) {
		reportCadenceTick(starts, cadenceTick{start: fake.Now(), read: value.Load()})
		if !first {
			return
		}
		first = false
		select {
		case <-worked:
		case <-ctx.Done():
		}
	})
	firstTick := testwait.Receive(t, "the first tick's start", starts)
	if firstTick.read != 0 {
		t.Fatalf("the first tick read %d, want 0: nothing was written before it", firstTick.read)
	}
	fake.Advance(writeAt)
	writtenAt := fake.Now()
	value.Store(1)
	fake.Advance(work - writeAt)
	close(worked)
	fake.AwaitArmedAt(t, "runEvery's wait for the tick one interval after the first started", firstTick.start.Add(interval))
	fake.Advance(interval - work)
	next := testwait.Receive(t, "the start of the tick after the write", starts)
	if next.read != 1 {
		t.Fatalf("the tick after the write read %d, want the write's 1", next.read)
	}
	if after := next.start.Sub(writtenAt); after > interval {
		t.Fatalf("the tick after a write made %s into a tick of %s started %s after the write, want within one interval (%s)",
			writtenAt.Sub(firstTick.start), work, after, interval)
	}
}

func TestRunEveryStartsTheNextTickAtOnceAfterATickLongerThanTheInterval(t *testing.T) {
	t.Parallel()
	const interval, work = 300 * time.Millisecond, 600 * time.Millisecond
	fake := cadenceClock()
	ticks := make(chan cadenceTick, 16)
	began, worked := make(chan struct{}), make(chan struct{})
	first := true
	startRunEvery(t, fake, interval, func(ctx context.Context) {
		tick := cadenceTick{start: fake.Now()}
		if first {
			first = false
			close(began)
			select {
			case <-worked:
			case <-ctx.Done():
			}
		}
		tick.end = fake.Now()
		reportCadenceTick(ticks, tick)
	})
	testwait.Receive(t, "the first tick's start", began)
	fake.Advance(work)
	close(worked)
	long := testwait.Receive(t, "the first tick", ticks)
	next := testwait.Receive(t, "the tick after it", ticks)
	if gap := next.start.Sub(long.end); gap != 0 {
		t.Fatalf("the tick after a %s tick of a %s interval started %s after it ended, want at once",
			long.end.Sub(long.start), interval, gap)
	}
}

func TestRunEveryReturnsOnceItsContextEndsAndTicksNoMore(t *testing.T) {
	t.Parallel()
	fake := cadenceClock()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan struct{})
	ticked := make(chan struct{}, 1)
	calls := 0
	go func() {
		defer close(returned)
		runEvery(ctx, fake, time.Hour, func(context.Context) {
			calls++
			select {
			case ticked <- struct{}{}:
			default:
			}
		})
	}()
	testwait.Receive(t, "the first tick", ticked)
	fake.AwaitArmed(t, "runEvery's wait for its next tick", 1)
	cancel()
	testwait.Receive(t, "runEvery to return once its context ended", returned)
	if calls != 1 {
		t.Fatalf("runEvery called its tick %d times, want once: no call after its context ended", calls)
	}
}
