package redeliver_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const webhookRedeliveryLease = "webhook-redelivery"

func redeliverTestLeases(t *testing.T) duty.Leases {
	t.Helper()
	return storetest.Leases(t, storetest.Open(t).Pool)
}

func startSweep(t *testing.T, sweeper *redeliver.Sweeper, interval time.Duration, leases duty.Leases) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sweeper.Run(ctx, interval, leases)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		testwait.Receive(t, "the running sweep to return after cancellation", done)
	})
	t.Cleanup(stop)
	return stop
}

func captureDefaultLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buffer := &lockedBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(buffer, nil))
	return buffer
}

type countingGitHub struct{ calls atomic.Int64 }

func (g *countingGitHub) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	g.calls.Add(1)
	return githubapp.DeliveryPage{}, nil
}

func (g *countingGitHub) Redeliver(context.Context, int64) error {
	g.calls.Add(1)
	return nil
}

// The running sweep lists nothing while another caller - the other envoy-dispatch process's own
// sweep - holds the webhook-redelivery lease. The lease is not what makes a redelivery safe (the
// KV compare-and-set on each delivery's record is); it is what keeps N processes from spending N
// times the listing calls on one installation's rate limit for one result.
//
//nolint:paralleltest // it replaces the default logger (captureDefaultLogs), where the lease logs.
func TestARunningSweepWhoseLeaseIsHeldElsewhereListsNothing(t *testing.T) {
	leases := redeliverTestLeases(t)
	logs := captureDefaultLogs(t)
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(context.Background(), nil, leases, webhookRedeliveryLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other caller to take the webhook-redelivery lease", taken)

	github := &countingGitHub{}
	sweeper := &redeliver.Sweeper{GitHub: github, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stop := startSweep(t, sweeper, time.Hour, leases)
	testwait.Until(t, "the running sweep to report skipping the "+webhookRedeliveryLease+" lease", func() (*lockedBuffer, bool) {
		return logs, logs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease) > 0
	})
	stop()
	releaseHolder()
	if !testwait.Receive(t, "the other caller's pass to return", held) {
		t.Fatal("the other caller never held the lease, so the sweep was free to list")
	}
	if calls := github.calls.Load(); calls != 0 {
		t.Fatalf("the sweep made %d GitHub calls under a lease held elsewhere; want none", calls)
	}
}

type sweepEvents struct {
	mu     sync.Mutex
	events []string
}

func (e *sweepEvents) add(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, name)
}

// Write takes the sweep's log and records its summary line.
func (e *sweepEvents) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`msg="webhook redelivery sweep"`)) {
		e.add("end")
	}
	return len(p), nil
}

func (e *sweepEvents) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.events)
}

func (e *sweepEvents) count(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, event := range e.events {
		if event == name {
			n++
		}
	}
	return n
}

type recordingGitHub struct{ events *sweepEvents }

func (g recordingGitHub) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	g.events.add("list")
	return githubapp.DeliveryPage{}, nil
}

func (recordingGitHub) Redeliver(context.Context, int64) error { return nil }

var errNoStateInABubble = errors.New("the schedule's test opens no state")

const sweepTime = 10 * time.Second

type sweepLease struct {
	mu      sync.Mutex
	took    []time.Time
	gave    []time.Time
	names   []string
	dues    []time.Time
	periods []time.Duration
}

func (l *sweepLease) exclusive(ctx context.Context, _ *slog.Logger, _ duty.Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	l.mu.Lock()
	l.took = append(l.took, time.Now())
	l.names = append(l.names, name)
	l.dues = append(l.dues, due)
	l.periods = append(l.periods, period)
	l.mu.Unlock()
	pass(ctx)
	time.Sleep(sweepTime)
	l.mu.Lock()
	l.gave = append(l.gave, time.Now())
	l.mu.Unlock()
	return true
}

func (l *sweepLease) times() (took, gave []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.took), slices.Clone(l.gave)
}

type drawSequence struct {
	mu     sync.Mutex
	draws  []time.Duration
	fromNs []time.Duration
}

func (s *drawSequence) draw(n time.Duration) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	drawn := s.draws[len(s.fromNs)%len(s.draws)]
	s.fromNs = append(s.fromNs, n)
	return drawn
}

func (s *drawSequence) calls() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.fromNs)
}

// The running sweep sweeps at start and then waits the interval less up to a tenth of it after
// every sweep (duty.JitteredWithin), drawn afresh each time, so no wait is longer than the interval
// and two processes started together drift apart rather than reaching the lease in step for the
// life of both. With the draws fixed to a sequence that alternates between the smallest and the
// largest, each draw unlike the one before it, the first sweep is due the moment the loop starts,
// before any wait; the loop draws once after each sweep, from a tenth of the interval; and each
// later sweep is due, measured from the end of the sweep before it, after exactly the interval less
// the draw made after that sweep: its own draw and no other, more than 0.9 of an interval and at
// most one, a plain ticker's, the interval less the sweep's own time, being shorter than that. Each
// sweep hands duty.Exclusive a period of duty.LeasePeriod(interval), which every one of those waits
// is longer than, and the moment its timer fired as its due time, the moment duty.Exclusive
// buckets its period by.
//
// It runs on the fake clock of a synctest bubble, where those gaps are exact: measured against the
// wall clock they carried whatever the lease's own statements and a loaded runner's scheduler took
// between one sweep and the next, which no allowance bounds (run 41295911468 read 1.245970106s for
// a wait of 1.099999999s). The bubble's lease is this test's own; that a wait longer than the
// period always reaches the next period, which is what keeps a sweep from being skipped as served,
// is the row below against the real one.
//
//nolint:paralleltest // it writes the package variable jittered (redeliver.FixJitter), which every sweep loop draws its waits from.
func TestTheRunningSweepSweepsAtStartThenWaitsMoreThanNineTenthsAndAtMostOneInterval(t *testing.T) {
	const (
		interval = time.Minute
		tenth    = interval / 10
		sweeps   = 4
	)
	period := duty.LeasePeriod(interval)
	for _, tc := range []struct {
		name  string
		draws []time.Duration
	}{
		{name: "smallest draw first", draws: []time.Duration{0, tenth - 1, 1, tenth - 2}},
		{name: "largest draw first", draws: []time.Duration{tenth - 1, 0, tenth - 2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draws := &drawSequence{draws: tc.draws}
			redeliver.FixJitter(t, draws.draw)
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				lease := &sweepLease{}
				sweeper := &redeliver.Sweeper{
					Open:   func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNoStateInABubble },
					Logger: slog.New(slog.NewTextHandler(logs, nil)),
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				started := time.Now()
				go func() {
					defer close(done)
					sweeper.RunUnderLease(ctx, interval, lease.exclusive)
				}()
				fourthEnds := sweeps * sweepTime
				for _, drawn := range tc.draws[:sweeps-1] {
					fourthEnds += interval - drawn
				}
				time.Sleep(fourthEnds + interval/2)
				cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("RunUnderLease did not return after cancellation")
				}

				took, gave := lease.times()
				if len(took) < sweeps || len(gave) < sweeps {
					t.Fatalf("%d sweeps took the lease and %d gave it back in the time %d cycles of the loop take, want %d of each", len(took), len(gave), sweeps, sweeps)
				}
				if first := took[0].Sub(started); first != 0 {
					t.Errorf("the first sweep was due %v after the loop started, want at start, before any wait", first)
				}
				for index := 1; index < sweeps; index++ {
					wait := took[index].Sub(gave[index-1])
					if wait <= interval-tenth || wait > interval {
						t.Errorf("sweep %d was due %v after sweep %d ended, want within (%v, %v]", index+1, wait, index, interval-tenth, interval)
					}
					if want := interval - tc.draws[index-1]; wait != want {
						t.Errorf("sweep %d was due %v after sweep %d ended, want %v, the interval less the draw made after sweep %d", index+1, wait, index, want, index)
					}
				}
				if len(took) != sweeps {
					t.Errorf("%d sweeps in the time %d cycles of the loop take, want %d: the loop left less between two of them than it drew", len(took), sweeps, sweeps)
				}
				if calls := draws.calls(); !slices.Equal(calls, slices.Repeat([]time.Duration{tenth}, len(gave))) {
					t.Errorf("the loop drew from %v after %d sweeps ended, want one draw from %v after each", calls, len(gave), tenth)
				}
				if attempted := logs.count("webhook redelivery sweep failed"); attempted != len(gave) {
					t.Errorf("%d of the %d sweeps that ended ran a sweep, want all of them: the pass the loop runs under the lease is the sweep itself\n%s", attempted, len(gave), logs)
				}
				for index := range took {
					if lease.names[index] != webhookRedeliveryLease || lease.periods[index] != period {
						t.Errorf("sweep %d took lease %q for a period of %v, want %s for %v, duty.LeasePeriod of the interval %v", index+1, lease.names[index], lease.periods[index], webhookRedeliveryLease, period, interval)
					}
					if !lease.dues[index].Equal(took[index]) {
						t.Errorf("sweep %d was handed a due time of %v, want %v, the moment its timer fired", index+1, lease.dues[index].Sub(started), took[index].Sub(started))
					}
				}
			})
		})
	}
}

// No sweep of a lone process is refused as a period another pass has served. A sweep is skipped
// when duty_passes already records a pass in the period its due time falls in, and the loop's own
// waits must never land one there: each wait is longer than duty.LeasePeriod(interval), 0.9 of the
// interval, which is the period the sweep hands duty.Exclusive, so two sweeps are always in
// different periods however long a sweep or its lease took. This row runs the real sweep under the
// real lease - what the fake clock above models - at the largest draw, tenth - 1, a wait of 0.9 of
// an interval and a nanosecond: the shortest the loop ever leaves, a nanosecond longer than the
// period, and so the tightest case for the next period's boundary. It counts what came of each
// sweep and reads the order everything came in: each sweep listed and then ended, the loop asked
// for one wait after each sweep and before the next one listed, and the first sweep listed before
// any wait.
//
//nolint:paralleltest // it writes the package variable jittered (redeliver.FixJitter) and replaces the default logger (captureDefaultLogs).
func TestNoSweepOfALoneProcessIsSkippedAsAPeriodAlreadyServed(t *testing.T) {
	const sweeps = 4
	wait := duty.LeasePeriod(redeliver.Interval) + time.Nanosecond
	leases := redeliverTestLeases(t)
	logs := captureDefaultLogs(t)
	events := &sweepEvents{}
	redeliver.FixJitter(t, func(tenth time.Duration) time.Duration {
		events.add("wait")
		return tenth - 1
	})
	state := openState(t)
	due := time.Now().UTC().Truncate(redeliver.Interval)
	fake := clocktest.New(due)
	swept := &lockedBuffer{}
	sweeper := &redeliver.Sweeper{
		GitHub: recordingGitHub{events: events},
		Open:   func(context.Context) (bus.KeyValue, error) { return state, nil },
		Logger: slog.New(slog.NewTextHandler(io.MultiWriter(events, swept), nil)),
		Clock:  fake,
	}
	stop := startSweep(t, sweeper, redeliver.Interval, leases)
	for sweep := 1; sweep <= sweeps; sweep++ {
		testwait.Until(t, fmt.Sprintf("sweep %d to end", sweep), func() (string, bool) {
			if skipped := logs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease); skipped != 0 {
				t.Fatalf("sweep %d was skipped: a wait longer than the lease period should reach the next period\n%s", sweep, logs)
			}
			return fmt.Sprintf("events %q; lease log:\n%s; sweep log:\n%s", events.list(), logs, swept), events.count("end") >= sweep
		})
		if sweep < sweeps {
			due = due.Add(wait)
			fake.AwaitArmedAt(t, "the running sweep to arm the next wait", due)
			fake.Advance(wait)
		}
	}
	stop()

	for _, failure := range []string{"dispatch duty: take the lease", "dispatch duty: read the loop's last pass"} {
		if attempts := logs.count(failure, "lease="+webhookRedeliveryLease); attempts != 0 {
			t.Fatalf("%q for %d of the sweep's attempts:\n%s", failure, attempts, logs)
		}
	}
	if failed := swept.count("webhook redelivery sweep failed") - swept.count("webhook redelivery sweep failed", "context canceled"); failed != 0 {
		t.Fatalf("%d sweeps failed for something other than the shutdown:\n%s", failed, swept)
	}
	if skipped := logs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease); skipped != 0 {
		t.Errorf("%d sweeps were skipped, want none: a wait longer than the lease's period of 0.9 of an interval reaches the next period\n%s", skipped, logs)
	}
	var want []string
	for sweep := 1; sweep <= sweeps; sweep++ {
		if sweep > 1 {
			want = append(want, "wait")
		}
		want = append(want, "list", "end")
	}
	if got := events.list(); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("the running sweep did %q, want %q first", got, want)
	}
}
