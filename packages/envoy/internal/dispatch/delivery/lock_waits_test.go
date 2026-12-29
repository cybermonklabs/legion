package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The delivery lock helpers wait past the role's default statement_timeout and restore it
// before the transaction continues. The head upsert takes both a shared repository lock and
// a pull request head lock. Head writers share the repository lock, and a default-branch
// write takes it exclusively. A park waits behind the pull request head lock the upsert holds.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const repo = "example/wait"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_window_facts (repo, number, head_sha) values ('example/wait', 7, 'head-7')`); err != nil {
		t.Fatalf("seed the facts row the facts lock holds: %v", err)
	}
	deploys := func(ctx context.Context, tx pgx.Tx) error {
		return lockDeployProgram(ctx, tx, "example/wait", "renderer")
	}
	checkedProgramSet := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, map[string][]string{"example/wait": nil})
	}
	checkedPrograms := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, map[string][]string{"example/wait": {"renderer"}})
	}
	changes := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		var locks advisorystore.Batch
		queueLockChanges(batch, &locks)
		return locks.Send(ctx, tx, batch).Close()
	}
	headLinkRead := func(ctx context.Context, tx pgx.Tx) error { return lockHeadLinkReadOf(ctx, tx, "example/wait", 7) }
	headUpsert := func(ctx context.Context, tx pgx.Tx) error {
		_, err := upsertPullRequestHeadInTx(ctx, tx, nil, PullRequestHead{
			Repo: repo, Number: 8, HeadSHA: "head-8", HeadRef: "work", BaseRef: "main", State: "open",
		})
		return err
	}
	repositoryHeadWrites := func(ctx context.Context, tx pgx.Tx) error {
		return lockRepositoryHeadWrites(ctx, tx, []string{repo})
	}
	exclusiveRepositoryLock := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockRepositoryDefaultBranch(repo).Exec(ctx, tx)
		return err
	}
	parks := func(ctx context.Context, tx pgx.Tx) error {
		return lockParkableLinkReadsOf(ctx, tx, "example/wait", []int64{7, 8})
	}
	mergedHeadCI := func(ctx context.Context, tx pgx.Tx) error {
		return lockMergedHeadCI(ctx, tx, "example/wait", "0123456789abcdef0123456789abcdef01234567")
	}
	storedHeads := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockPullRequestLinkReadPairs([]string{"example/wait"}, []int{7}).Exec(ctx, tx)
		return err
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
		{Name: "a close's check of a repository's deploys behind a deploy write (LockCheckedDeploys)", Hold: deploys, Wait: checkedProgramSet},
		{Name: "a close's check of a program's deploys behind its deploy write (LockCheckedDeploys)", Hold: deploys, Wait: checkedPrograms},
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the change log (queueLockChanges)", Hold: changes, Wait: changes},
		{Name: "a pull request's link read (lockHeadLinkReadOf)", Hold: headLinkRead, Wait: headLinkRead},
		{Name: "a pull request's head upsert (upsertPullRequestHeadInTx)", Hold: exclusiveRepositoryLock, Wait: headUpsert},
		{Name: "a repository's head writers (lockRepositoryHeadWrites)", Hold: exclusiveRepositoryLock, Wait: repositoryHeadWrites},
		{Name: "the park's link reads behind a head write (lockParkableLinkReadsOf)", Hold: headUpsert, Wait: parks},
		{Name: "a merged head's kept CI runs (lockMergedHeadCI)", Hold: mergedHeadCI, Wait: mergedHeadCI},
		{Name: "the stored pull requests' heads (advisorystore.LockPullRequestLinkReadPairs)", Hold: storedHeads, Wait: storedHeads},
		{Name: "a pull request's facts row behind a settlement (lockWindowFacts)", Hold: facts, Wait: facts},
		{Name: "a repository's merge-window base (lockWindowBase)", Hold: windowBase, Wait: windowBase},
		{Name: "a commit's readiness check runs (lockReadinessChecks)", Hold: readinessChecks, Wait: readinessChecks},
		{Name: "a repository's readiness policy (lockReadinessPolicy)", Hold: readinessPolicy, Wait: readinessPolicy},
		{Name: "a readiness read behind a policy write (lockReadinessPolicyShared)", Hold: readinessPolicy, Wait: readinessPolicyRead},
	})
	t.Run("a repository's default-branch write (writeRepositoryBranch)", func(t *testing.T) {
		requireRepositoryBranchWriteWait(t, database.Pool, repo)
	})
}

func requireRepositoryBranchWriteWait(t *testing.T, pool *store.Pool, repo string) {
	t.Helper()
	ctx := t.Context()
	writer, pid := oneConnectionPool(t, pool)
	if before := storetest.StatementTimeoutIn(t, writer, "before the branch write"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the branch writer starts at statement_timeout %s, want %s", before, storetest.LockWaitRoleDefault)
	}
	write := func(readAt time.Time) error {
		var timeout string
		if err := writeRepositoryBranch(ctx, writer, nil, repo, "main", readAt, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return false, tx.QueryRow(ctx, `show statement_timeout`).Scan(&timeout)
		}); err != nil {
			return err
		}
		if want := storetest.LockWaitRoleDefault.String(); timeout != want {
			return fmt.Errorf("statement_timeout after the branch lock = %q, want %q", timeout, want)
		}
		return nil
	}
	if err := write(time.Unix(1, 0)); err != nil {
		t.Fatalf("warm the branch writer's connection: %v", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, holder)
	if err := lockRepositoryHeadWrites(ctx, holder, []string{repo}); err != nil {
		t.Fatalf("hold the shared repository lock: %v", err)
	}
	written := make(chan error, 1)
	go func() { written <- write(time.Unix(2, 0)) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, written); early {
		t.Fatalf("the branch write answered %v before it queued behind the shared repository lock", err)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the shared repository lock: %v", err)
	}
	if err := testwait.Receive(t, "the branch write that waited past the role default", written); err != nil {
		t.Fatalf("the branch write answered %v after the shared lock was released, want nil", err)
	}
}
