//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireNoChangedRowInTheWait(t *testing.T, pool *store.Pool, holder pgx.Tx, what string, write func(writer *store.Pool) error) {
	t.Helper()
	writer, pid := oneConnectionPool(t, pool)
	limits := writer.TurnLimits()
	limits.GiveWay = -1
	writer.SetTurnLimitsForTest(limits)
	done := make(chan error, 1)
	go func() { done <- write(writer) }()
	if err, answered := storetest.WaitForQueuedBehind(t, holder, pid, done); answered {
		t.Fatalf("%s ended (%v) while the test held the issue or project that it writes an event on", what, err)
	}
	if holdsTransactionID(t, pool, pid) {
		t.Fatalf("%s waits for a busy issue or project after it locked or changed rows, so each other write of those rows waits too", what)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue or project: %v", err)
	}
	if err := testwait.Receive(t, what, done); err != nil {
		t.Fatalf("%s, once the issue or project was free: %v", what, err)
	}
}

func TestADefaultBranchWaitsForABusyIssueBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 96)
	head := attributedHeadRow(196, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatalf("store the merged pull request: %v", err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, issue), "the write of the default branch", func(writer *store.Pool) error {
		return recordRepositoryBranch(ctx, writer, broker, head.Repo, "main", time.Now())
	})

	found := finalizedPayloads(t, ctx, pool, issue)
	if len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("%s holds %+v, want the merge before its branch was known and one correction", issue, found)
	}
}

func TestAParentsPullRequestWaitsForABusyIssueBeforeItMoves(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 22416
	left, kept := seedHeadIssue(t, ctx, pool, 97), seedHeadIssue(t, ctx, pool, 98)
	readAt := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", left, readAt)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: formerH1, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &kept, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(number), EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store the pull request under the parent: %v", err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, kept), "the move to the parent's repository", func(writer *store.Pool) error {
		moved, err := NewReconcile(writer, nil, events.NewBroker(), NewAttributor()).moveParentRow(ctx,
			parentRowCandidate{repo: forkRepo, number: number, urlRepo: parentRepo})
		if err == nil && !moved {
			err = errors.New("nothing moved")
		}
		return err
	})

	if _, found := readParentRow(t, ctx, pool, forkRepo, number); found {
		t.Errorf("#%d is still stored under %s", number, forkRepo)
	}
	if row, found := readParentRow(t, ctx, pool, parentRepo, number); !found || row.issueKey == nil || *row.issueKey != kept {
		t.Errorf("#%d under %s = %+v, %t; want it with %s", number, parentRepo, row, found, kept)
	}
	for _, issue := range []string{left, kept} {
		if told := attributionEvents(t, ctx, pool, issue); len(told) != 1 {
			t.Errorf("the move told %s %d times, want once", issue, len(told))
		}
	}
}

func TestADeployRecordWaitsForABusyProjectBeforeItLocksOrChangesARow(t *testing.T) {
	t.Parallel()
	for what, record := range map[string]func(ctx context.Context, writer *store.Pool) (bool, error){
		"the record of a deploy that the route receives": func(ctx context.Context, writer *store.Pool) (bool, error) {
			_, created, err := RecordDeploy(ctx, writer, events.NewBroker(), routeDeploy("renderer", 1))
			return created, err
		},
		"the record of an Apply that a receipt proves": func(ctx context.Context, writer *store.Pool) (bool, error) {
			stored, err := RecordReceiptDeploy(ctx, writer, events.NewBroker(), routeDeploy("renderer", 1), receiptOfRun("window", 1))
			return stored.Status == ReceiptStored, err
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliveryProject(t, ctx, pool)
			admitReceipts(t, ctx, pool)
			fence, err := duty.AdvanceGeneration(ctx, pool, deliveryReconcileLease)
			if err != nil {
				t.Fatalf("take the lease: %v", err)
			}
			fenced, end := duty.WithFence(ctx, fence)
			defer end()
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(deliveryProject)); err != nil {
				t.Fatalf("hold the project: %v", err)
			}

			requireNoChangedRowInTheWait(t, pool, holder, what, func(writer *store.Pool) error {
				recorded, err := record(fenced, writer)
				if err == nil && !recorded {
					err = errors.New("no deploy was recorded")
				}
				return err
			})

			var told int
			if err := pool.QueryRow(ctx, `select count(*) from events where project_key = $1 and type = $2`,
				deliveryProject, model.DeployWritten.Type()).Scan(&told); err != nil || told != 1 {
				t.Fatalf("%s told the project %d times (%v), want once", what, told, err)
			}
		})
	}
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
		{"a deploy that the route receives", func(t *testing.T, ctx context.Context, pool *store.Pool) (store.Owner, func(context.Context) error) {
			seedDeliveryProject(t, ctx, pool)
			return store.ProjectOwner(deliveryProject), func(ctx context.Context) error {
				_, created, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
				return once("the record", created, err)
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
