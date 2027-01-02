package delivery_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The read of the event log that finds a result's event wakes the evaluator, whose next pass takes the
// change off the journal's queue at the end of its gap. The wake here is the log's alone, so no
// notification reaches the evaluator, and the log is empty until the result, so nothing else signals it.
//
// An evaluator's first completed pass writes an event of its own on each project that names the repository
// (merge_window.stack_lending_changed), so that pass runs before a project names it.
func TestTheEvaluatorTakesAResultsChangeOnItsEventAlone(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Pass()
	h.Issue("ACME-1", "ACME", 1, "A")
	requireEmptyLog := func(when string) {
		t.Helper()
		var held string
		if err := h.Store.Pool.QueryRow(testwait.Context(t), `select coalesce(string_agg(type, ', ' order by id), '') from events`).Scan(&held); err != nil {
			t.Fatalf("read the event log %s: %v", when, err)
		}
		if held != "" {
			t.Fatalf("the log holds %s %s, want no event, since each could wake the evaluator", held, when)
		}
	}
	requireEmptyLog("before the evaluator runs")

	evaluatorClock := clocktest.New(time.Now())
	h.Evaluator.Clock = evaluatorClock
	start := evaluatorClock.Now()
	leases, err := h.Store.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For("merge-window")
	if err != nil {
		t.Fatal(err)
	}
	wake := hubtest.Wakes(t, h.Store, events.EventsChannel)[0]
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() { defer close(runDone); mergewindow.Run(ctx, h.Evaluator, lease, wake) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the evaluator's Run to return once its context ended", runDone)
	})
	evaluatorClock.AwaitArmedWhere(t, "the evaluator to wait only for its periodic pass", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].Equal(start.Add(mergewindow.PassInterval))
	})
	requireEmptyLog("before the result")

	h.Exec(`insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACME-1', 1, 'result.recorded', '{"kind":"system","id":"merge-window-test"}', '{"issue":"ACME-1"}', false)`)
	waiting := func() (n int) {
		t.Helper()
		if err := h.Store.Pool.QueryRow(testwait.Context(t), `select count(*) from merge_window_dispatch_changes
			where issue = 'ACME-1' and kind = 'result'`).Scan(&n); err != nil {
			t.Fatalf("count the result's changes: %v", err)
		}
		return n
	}
	if n := waiting(); n != 1 {
		t.Fatalf("%d changes wait for the evaluator after the result, want one", n)
	}
	gap := start.Add(2 * time.Second)
	evaluatorClock.AwaitArmedAt(t, "the result's event to owe the evaluator a pass at its gap", gap)
	evaluatorClock.Set(gap)
	testwait.Until(t, "the evaluator's pass to take the result's change", func() (int, bool) {
		n := waiting()
		return n, n == 0
	})
}
