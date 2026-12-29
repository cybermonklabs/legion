package cievents

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A batch's lock of the check runs it applies waits for a run's row past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a batch ahead that shares the run holds its row through its whole apply
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCheckRunLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	run := newTestRun(9301)
	insertRun(t, database.Pool, run, 1)
	insertJob(t, database.Pool, run.id, run.suite+1, 1, run.sha)
	holdSuite(t, database.Pool, run)
	applyEach(t, database.Pool, testStatus{run.sha, "ci/wait", "success", 1, stamp(1), nil}.delivery(t, 1))
	rows := func(ctx context.Context, tx pgx.Tx) error { return lockCheckRunRows(ctx, tx, []int64{run.id}) }
	jobRows := func(ctx context.Context, tx pgx.Tx) error { return lockWorkflowJobRows(ctx, tx, []int64{run.id}) }
	suiteRows := func(ctx context.Context, tx pgx.Tx) error { return lockCheckSuiteRows(ctx, tx, []int64{run.suite}) }
	attemptRows := func(ctx context.Context, tx pgx.Tx) error {
		return lockWorkflowRunRows(ctx, tx, []int64{run.suite + 1}, []int64{1})
	}
	statusRows := func(ctx context.Context, tx pgx.Tx) error {
		return lockStatusRows(ctx, tx, []string{run.repo}, []string{run.sha}, []string{"ci/wait"})
	}
	receiptObject := func(ctx context.Context, tx pgx.Tx) error { return lockReceiptObject(ctx, tx, "ci-loss:1:wait") }
	heldHead := func(table string, number int) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from `+table+` where repo = $1 and number = $2 for update`, run.repo, number)
			return err
		}
	}
	heldCommit := func(sha string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into pull_request_item_heads (repo, number, head_sha) values ($1, 95, $2)`, run.repo, sha)
			return err
		}
	}
	headRows := func(sha string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			var named ciRows
			named.add(contracts.GithubStatusKind, 0, run.repo, sha)
			return lockHeadRows(ctx, tx, named)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state) values ($1, 93, $2, 'open')`,
		run.repo, headSHA(93)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_item_heads (repo, number, head_sha) values ($1, 94, $2)`,
		run.repo, headSHA(94)); err != nil {
		t.Fatal(err)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a batch's check runs (lockCheckRunRows)", Hold: rows, Wait: rows},
		{Name: "a batch's workflow jobs (lockWorkflowJobRows)", Hold: jobRows, Wait: jobRows},
		{Name: "a batch's check suites (lockCheckSuiteRows)", Hold: suiteRows, Wait: suiteRows},
		{Name: "a batch's workflow-run attempts (lockWorkflowRunRows)", Hold: attemptRows, Wait: attemptRows},
		{Name: "a batch's status contexts (lockStatusRows)", Hold: statusRows, Wait: statusRows},
		{Name: "the lane's controls (lockLaneControls)", Hold: lockLaneControls, Wait: lockLaneControls},
		{Name: "a receipt object's claim (lockReceiptObject)", Hold: receiptObject, Wait: receiptObject},
		{Name: "a batch's pull request heads (lockHeadRows)", Hold: heldHead("pull_request_heads", 93), Wait: headRows(headSHA(93))},
		{Name: "a batch's commit that a first head brings (lockHeadRows)", Hold: heldCommit(headSHA(95)), Wait: headRows(headSHA(95))},
		{Name: "a batch's retained heads (lockHeadRows)", Hold: heldHead("pull_request_item_heads", 94), Wait: headRows(headSHA(94))},
	})
}
