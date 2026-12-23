package docs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cadenceTick is what a fake tick of runEvery reports: when it started, the shared value it read
// at its start, and when it returned.
type cadenceTick struct {
	start, end time.Time
	read       int64
}

// startRunEvery runs runEvery over tick, every interval, on a goroutine of its own until the test
// ends.
func startRunEvery(t *testing.T, interval time.Duration, tick func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		runEvery(ctx, interval, tick)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
}

// holdCadenceTick holds a fake tick until at, or until ctx ends.
func holdCadenceTick(ctx context.Context, at time.Time) {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// reportCadenceTick hands tick to the test through ticks, or drops it where the test has stopped
// taking them, so a fake tick never waits on the test.
func reportCadenceTick(ticks chan<- cadenceTick, tick cadenceTick) {
	select {
	case ticks <- tick:
	default:
	}
}

// A row written during a tick, after the tick read it, is read by the next tick, which starts
// within one interval of the write: the next tick starts one interval after the last one started,
// not one interval after it ended.
//
// The first tick reads the shared value at its start and works for 600 ms of a 1 s interval; the
// test writes the value 300 ms after that start, and the first tick holds until the write is
// made, so the write lands during it and after its read. The next tick reads the write and starts
// about 700 ms after it, where a wait of one interval after each tick ended would start it about
// 1300 ms after.
func TestRunEveryReadsAWriteMadeDuringATickWithinOneIntervalOfIt(t *testing.T) {
	t.Parallel()
	const interval, work, writeAt = time.Second, 600 * time.Millisecond, 300 * time.Millisecond
	var value atomic.Int64
	starts := make(chan cadenceTick, 16)
	written := make(chan struct{})
	first := true
	startRunEvery(t, interval, func(ctx context.Context) {
		tick := cadenceTick{start: time.Now(), read: value.Load()}
		reportCadenceTick(starts, tick)
		if !first {
			return
		}
		first = false
		select {
		case <-written:
		case <-ctx.Done():
		}
		holdCadenceTick(ctx, tick.start.Add(work))
	})
	firstTick := testwait.Receive(t, "the first tick's start", starts)
	if firstTick.read != 0 {
		t.Fatalf("the first tick read %d, want 0: nothing was written before it", firstTick.read)
	}
	holdCadenceTick(context.Background(), firstTick.start.Add(writeAt))
	writtenAt := time.Now()
	value.Store(1)
	close(written)
	next := testwait.Receive(t, "the start of the tick after the write", starts)
	if next.read != 1 {
		t.Fatalf("the tick after the write read %d, want the write's 1", next.read)
	}
	if after := next.start.Sub(writtenAt); after > interval {
		t.Fatalf("the tick after a write made %s into a tick of %s started %s after the write, want within one interval (%s)",
			writtenAt.Sub(firstTick.start), work, after, interval)
	}
}

// A tick that runs longer than the interval is followed at once: the next tick is already due one
// interval after the long tick started, so runEvery waits for nothing once it returns.
//
// The first tick works for 600 ms of a 300 ms interval; the second starts within 250 ms of its
// end, where a wait of one interval after each tick ended would start it 300 ms after or later.
func TestRunEveryStartsTheNextTickAtOnceAfterATickLongerThanTheInterval(t *testing.T) {
	t.Parallel()
	const interval, work, atOnce = 300 * time.Millisecond, 600 * time.Millisecond, 250 * time.Millisecond
	ticks := make(chan cadenceTick, 16)
	first := true
	startRunEvery(t, interval, func(ctx context.Context) {
		tick := cadenceTick{start: time.Now()}
		if first {
			first = false
			holdCadenceTick(ctx, tick.start.Add(work))
		}
		tick.end = time.Now()
		reportCadenceTick(ticks, tick)
	})
	long := testwait.Receive(t, "the first tick", ticks)
	next := testwait.Receive(t, "the tick after it", ticks)
	if gap := next.start.Sub(long.end); gap > atOnce {
		t.Fatalf("the tick after a %s tick of a %s interval started %s after it ended, want at once (within %s)",
			long.end.Sub(long.start), interval, gap, atOnce)
	}
}

// runEvery returns once its context ends, while it waits for the next tick, and calls no tick
// after that.
//
// The interval is an hour, so once the first tick has returned runEvery waits for the next one;
// the context ends during that wait, and runEvery returns within 5 s having called its tick once.
func TestRunEveryReturnsOnceItsContextEndsAndTicksNoMore(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan struct{})
	ticked := make(chan struct{}, 1)
	calls := 0
	go func() {
		defer close(returned)
		runEvery(ctx, time.Hour, func(context.Context) {
			calls++
			select {
			case ticked <- struct{}{}:
			default:
			}
		})
	}()
	testwait.Receive(t, "the first tick", ticked)
	// runEvery reads ctx once a tick returns and then waits for the next tick; this span lets it
	// reach that wait, an hour off, so the context ends during the wait.
	testwait.Quiet(t, "a second tick", ticked, 100*time.Millisecond,
		"runEvery's wait for its next tick changes no state the test can read, so only a span lets it reach that wait")
	cancel()
	select {
	case <-returned:
	case <-time.After(bound):
		t.Fatalf("runEvery did not return within %s of its context ending, want it to stop waiting for the next tick", bound)
	}
	if calls != 1 {
		t.Fatalf("runEvery called its tick %d times, want once: no call after its context ended", calls)
	}
}
