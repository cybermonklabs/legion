package mergebotgithub_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// The listener stores a receipt before it publishes the copy. A first receipt with no accepted copy
// (copy_seq 0) holds the stored runs as main's one receipt holds them at the same position of the
// receipt stream, so OwnCI lists the runs from GitHub there, as main's does. A stuck one, whose listener
// ended between its two receipts or whose withdrawal was not stored, stands until its hold ends (the
// minute rule, the prune at 72 hours), so the reads keep GitHub's answer of a head that only first
// receipts hold under the head's evidence generation: a stuck head costs OwnCI one listing on any number
// of asks, and a receipt or a copy that changes the head (cievents.MarkOwed raises the generation) costs
// one more. A receipt of an accepted copy that the intake has not applied holds the runs as main's one
// receipt does, and OwnCI lists them on each ask, as main does, until the copy applies.
// The store is read as cmd/dispatch/merge_bot.go reads it (cievents.WorkflowRunsAt).
// Controls: the stuck head reads held in the record (the receipt holds); the accepted copy's receipt
// lists once on each ask (the counter sees each listing).
// Mutants: the reads keep no answer of a held head (a listing on each ask of the stuck head; fails);
// the kept answer's key ignores the generation (no listing after the head changed; fails); first
// receipts hold nothing in the stored runs (no listing while the stuck receipt holds; fails).
func TestAStuckFirstReceiptCostsOwnCIOneListingUntilTheHeadChanges(t *testing.T) {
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
		}
		if listings := counts.listings.Swap(0); listings != wantListings {
			t.Errorf("%s: OwnCI sent %d runs listings to GitHub over %d asks, want %d", step, listings, passes, wantListings)
		}
	}
	// changed commits what the receipt intake commits with a receipt or a copy that changes the head.
	changed := func() {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := cievents.MarkOwed(t.Context(), tx, []cievents.Applied{{Repo: repo, SHA: head, Changed: true}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	firstReceipt := func(delivery string, copySeq int64) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			raw_stream, received_at, copy_seq) values ($1, 1, $2, 'workflow_run', 31, '', 3, $3, 700, 5, $4, now(), $5)`,
			repo, head, delivery, cievidence.CopiesStream, copySeq)
		changed()
	}
	ask("control: with no receipt", 1, 0)
	firstReceipt("stuck", 0)
	if !heldByAReceipt(t, pool, head) {
		t.Fatal("control: the stuck first receipt does not hold its context in the record")
	}
	ask("while a stuck first receipt holds", 6, 1)
	firstReceipt("stuck-later", 0)
	ask("after a later first receipt at the head", 3, 1)
	changed()
	ask("after a copy changed the head", 3, 1)
	ask("with the head unchanged since", 3, 0)
	exec(`delete from ci_receipt_debts where delivery_guid like 'stuck%'`)
	firstReceipt("accepted", 9)
	ask("control: while a receipt of an accepted copy that is not applied holds", 3, 3)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('accepted', 'ci_workflow_run')`)
	ask("once the accepted copy is applied", 2, 0)
}

// The listener commits a delivery's first receipt (R1) in one batch of the receipt intake and its
// receipt of the accepted copy (R2) in the next. Between the two, the store holds the run's attempt 1,
// passed, and GitHub lists attempt 2, in progress: the delivery is of attempt 2. Main stores its one
// receipt where R1 stands in the receipt stream, and it holds the runs there, so OwnCI lists the runs
// from GitHub and answers unfinished. This release's R1 holds the runs the same way: OwnCI answers
// unfinished, as main does, with the same requests by each credential (one listing; no jobs read).
// Controls: main's answer is unfinished (the store alone would answer passed); each arm's receipt holds
// the record.
// Mutant: first receipts hold nothing in the stored runs (this release answers passed from the store
// with a jobs read where main answers unfinished; fails).
func TestBetweenItsTwoReceiptsADeliveryHoldsOwnCIWhereMainsReceiptDoes(t *testing.T) {
	t.Parallel()
	const run int64 = 61
	sha := fmt.Sprintf("%040x", 0xbead01)
	type arm struct {
		pool   *store.Pool
		reads  mergebotgithub.Reads
		counts *requestCounts
	}
	newArm := func() arm {
		counts := &requestCounts{}
		pool := storetest.Open(t).Pool
		if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
			values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', 700, 0, 'lane-control:1:event-fed', '{}', true, now())`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, status, conclusion,
			run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1::bigint, 1, $1::bigint + 800, $2, $3, $4, 'pull_request', 'feature', 'completed', 'success', now() - interval '50 minutes',
				now() - interval '40 minutes', now() - interval '40 minutes', now() - interval '40 minutes', now() - interval '40 minutes',
				now() - interval '40 minutes', 1, 700, 'run-61-1')`, run, repo, sha, mergebotgithub.CIWorkflow); err != nil {
			t.Fatal(err)
		}
		client := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/")
			if path == "workflows/ci.yaml/runs" && r.URL.Query().Get("head_sha") == sha && r.URL.Query().Get("event") == "pull_request" {
				_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":%d,"run_attempt":2,"head_sha":%q,"event":"pull_request",`+
					`"path":".github/workflows/ci.yaml","head_branch":"feature","status":"in_progress",`+
					`"created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:50:00Z","updated_at":"2026-12-07T09:51:00Z"}]}`, run, sha)
				return
			}
			if path == fmt.Sprintf("runs/%d/attempts/1/jobs", run) {
				_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"name":%q,"head_sha":%q,"run_attempt":1,"status":"completed","conclusion":"success",`+
					`"check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/6101","steps":[{"name":"Set up job","status":"completed","conclusion":"success"}]}]}`,
					mergebot.CICheck, sha)
				return
			}
			t.Errorf("unexpected read %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}, githubapp.WithHTTPClient(&http.Client{Transport: counts}))
		return arm{pool: pool, counts: counts, reads: mergebotgithub.New(client).WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
			return cievents.WorkflowRunsAt(ctx, pool, repo, sha, mergebotgithub.CIWorkflow, event)
		})}
	}
	branch, main := newArm(), newArm()
	for name, arm := range map[string]arm{"this release": branch, "main": main} {
		if got := arm.reads.OwnCI(t.Context(), repo, 7, sha, "main"); got.State != mergebot.OwnCIPassed {
			t.Fatalf("control: with no receipt, %s's store answers %+v, want passed", name, got)
		}
		arm.counts.take()
	}
	applyReceipts(t, branch.pool, []cievents.Raw{workflowRunReceipt(t, sha, run, "attempt-2", contracts.GitHubCIReceiptFirstForCopy, 30, 1)})
	applyReceipts(t, main.pool, []cievents.Raw{workflowRunReceipt(t, sha, run, "attempt-2", contracts.GitHubCIReceiptForCopy, 31, 1)})
	for name, arm := range map[string]arm{"this release": branch, "main": main} {
		if !heldByAReceipt(t, arm.pool, sha) {
			t.Fatalf("control: %s's receipt does not hold the record", name)
		}
	}
	got, want := branch.reads.OwnCI(t.Context(), repo, 7, sha, "main"), main.reads.OwnCI(t.Context(), repo, 7, sha, "main")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("between the two receipts OwnCI answered %+v, main %+v", got, want)
	}
	if want.State != mergebot.OwnCINotPassed || want.Why != mergebot.OwnCIUnfinished {
		t.Errorf("control: main answered %+v, want the run unfinished", want)
	}
	if gotCounts, wantCounts := branch.counts.take(), main.counts.take(); !maps.Equal(gotCounts, wantCounts) {
		t.Errorf("between the two receipts OwnCI sent %v, main %v", gotCounts, wantCounts)
	}
}
