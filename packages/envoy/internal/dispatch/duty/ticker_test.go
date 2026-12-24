package duty_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fixJitter(t *testing.T, draw func(n time.Duration) time.Duration) {
	t.Helper()
	saved := *duty.JitterN
	*duty.JitterN = draw
	t.Cleanup(func() { *duty.JitterN = saved })
}

type passClock struct {
	mu sync.Mutex
	at []time.Time
}

func (c *passClock) record() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = append(c.at, time.Now())
}

func (c *passClock) times() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Time(nil), c.at...)
}

//nolint:paralleltest // its rows fix duty.JitterN (fixJitter), the package variable every jittered wait reads.
func TestRunJitteredWaitsMoreThanNineTenthsAndAtMostOneIntervalAfterEveryPass(t *testing.T) {
	const interval = 5 * time.Minute
	period := duty.LeasePeriod(interval)
	for _, tc := range []struct {
		name string
		draw func(n time.Duration) time.Duration
		gap  time.Duration
	}{
		{name: "smallest draw", draw: func(time.Duration) time.Duration { return 0 }, gap: interval},
		{name: "largest draw", draw: func(n time.Duration) time.Duration { return n - 1 }, gap: interval - interval/10 + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixJitter(t, tc.draw)
			synctest.Test(t, func(t *testing.T) {
				var passes passClock
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				booted := time.Now()
				go func() {
					defer close(done)
					duty.RunJittered(ctx, interval, func() bool { return false }, func(_ context.Context, due time.Time) {
						if now := time.Now(); !due.Equal(now) {
							t.Errorf("a pass at %v was handed due %v, want the moment its timer fired", now.Sub(booted), due.Sub(booted))
						}
						passes.record()
					})
				}()
				synctest.Sleep(6 * interval)
				stop(t, "RunJittered", cancel, done)

				at := passes.times()
				if len(at) < 6 {
					t.Fatalf("passes in six intervals = %d, want at least 6", len(at))
				}
				if start := at[0].Sub(booted); start < 0 || start >= interval {
					t.Errorf("first pass %v after boot, want within [0, %v)", start, interval)
				}
				for i := 1; i < len(at); i++ {
					gap := at[i].Sub(at[i-1])
					if gap <= period || gap > interval {
						t.Errorf("gap before pass %d = %v, want within (%v, %v]", i+1, gap, period, interval)
					}
					if gap != tc.gap {
						t.Errorf("gap before pass %d = %v, want %v for this draw", i+1, gap, tc.gap)
					}
				}
			})
		})
	}
}

func TestRunJitteredDoesNotStartWhenIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ran := false
		duty.RunJittered(context.Background(), time.Minute, func() bool { return true }, func(context.Context, time.Time) { ran = true })
		if ran {
			t.Error("an idle loop ran a pass")
		}
	})
}

func TestRunLeasedAfterEachPassTicksAtStartAndThenAtTheWaitEachPassAsksFor(t *testing.T) {
	t.Parallel()
	leases := leasesOf(t, storetest.Open(t))
	const interval, step = time.Hour, 100 * time.Millisecond
	const passes = 4

	type passTimes struct {
		began, ended time.Time
		period       time.Duration
	}
	ran := make(chan passTimes, 1)
	tickSet := make(chan struct{}, 1)
	tickSet <- struct{}{}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	fake := clocktest.New(tickDue)
	go func() {
		defer close(done)
		duty.RunLeasedAfterEachPassOn(ctx, fake, nil, leases, "block-index", interval, func(ctx context.Context, period time.Duration) time.Duration {
			select {
			case <-tickSet:
			case <-ctx.Done():
				return step
			}
			began := fake.Now()
			fake.Advance(step / 2)
			select {
			case ran <- passTimes{began: began, ended: fake.Now(), period: period}:
			case <-ctx.Done():
			}
			return step
		})
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the pass-paced loop to return after cancellation", done)
	})

	wantStart, wantPeriod := tickDue, interval
	for i := 1; i <= passes; i++ {
		p := testwait.Receive(t, "the next block-index pass", ran)
		if !p.began.Equal(wantStart) || p.period != wantPeriod {
			t.Fatalf("pass %d started at %s with period %v; want %s with period %v",
				i, p.began.Format(time.RFC3339Nano), p.period, wantStart.Format(time.RFC3339Nano), wantPeriod)
		}
		wantStart, wantPeriod = p.ended.Add(step), step
		armed := fake.AwaitArmed(t, "the wait after the block-index pass", 1)
		if len(armed) != 1 || !armed[0].Equal(wantStart) {
			t.Fatalf("after pass %d ended at %s, timers armed at %v; want just %s (%v later)",
				i, p.ended.Format(time.RFC3339Nano), armed, wantStart.Format(time.RFC3339Nano), step)
		}
		if i < passes {
			fake.Set(armed[0])
			tickSet <- struct{}{}
		}
	}
}

// TestRunLeasedPassesAfterEachTicksEachPassAtItsOwnWait runs two passes on one loop: the first's
// period reads served, as a process of another build that came first in it leaves it, and the
// second asks for step after each of its passes. The second runs at start and then step after each
// of its passes, its period the wait it asked for, and the first, which skipped at start, runs no
// pass: its next tick is an interval away, so the timer the loop arms is the second's.
//
// Production change that fails it: a loop that runs both passes under the first's lease, or that
// ticks the second only when the first is due.
func TestRunLeasedPassesAfterEachTicksEachPassAtItsOwnWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	const served, own = "passes-served-elsewhere", "passes-own"
	const interval, step = time.Hour, 100 * time.Millisecond
	recordAsThePreviousBuild(t, database, served, tickDue, interval)
	fake := clocktest.New(tickDue)

	type passRun struct {
		lease  string
		began  time.Time
		period time.Duration
	}
	ran := make(chan passRun, 1)
	pass := func(lease string, wait time.Duration) func(context.Context, time.Duration) time.Duration {
		return func(ctx context.Context, period time.Duration) time.Duration {
			select {
			case ran <- passRun{lease: lease, began: fake.Now(), period: period}:
			case <-ctx.Done():
			}
			return wait
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunLeasedPassesAfterEachOn(ctx, fake, nil, leases, interval,
			duty.LeasedPass{Lease: served, Pass: pass(served, interval)},
			duty.LeasedPass{Lease: own, Pass: pass(own, step)})
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the loop of two passes to return after cancellation", done)
	})

	wantStart, wantPeriod := tickDue, interval
	for i := 1; i <= 3; i++ {
		p := testwait.Receive(t, "the next pass", ran)
		if p.lease != own || p.period != wantPeriod || !p.began.Equal(wantStart) {
			t.Fatalf("pass %d was %s's at %s with period %v; want %s's at %s with period %v",
				i, p.lease, p.began.Format(time.RFC3339Nano), p.period, own, wantStart.Format(time.RFC3339Nano), wantPeriod)
		}
		wantStart, wantPeriod = wantStart.Add(step), step
		fake.AwaitArmedAt(t, "the wait after "+own+"'s pass", wantStart)
		fake.Set(wantStart)
	}
}

func TestRunLeasedWaitsAnIntervalBeforeTheFirstTickWhenAsked(t *testing.T) {
	t.Parallel()
	const interval = 300 * time.Millisecond
	const name = "issue-ask-repair"
	first := tickDue.Add(interval)
	database := storetest.Open(t)
	t.Run("first tick", func(t *testing.T) {
		t.Parallel()
		leases := leasesOf(t, database)
		fake := clocktest.New(tickDue)
		ran := make(chan time.Time, 1)
		startLeasedLoop(t, fake, nil, leases, name+"-first-tick", interval, func(context.Context) {
			select {
			case ran <- fake.Now():
			default:
			}
		})

		fake.AwaitArmedAt(t, "the first issue-ask-repair tick", first)
		select {
		case at := <-ran:
			t.Fatalf("the first pass ran at %s before the first tick at %s", at, first)
		default:
		}
		fake.Set(first)
		if at := testwait.Receive(t, "the first issue-ask-repair pass", ran); !at.Equal(first) {
			t.Fatalf("the first pass ran at %s, want %s", at, first)
		}
		fake.AwaitArmedAt(t, "the second tick, after the first pass returns", first.Add(interval))
	})

	t.Run("cancel during the first pass", func(t *testing.T) {
		t.Parallel()
		leases := leasesOf(t, database)
		fake := clocktest.New(tickDue)
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		letPassReturn := sync.OnceFunc(func() { close(release) })
		ctx, stop := context.WithCancel(context.Background())
		waitCtx := testwait.Context(t)
		go func() {
			defer close(done)
			duty.RunLeasedOn(ctx, fake, nil, leases, name+"-cancel", interval, duty.TickAfterInterval, func(context.Context) {
				close(entered)
				select {
				case <-release:
				case <-waitCtx.Done():
				}
			})
		}()
		t.Cleanup(func() {
			stop()
			letPassReturn()
			testwait.Receive(t, "the loop to finish after releasing its first pass", done)
		})

		fake.AwaitArmedAt(t, "the first tick of the loop to cancel", first)
		select {
		case <-entered:
			t.Fatal("the loop entered its first pass before the test fired its first tick")
		default:
		}
		fake.Set(first)
		testwait.Receive(t, "the first pass to enter", entered)
		stop()
		select {
		case <-done:
			t.Fatal("the loop returned while its first pass was still blocked")
		default:
		}
		letPassReturn()
		testwait.Receive(t, "the cancelled loop to return after its first pass", done)
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the loop returned with ticks still armed at %v", armed)
		}
	})
}
