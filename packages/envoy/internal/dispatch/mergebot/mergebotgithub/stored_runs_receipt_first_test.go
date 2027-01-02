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

// The listener stores a receipt before it publishes the copy; main publishes its one receipt after the
// broker accepts the copy. So a first receipt alone (copy_seq 0) holds nothing in the stored runs, at
// any age: OwnCI answers from the record with no runs listing, on any number of asks, as main's does
// with no receipt. A receipt of an accepted copy that the intake has not applied holds the runs, as
// main's one receipt does, and OwnCI lists them on each ask, as main does, until the copy applies.
// The store is read as cmd/dispatch/merge_bot.go reads it (cievents.WorkflowRunsAt).
// Controls: the accepted copy's receipt holds the record and lists once on each ask (the hold check and
// the counter see it).
// Mutants: the view holds a first receipt (a listing on each ask; fails); a receipt of an accepted copy
// holds nothing (no listing for it; fails).
func TestAFirstReceiptAloneHoldsNoOwnCI(t *testing.T) {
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
	// receipt stores delivery's receipt row, stored received ago.
	receipt := func(delivery string, copySeq int64, received string, wantHeld bool) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			raw_stream, received_at, copy_seq)
			values ($1, 1, $2, 'workflow_run', 31, '', 3, $3, 700, 5, $4, now() - $6::interval, $5)`,
			repo, head, delivery, cievidence.CopiesStream, copySeq, received)
		if held := heldByAReceipt(t, pool, head); held != wantHeld {
			t.Fatalf("the receipt of %s holds its context in the record: %t, want %t", delivery, held, wantHeld)
		}
	}
	ask("control: with no receipt", 1, 0)
	receipt("first", 0, "0 seconds", false)
	ask("at a first receipt just stored", 3, 0)
	receipt("first-old", 0, "2 minutes", false)
	ask("at a first receipt two minutes old", 3, 0)
	exec(`delete from ci_receipt_debts where delivery_guid like 'first%'`)
	receipt("accepted", 9, "2 minutes", true)
	ask("control: while a receipt of an accepted copy that is not applied holds", 3, 1)
	exec(`insert into applied_deliveries (delivery_id, effect) values ('accepted', 'ci_workflow_run')`)
	ask("once the accepted copy is applied", 2, 0)
}

// The listener commits a delivery's first receipt (R1), then publishes the copy, then commits its
// receipt of the accepted copy (R2). Main publishes the copy first and its one receipt after the
// broker accepts it, where R2 stands. So between R1 and R2 neither record holds the runs, and OwnCI
// answers from the store in both arms, with the same requests by each credential, also where GitHub
// starts a re-run between two asks. From R2 (main's receipt in its arm) both hold the runs and list
// them from GitHub, and both answer the re-run unfinished.
// Controls: neither arm holds the record between the receipts, and both hold it after them; main's
// answer changes from passed to unfinished once its receipt holds (GitHub changed between the asks).
// Mutants: the view holds a first receipt (this release lists between the receipts where main does
// not; fails); a receipt of an accepted copy holds nothing (this release answers passed after R2 where
// main answers unfinished; fails).
func TestBetweenItsTwoReceiptsADeliveryReadsOwnCIAsMainDoes(t *testing.T) {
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
	compare := func(phase string, wantHeld bool) []mergebot.OwnCI {
		t.Helper()
		for name, arm := range map[string]arm{"this release": branch, "main": main} {
			if held := heldByAReceipt(t, arm.pool, sha); held != wantHeld {
				t.Fatalf("control: %s, %s's record holds a receipt's context: %t, want %t", phase, name, held, wantHeld)
			}
		}
		var answers []mergebot.OwnCI
		for _, step := range []string{"before the re-run", "after GitHub started the re-run"} {
			branch.rerun.Store(step != "before the re-run")
			main.rerun.Store(step != "before the re-run")
			got, want := branch.reads.OwnCI(t.Context(), repo, 7, sha, "main"), main.reads.OwnCI(t.Context(), repo, 7, sha, "main")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: OwnCI answered %+v, main %+v", phase, step, got, want)
			}
			if gotCounts, wantCounts := branch.counts.take(), main.counts.take(); !maps.Equal(gotCounts, wantCounts) {
				t.Errorf("%s, %s: OwnCI sent %v, main %v", phase, step, gotCounts, wantCounts)
			}
			answers = append(answers, want)
		}
		return answers
	}
	applyReceipts(t, branch.pool, []cievents.Raw{workflowRunReceipt(t, sha, run, "attempt-2", contracts.GitHubCIReceiptFirstForCopy, 30, 1)})
	between := compare("between the two receipts", false)
	applyReceipts(t, branch.pool, []cievents.Raw{workflowRunReceipt(t, sha, run, "attempt-2", contracts.GitHubCIAcceptedCopy, 30, 2)})
	applyReceipts(t, main.pool, []cievents.Raw{workflowRunReceipt(t, sha, run, "attempt-2", contracts.GitHubCIReceiptForCopy, 30, 1)})
	after := compare("after the receipt of the accepted copy", true)
	if between[1].State != mergebot.OwnCIPassed || after[1].State != mergebot.OwnCINotPassed || after[1].Why != mergebot.OwnCIUnfinished {
		t.Errorf("control: main answered %+v between the receipts and %+v after its receipt; want passed, then the re-run unfinished", between[1], after[1])
	}
}
