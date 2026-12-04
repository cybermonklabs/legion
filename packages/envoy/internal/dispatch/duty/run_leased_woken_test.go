package duty_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// The rows below run the pass-paced loop inside a synctest bubble, through a gate of the test's
// own in place of Exclusive (RunLeasedAfterEachPassUnderGate), so its timers run on the bubble's
// clock and each tick's moment is exact.

// gatedTick is one call the loop made of its gate: when it came, and the due time and the period
// the loop handed it.
type gatedTick struct {
	at     time.Time
	due    time.Time
	period time.Duration
}

// tickGate is Exclusive's shape over a lease the test controls: it records each call and runs the
// pass unless refuse refuses that call, numbered from 1, as a lease another session holds does.
type tickGate struct {
	mu     sync.Mutex
	ticks  []gatedTick
	refuse func(call int) bool
}

func (g *tickGate) exclusive(ctx context.Context, _ *slog.Logger, _ duty.Leases, _ string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	g.mu.Lock()
	g.ticks = append(g.ticks, gatedTick{at: time.Now(), due: due, period: period})
	refused := g.refuse != nil && g.refuse(len(g.ticks))
	g.mu.Unlock()
	if refused {
		return false
	}
	pass(ctx)
	return true
}

func (g *tickGate) calls() []gatedTick {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.ticks)
}

// wantTicks fails unless the gate's calls are want, in order.
func wantTicks(t *testing.T, gate *tickGate, want ...gatedTick) {
	t.Helper()
	got := gate.calls()
	if len(got) != len(want) {
		t.Fatalf("the loop called its gate %d times (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if !got[i].at.Equal(want[i].at) || !got[i].due.Equal(want[i].due) || got[i].period != want[i].period {
			t.Errorf("gate call %d came at %v with due %v and period %v, want at %v with due %v and period %v",
				i+1, got[i].at, got[i].due, got[i].period, want[i].at, want[i].due, want[i].period)
		}
	}
}

// askPassNow sends one request on wake from a goroutine of its own, as a caller of the loop does,
// and answers a channel that closes once the loop has taken it and the channel its answer comes on.
func askPassNow(wake chan<- duty.PassNow) (taken <-chan struct{}, answer <-chan bool) {
	answered := make(chan bool, 1)
	took := make(chan struct{})
	go func() {
		wake <- answered
		close(took)
	}()
	return took, answered
}

// requireAnswer fails unless the request's answer has come, and is want.
func requireAnswer(t *testing.T, answer <-chan bool, want bool) {
	t.Helper()
	select {
	case ran := <-answer:
		if ran != want {
			t.Fatalf("the request was answered that its pass ran: %t, want %t", ran, want)
		}
	default:
		t.Fatal("the request had no answer once the loop was waiting again")
	}
}

// A request makes the pass-paced loop's next tick at once: through the gate with no due time and
// no period, as a woken loop's tick goes (RunWoken), so no period a tick served can refuse it, and
// with its pass handed a period of zero; the request is answered that the pass ran. The loop takes
// a request only once the pass it is running has returned, so its passes never overlap, whoever
// asked for one: a request sent while the tick at start is held is still waiting to be taken once
// every goroutine has blocked, and the woken pass begins after the held one ends. After the woken
// tick the loop waits what that pass asked for, and the timer's tick comes that wait later, with
// that wait as its period.
func TestARequestRunsThePassPacedLoopsNextTickAtOnceAndNeverBesideAPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const interval, step = time.Hour, 10 * time.Minute
		booted := time.Now()
		gate := &tickGate{}
		held := make(chan struct{})
		var mu sync.Mutex
		var passes []string
		wake := make(chan duty.PassNow)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			duty.RunLeasedAfterEachPassUnderGate(ctx, "block-index", interval, wake, gate.exclusive, func(_ context.Context, period time.Duration) time.Duration {
				mu.Lock()
				number := len(passes)/2 + 1
				passes = append(passes, fmt.Sprintf("pass %d began with period %v", number, period))
				mu.Unlock()
				if number == 1 {
					<-held
				}
				mu.Lock()
				passes = append(passes, fmt.Sprintf("pass %d ended", number))
				mu.Unlock()
				if number == 1 {
					return interval
				}
				return step
			})
		}()
		synctest.Wait()
		taken, answer := askPassNow(wake)
		synctest.Wait()
		select {
		case <-taken:
			t.Fatal("the loop took a request while its pass at start was still running")
		default:
		}
		close(held)
		synctest.Wait()
		requireAnswer(t, answer, true)
		time.Sleep(step)
		synctest.Wait()
		stop(t, "the pass-paced loop", cancel, done)

		mu.Lock()
		got := slices.Clone(passes)
		mu.Unlock()
		want := []string{
			"pass 1 began with period 1h0m0s", "pass 1 ended",
			"pass 2 began with period 0s", "pass 2 ended",
			"pass 3 began with period 10m0s", "pass 3 ended",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the passes ran as %q, want %q", got, want)
		}
		wantTicks(t, gate,
			gatedTick{at: booted, due: booted, period: interval},
			gatedTick{at: booted, period: 0},
			gatedTick{at: booted.Add(step), due: booted.Add(step), period: step})
	})
}

// A request whose tick the lease refuses, as one another session holds does, is answered that its
// pass did not run. The loop then waits the whole interval, as after any tick whose pass did not
// run, with the interval as the next tick's period: the wait the tick before the request asked
// for, which the request cut short, arms no tick of its own.
func TestARequestWhoseTickTheLeaseRefusesIsAnsweredThatItsPassDidNotRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const interval, step = time.Hour, 10 * time.Minute
		booted := time.Now()
		gate := &tickGate{refuse: func(call int) bool { return call == 2 }}
		var mu sync.Mutex
		var periods []time.Duration
		wake := make(chan duty.PassNow)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			duty.RunLeasedAfterEachPassUnderGate(ctx, "block-index", interval, wake, gate.exclusive, func(_ context.Context, period time.Duration) time.Duration {
				mu.Lock()
				periods = append(periods, period)
				mu.Unlock()
				return step
			})
		}()
		synctest.Wait()
		_, answer := askPassNow(wake)
		synctest.Wait()
		requireAnswer(t, answer, false)
		time.Sleep(interval)
		synctest.Wait()
		stop(t, "the pass-paced loop", cancel, done)

		mu.Lock()
		got := slices.Clone(periods)
		mu.Unlock()
		if want := []time.Duration{interval, interval}; !slices.Equal(got, want) {
			t.Errorf("the passes that ran were handed periods %v, want %v: the tick at start and the tick an interval after the refused request", got, want)
		}
		wantTicks(t, gate,
			gatedTick{at: booted, due: booted, period: interval},
			gatedTick{at: booted, period: 0},
			gatedTick{at: booted.Add(interval), due: booted.Add(interval), period: interval})
	})
}
