package mergebotgithub_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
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

// The listener stores a receipt before it publishes the copy, and within 11 seconds the receipt of the
// accepted copy or a withdrawal. In its first minute in the record a first receipt with no accepted
// copy (copy_seq 0) holds the stored runs as main's one receipt holds them at the same position of the
// receipt stream, so OwnCI lists the runs from GitHub on each ask there, as main's does. After that
// minute its listener is known to have ended between its two receipts, where main stores no receipt, so
// the stored runs answer past it, as main's do: OwnCI lists nothing from GitHub for it, on any number
// of asks. A later first receipt at the head holds for its own first minute. A receipt of an accepted
// copy that the intake has not applied holds the runs at any age, as main's one receipt does, and OwnCI
// lists them on each ask, as main does, until the copy applies.
// The store is read as cmd/dispatch/merge_bot.go reads it (cievents.WorkflowRunsAt).
// Controls: the stuck head reads held in the record at every step (the check selection holds the
// context); the accepted copy's receipt lists once on each ask (the counter sees each listing).
// Mutants: the stored runs hold at a first receipt at any age (a listing on each ask after its minute;
// fails); they hold at no first receipt (no listing in its first minute; fails); a receipt of an
// accepted copy ends its hold after a minute (no listing for the old one; fails).
func TestAFirstReceiptHoldsOwnCIOnlyInItsFirstMinuteInTheRecord(t *testing.T) {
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
	// receipt stores delivery's receipt row, the intake having stored its newest first receipt stored
	// ago (first_receipt_stored_at).
	receipt := func(delivery string, copySeq int64, stored string) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			raw_stream, received_at, copy_seq, first_receipt_stored_at)
			values ($1, 1, $2, 'workflow_run', 31, '', 3, $3, 700, 5, $4, now(), $5, now() - $6::interval)`,
			repo, head, delivery, cievidence.CopiesStream, copySeq, stored)
		if !heldByAReceipt(t, pool, head) {
			t.Fatalf("control: the receipt of %s does not hold its context in the record", delivery)
		}
	}
	aged := func(delivery string) {
		t.Helper()
		exec(`update ci_receipt_debts set first_receipt_stored_at = now() - interval '2 minutes' where delivery_guid = $1`, delivery)
		if !heldByAReceipt(t, pool, head) {
			t.Fatalf("control: after its first minute the receipt of %s does not hold its context in the record", delivery)
		}
	}
	ask("control: with no receipt", 1, 0)
	receipt("stuck", 0, "0 seconds")
	ask("in a first receipt's first minute in the record", 3, 1)
	aged("stuck")
	ask("after the stuck first receipt's first minute", 6, 0)
	receipt("stuck-later", 0, "0 seconds")
	ask("in the first minute of a later first receipt at the head", 2, 1)
	aged("stuck-later")
	ask("after the later first receipt's first minute", 3, 0)
	exec(`delete from ci_receipt_debts where delivery_guid like 'stuck%'`)
	receipt("accepted", 9, "2 minutes")
	ask("control: while a receipt of an accepted copy that is not applied holds, two minutes old", 3, 1)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('accepted', 'ci_workflow_run')`)
	ask("once the accepted copy is applied", 2, 0)
}

// The listener commits a delivery's first receipt (R1) in one batch of the receipt intake and its
// receipt of the accepted copy (R2) in the next. Between the two, the store holds the run's attempt 1,
// passed. Main stores its one receipt where R1 stands in the receipt stream, and it holds the runs
// there, so OwnCI lists the runs from GitHub on each ask. This release's R1 holds the runs the same way
// in its first minute in the record: on each ask OwnCI answers as main does, with the same requests by
// each credential, also where GitHub starts a re-run between two asks (attempt 1 passed, then attempt 2
// in progress) and no receipt or copy has applied since.
// Controls: main's answer changes from passed to unfinished (GitHub changed between the asks); each
// arm's receipt holds the record.
// Mutants: first receipts hold nothing in the stored runs (this release answers passed from the store
// on the second ask where main answers unfinished; fails); the reads keep an answer of a held head
// (the second ask answers passed with no listing; fails).
func TestBetweenItsTwoReceiptsADeliveryHoldsOwnCIWhereMainsReceiptDoes(t *testing.T) {
	t.Parallel()
	const run int64 = 61
	sha := fmt.Sprintf("%040x", 0xbead01)
	type arm struct {
		pool   *store.Pool
		reads  mergebotgithub.Reads
		counts *requestCounts
		rerun  *atomic.Bool
	}
	newArm := func() arm {
		counts, rerun := &requestCounts{}, &atomic.Bool{}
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
				if rerun.Load() {
					_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":%d,"run_attempt":2,"head_sha":%q,"event":"pull_request",`+
						`"path":".github/workflows/ci.yaml","head_branch":"feature","status":"in_progress",`+
						`"created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:50:00Z","updated_at":"2026-12-07T09:51:00Z"}]}`, run, sha)
					return
				}
				_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":%d,"run_attempt":1,"head_sha":%q,"event":"pull_request",`+
					`"path":".github/workflows/ci.yaml","head_branch":"feature","status":"completed","conclusion":"success",`+
					`"created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:10:00Z","updated_at":"2026-12-07T09:20:00Z"}]}`, run, sha)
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
		return arm{pool: pool, counts: counts, rerun: rerun, reads: mergebotgithub.New(client).WithStoredRuns(func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error) {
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
	var answers []mergebot.OwnCI
	for _, step := range []string{"before the re-run", "after GitHub started the re-run"} {
		if step != "before the re-run" {
			branch.rerun.Store(true)
			main.rerun.Store(true)
		}
		got, want := branch.reads.OwnCI(t.Context(), repo, 7, sha, "main"), main.reads.OwnCI(t.Context(), repo, 7, sha, "main")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, between the two receipts OwnCI answered %+v, main %+v", step, got, want)
		}
		if gotCounts, wantCounts := branch.counts.take(), main.counts.take(); !maps.Equal(gotCounts, wantCounts) {
			t.Errorf("%s, between the two receipts OwnCI sent %v, main %v", step, gotCounts, wantCounts)
		}
		answers = append(answers, want)
	}
	if answers[0].State != mergebot.OwnCIPassed || answers[1].State != mergebot.OwnCINotPassed || answers[1].Why != mergebot.OwnCIUnfinished {
		t.Errorf("control: main answered %+v, then %+v; want passed, then the re-run unfinished", answers[0], answers[1])
	}
}
