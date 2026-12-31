package redeliver_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the running sweep to return after cancellation", done)
		})
	}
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
	state := openState(t)
	sweeper := &redeliver.Sweeper{
		GitHub: github,
		Open:   func(context.Context) (envoybustest.KeyValue, error) { return state, nil },
		Logger: slog.New(slog.DiscardHandler),
	}
	stop := startSweep(t, sweeper, time.Hour, leases)
	line := testwait.Next(t, "the running sweep to try the "+webhookRedeliveryLease+" lease", logs.Stream(), func(line string) bool {
		return strings.Contains(line, " lease="+webhookRedeliveryLease+" ") || strings.HasSuffix(line, " lease="+webhookRedeliveryLease)
	})
	stop()
	releaseHolder()
	if !testwait.Receive(t, "the other caller's pass to return", held) {
		t.Fatal("the other caller never held the lease, so the sweep was free to list")
	}
	if calls := github.calls.Load(); calls != 0 {
		t.Fatalf("the sweep made %d GitHub calls under a lease held elsewhere; want none", calls)
	}
	if !strings.Contains(line, `msg="dispatch duty: leased pass skipped"`) {
		t.Fatalf("the running sweep did not report skipping the held %s lease:\n%s", webhookRedeliveryLease, logs)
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

type recordingGitHub struct{ events *sweepEvents }

func (g recordingGitHub) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	g.events.add("list")
	return githubapp.DeliveryPage{}, nil
}

func (recordingGitHub) Redeliver(context.Context, int64) error { return nil }

var errNoStateInABubble = errors.New("the schedule's test opens no state")

const sweepTime = 10 * time.Second

type sweepLease struct {
	sweep   func()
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
	l.sweep()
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
				lease := &sweepLease{sweep: func() { time.Sleep(sweepTime) }}
				sweeper := &redeliver.Sweeper{
					Open: func(context.Context) (envoybustest.KeyValue, error) {
						return envoybustest.KeyValue{}, errNoStateInABubble
					},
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

//nolint:paralleltest // it replaces the default logger (captureDefaultLogs), where the lease logs.
func TestAPassThatSpentItsRequestsIsFollowedAtOnceUnderTheLease(t *testing.T) {
	leases := redeliverTestLeases(t)
	logs := captureDefaultLogs(t)
	h := newHarnessWithoutRateStore(t)
	h.clock.Set(h.clock.Now().Truncate(redeliver.Interval))
	h.sweptUpToNow()
	for i := range 5 {
		h.due(fmt.Sprintf("guid-%d", i), "push", http.StatusServiceUnavailable, 0, time.Hour)
	}
	const pace = time.Minute
	sweeper := h.sweeper()
	sweeper.MaxRequests, sweeper.Pace = 2, pace
	start := h.clock.Now()
	stop := startSweep(t, sweeper, redeliver.Interval, leases)
	for request := 1; request <= 5; request++ {
		h.clock.AwaitArmedAt(t, fmt.Sprintf("the pause after request %d", request), h.clock.Now().Add(pace))
		if got := len(h.requests()); got != request {
			t.Fatalf("%s after the first request %d were sent, want %d: one each minute, across the passes", h.clock.Now().Sub(start), got, request)
		}
		h.clock.Advance(pace)
	}
	testwait.Next(t, "the third pass to end", h.logs.Stream(), func(line string) bool {
		return strings.Contains(line, `msg="webhook redelivery sweep"`) && strings.Contains(line, " capped=false")
	})
	h.clock.AwaitArmed(t, "the wait after a pass with requests to spare", 1)
	stop()
	if got := h.logs.count("webhook redelivery sweep", " capped=true"); got != 2 {
		t.Errorf("%d passes ended at their cap, want 2:\n%s", got, h.logs)
	}
	if skipped := logs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease); skipped != 0 {
		t.Errorf("%d passes were skipped, want none: each pass that spent its requests lasts longer than the lease's period\n%s", skipped, logs)
	}
}

func TestACappedPassWaitsAnIntervalWhereAnotherProcessTookTheLease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		listed func(*harness)
	}{
		{"after a pass that read the whole list", func(*harness) {}},
		{"after a pass whose listing failed", func(h *harness) { h.webhook.FailListingAfter(0, http.StatusBadGateway) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessWithoutRateStore(t)
			h.sweptUpToNow()
			for i := range 3 {
				h.due(fmt.Sprintf("guid-%d", i), "push", http.StatusServiceUnavailable, 0, time.Hour)
			}
			tc.listed(h)
			sweeper := h.sweeper()
			sweeper.MaxRequests = 1
			var tries atomic.Int64
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				sweeper.RunUnderLease(ctx, redeliver.Interval, func(ctx context.Context, _ *slog.Logger, _ duty.Leases, _ string, _ time.Time, _ time.Duration, pass func(context.Context)) bool {
					if tries.Add(1) == 2 {
						return false
					}
					pass(ctx)
					return true
				})
			}()
			h.clock.AwaitArmed(t, "the wait of the process that lost the lease", 1)
			if got, asked := tries.Load(), len(h.requests()); got != 2 || asked != 1 {
				t.Errorf("before its wait the process tried the lease %d times and sent %d requests, want 2 and 1: one capped pass, one try the other process won, then the wait", got, asked)
			}
			cancel()
			testwait.Receive(t, "the running sweep to return after cancellation", done)
		})
	}
}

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
		Open:   func(context.Context) (envoybustest.KeyValue, error) { return state, nil },
		Logger: slog.New(slog.NewTextHandler(io.MultiWriter(events, swept), nil)),
		Clock:  fake,
	}
	stop := startSweep(t, sweeper, redeliver.Interval, leases)
	for sweep := 1; sweep <= sweeps; sweep++ {
		due = due.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the running sweep to arm its wait after pass %d", sweep), due)
		if skipped := logs.count("dispatch duty: leased pass skipped", "lease="+webhookRedeliveryLease); skipped != 0 {
			t.Fatalf("sweep %d was skipped: a wait longer than the lease period should reach the next period\n%s", sweep, logs)
		}
		if completed := swept.count("webhook redelivery sweep"); completed != sweep {
			t.Fatalf("after sweep %d, got %d completed sweeps\nlease log:\n%s\nsweep log:\n%s", sweep, completed, logs, swept)
		}
		if sweep < sweeps {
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
	for range sweeps {
		want = append(want, "list", "end", "wait")
	}
	if got := events.list(); !slices.Equal(got, want) {
		t.Errorf("the running sweep did %q, want %q", got, want)
	}
}
