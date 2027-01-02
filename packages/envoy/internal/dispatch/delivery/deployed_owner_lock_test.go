package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheDeployRecorderWaitsForTheIssuesOwnerLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 601, merged, deployedIssue)
	seedDeployRun(t, ctx, pool, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder transaction: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(deployedIssue)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	type outcome struct {
		written int
		err     error
	}
	recorderPool, recorderPID := oneConnectionPool(t, pool)
	passes := make(chan outcome, 1)
	go func() {
		written, err := RecordDeployedEvents(context.Background(), recorderPool, settings, events.NewBroker())
		passes <- outcome{written, err}
	}()
	if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, recorderPID, passes); answeredEarly {
		t.Fatalf("the deploy recorder finished (wrote %d, err %v) while this test held %s: it marked the row "+
			"without the lock issue.deployed's append takes", early.written, early.err, store.IssueOwner(deployedIssue).LockKey())
	}
	if holdsTransactionID(t, pool, recorderPID) {
		t.Fatalf("the deploy recorder waits for %s with a transaction id already open: it marked the pull "+
			"request's row before it took that lock. Take the issue's owner lock (store.LockOwner) before the "+
			"update.", store.IssueOwner(deployedIssue).LockKey())
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	if pass := testwait.Receive(t, "the deploy recorder to finish once the lock was released", passes); pass.err != nil || pass.written != 1 {
		t.Fatalf("the pass once the lock was released wrote %d issue.deployed events (err %v), want 1", pass.written, pass.err)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 601, 910, "2024-01-01T02:10:00Z")
}

func TestADeliveryWriteWaitsForItsBusyOwnerWithNoConnection(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	once := func(what string, done bool, err error) error {
		if err == nil && !done {
			return errors.New(what + " wrote nothing")
		}
		return err
	}
	for _, row := range []struct {
		name string
		seed func(t *testing.T, ctx context.Context, pool *store.Pool) (busy store.Owner, write func(ctx context.Context) error)
	}{
		{"a production deploy", func(t *testing.T, ctx context.Context, pool *store.Pool) (store.Owner, func(context.Context) error) {
			settings := seedDeliverySettings(t, ctx, pool)
			seedProjectRepository(t, ctx, pool, "WDGT", "Widgets", repo)
			at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			seedDeployRun(t, ctx, pool, 100, at, at.Add(time.Hour), DeliveryJobConclusionSuccess)
			return store.ProjectOwner("WDGT"), func(ctx context.Context) error {
				recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
				return once("the pass", recorded == 1, err)
			}
		}},
		{"the move of a parent's pull request", func(t *testing.T, ctx context.Context, pool *store.Pool) (store.Owner, func(context.Context) error) {
			left, kept := seedHeadIssue(t, ctx, pool, 71), seedHeadIssue(t, ctx, pool, 72)
			readAt := time.Now().Add(-48 * time.Hour)
			storeForkKeyedRow(t, ctx, pool, 94, parentURL(94), "open", left, readAt)
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
					title, url, event_at, checked_at, attribution_rule)
				values ($1, 94, $2, 'legion/work', 'main', 'open', $3, 'branch', 'the work', $4, $5, $5, $6)
			`, parentRepo, fmt.Sprintf("%040x", 94), kept, parentURL(94), readAt, AttributionRuleVersion); err != nil {
				t.Fatalf("store (%s, 94): %v", parentRepo, err)
			}
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			return store.IssueOwner(left), func(ctx context.Context) error {
				moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 94, urlRepo: parentRepo})
				return once("the move", moved, err)
			}
		}},
		{"a repository's default branch", func(t *testing.T, ctx context.Context, pool *store.Pool) (store.Owner, func(context.Context) error) {
			issue, broker := seedHeadIssue(t, ctx, pool, 195), events.NewBroker()
			if err := recordRepositoryBranch(ctx, pool, broker, repo, "trunk", time.Now().Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			head := attributedHeadRow(195, &issue, sourceBranch)
			head.State, head.MergeCommitSHA = "merged", finalizedMerge
			if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
				t.Fatal(err)
			}
			return store.IssueOwner(issue), func(ctx context.Context) error {
				if err := recordRepositoryBranch(ctx, pool, broker, repo, "main", time.Now()); err != nil {
					return err
				}
				found := finalizedPayloads(t, ctx, pool, issue)
				return once("the correction", len(found) == 2 && found[1].Protected, nil)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			busy, write := row.seed(t, t.Context(), database.Pool)
			storetest.RequireWaitWithoutConnection(t, database, busy, row.name, write)
		})
	}
}
