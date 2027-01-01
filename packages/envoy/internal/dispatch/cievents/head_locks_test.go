package cievents

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pullRequestsLockedAgainst(t *testing.T, pool *store.Pool, lock string) []int32 {
	t.Helper()
	var locked []int32
	if err := pool.QueryRow(t.Context(), `with free as materialized (
			select number from pull_request_heads `+lock+` skip locked
		), free_retained as materialized (
			select number from pull_request_item_heads `+lock+` skip locked
		)
		select coalesce(array_agg(number order by number), '{}') from (
			select number from pull_request_heads union select number from pull_request_item_heads
		) stored
		where number not in (select number from free union all select number from free_retained)`).Scan(&locked); err != nil {
		t.Fatalf("read the pull requests locked against %s: %v", lock, err)
	}
	return locked
}

func requireBatchLocks(t *testing.T, pool *store.Pool, registry *Registry, msgs []Message, parked string, want []int32) {
	t.Helper()
	ctx := t.Context()
	raws, batch := make([]Raw, len(msgs)), make([]decoded, len(msgs))
	for i, msg := range msgs {
		raws[i] = rawOf(t, msg)
		batch[i] = decodeRaw(raws[i])
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockBatch(ctx, tx, registry, batch); err != nil {
		t.Fatalf("lock the batch: %v", err)
	}
	if got := pullRequestsLockedAgainst(t, pool, "for update"); !slices.Equal(got, want) {
		t.Errorf("before its first CI row the batch locks the pull requests %v, want %v", got, want)
	}
	if got := pullRequestsLockedAgainst(t, pool, "for no key update"); len(got) != 0 {
		t.Errorf("the batch's locks hold off a write that moves no key of the pull requests %v, want none", got)
	}
	results, err := ApplyBatch(ctx, tx, registry, raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	for i, result := range results {
		if result.Parked != parked || result.Refused != "" {
			t.Errorf("message %d is parked %q and refused %q (%v), want parked %q", i, result.Parked, result.Refused, result.Err, parked)
		}
	}
	if got := pullRequestsLockedAgainst(t, pool, "for update"); !slices.Equal(got, want) {
		t.Errorf("once its CI rows are written the batch locks the pull requests %v, want %v and none its rows' stamps added", got, want)
	}
}

func TestABatchLocksThePullRequestsOfItsCIRowsBeforeItWritesThem(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const (
		oldName = "octo-org/old-name"
		newName = "octo-org/new-name"
		parent  = "upstream/octo-repo"
	)
	renamed, filled, spelled := newTestRun(9401), newTestRun(9403), newTestRun(9405)
	renamed.repo, filled.repo, spelled.repo = newName, newName, "Octo-Org/Spelled.git"
	renamedStored, filledStored := renamed, filled
	renamedStored.repo, renamedStored.sha = oldName, headSHA(3)
	filledStored.repo, filledStored.sha = oldName, ""
	insertRun(t, w.pool, renamedStored, 1)
	insertRun(t, w.pool, filledStored, 2)
	stored := testRun{id: 9500, suite: 9501, sha: headSHA(11), repo: testRepo}
	holdSuite(t, w.pool, stored)
	w.exec(`update ci_workflow_runs set head_sha = $2 where run_id = $1`, stored.suite+1, headSHA(15))
	insertJob(t, w.pool, 9503, 9504, 1, headSHA(13))

	w.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, 1, $2, 'closed')`, newName, renamed.sha)
	w.openHead(newName, 2, headSHA(99))
	w.formerHead(newName, 2, renamed.sha)
	w.openHead(oldName, 3, renamedStored.sha)
	w.openHead(oldName, 4, filled.sha)
	readThrough := `insert into pull_request_heads (repo, number, head_sha, state, read_via) values ($1, $2, $3, 'open', $4)`
	w.exec(readThrough, parent, 5, renamed.sha, "Octo-Org/New-Name")
	w.exec(readThrough, parent, 6, headSHA(98), "Octo-Org/New-Name")
	w.formerHead(parent, 6, renamed.sha)
	retained := `insert into pull_request_item_heads (repo, number, head_sha, read_via) values ($1, $2, $3, $4)`
	w.exec(retained, newName, 7, renamed.sha, "")
	w.exec(retained, parent, 8, renamed.sha, newName)
	w.exec(retained, "octo-org/spelled", 16, spelled.sha, "")
	w.exec(retained, parent, 17, spelled.sha, "octo-org/spelled")
	w.openHead(testRepo, 11, stored.sha)
	w.openHead(testRepo, 12, headSHA(12))
	w.openHead(testRepo, 13, headSHA(13))
	w.openHead("Octo-Org/Octo-Repo", 14, headSHA(14))
	w.openHead(testRepo, 15, headSHA(15))
	w.openHead(newName, 90, headSHA(97))
	w.openHead(parent, 91, renamed.sha)
	w.exec(retained, parent, 92, renamed.sha, "")
	w.exec(retained, "octo-org/spelled.git", 93, spelled.sha, "")
	w.exec(retained, parent, 94, spelled.sha, "octo-org/spelled.git")

	requireBatchLocks(t, w.pool, Default(), []Message{
		delivery(t, recorded(t, "completed", renamed, nil), 10),
		delivery(t, recorded(t, "completed", filled, nil), 11),
		newTestSuite(stored.suite, headSHA(90), 1, stamp(60)).delivery(t, 12),
		newTestAttempt(9600, 1, 9601, headSHA(12), stamp(1)).delivery(t, 13),
		jobDeliveryOf(t, 9503, 9504, 1, headSHA(91), "completed", stamp(1), 14),
		testStatus{headSHA(14), "ci/lint", "success", 1, stamp(1), nil}.delivery(t, 15),
		newTestAttempt(stored.suite+1, 1, stored.suite, headSHA(92), stamp(1)).delivery(t, 16),
		delivery(t, recorded(t, "completed", spelled, nil), 17),
	}, "", []int32{1, 2, 3, 4, 5, 6, 7, 8, 11, 12, 13, 14, 15, 16, 17})
}

func TestABatchWithNoHandlerLocksOnlyThePullRequestsOfTheReadsItRecords(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	delivered, answered := newTestRun(9701), newTestRun(9702)
	w.openHead(testRepo, 1, delivered.sha)
	w.openHead(testRepo, 2, answered.sha)
	requireBatchLocks(t, w.pool, NewRegistry(), []Message{
		delivery(t, recorded(t, "completed", delivered, nil), 10),
	}, ParkedNoHandler, nil)
	requireBatchLocks(t, w.pool, NewRegistry(), []Message{
		repairOf(t, readAnswer(answered, json.RawMessage(`{"id":9702}`), 9, at(9)), 11),
	}, ParkedNoHandler, []int32{2})
}
