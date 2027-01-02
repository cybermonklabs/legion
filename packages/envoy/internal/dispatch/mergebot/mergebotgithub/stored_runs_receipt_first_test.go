package mergebotgithub_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// storeWholeRuns writes, at sha in repo, the two attempts of run (a failure, then a success) that
// ci.yaml's pull_request event started, as the CI intake stores them, under an activated lane that
// serves: cievents.WorkflowRunsAt answers them whole.
func storeWholeRuns(t *testing.T, pool *store.Pool, sha string, run int64, lane bool) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	if lane {
		exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
			values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', 700, 0, 'lane-control:1:event-fed', '{}', true, now())`)
	}
	for _, attempt := range []struct {
		n                int
		conclusion       string
		started, updated string
	}{{1, "failure", "50 minutes", "40 minutes"}, {2, "success", "30 minutes", "20 minutes"}} {
		exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1::bigint, $2, $1::bigint + 800, $3, $4, $5, 'pull_request', 'feature', 'completed', $6, now() - $7::interval, now() - $8::interval,
				now() - $8::interval, now() - $8::interval, now() - $8::interval, now() - $8::interval, $9, 700, $10)`,
			run, attempt.n, repo, sha, mergebotgithub.CIWorkflow, attempt.conclusion, attempt.started, attempt.updated,
			run*10+int64(attempt.n), fmt.Sprintf("run-%d-%d-%s", run, attempt.n, sha[:8]))
	}
}

// heldByAReceipt is whether the CI record holds a context of sha unread for an uncovered receipt
// (cievents.GapCICopyNotApplied), as the check selection reads it.
func heldByAReceipt(t *testing.T, pool *store.Pool, sha string) bool {
	t.Helper()
	heads, err := cievents.ReadHeads(t.Context(), pool, []cievents.HeadRef{{Repo: repo, SHA: sha}})
	if err != nil {
		t.Fatalf("read the record of %s: %v", sha, err)
	}
	return slices.ContainsFunc(heads[0].Missing, func(gap cievents.Gap) bool { return gap.Reason == cievents.GapCICopyNotApplied })
}

// The listener stores a receipt before it publishes the copy. Main stores its one receipt only once
// the broker accepts the copy, so a first receipt with no accepted copy (copy_seq 0) stands where main
// holds nothing. A stuck one, whose listener ended between its two receipts or whose withdrawal was
// not stored, holds its context in the check selection until its hold ends (the minute rule, 72 hours),
// but the stored runs answer past it, as main's do: OwnCI lists nothing from GitHub for it, on no
// number of passes, and a later first receipt at the head changes nothing (at most one listing per
// stuck head, here none). A receipt of an accepted copy that the intake has not applied holds the runs
// as main's one receipt does, and OwnCI lists them on each ask, as main does, until the copy applies.
// The store is read as cmd/dispatch/merge_bot.go reads it (cievents.WorkflowRunsAt).
// Controls: the stuck head reads held in the record (the receipt holds); the accepted copy's receipt
// lists once on each ask (the counter sees each listing).
// Mutant: a first receipt holds the stored runs (workflowRunsAtOwed counts copy_seq 0; a listing on
// each ask of the stuck head; fails).
func TestAStuckFirstReceiptSendsOwnCINoRequestOnAnyPass(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	storeWholeRuns(t, pool, head, 31, true)
	var counts runReads
	reads := runsGitHub(t, &counts).WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
		return cievents.WorkflowRunsAt(ctx, pool, repo, sha, mergebotgithub.CIWorkflow, event)
	})
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 31}
	ask := func(step string, passes int, wantListings int32) {
		t.Helper()
		for pass := range passes {
			if got := reads.OwnCI(t.Context(), repo, 7, head, "main"); !reflect.DeepEqual(got, passed) {
				t.Errorf("%s, pass %d: OwnCI answered %+v, want %+v", step, pass+1, got, passed)
			}
			if listings := counts.listings.Swap(0); listings != wantListings {
				t.Errorf("%s, pass %d: OwnCI sent %d runs listings to GitHub, want %d", step, pass+1, listings, wantListings)
			}
		}
	}
	firstReceipt := func(delivery string, copySeq int64) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			raw_stream, received_at, copy_seq) values ($1, 1, $2, 'workflow_run', 31, '', 3, $3, 700, 5, $4, now(), $5)`,
			repo, head, delivery, cievidence.CopiesStream, copySeq)
	}
	ask("control: with no receipt", 1, 0)
	firstReceipt("stuck", 0)
	if !heldByAReceipt(t, pool, head) {
		t.Fatal("control: the stuck first receipt does not hold its context in the record")
	}
	ask("while a stuck first receipt holds", 6, 0)
	firstReceipt("stuck-later", 0)
	ask("after a later first receipt at the head", 3, 0)
	exec(`delete from ci_receipt_debts where delivery_guid like 'stuck%'`)
	firstReceipt("accepted", 9)
	ask("control: while a receipt of an accepted copy that is not applied holds", 3, 1)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('accepted', 'ci_workflow_run')`)
	ask("once the accepted copy is applied", 2, 0)
}
