package cievents

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// After a suspension and a new activation, no head reads whole until a full backfill of the new
// activation records its completion (RecordFullBackfill): the lane's own gap, lane_not_backfilled,
// touches every name of a head the record read whole before, though no fact of the head changed.
// The record of the completion ends the gap, marks owed the check states of the issue that holds
// the head's open pull request, so the settler reads the head again, and leaves the merge window's
// view of the head, read before the completion, no longer current.
// Mutants: no gap after the new activation (the head reads whole; fails); the completion marks no
// issue owed (fails); the window's view stays current after the completion (fails).
func TestAReactivatedLaneReadsNoHeadWholeUntilItsFullBackfillIsRecorded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(93)
	w.issue("GVUP-93")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 93, $2, 'open', 'GVUP-93')`, testRepo, sha)
	statusAt(t, w.pool, sha, "ci/x", 930, time.Now().Add(time.Hour), 1)
	if head := laneHead(t, w.pool, sha); !head.Known || !head.Whole() {
		t.Fatalf("on the backfilled lane the head reads known %t with gaps %+v, want whole", head.Known, head.Missing)
	}

	if err := control(t, w.pool, contracts.LaneSuspend, 2, "pause", 2); err != nil {
		t.Fatal(err)
	}
	if err := control(t, w.pool, contracts.LaneActivate, 3, "again", 3); err != nil {
		t.Fatal(err)
	}
	notBackfilled := Gap{Reason: "lane_not_backfilled"}
	head := laneHead(t, w.pool, sha)
	if !slices.Equal(head.Missing, []Gap{notBackfilled}) {
		t.Errorf("after the new activation the head reads gaps %+v, want the lane's gap %+v alone", head.Missing, notBackfilled)
	}
	for _, name := range []string{"ci/x", "anything"} {
		if gap, touched := head.Touched(name); !touched || gap != notBackfilled {
			t.Errorf("after the new activation %s reads %+v (touched %t), want %+v", name, gap, touched, notBackfilled)
		}
	}

	w.exec(`insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, 93, $2, jsonb_build_object('evidence', to_jsonb(e)), '{}' from ci_window_evidence_stamp($1, $2) e`, testRepo, sha)
	viewCurrent := func() bool {
		t.Helper()
		var current bool
		if err := w.pool.QueryRow(t.Context(), `select ci_window_evidence_current(repo, head_sha, settlement)
			from pull_request_event_window_checks where head_sha = $1`, sha).Scan(&current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	if !viewCurrent() {
		t.Fatal("the merge window's view read after the new activation is not current before the backfill completes")
	}
	w.exec(`delete from check_states_owed`)
	w.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 3, now(), now())`, cievidence.NotificationsDurable, testEpoch)
	if err := RecordFullBackfill(t.Context(), w.pool, 3, cievidence.NotificationsDurable); err != nil {
		t.Fatalf("record the full backfill of activation 3: %v", err)
	}
	if head := laneHead(t, w.pool, sha); !head.Whole() {
		t.Errorf("after the full backfill of the new activation the head reads gaps %+v, want whole", head.Missing)
	}
	if got := w.owed("GVUP-93"); got == 0 {
		t.Errorf("after the full backfill GVUP-93 holds no mark, want its open head marked owed")
	}
	if viewCurrent() {
		t.Errorf("after the full backfill the merge window's view read before it is still current")
	}
}
