//go:build testhooks

package docs

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testgate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// appendUnrelatedIssueEvent appends one non-ask event on issue so the event log advances by one id.
func appendUnrelatedIssueEvent(t *testing.T, database *store.Store, issue string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin unrelated event: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		t.Fatalf("lock issue %s: %v", issue, err)
	}
	appended, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &issue,
		Type:     "issue.updated",
		Actor:    catchUpAlice,
		Payload:  []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("append unrelated event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit unrelated event: %v", err)
	}
	return appended.ID
}

// A DecisionStep whose catch-up has read events through id 5 (caughtUpThrough == 5) keeps that
// high-water mark in memory. After the database empties events and restarts events_id_seq,
// ResetForTest restores NewDecisionStep's state so a reused id 2 carrying ask.answered is applied
// even when newer unrelated events push newest past id 5 (defeating catchUp's lazy newest < mark
// reset check). Negative control: no ResetForTest, and catch-up reads only ids 6 and 7, leaving
// the ask's node without the answer.
func TestDecisionStepResetForTestAppliesAReusedAskEvent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	ask, issue := seedCatchUpAsk(t, database, "RSET")
	step := NewDecisionStep(database, catchUpCommit, nil)

	// Advance the pre-reset event log to id 5 and let catch-up record caughtUpThrough = 5.
	for range 5 {
		appendUnrelatedIssueEvent(t, database, issue)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("pre-reset Tick: %v", err)
	}
	if step.caughtUpThrough != 5 {
		t.Fatalf("caughtUpThrough after pre-reset Tick = %d, want 5", step.caughtUpThrough)
	}
	genBefore := step.horizon.Generation()

	// Register another build so that even without ResetForTest's catchUpOwed = true, Tick still
	// enters catchUp — proving caughtUpThrough == 5 (not only catchUpOwed == false) would skip id 2.
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, heartbeat_at)
		values (gen_random_uuid(), 'other-build', now() + interval '1 hour')
	`); err != nil {
		t.Fatalf("register another build: %v", err)
	}

	// Empty the event log and restart its sequence as the reset hook does, then reset the step.
	for _, stmt := range []string{
		`delete from events`,
		`delete from event_horizon`,
		`alter sequence events_id_seq restart with 1`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("empty events (%s): %v", stmt, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update issues set last_seq = 0 where key = $1`, issue); err != nil {
		t.Fatalf("reset issue last_seq: %v", err)
	}
	if err := step.ResetForTest(ctx); err != nil {
		t.Fatalf("ResetForTest: %v", err)
	}
	// Write event 1 (unrelated), event 2 (ask.answered at reused id 2 <= old mark 5), and
	// unrelated events 3..7 (past old mark 5).
	if id := appendUnrelatedIssueEvent(t, database, issue); id != 1 {
		t.Fatalf("first post-reset event id = %d, want 1", id)
	}
	answered := answerAsThePreviousBuild(t, database, issue, ask, "yes")
	if answered != 2 {
		t.Fatalf("ask.answered event id = %d, want 2", answered)
	}
	for want := int64(3); want <= 7; want++ {
		if id := appendUnrelatedIssueEvent(t, database, issue); id != want {
			t.Fatalf("unrelated post-reset event id = %d, want %d", id, want)
		}
	}

	if err := step.Tick(ctx); err != nil {
		t.Fatalf("post-reset Tick: %v", err)
	}
	state, event := newestAnswerState(t, database, ask)
	if state != asks.StateAnswered || event != answered {
		t.Fatalf("ask node answer state = (%q, event %d), want (%q, event %d)", state, event, asks.StateAnswered, answered)
	}
	if genAfter := step.horizon.Generation(); genAfter <= genBefore {
		t.Fatalf("horizon generation after ResetForTest = %d, want > %d", genAfter, genBefore)
	}
}

// DecisionStep.Tick enters the process-wide test gate under the label "decision step" before
// probing or touching the database, so a closed gate holds it until Open.
func TestDecisionStepTickWaitsAtTheClosedGate(t *testing.T) {
	// Not parallel: it closes the process's one test gate (testgate.Close).
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	step := NewDecisionStep(database, catchUpCommit, nil)

	if err := testgate.Close(ctx); err != nil {
		t.Fatalf("testgate.Close: %v", err)
	}
	var openOnce sync.Once
	open := func() { openOnce.Do(testgate.Open) }
	t.Cleanup(open)

	done := make(chan error, 1)
	go func() {
		done <- step.Tick(ctx)
	}()
	testwait.Until(t, "DecisionStep.Tick to wait at the closed test gate", func() ([]string, bool) {
		waiters := testgate.Waiters()
		return waiters, slices.Contains(waiters, "decision step")
	})
	select {
	case err := <-done:
		t.Fatalf("Tick returned %v while the test gate was closed", err)
	default:
	}

	open()
	if err := testwait.Receive(t, "DecisionStep.Tick to finish after Open", done); err != nil {
		t.Fatalf("Tick after Open: %v", err)
	}
}
