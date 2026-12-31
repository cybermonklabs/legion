//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnUndoThatChangesNothingWaitsBehindAFullQueue(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-full", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	limits := process.store.Pool.TurnLimits()
	limits.Requests = 1
	process.store.Pool.SetTurnLimitsForTest(limits)
	undo, undone := undoThatChangesNothing(t, process, issue)
	holder := process.sendHeld(t, turnComment(issue, "the comment that holds the issue"))
	filling := process.start(t, &turnCall{turnRequest: turnComment(issue, "the comment that fills the queue")})
	process.awaitPlaces(t, "the comment to wait", filling)
	waiting := process.run(t, "an undo that changes nothing", func(ctx context.Context) error { return undo(store.WithTurnRequest(ctx)) })
	if place := process.awaitPlaces(t, "the undo to wait with it", filling, waiting); place.InMemory != 2 {
		t.Errorf("behind a full queue the comment and the undo wait as %s, want both in memory", place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, filling, waiting, holder)
	undone(t)
}
