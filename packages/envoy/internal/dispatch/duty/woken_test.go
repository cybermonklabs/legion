package duty_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Most rows below run inside a synctest bubble, so the loop's timers run on a fake clock: an hour
// of idleness costs nothing, and a pass's start time is exact. The lease in those rows is a fake
// of Exclusive's shape (fakeLease); the last row takes a real one from Postgres.

// signal wakes the loop the way a pglisten.Hub does: a non-blocking send into a buffer of one.
func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// runLoop runs loop with exclusive in place of Exclusive until the returned cancel is called, and
// done closes once it has returned.
func runLoop(loop duty.WokenLoop, exclusive duty.ExclusiveFunc) (cancel context.CancelFunc, done <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		loop.Run(ctx, exclusive)
	}()
	return cancel, finished
}

// stop checks that the loop returns after cancellation without another wake or tick.
// A blocking receive would let a loop that ignored its cancel keep ticking until go test's alarm.
func stop(t *testing.T, loop string, cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	cancel()
	synctest.Wait()
	select {
	case <-done:
	default:
		t.Fatalf("%s had not returned once its context ended", loop)
	}
}

// wantPassesAt fails unless the passes started exactly offsets after start, and no other pass did.
func wantPassesAt(t *testing.T, passes *passClock, start time.Time, offsets ...time.Duration) {
	t.Helper()
	at := passes.times()
	got := make([]time.Duration, len(at))
	for i, when := range at {
		got[i] = when.Sub(start)
	}
	if len(got) != len(offsets) {
		t.Fatalf("passes started at %v after boot, want %v", got, offsets)
	}
	for i := range got {
		if got[i] != offsets[i] {
			t.Fatalf("passes started at %v after boot, want %v", got, offsets)
		}
	}
}

// noLease is an exclusive the rows without a lease never call.
func noLease(t *testing.T) duty.ExclusiveFunc {
	return func(context.Context, *slog.Logger, duty.Leases, string, time.Time, time.Duration, func(context.Context)) bool {
		t.Error("a loop with no lease asked for one")
		return false
	}
}

// After its boot pass a loop with no wake and no due time does nothing at all - no pass in an hour,
// so no timer is armed either, since an armed timer would have fired one.
func TestAWokenLoopRunsOnceAtStartAndThenNothingWhileIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   make(chan struct{}, 1),
			MinGap: 5 * time.Second,
			Pass:   func(context.Context) time.Time { passes.record(); return time.Time{} },
		}, noLease(t))
		testwait.Idle(t, time.Hour, "the loop's one timer, which a loop with no wake and no due time leaves unarmed after its boot pass: the timers it arms are MinGap's 5 s gap and a pass's due time, so one armed by mistake would have fired a pass inside the hour")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0)
	})
}

// Idle is called each time the loop is about to wait with nothing owed and nothing due, and not
// while a pass's due time is armed: here the boot pass asks to run again 10 s on, so the loop is
// first idle after that pass, and again after the pass a later wake earns.
func TestAWokenLoopReportsIdleOnlyWithNothingOwedOrDue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes, idles passClock
		wake := make(chan struct{}, 1)
		booted := time.Now()
		first := true
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   wake,
			MinGap: 5 * time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				if first {
					first = false
					return booted.Add(10 * time.Second)
				}
				return time.Time{}
			},
			Idle: idles.record,
		}, noLease(t))
		synctest.Sleep(time.Minute)
		signal(wake)
		testwait.Idle(t, time.Minute, "MinGap's 5 s gap after the woken pass at a minute, the one timer the loop could arm with nothing owed or due: a pass or an idle report that timer brought would come inside the minute")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 10*time.Second, time.Minute)
		var reported []time.Duration
		for _, at := range idles.times() {
			reported = append(reported, at.Sub(booted))
		}
		if want := []time.Duration{10 * time.Second, time.Minute}; !slices.Equal(reported, want) {
			t.Fatalf("idle reported at %v after boot, want %v", reported, want)
		}
	})
}

// Wakes that arrive inside MinGap of a pass's start collapse into one pass at the end of the gap,
// so a loop under load runs no more often than the timer it replaced; a wake after the gap runs at
// once.
func TestWakesInsideTheMinimumGapCollapseIntoOnePass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   wake,
			MinGap: 5 * time.Second,
			Pass:   func(context.Context) time.Time { passes.record(); return time.Time{} },
		}, noLease(t))
		for range 3 {
			synctest.Sleep(time.Second)
			signal(wake)
		}
		testwait.Idle(t, 17*time.Second, "MinGap's 5 s gap after the pass at 5 s: a second pass the collapsed wakes still owed would start by 10 s, inside the span")
		wantPassesAt(t, &passes, booted, 0, 5*time.Second)

		signal(wake)
		synctest.Wait()
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 5*time.Second, 20*time.Second)
	})
}

// A change that lands while a pass runs may have been read too early by it, so its wake earns one
// more pass after the gap.
func TestAWakeDuringAPassEarnsAPassAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		inside, release := make(chan struct{}), make(chan struct{})
		first := true
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   wake,
			MinGap: 5 * time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				if first {
					first = false
					close(inside)
					<-release
				}
				return time.Time{}
			},
		}, noLease(t))
		defer cancel()
		synctest.Wait()
		select {
		case <-inside:
		default:
			t.Fatal("WokenLoop had not entered its first pass")
		}
		signal(wake)
		close(release)
		testwait.Idle(t, time.Minute, "MinGap's 5 s gap, which holds the pass the wake earned to 5 s: a further pass that wake, or anything else, owed would start by 10 s, inside the minute")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 5*time.Second)
	})
}

// A wake already in the channel when the loop starts (a pglisten.Hub signals its wake after its
// LISTEN, so one usually is) earns a pass after the boot pass: the boot pass takes no wake, so it
// never serves one in place of the pass the wake is owed. The loop then rests, with no timer.
func TestAWakeWaitingAtBootEarnsAPassAfterTheBootPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		signal(wake)
		// rests holds, for each time the loop reported a rest, how many passes it had run.
		var rests []int
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake: wake,
			Pass: func(context.Context) time.Time { passes.record(); return time.Time{} },
			Waiting: func(_ time.Time, ok bool) {
				if !ok {
					rests = append(rests, len(passes.times()))
				}
			},
		}, noLease(t))
		time.Sleep(time.Hour)
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 0)
		if want := []int{2}; !slices.Equal(rests, want) {
			t.Fatalf("the loop reported a rest after %v passes, want once, after the boot pass and the wake's", rests)
		}
	})
}

// A due time a pass returns fires one pass, and only one: the next pass returns none.
func TestADueTimeAPassReturnsFiresOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		calls := 0
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			MinGap: 5 * time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				calls++
				if calls == 1 {
					return time.Now().Add(30 * time.Second)
				}
				return time.Time{}
			},
		}, noLease(t))
		testwait.Idle(t, time.Hour, "the 30 s due time the boot pass returns, and MinGap's 5 s gap after the pass it fires: a due timer that fired again would do so inside the hour")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 30*time.Second)
	})
}

// Each pass's due time replaces the one before: a pass woken before the first due time that
// returns a later one moves the timer there, and nothing fires at the first.
func TestALaterPassesDueTimeReplacesTheEarlierOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		calls := 0
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   wake,
			MinGap: time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				calls++
				switch calls {
				case 1:
					return time.Now().Add(30 * time.Second)
				case 2:
					return time.Now().Add(time.Minute)
				}
				return time.Time{}
			},
		}, noLease(t))
		synctest.Sleep(10 * time.Second)
		signal(wake)
		testwait.Idle(t, 2*time.Hour, "the boot pass's due time at 30 s, which the woken pass's at 70 s replaces, and MinGap's 1 s gap: a timer left at 30 s, or one armed again after the pass at 70 s, would fire inside the two hours")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 10*time.Second, 70*time.Second)
	})
}

// A due time sooner than MinGap after the pass that returned it waits out the gap: a pass asking
// to run again at once cannot make the loop poll faster than its gap.
func TestADueTimeWaitsOutTheMinimumGap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		calls := 0
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			MinGap: 5 * time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				calls++
				if calls < 3 {
					return time.Now().Add(time.Second)
				}
				return time.Time{}
			},
		}, noLease(t))
		testwait.Idle(t, time.Hour, "the due times 1 s after each of the first two passes, which MinGap's 5 s gap holds back to 5 s and 10 s: a due timer that fired inside its gap, or a fourth pass, would start inside the hour")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 5*time.Second, 10*time.Second)
	})
}

// With no MinGap a leased loop runs at most one pass at a time and owes at most one: five wakes
// during a pass of one second earn one pass, which starts as that pass ends, and a wake after both
// passes runs a pass at once. A lease no other process holds makes no retry, so Retry, ten seconds
// here, holds nothing, and a leased loop with no MinGap runs.
func TestWakesDuringAPassMakeOneOwedPassAtItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		lease := &fakeLease{}
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Lease: "legion-facts",
			Wake:  wake,
			Retry: 10 * time.Second,
			Pass: func(ctx context.Context) time.Time {
				passes.record()
				// The pass's own time on the bubble's clock, the row's subject, not a wait.
				_ = clock.Real().Sleep(ctx, time.Second)
				return time.Time{}
			},
		}, lease.exclusive)
		for range 5 {
			synctest.Sleep(150 * time.Millisecond)
			signal(wake)
		}
		synctest.Sleep(2500*time.Millisecond - time.Since(booted))
		signal(wake)
		testwait.Idle(t, time.Hour, "an owed pass's immediate timer (MinGap is zero) and Retry's 10 s plus up to a tenth, the timers the loop could arm with no due time: a fourth pass would start inside the hour")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, time.Second, 2500*time.Millisecond)
	})
}

// A Backoff's waits begin at First and double up to Max, and Reset begins them again at First:
// 250 ms doubling to the 10 s the Legion facts consumer retries a held-back event by at most.
func TestABackoffDoublesFromItsFirstWaitToItsMaxUntilReset(t *testing.T) {
	t.Parallel()
	b := duty.Backoff{First: 250 * time.Millisecond, Max: 10 * time.Second}
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
		4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	got := make([]time.Duration, len(want))
	for i := range got {
		got[i] = b.Next()
	}
	if !slices.Equal(got, want) {
		t.Errorf("the waits are %v, want %v", got, want)
	}
	b.Reset()
	if first := b.Next(); first != want[0] {
		t.Errorf("after Reset the wait is %v, want %v", first, want[0])
	}
}

// fakeLease is Exclusive's shape over a lease the test controls: it refuses the first refusals
// attempts, as a lease held by another process (or one that could not be taken) does, and runs the
// pass on every attempt after. It records each attempt's time, name, due time and period.
type fakeLease struct {
	mu       sync.Mutex
	refusals int
	attempts []time.Time
	names    []string
	dues     []time.Time
	periods  []time.Duration
}

func (f *fakeLease) exclusive(ctx context.Context, _ *slog.Logger, _ duty.Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	f.mu.Lock()
	f.attempts = append(f.attempts, time.Now())
	f.names = append(f.names, name)
	f.dues = append(f.dues, due)
	f.periods = append(f.periods, period)
	refused := len(f.attempts) <= f.refusals
	f.mu.Unlock()
	if refused {
		return false
	}
	pass(ctx)
	return true
}

// A pass refused its lease is retried every Retry, plus up to a tenth again, until a pass of its
// own runs, with no wake: the process holding the lease may have read before the change that woke
// this loop. Once it has run, the loop is idle again. Every attempt goes through the lease named
// for the loop, with no period and no due time.
//
//nolint:paralleltest // it fixes duty.JitterN (fixJitter), the package variable every jittered wait reads.
func TestARefusedLeaseIsRetriedUntilAPassOfItsOwnRuns(t *testing.T) {
	const retry = 2 * time.Second
	fixJitter(t, func(n time.Duration) time.Duration { return n - 1 })
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		lease := &fakeLease{refusals: 3}
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Lease: "suggestion-outcomes",
			Wake:  make(chan struct{}, 1),
			Retry: retry,
			Pass:  func(context.Context) time.Time { passes.record(); return time.Time{} },
		}, lease.exclusive)
		testwait.Idle(t, time.Hour, "the retry timer, Retry's 2 s plus up to a tenth after each refused attempt: a retry the loop armed after the pass that ran would attempt again inside the hour")
		stop(t, "WokenLoop", cancel, done)

		lease.mu.Lock()
		defer lease.mu.Unlock()
		if len(lease.attempts) != 4 {
			t.Fatalf("attempts = %d, want 3 refused and the one that ran", len(lease.attempts))
		}
		for i := 1; i < len(lease.attempts); i++ {
			if gap := lease.attempts[i].Sub(lease.attempts[i-1]); gap < retry || gap >= retry+retry/10 {
				t.Errorf("retry %d came %v after the refusal, want within [%v, %v)", i, gap, retry, retry+retry/10)
			}
		}
		for i := range lease.attempts {
			if lease.names[i] != "suggestion-outcomes" || lease.periods[i] != 0 || !lease.dues[i].IsZero() {
				t.Errorf("attempt %d took lease %q with period %v due %v, want suggestion-outcomes with neither", i+1, lease.names[i], lease.periods[i], lease.dues[i])
			}
		}
		wantPassesAt(t, &passes, booted, lease.attempts[3].Sub(booted))
	})
}

// Cancelling the context returns the loop at once from every wait: idle, a retry's wait, a gap's
// wait. A pass shutdown cut short reports it did not run, and the loop returns rather than
// retrying it.
func TestAWokenLoopReturnsAtOnceWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	returnsAtOnce := func(t *testing.T, cancel context.CancelFunc, done <-chan struct{}) {
		t.Helper()
		synctest.Wait()
		stop(t, "WokenLoop", cancel, done)
	}
	idlePass := func(context.Context) time.Time { return time.Time{} }

	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			cancel, done := runLoop(duty.WokenLoop{Wake: make(chan struct{}, 1), Pass: idlePass}, noLease(t))
			returnsAtOnce(t, cancel, done)
		})
	})
	t.Run("waiting to retry a refused lease", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			lease := &fakeLease{refusals: 1 << 30}
			cancel, done := runLoop(duty.WokenLoop{Lease: "l", Retry: time.Hour, Pass: idlePass}, lease.exclusive)
			returnsAtOnce(t, cancel, done)
		})
	})
	t.Run("waiting out the gap", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wake := make(chan struct{}, 1)
			cancel, done := runLoop(duty.WokenLoop{Wake: wake, MinGap: time.Hour, Pass: idlePass}, noLease(t))
			synctest.Wait()
			signal(wake)
			returnsAtOnce(t, cancel, done)
		})
	})
	t.Run("a pass cut short", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			attempts := 0
			cutShort := func(context.Context, *slog.Logger, duty.Leases, string, time.Time, time.Duration, func(context.Context)) bool {
				attempts++
				cancel()
				return false
			}
			loop := duty.WokenLoop{Lease: "l", Retry: time.Second, Pass: idlePass}
			loop.Run(ctx, cutShort)
			if attempts != 1 {
				t.Errorf("attempts = %d, want the one shutdown cut short", attempts)
			}
		})
	})
}

// A lease another session holds keeps both the boot attempt and a retry from running the pass.
// After that session gives the lease back, the next retry runs the pass without a wake.
func TestRunWokenRetriesALeaseHeldElsewhereUntilThePassRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := testwait.Context(t)
	const name = "reference-excerpts"

	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the other process's connection: %v", err)
	}
	defer holder.Release()
	var locked bool
	if err := holder.QueryRow(ctx, duty.TakeLease, duty.LeaseNamespace, name).Scan(&locked); err != nil || !locked {
		t.Fatalf("hold the lease: %v (%t)", err, locked)
	}

	ran := make(chan struct{}, 8)
	fake := clocktest.New(tickDue)
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunWoken(loopCtx, duty.WokenLoop{
			Lease:  name,
			Leases: leases,
			Wake:   make(chan struct{}, 1),
			Retry:  50 * time.Millisecond,
			Clock:  fake,
			Pass:   func(context.Context) time.Time { ran <- struct{}{}; return time.Time{} },
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the woken loop to return after cancellation", done)
	})

	retry := fake.AwaitArmed(t, "a retry after the held lease refused the boot attempt", 1)[0]
	select {
	case <-ran:
		t.Fatal("the boot attempt ran its pass while another session held the lease")
	default:
	}
	fake.Set(retry)
	retry = fake.AwaitArmed(t, "a second retry after the held lease refused the first retry", 1)[0]
	select {
	case <-ran:
		t.Fatal("the first retry ran its pass while another session held the lease")
	default:
	}
	var freed bool
	if err := holder.QueryRow(ctx, duty.FreeLease, duty.LeaseNamespace, name).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the lease go: %v (%t)", err, freed)
	}
	fake.Set(retry)
	testwait.Receive(t, "the woken pass after the lease was released", ran)
}

// A signal of the wake reaches the flagged wake only once every flag is set, so a pass that takes
// the flagged signal reads each flag set.
//
// Control: a forwarder that sets only the first flag fails it.
func TestFlagOnWakeSetsEveryFlagBeforeItSignals(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var first, second atomic.Bool
	wake := make(chan struct{}, 1)
	flagged := duty.FlagOnWake(ctx, wake, &first, &second)
	signal(wake)
	testwait.Receive(t, "the flagged wake after a signal", flagged)
	if !first.Load() || !second.Load() {
		t.Fatalf("the flagged wake was signalled with the flags %t and %t, want both set", first.Load(), second.Load())
	}
}

// Signals that arrive while nothing reads the flagged wake fold into one, as a pglisten.Hub wake's
// do: the flagged wake keeps a buffer of one and a send that never blocks. Once the one signal is
// read, the bubble waits for every goroutine to block (synctest.Wait), so a forwarder whose send
// blocked has delivered the signal it held, and the second read finds it.
//
// Control: a forwarder whose send blocks leaves a second signal, and the test fails there.
func TestFlagOnWakeFoldsSignalsIntoOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var flag atomic.Bool
		wake := make(chan struct{}, 1)
		flagged := duty.FlagOnWake(ctx, wake, &flag)
		for range 3 {
			signal(wake)
			synctest.Wait()
		}
		if held := len(flagged); held != 1 {
			t.Fatalf("after three signals nobody read, the flagged wake holds %d signals, want 1", held)
		}
		<-flagged
		synctest.Wait()
		select {
		case <-flagged:
			t.Fatal("the flagged wake held a second signal")
		default:
		}
	})
}

// A nil wake, which a loop that is not to be woken is given, answers nil: a WokenLoop on it runs at
// its start and at its due times alone, and no goroutine is started.
func TestFlagOnWakeOfANilWakeIsNil(t *testing.T) {
	t.Parallel()
	var flag atomic.Bool
	if flagged := duty.FlagOnWake(context.Background(), nil, &flag); flagged != nil {
		t.Fatalf("FlagOnWake of a nil wake answered %v, want nil", flagged)
	}
}
