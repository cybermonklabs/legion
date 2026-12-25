package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A hold a backfill puts on a head whose status list it cut changes what the head reads with no
// fact of the head, so it leaves the merge window's stored view of the head no longer current and
// marks owed the check states of the issue that holds the head open, as an applied fact does.
// Mutants: the hold leaves the view current (fails); the hold marks no issue owed (fails).
func TestACutHeadsHoldMakesItsWindowViewStaleAndMarksItsIssueOwed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(94)
	w.issue("GVUP-94")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 94, $2, 'open', 'GVUP-94')`, testRepo, sha)
	statusAt(t, w.pool, sha, "ci/x", 940, time.Now().Add(time.Hour), 1)
	w.exec(`insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, 94, $2, jsonb_build_object('evidence', to_jsonb(e)), '{}' from ci_window_evidence_stamp($1, $2) e`, testRepo, sha)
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
		t.Fatal("the merge window's view is not current before the hold")
	}
	w.exec(`delete from check_states_owed`)
	var generation int64
	if err := w.pool.QueryRow(t.Context(), `select max(generation) from ci_lane_controls where op = 'activate'`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if err := HoldHead(t.Context(), w.pool, HeadHold{Activation: generation, Repo: testRepo, SHA: sha, Kind: contracts.GithubStatusKind,
		Cause: "backfill:status_list:test", StreamEpoch: testEpoch, StreamSeq: 1}); err != nil {
		t.Fatalf("hold the cut head: %v", err)
	}
	if head := laneHead(t, w.pool, sha); head.Whole() {
		t.Errorf("the held head reads whole, want it held")
	}
	if viewCurrent() {
		t.Errorf("after the hold the merge window's view of the head is still current")
	}
	if got := w.owed("GVUP-94"); got == 0 {
		t.Errorf("after the hold GVUP-94 holds no mark, want its open head marked owed")
	}
}
