package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoreUnderALockBudgetGivesUpWithIt(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, statement string }{
		{"the pull request's own lock", fmt.Sprintf(`select pg_advisory_xact_lock(%s) from (values (%d)) pr(number)`,
			refs.PullRequestHeadLockKeyOf("'"+gadgetsRepo+"'"), lockedPullRequest)},
		{"the repository's correction lock", fmt.Sprintf(`select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower('%s'), 0))`, gadgetsRepo)},
		{"the delivery evidence lock", `select pg_advisory_xact_lock(hashtext('dispatch-delivery-evidence-deployment'), 0)`},
		{"the lock on its number", storesHead.between},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{})
			holder, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(r.ctx, held.statement); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(r.ctx, 3*time.Second)
			defer cancel()
			request := WithLockBudget(wait, 100*time.Millisecond)
			for _, what := range []string{"the first store", "another store of the same request"} {
				if err := storesHead.run(request, r, r.pool); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !errors.Is(err, ErrHeadNotStored) {
					t.Fatalf("%s behind %s ends with %v, want the end of its lock wait", what, held.name, err)
				}
				if left := lockBudgetOf(request).left; left != 0 {
					t.Errorf("%s leaves %v of the budget, want none", what, left)
				}
			}
			if err := holder.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			if err := storesHead.run(r.ctx, r, r.pool); err != nil {
				t.Errorf("the webhook's store once the lock is free: %v", err)
			}
		})
	}

	t.Run("a finalized event's owner", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedDefaultBranch(t, ctx, pool)
		issue := seedHeadIssue(t, ctx, pool, 979)
		head := attributedHeadRow(979, &issue, sourceBranch)
		head.State, head.MergeCommitSHA = "merged", finalizedMerge
		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
			t.Fatal(err)
		}
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		request := WithLockBudget(wait, 100*time.Millisecond)
		if err := UpsertPullRequestHead(request, pool, events.NewBroker(), head); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !errors.Is(err, ErrHeadNotStored) {
			t.Fatalf("the finalized head behind its owner ends with %v, want the end of its lock wait", err)
		}
		if left := lockBudgetOf(request).left; left != 0 {
			t.Errorf("the finalized head leaves %v of the budget, want none", left)
		}
	})
}

func TestAStoreWithoutALockBudgetWaitsForThePullRequestsLock(t *testing.T) {
	t.Parallel()
	r := newLockedRig(t, lockedState{})
	holder, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(r.ctx, holder, gadgetsRepo, lockedPullRequest); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := oneConnectionPool(t, r.pool)
	stored := make(chan error, 1)
	go func() { stored <- storesHead.run(r.ctx, r, writer) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, writerPID, stored); ended {
		t.Fatalf("the store ended (%v) while the lock was held", err)
	}
	if err := holder.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the store to end", stored); err != nil {
		t.Errorf("the store behind the lock: %v", err)
	}
}

func TestAnUnstartedHeadBudgetRestoresTheSessionLockWait(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	one, _ := oneConnectionPool(t, pool)
	for round := range 2 {
		tx, err := one.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var end *string
		if err := tx.QueryRow(ctx, `select current_setting('dispatch.lock_budget_ends', true)`).Scan(&end); err != nil {
			t.Fatal(err)
		}
		if round == 0 && end != nil || round == 1 && (end == nil || *end != "") {
			t.Fatalf("round %d begins with budget end %v, want unknown then empty", round+1, end)
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout = '13ms'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, restOfLockBudget); err != nil {
			t.Fatalf("restore the lock wait without a started budget: %v", err)
		}
		var restored bool
		if err := tx.QueryRow(ctx, `select setting = reset_val from pg_settings where name = 'lock_timeout'`).Scan(&restored); err != nil || !restored {
			t.Fatalf("the session lock wait was restored: %t, error %v", restored, err)
		}
		if _, err := tx.Exec(ctx, startLockBudget, 100); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
