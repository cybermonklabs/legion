package workflowstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func readReviewEvidence(ctx context.Context, q store.Queryer, repo, head string) (ReviewCIEvidence, error) {
	evidence, err := cievents.ReadEvidence(ctx, q, repo, head)
	return ReviewCIEvidence(evidence), err
}

func storeCheckRun(t *testing.T, pool *store.Pool, id int, repo, head, name, state, conclusion string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id,
			app_slug, check_suite_id, status, conclusion, html_url, first_stored_at,
			last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, 1, 'actions', 0, $5, $6, '', now(), now(), $1, 1, 'fixture')
		on conflict (check_run_id) do update set status = excluded.status, conclusion = excluded.conclusion
	`, id, repo, head, name, state, conclusion); err != nil {
		t.Fatal(err)
	}
}

// In each row a check is pending, or none is stored, both before and after the batch that is committed once the first statement
// that holds the row's words has its answer. A read of the runs, the statuses and the receipts in several statements finds every
// check ended. The transaction is read-only, so a review that settles fails on its write.
func TestAReviewWaitsWhileABatchOfResultsIsStoredDuringItsRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "example-org/source"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id int, head, state, conclusion string) {
		t.Helper()
		storeCheckRun(t, database.Pool, id, repo, head, "build", state, conclusion)
	}
	status := func(head, name, state string) {
		t.Helper()
		exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, first_stored_at,
				last_message_at, stream_seq, stream_epoch, delivery)
			values ($1, 1, $2, $3, 1, $4, now(), now(), now(), 1, 1, 'fixture')
			on conflict (lower(repo), head_sha, context) do update set state = excluded.state`, repo, head, name, state)
	}
	receipt := func(head, name string) {
		t.Helper()
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
				stream_epoch, raw_seq, received_at)
			values ($1, 1, $2, 'status', 0, $3, 0, $2, 1, 10, now())`, repo, head, name)
	}
	for _, row := range []struct {
		name, head, after string
		before, batch     func(head string)
	}{
		{
			"a status turns pending and its receipt is applied", "1111111111111111111111111111111111111111", "ci_receipt_uncovered",
			func(head string) {
				status(head, "ci/a", "pending")
				status(head, "ci/b", "success")
				receipt(head, "ci/b")
			},
			func(head string) {
				status(head, "ci/b", "pending")
				exec(`insert into applied_deliveries (delivery_id, effect) values ($1, 'ci_status')`, head)
				status(head, "ci/a", "success")
			},
		},
		{
			"a status turns pending and a newer receipt of the pending one arrives", "2222222222222222222222222222222222222222", "from ci_commit_statuses",
			func(head string) {
				status(head, "ci/a", "success")
				status(head, "ci/b", "pending")
			},
			func(head string) {
				status(head, "ci/a", "pending")
				receipt(head, "ci/b")
			},
		},
		{
			"a run is queued and the pending status succeeds", "3333333333333333333333333333333333333333", "from ci_check_runs",
			func(head string) {
				run(31, head, "completed", "success")
				status(head, "ci/a", "pending")
			},
			func(head string) {
				run(32, head, "queued", "")
				status(head, "ci/a", "success")
			},
		},
		{
			"the first suite and its run are stored", "4444444444444444444444444444444444444444", "from ci_check_runs",
			func(string) {},
			func(head string) {
				exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status,
						lists_pull_request, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
					values (41, 1, $1, $2, 1, 'actions', 'queued', true, now(), now(), now(), 1, 1, 'fixture')`, repo, head)
				run(41, head, "queued", "")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.before(row.head)
			w := TaskWorkflow{
				TaskWorkflow: report.TaskWorkflow{
					Issue: "LEG-1",
					Open:  true,
					Attempts: []TaskAttempt{{
						ID: "review-run", Current: true, Definition: report.AttemptPlanTask{Role: "reviewer"},
						Launches: []AttemptLaunch{{Number: 1, Session: "reviewer",
							Placement: &report.Placement{Repository: repo, PullRequest: 1, Revision: row.head}}},
						Report: &report.Receipt{ID: "0199a000-0000-7000-8000-000000000001", Issue: "LEG-1", Run: "review-run", Launch: 1, Session: "reviewer",
							Facts: report.Facts{Verdict: "pass", Commit: row.head}},
					}},
					PullRequests: []TaskPull{{Repository: repo, Number: 1, Head: row.head, State: "open"}},
				},
				byAttempt: map[string]taskAttemptState{"review-run": {decision: report.TaskWaiting}},
			}
			between := storetest.NewCommitBetweenReads(row.after)
			between.Arm(func() { row.batch(row.head) })
			options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}
			err := pgx.BeginTxFunc(t.Context(), storetest.TracedStore(t, database, between).Pool, options, func(tx pgx.Tx) error {
				_, err := w.SettleReviewChecks(t.Context(), tx, readReviewEvidence)
				return err
			})
			if err != nil {
				t.Errorf("the review does not wait: %v", err)
			}
			if !between.Fired() {
				t.Error("the read sent no statement with the row's words, so nothing was stored during it")
			}
		})
	}
}
