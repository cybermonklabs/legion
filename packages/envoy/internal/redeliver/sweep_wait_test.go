package redeliver_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// errNoStateInABubble is what the sweeper's Open answers inside the synctest bubbles below, so the
// sweeps there reach neither NATS nor GitHub. A bubble's clock advances only while every goroutine
// in it is durably blocked, which a goroutine waiting on a socket never is, so a round trip out of
// the bubble would hold that clock for as long as the wire took - and nats.go waits for its reply
// on a channel it makes on the caller's goroutine, inside the bubble, which the connection's
// response subscription then answers on from outside it: not a panic a test could read, but the
// runtime's fatal "send on synctest channel from outside bubble" (nats.go createNewRequestAndSend
// and respHandler, runtime/chan.go chansend). Open is the first thing every sweep does
// (openState), so the moment it is called is the moment the loop starts a sweep. What a sweep does
// is sweep_test.go's.
var errNoStateInABubble = errors.New("the schedule's test opens no state")

// Where an event never arrives, the listener's own timer brings the record up to date, the webhook
// redelivery with a sweep after two minutes: cmd/listener runs the sweep as
// sweeper.Run(ctx, redeliver.Interval). This drives that loop on a synctest fake clock for twenty
// intervals, with an Open that records when each sweep started and opens nothing, and measures the
// wait between sweeps: no wait may be longer than redeliver.Interval, whatever the jitter draws.
// The control fixes the draw to zero, which makes every wait the interval itself; the loop's own
// draw is the random one a deployment makes; and the largest draw fixes it at the top of its range,
// which gives the shortest wait the loop leaves, and gave the longest, just under 1.1 intervals,
// where the draw was added to the interval.
//
// It names nothing but redeliver.FixJitter, Sweeper.Run, Sweeper.Open and redeliver.Interval, so
// the same file runs against a build whose waits overran the interval and shows the overrun there.
//
//nolint:paralleltest // its rows write the package variable jittered (redeliver.FixJitter), which every sweep loop draws its waits from.
func TestTheSweepWaitsAtMostTwoMinutesBetweenSweeps(t *testing.T) {
	for _, tc := range []struct {
		name string
		// draw fixes the jitter's draw for its bound; nil keeps the loop's own.
		draw func(n time.Duration) time.Duration
	}{
		{"control_no_jitter", func(time.Duration) time.Duration { return 0 }},
		{"the_loops_own_draw", nil},
		{"largest_draw", func(n time.Duration) time.Duration { return n - 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.draw != nil {
				redeliver.FixJitter(t, tc.draw)
			}
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var starts []time.Time
				sweeper := &redeliver.Sweeper{
					Open: func(context.Context) (bus.KeyValue, error) {
						mu.Lock()
						defer mu.Unlock()
						starts = append(starts, time.Now())
						return bus.KeyValue{}, errNoStateInABubble
					},
					Logger: slog.New(slog.DiscardHandler),
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					sweeper.Run(ctx, redeliver.Interval)
				}()
				// Advance the bubble's clock to exercise the loop for twenty intervals.
				synctest.Sleep(20 * redeliver.Interval)
				cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("Run did not return after cancellation")
				}

				mu.Lock()
				defer mu.Unlock()
				if len(starts) < 10 {
					t.Fatalf("sweeps started in twenty intervals = %d, want at least 10", len(starts))
				}
				var longest time.Duration
				late := 0
				for i := 1; i < len(starts); i++ {
					gap := starts[i].Sub(starts[i-1])
					longest = max(longest, gap)
					if gap > redeliver.Interval {
						late++
					}
				}
				t.Logf("stated wait %v; sweeps started %d; waits longer than stated %d of %d; longest wait %v",
					redeliver.Interval, len(starts), late, len(starts)-1, longest)
				if late > 0 {
					t.Errorf("%d of %d waits between sweeps were longer than the stated %v, the longest %v",
						late, len(starts)-1, redeliver.Interval, longest)
				}
			})
		})
	}
}

// sweepTime stands for a real sweep's own time inside the bubble - the listing and the records it
// writes - so a loop that ticked on a fixed cadence rather than waiting after each sweep would show
// it missing from the gap.
const sweepTime = 10 * time.Second

// timedSweeps is an Open in the sweeper's shape that records the fake clock when each sweep
// started and when it ended, and spends sweepTime in between, a sweep's own time, before it
// answers errNoStateInABubble, which ends the sweep.
type timedSweeps struct {
	mu    sync.Mutex
	began []time.Time
	ended []time.Time
}

func (s *timedSweeps) open(context.Context) (bus.KeyValue, error) {
	s.mu.Lock()
	s.began = append(s.began, time.Now())
	s.mu.Unlock()
	// Advance the bubble's clock by the time a real sweep would spend.
	time.Sleep(sweepTime)
	s.mu.Lock()
	s.ended = append(s.ended, time.Now())
	s.mu.Unlock()
	return bus.KeyValue{}, errNoStateInABubble
}

// times answers when each sweep started and when it ended.
func (s *timedSweeps) times() (began, ended []time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.began), slices.Clone(s.ended)
}

// drawSequence hands the loop's jitter draws out of draws in turn, one per call, and records the
// tenth of the interval each call drew from. Each draw differs from the one before it, so a loop
// that drew once and reused that draw, or waited out one draw after another sweep's, shows a wait
// that is not its own draw.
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

// calls answers the tenth of the interval each draw was made from, in the order they were made.
func (s *drawSequence) calls() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.fromNs)
}

// The running sweep sweeps at start and then waits the interval less up to a tenth of it after
// every sweep (jittered), drawn afresh each time, so no wait is longer than the interval and two
// processes started together, as a rollout of the listener makes for a moment, drift apart rather
// than listing in step. With the draws fixed to a sequence that alternates between the smallest and
// the largest, each draw unlike the one before it, the first sweep starts the moment the loop
// starts, before any wait; the loop draws once after each sweep, from a tenth of the interval; and
// each later sweep starts, measured from the end of the sweep before it, after exactly the interval
// less the draw made after that sweep: its own draw and no other, more than 0.9 of an interval and
// at most one, a plain ticker's, the interval less the sweep's own time, being shorter than that.
// That wait is longer than the nine tenths of a backoff after which a delivery's next request is
// due (decide), so the sweep that many intervals on always finds it due.
//
// It runs on the fake clock of a synctest bubble, where those gaps are exact: measured against the
// wall clock they carried whatever a loaded runner's scheduler took between one sweep and the
// next, which no allowance bounds.
//
//nolint:paralleltest // it writes the package variable jittered (redeliver.FixJitter), which every sweep loop draws its waits from.
func TestTheRunningSweepSweepsAtStartThenWaitsMoreThanNineTenthsAndAtMostOneInterval(t *testing.T) {
	const (
		interval = time.Minute
		tenth    = interval / 10
		sweeps   = 4
	)
	for _, tc := range []struct {
		name  string
		draws []time.Duration // one per sweep, the draw made after it
	}{
		{name: "smallest draw first", draws: []time.Duration{0, tenth - 1, 1, tenth - 2}},
		{name: "largest draw first", draws: []time.Duration{tenth - 1, 0, tenth - 2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draws := &drawSequence{draws: tc.draws}
			redeliver.FixJitter(t, draws.draw)
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				timed := &timedSweeps{}
				sweeper := &redeliver.Sweeper{
					Open:   timed.open,
					Logger: slog.New(slog.NewTextHandler(logs, nil)),
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				started := time.Now()
				go func() {
					defer close(done)
					sweeper.Run(ctx, interval)
				}()
				// The fourth sweep ends after four sweeps' time and the three waits between
				// them; the fifth starts more than 0.9 of an interval later, so half of one
				// after the fourth ends is after the fourth sweep and before the fifth. Only
				// the bubble's clock moves during the sleep.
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
					t.Fatal("Run did not return after cancellation")
				}

				began, ended := timed.times()
				if len(began) < sweeps || len(ended) < sweeps {
					t.Fatalf("%d sweeps started and %d ended in the time %d cycles of the loop take, want %d of each", len(began), len(ended), sweeps, sweeps)
				}
				if first := began[0].Sub(started); first != 0 {
					t.Errorf("the first sweep started %v after the loop started, want at start, before any wait", first)
				}
				for index := 1; index < sweeps; index++ {
					wait := began[index].Sub(ended[index-1])
					if wait <= interval-tenth || wait > interval {
						t.Errorf("sweep %d started %v after sweep %d ended, want within (%v, %v]", index+1, wait, index, interval-tenth, interval)
					}
					if want := interval - tc.draws[index-1]; wait != want {
						t.Errorf("sweep %d started %v after sweep %d ended, want %v, the interval less the draw made after sweep %d", index+1, wait, index, want, index)
					}
				}
				if len(began) != sweeps {
					t.Errorf("%d sweeps in the time %d cycles of the loop take, want %d: the loop left less between two of them than it drew", len(began), sweeps, sweeps)
				}
				if calls := draws.calls(); !slices.Equal(calls, slices.Repeat([]time.Duration{tenth}, len(ended))) {
					t.Errorf("the loop drew from %v after %d sweeps ended, want one draw from %v after each", calls, len(ended), tenth)
				}
				if attempted := logs.count("webhook redelivery sweep failed"); attempted != len(ended) {
					t.Errorf("%d of the %d sweeps that ended logged their line, want all of them: each turn of the loop is a sweep and its line (sweepAndReport)\n%s", attempted, len(ended), logs)
				}
			})
		})
	}
}
