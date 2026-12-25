package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRepositoryBranchRefreshWaitsForTheHeadFinalization(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 90)
	head := attributedHeadRow(190, &issue, sourceBranch)
	head.Repo = "Acme/Widgets"
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := upsertPullRequestHeadInTx(ctx, tx, broker, head); err != nil {
		t.Fatal(err)
	}
	pid := int(tx.Conn().PgConn().PID())
	observed := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- recordRepositoryBranch(ctx, pool, broker, "acme/widgets", "main", observed)
	}()
	testwait.Until(t, "the branch refresh to wait for the head writer's repository lock", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("the branch refresh finished before the head writer committed: %v", err)
		default:
		}
		var blocked bool
		if err := pool.QueryRow(ctx, `select exists (
			select 1 from pg_locks l where l.locktype = 'advisory' and not l.granted
				and $1::integer = any(pg_blocking_pids(l.pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the branch refresh that waited for the head transaction", done); err != nil {
		t.Fatal(err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, head.Repo, "old-default", observed.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	var branch string
	if err := pool.QueryRow(ctx, `select default_branch from repository_default_branches where repo = 'acme/widgets'`).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	if branch != "main" {
		t.Fatalf("the older observation left branch %q, want main", branch)
	}
	found := finalizedPayloads(t, ctx, pool, issue)
	if len(found) != 2 || found[0].Protected || !found[1].Protected || found[1].Repository != head.Repo {
		t.Fatalf("the concurrent writes left %+v, want an unprotected event and one correction for %s", found, head.Repo)
	}
	t.Logf("the refresh waited behind the mixed-case head and appended one protected correction")
}

func TestRepositoryBranchRefreshCorrectsTwoLegacySpellingsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 91)
	head := attributedHeadRow(191, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0].Protected {
		t.Fatalf("the initial merge left %+v, want one unprotected event", found)
	}
	tag, err := pool.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source)
		select 'Acme/Widgets', number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source
		from pull_request_heads where repo = $1 and number = $2`, head.Repo, head.Number)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the second spelling of the attributed head: %v, %v", tag, err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, head.Repo, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("the refresh left %+v, want one correction for the pull request stored twice", found)
	}
}
