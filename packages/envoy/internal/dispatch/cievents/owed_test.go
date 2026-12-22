package cievents

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// laneOwed applies the lane control c at seq as a batch of the intake or the replayer does: the
// handler, then MarkOwed of what it applied, in one transaction.
func laneOwed(t *testing.T, pool *store.Pool, c contracts.CILaneControl, seq uint64) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	applied, err := LaneControlHandler().Apply(t.Context(), tx, controlMessage(t, c, seq))
	if err != nil {
		t.Fatalf("apply the lane control %+v: %v", c, err)
	}
	if err := MarkOwed(t.Context(), tx, []Applied{applied}); err != nil {
		t.Fatalf("mark what the lane control %+v changed: %v", c, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A lane control that applies decides whether any head reads whole: a suspension starts the lane's
// own gap of every name (GapLaneSuspended) and an activation ends it, though no fact of any head
// changes. MarkOwed then marks owed every issue that holds an open pull request, whatever its head,
// as an intake's take-over does, so the settler reads each head's record again; a repeat of the
// same control applies nothing and marks nothing.
//
// Mutant: MarkOwed reads no lane change (the issue is unmarked after the suspension; fails).
func TestALaneControlMarksEveryOpenHeadOwed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.issue("GVUP-91")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 91, $2, 'open', 'GVUP-91')`, testRepo, headSHA(91))
	suspend := contracts.CILaneControl{Op: contracts.LaneSuspend, Generation: 2, ID: "pause"}
	laneOwed(t, w.pool, suspend, 20)
	if got := w.owed("GVUP-91"); got == 0 {
		t.Fatalf("after the suspension GVUP-91 holds no mark, want its open head marked owed")
	}
	w.exec(`delete from check_states_owed`)
	laneOwed(t, w.pool, suspend, 21)
	if got := w.owed("GVUP-91"); got != 0 {
		t.Errorf("a repeat of the suspension left GVUP-91 %d marks, want none", got)
	}
	laneOwed(t, w.pool, contracts.CILaneControl{Op: contracts.LaneActivate, Generation: 3, ID: "again", Evidence: laneEvidence()}, 22)
	if got := w.owed("GVUP-91"); got == 0 {
		t.Errorf("after the activation GVUP-91 holds no mark, want its open head marked owed")
	}
}
