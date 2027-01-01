package mergewindow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reservation of an installation's post budget waits for the budget's lock past the role's
// default statement_timeout and gives its transaction back the bound in force before, as every
// take of the advisory lock registry that waits does (advisorystore's lockwait.go): another
// reservation for that installation ahead, by this process or another replica, holds the lock
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheMergeWindowsPostBudgetLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	const repo = "example/wait"
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state)
			values ('example/wait', 1, 'current', 'open'), ('example/wait', 2, 'current', 'open'),
				('example/wait', 3, 'current', 'open')`,
		`insert into merge_window_decisions (repo, number, head, verdict)
			values ('example/wait', 3, 'former', 'free')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the lock-wait rows: %v", err)
		}
	}
	var id int64
	if err := database.Pool.QueryRow(ctx, `insert into merge_window_events (repo, number, head, kind, source, event_at)
		values ($1, 2, 'former', 'push', 'github', $2) returning id`, repo, time.Unix(1_700_000_000, 0).UTC()).Scan(&id); err != nil {
		t.Fatalf("seed the event whose head is locked: %v", err)
	}
	head := func(number int) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from pull_request_heads where repo = $1 and number = $2 for update`, repo, number)
			return err
		}
	}
	decisionHeads := func(ctx context.Context, tx pgx.Tx) error {
		return lockDecisionHeads(ctx, tx, repo, []int32{1}, []int64{id})
	}
	fillHeads := func(ctx context.Context, tx pgx.Tx) error {
		return lockFillDecisionHeads(ctx, tx, repo, []int64{id})
	}
	events := func(ctx context.Context, tx pgx.Tx) error {
		return lockDecisionEvents(ctx, tx, repo, []int64{id})
	}
	decisions := func(ctx context.Context, tx pgx.Tx) error {
		return lockDecisionRows(ctx, tx, repo)
	}
	budget := func(ctx context.Context, tx pgx.Tx) error { return lockPostBudget(ctx, tx, "installation:1") }
	waits := []storetest.LockWait{
		{Name: "an installation's post budget (lockPostBudget)", Hold: budget, Wait: budget},
		{Name: "a decision's new head (lockDecisionHeads)", Hold: head(1), Wait: decisionHeads},
		{Name: "a decision's event head (lockDecisionHeads)", Hold: head(2), Wait: decisionHeads},
		{Name: "a decision's removed head (lockDecisionHeads)", Hold: head(3), Wait: decisionHeads},
		{Name: "a fill's event head (lockFillDecisionHeads)", Hold: head(2), Wait: fillHeads},
		{Name: "a decision or fill's events (lockDecisionEvents)", Hold: events, Wait: events},
		{Name: "a decision's prior rows (lockDecisionRows)", Hold: decisions, Wait: decisions},
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, waits)
	for _, wait := range waits {
		t.Run(wait.Name+" preserves a transaction bound", func(t *testing.T) {
			holding, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire the holder's connection: %v", err)
			}
			defer holding.Release()
			waiting, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire the waiter's connection: %v", err)
			}
			defer waiting.Release()
			testdb.Warm(t, holding, func(ctx context.Context, tx pgx.Tx) error {
				if err := wait.Hold(ctx, tx); err != nil {
					return err
				}
				if _, err := storetest.QueuedBehind(ctx, tx, 0); err != nil {
					return err
				}
				_, err := storetest.LockWaitsOf(ctx, tx, 0)
				return err
			})
			testdb.Warm(t, waiting, func(ctx context.Context, tx pgx.Tx) error {
				storetest.StatementTimeoutIn(t, tx, "in the waiter's warm-up")
				return wait.Wait(ctx, tx)
			})
			for _, bounded := range []struct {
				name    string
				bound   time.Duration
				release bool
			}{
				{"restores the bound after success", 5 * time.Second, true},
				{"ends at the bound", 300 * time.Millisecond, false},
			} {
				t.Run(bounded.name, func(t *testing.T) {
					holder, err := holding.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the holder: %v", err)
					}
					defer func() { _ = holder.Rollback(context.Background()) }()
					if err := wait.Hold(ctx, holder); err != nil {
						t.Fatalf("hold the lock: %v", err)
					}
					waiter, err := waiting.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the waiter: %v", err)
					}
					defer func() { _ = waiter.Rollback(context.Background()) }()
					if _, err := waiter.Exec(ctx, store.StatementTimeoutSetting(bounded.bound)); err != nil {
						t.Fatalf("set the waiter's transaction-local bound: %v", err)
					}
					waited := make(chan error, 1)
					began := time.Now()
					go func() { waited <- wait.Wait(ctx, waiter) }()
					errWait, ended := storetest.WaitForQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), waited)
					if bounded.release {
						if ended {
							t.Fatalf("the wait ended before the holder released its lock: %v", errWait)
						}
						storetest.HoldPastTheDefault(t)
						if err := holder.Commit(ctx); err != nil {
							t.Fatalf("release the held lock inside the bound: %v", err)
						}
						if err := testwait.Receive(t, "the bounded wait to finish", waited); err != nil {
							t.Fatalf("the wait failed after release inside its bound: %v", err)
						}
						if after := storetest.StatementTimeoutIn(t, waiter, "after the successful bounded wait"); after != bounded.bound {
							t.Fatalf("statement_timeout after the wait = %s, want the transaction's own %s bound", after, bounded.bound)
						}
						return
					}
					if !ended {
						select {
						case errWait = <-waited:
						case <-time.After(time.Second):
							_ = holder.Rollback(ctx)
							errWait = testwait.Receive(t, "the unbounded wait to finish after release", waited)
							t.Fatalf("the wait exceeded its transaction's %s bound, then answered %v after release", bounded.bound, errWait)
						}
					}
					elapsed := time.Since(began)
					var pgErr *pgconn.PgError
					if !errors.As(errWait, &pgErr) || pgErr.Code != "57014" || !strings.Contains(pgErr.Message, "statement timeout") {
						t.Fatalf("the bounded wait answered %v after %s, want SQLSTATE 57014 (statement timeout)", errWait, elapsed)
					}
					if elapsed < bounded.bound {
						t.Fatalf("the wait ended after %s, before its transaction's %s bound", elapsed, bounded.bound)
					}
				})
			}
		})
	}
}
