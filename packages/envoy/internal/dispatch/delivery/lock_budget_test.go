package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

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
			request := WithLockBudget(r.ctx, 100*time.Millisecond)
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
