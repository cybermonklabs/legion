package cievents

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdRows(t *testing.T, pool *store.Pool, sha string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_lane_head_holds where head_sha = $1`, sha).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// A backfill's hold and its cover are of the lane's latest activation alone. HoldHead for an
// activation the lane's latest control is not, after a suspension and a later activation or while
// the lane is suspended, writes no hold and answers an error, so the run that began on that
// activation stops before it publishes; HoldHead for the latest activation holds the head. A cover
// naming an activation a later one followed records no cover of the head, though its read began
// after the activation it names.
//
// Mutants (each fails): a hold written for the activation it names, whatever the latest control; a
// cover recorded for any activation its read began after.
func TestAHoldOrACoverOfAnActivationNoLongerTheLatestWritesNothing(t *testing.T) {
	pool, _ := bareTestPool(t)
	activateBackfilled(t, pool, 1, "first", 1)
	if err := control(t, pool, contracts.LaneSuspend, 2, "pause", 2); err != nil {
		t.Fatal(err)
	}
	activateBackfilled(t, pool, 3, "again", 3)
	stale, latest, suspended := headSHA(91), headSHA(92), headSHA(93)
	hold := func(activation int64, sha, kind, cause string) error {
		return HoldHead(t.Context(), pool, HeadHold{Activation: activation, Repo: testRepo, SHA: sha, Kind: kind, Cause: cause,
			StreamEpoch: testEpoch, StreamSeq: 10})
	}
	if err := hold(1, stale, contracts.GithubCheckRun, "backfill:reading:stale"); err == nil {
		t.Errorf("a hold of activation 1 after activation 3 answered no error, want one that stops the run")
	}
	if rows := holdRows(t, pool, stale); rows != 0 {
		t.Errorf("a hold of activation 1 after activation 3 wrote %d holds, want none", rows)
	}
	if err := hold(3, latest, contracts.GithubCheckRun, "backfill:reading:latest"); err != nil {
		t.Fatalf("a hold of activation 3, the latest: %v", err)
	}
	if rows := holdRows(t, pool, latest); rows != 1 || !headHeld(t, pool, latest) {
		t.Errorf("a hold of activation 3, the latest, wrote %d holds and the head reads %v, want one hold and the head held",
			rows, reasonsAt(t, pool, latest))
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into applied_deliveries (delivery_id, effect) values ('answer-1', 'ci_commit_status')`)
	if _, err := applyCover(t, pool, coverOf(t, stale, 1, testEpoch, 50, true, []string{"answer-1"}, 60)); err != nil {
		t.Fatalf("a cover naming activation 1, read after it: %v", err)
	}
	var covers int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_lane_covers where head_sha = $1`, stale).Scan(&covers); err != nil {
		t.Fatal(err)
	}
	if covers != 0 {
		t.Errorf("a cover naming activation 1 after activation 3 recorded %d covers, want none", covers)
	}

	if err := control(t, pool, contracts.LaneSuspend, 4, "pause-again", 4); err != nil {
		t.Fatal(err)
	}
	if err := hold(3, suspended, contracts.GithubStatusKind, "backfill:status_list:suspended"); err == nil {
		t.Errorf("a hold of activation 3 while the lane is suspended answered no error, want one that stops the run")
	}
	if rows := holdRows(t, pool, suspended); rows != 0 {
		t.Errorf("a hold of activation 3 while the lane is suspended wrote %d holds, want none", rows)
	}
}
