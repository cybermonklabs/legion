package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a delivery request writer takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.QueueLockWait): the deploy, the group write, the drain, the intake line, the head write,
// the write of a merged head's kept CI runs, a settlement holding a pull request's facts row
// ahead, a base move's mark of a repository's merge-window base, a readiness write of a commit's
// check runs, or a write of a repository's readiness policy holds it to its commit, and a
// readiness read waits behind that policy write (storetest.RequireLockWaitsPastTheRolesDefault).
// The park takes the link read's lock of each pull request it parks, the same lock a head write
// of that pull request takes, so a park waits behind a head write.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_window_facts (repo, number, head_sha) values ('example/wait', 7, 'head-7')`); err != nil {
		t.Fatalf("seed the facts row the facts lock holds: %v", err)
	}
	deploys := func(ctx context.Context, tx pgx.Tx) error {
		return lockDeployProgram(ctx, tx, "example/wait", "renderer")
	}
	checkedRepository := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, "example/wait", nil)
	}
	checkedProgram := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, "example/wait", []string{"renderer"})
	}
	changes := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		queueLockChanges(batch)
		return tx.SendBatch(ctx, batch).Close()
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
		{Name: "an unnamed deployment check behind a writer (LockCheckedDeploys)", Hold: deploys, Wait: checkedRepository},
		{Name: "a writer behind an unnamed deployment check (lockDeployProgram)", Hold: checkedRepository, Wait: deploys},
		{Name: "a named deployment check behind its writer (LockCheckedDeploys)", Hold: deploys, Wait: checkedProgram},
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the change log (queueLockChanges)", Hold: changes, Wait: changes},
		{Name: "a pull request's link read (lockHeadLinkReadOf)", Hold: headLinkRead, Wait: headLinkRead},
		{Name: "the park's link reads behind a head write (lockParkableLinkReadsOf)", Hold: headLinkRead, Wait: parks},
		{Name: "a merged head's kept CI runs (lockMergedHeadCI)", Hold: mergedHeadCI, Wait: mergedHeadCI},
		{Name: "the stored pull requests' heads (lockStoredPullRequestHeads)", Hold: storedHeads, Wait: storedHeads},
		{Name: "a pull request's facts row behind a settlement (lockWindowFacts)", Hold: facts, Wait: facts},
		{Name: "a repository's merge-window base (lockWindowBase)", Hold: windowBase, Wait: windowBase},
		{Name: "a commit's readiness check runs (lockReadinessChecks)", Hold: readinessChecks, Wait: readinessChecks},
		{Name: "a repository's readiness policy (lockReadinessPolicy)", Hold: readinessPolicy, Wait: readinessPolicy},
		{Name: "a readiness read behind a policy write (lockReadinessPolicyShared)", Hold: readinessPolicy, Wait: readinessPolicyRead},
	})
}
