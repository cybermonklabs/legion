package mergebotgithub_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener stores a receipt before it publishes the copy. Where the broker never accepts that copy,
// main stores no receipt, so main's stored runs stay whole and OwnCI reads no GitHub. This release keeps
// the first receipt (copy_seq 0) in ci_receipt_uncovered, as main's one receipt at that position of the
// receipt stream holds the head, until the receipt intake has applied a receipt published more than a
// minute after it, or for 72 hours (contracts.GitHubCIReceiptTTL) on a stream that carries no later receipt.
// This is the named limit of the failure path: while the receipt holds, the stored runs of its head are
// not whole, so each OwnCI of the head lists the runs from GitHub with the bot's installation token, as
// main does for a head whose record is not whole. The reads stop once a receipt a minute later is applied,
// when the 72 hours end, and when the copy is applied. The store is read as cmd/dispatch/merge_bot.go reads
// it (cievents.WorkflowRunsAt).
// Control: with no receipt, OwnCI takes the stored runs and lists nothing.
// Mutants: the hold ignores the receipt intake (a listing after a receipt 61 seconds later; fails); the
// receipt holds at any age (a listing after the 72 hours; fails); a receipt with no accepted copy holds
// nothing (no listing while it holds; fails); an applied copy leaves the receipt held (a listing after the
// copy applies; fails).
func TestAFirstReceiptWithNoAcceptedCopyListsRunsFromGitHubUntilItsHoldEnds(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', 700, 0, 'lane-control:1:event-fed', '{}', true, now())`)
	for _, attempt := range []struct {
		n                int
		conclusion       string
		started, updated string
	}{{1, "failure", "50 minutes", "40 minutes"}, {2, "success", "30 minutes", "20 minutes"}} {
		exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values (31, $1, 831, $2, $3, $4, 'pull_request', 'feature', 'completed', $5, now() - $6::interval, now() - $7::interval,
				now() - $7::interval, now() - $7::interval, now() - $7::interval, now() - $7::interval, $8, 700, $9)`,
			attempt.n, repo, head, mergebotgithub.CIWorkflow, attempt.conclusion, attempt.started, attempt.updated,
			int64(attempt.n), fmt.Sprintf("run-31-%d", attempt.n))
	}
	var counts runReads
	reads := runsGitHub(t, &counts).WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
		return cievents.WorkflowRunsAt(ctx, pool, repo, sha, mergebotgithub.CIWorkflow, event)
	})
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 31}
	ask := func(step string, wantListings int32) {
		t.Helper()
		for call := range 2 {
			if got := reads.OwnCI(t.Context(), repo, 7, head, "main"); !reflect.DeepEqual(got, passed) {
				t.Errorf("%s, call %d: OwnCI answered %+v, want %+v", step, call+1, got, passed)
			}
			if listings := counts.listings.Swap(0); listings != wantListings {
				t.Errorf("%s, call %d: OwnCI sent %d runs listings to GitHub, want %d", step, call+1, listings, wantListings)
			}
		}
	}
	ask("control: with no receipt", 0)
	exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
		raw_stream, received_at, copy_seq) values ($1, 1, $2, 'workflow_run', 31, '', 3, 'never-accepted', 700, 5, $3, now(), 0)`,
		repo, head, cievidence.CopiesStream)
	ask("while the first receipt of a copy the broker never accepted holds", 1)
	intake := func(after string) {
		t.Helper()
		exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at,
				applied_receipt_published_at)
			select $1, 0, 900, 1, at, now(), at
			from (select (select received_at from ci_receipt_debts where delivery_guid = 'never-accepted') + $2::interval as at) published
			on conflict (durable, worker) do update set last_applied_published_at = excluded.last_applied_published_at,
				applied_receipt_published_at = excluded.applied_receipt_published_at`,
			cievidence.ReceiptsDurable, after)
	}
	intake("59 seconds")
	ask("once the receipt intake applied a receipt published 59 seconds after the first receipt", 1)
	intake("61 seconds")
	ask("once the receipt intake applied a receipt published 61 seconds after the first receipt", 0)
	exec(`delete from ci_event_positions where durable = $1`, cievidence.ReceiptsDurable)
	ask("control: on a receipt stream with no later receipt", 1)
	exec(`update ci_receipt_debts set received_at = $1 where delivery_guid = 'never-accepted'`, time.Now().Add(-contracts.GitHubCIReceiptTTL-time.Minute))
	ask("once the first receipt is 72 hours old on a receipt stream with no later receipt", 0)
	exec(`update ci_receipt_debts set received_at = now() where delivery_guid = 'never-accepted'`)
	ask("control: once the first receipt is young again", 1)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('never-accepted', 'ci_workflow_run')`)
	ask("once the copy is applied", 0)
}
