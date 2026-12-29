package delivery

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a delivery request writer takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.QueueLockWait): the deploy, the intake line, the head write,
// the write of a merged head's kept CI runs, a settlement holding a pull request's facts row
// ahead, a base move's mark of a repository's merge-window base, a readiness write of a commit's
// check runs, or a write of a repository's readiness policy holds it to its commit, and a
// readiness read waits behind that policy write (storetest.RequireLockWaitsPastTheRolesDefault).
// The park takes the link read's lock of each pull request it parks, the same lock a head write
// of that pull request takes, so a park waits behind a head write. A write of a delivery takes
// the rows of the pull request's head, item, merge groups, stagings and runs one table after another, so it waits for a
// holder of each.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_window_facts (repo, number, head_sha) values ('example/wait', 7, 'head-7')`); err != nil {
		t.Fatalf("seed the facts row the facts lock holds: %v", err)
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state) values ('example/wait', 9, 'head-9', 'merged')`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ('example/wait', 9, 'Waited for', 'https://github.com/example/wait/pull/9', 'octocat', now())`,
		`insert into pull_request_items (repo, number) values ('example/wait', 9) on conflict do nothing`,
		`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ('example/wait', 90, 'pr_checks', 9, 'head-9', now(), now(), 'https://github.com/example/wait/actions/runs/90')`,
		`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('example/wait', 'group-9', 'gh-readonly-queue/main/pr-9-base', 'base')`,
		`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
			values ('example/wait', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":9,"lower":[]}]', '[]', 'staging-9', now())`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the rows that a write of a delivery locks: %v", err)
		}
	}
	heldRow := func(table, column string, value any) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			held, err := tx.Exec(ctx, `select 1 from `+table+` where repo = 'example/wait' and `+column+` = $1 for update`, value)
			if err == nil && held.RowsAffected() != 1 {
				err = fmt.Errorf("the test holds %d rows of %s, want 1", held.RowsAffected(), table)
			}
			return err
		}
	}
	aheadOfDelivery := func(ctx context.Context, tx pgx.Tx) error {
		return lockRowsAheadOfDeliveries(ctx, tx, []string{"example/wait"}, []int{9})
	}
	deploys := func(ctx context.Context, tx pgx.Tx) error {
		return lockDeployProgram(ctx, tx, "example/wait", "renderer")
	}
	headLinkRead := func(ctx context.Context, tx pgx.Tx) error { return lockHeadLinkReadOf(ctx, tx, "example/wait", 7) }
	parks := func(ctx context.Context, tx pgx.Tx) error {
		return lockParkableLinkReadsOf(ctx, tx, "example/wait", []int64{7, 8})
	}
	mergedHeadCI := func(ctx context.Context, tx pgx.Tx) error {
		return lockMergedHeadCI(ctx, tx, "example/wait", "0123456789abcdef0123456789abcdef01234567")
	}
	storedHeads := func(ctx context.Context, tx pgx.Tx) error {
		return lockStoredPullRequestHeads(ctx, tx, []string{"example/wait"}, []int{7})
	}
	facts := func(ctx context.Context, tx pgx.Tx) error {
		return lockWindowFacts(ctx, tx, "example/wait", 7)
	}
	windowBase := func(ctx context.Context, tx pgx.Tx) error {
		return lockWindowBase(ctx, tx, "example/wait")
	}
	readinessChecks := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessChecks(ctx, tx, "example/wait", "head-7")
	}
	readinessPolicy := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessPolicy(ctx, tx, "example/wait")
	}
	readinessPolicyRead := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessPolicyShared(ctx, tx, "example/wait")
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a program's deploys (lockDeployProgram)", Hold: deploys, Wait: deploys},
		{Name: "a pull request's link read (lockHeadLinkReadOf)", Hold: headLinkRead, Wait: headLinkRead},
		{Name: "the park's link reads behind a head write (lockParkableLinkReadsOf)", Hold: headLinkRead, Wait: parks},
		{Name: "a merged head's kept CI runs (lockMergedHeadCI)", Hold: mergedHeadCI, Wait: mergedHeadCI},
		{Name: "the stored pull requests' heads (lockStoredPullRequestHeads)", Hold: storedHeads, Wait: storedHeads},
		{Name: "a pull request's facts row behind a settlement (lockWindowFacts)", Hold: facts, Wait: facts},
		{Name: "a repository's merge-window base (lockWindowBase)", Hold: windowBase, Wait: windowBase},
		{Name: "a commit's readiness check runs (lockReadinessChecks)", Hold: readinessChecks, Wait: readinessChecks},
		{Name: "a repository's readiness policy (lockReadinessPolicy)", Hold: readinessPolicy, Wait: readinessPolicy},
		{Name: "a readiness read behind a policy write (lockReadinessPolicyShared)", Hold: readinessPolicy, Wait: readinessPolicyRead},
		{Name: "a delivery's commit (lockRowsAheadOfDeliveries)", Hold: heldRow("pull_request_item_heads", "number", 9), Wait: aheadOfDelivery},
		{Name: "a delivery's head (lockRowsAheadOfDeliveries)", Hold: heldRow("pull_request_heads", "number", 9), Wait: aheadOfDelivery},
		{Name: "a delivery's item (lockRowsAheadOfDeliveries)", Hold: heldRow("pull_request_items", "number", 9), Wait: aheadOfDelivery},
		{Name: "a delivery's merge group (lockRowsAheadOfDeliveries)", Hold: heldRow("merge_window_merge_groups", "head_sha", "group-9"), Wait: aheadOfDelivery},
		{Name: "a delivery's staging (lockRowsAheadOfDeliveries)", Hold: heldRow("merge_bot_stagings", "sha", "staging-9"), Wait: aheadOfDelivery},
		{Name: "a delivery's run (lockRowsAheadOfDeliveries)", Hold: heldRow("delivery_runs", "run_id", 90), Wait: aheadOfDelivery},
	})
}
