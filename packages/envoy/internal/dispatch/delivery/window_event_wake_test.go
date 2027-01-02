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
func TestTheEvaluatorTakesAResultsChangeOnItsEventAlone(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Reconcile()
	h.Pass()
	count := func(what, query string) int {
		t.Helper()
		var n int
		if err := h.Store.Pool.QueryRow(testwait.Context(t), query).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return n
	}
	if n := count("the events", `select count(*) from events`); n != 0 {
		t.Fatalf("the log holds %d events before the result, want none, since each could wake the evaluator", n)
	}

	evaluatorClock := clocktest.New(time.Now())
	h.Evaluator.Clock = evaluatorClock
	gap := evaluatorClock.Now().Add(2 * time.Second)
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
	evaluatorClock.AwaitArmedWhere(t, "the evaluator to rest after its first pass, with no pass owed at its gap", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].After(gap)
	})

	h.Exec(`insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACME-1', 1, 'result.recorded', '{"kind":"system","id":"merge-window-test"}', '{"issue":"ACME-1"}', false)`)
	const waiting = `select count(*) from merge_window_dispatch_changes where issue = 'ACME-1' and kind = 'result'`
	if n := count("the result's changes", waiting); n != 1 {
		t.Fatalf("%d changes wait for the evaluator after the result, want one", n)
	}
	evaluatorClock.AwaitArmedAt(t, "the result's event to owe the evaluator a pass at its gap", gap)
	evaluatorClock.Set(gap)
	testwait.Until(t, "the evaluator's pass to take the result's change", func() (int, bool) {
		n := count("the result's changes", waiting)
		return n, n == 0
	})
}
