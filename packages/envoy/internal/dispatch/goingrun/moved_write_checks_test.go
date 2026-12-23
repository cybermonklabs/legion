package goingrun

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the going runs checks while
// the write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T) (*store.Store, storetest.CheckCase)
	}{
		{"store/G1", createCheck},
		{"store/G2", stopCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database, c := check.make(t)
			storetest.RunCheckCase(t, database, c)
		})
	}
}

// queuedRuns answers how many runs alice has queued, as a case's answer names it.
func queuedRuns(ctx context.Context, pool *store.Pool) string {
	var queued int
	if err := pool.QueryRow(ctx, `select count(*) from going_runs where author_login = 'alice' and state = 'queued'`).Scan(&queued); err != nil {
		return "queued=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("queued=%d", queued)
}

// createCheck: a run's create, holding alice's runs lock before it begins as api's create does,
// waits for it while another create holds it and queues alice's last free run meanwhile. The create
// counts her queued runs under the lock and refuses a full queue.
func createCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	pool := database.Pool
	for range queuedPerPerson - 1 {
		createTestRun(t, pool, "alice")
	}
	newRun := func() NewRun {
		return NewRun{ID: uuid.NewString(), Login: "alice", Words: "Pelicans in spring", Level: "standard", Mode: "ask"}
	}
	return database, storetest.CheckCase{
		Row:  "store/G1",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(PersonKey("alice")),
		Write: func(ctx context.Context) string {
			err := func() error {
				tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(PersonKey("alice")))
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := Create(ctx, tx, newRun(), Grant{Kind: "header", Login: "alice"}); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}()
			answer := storetest.CheckErr(err)
			if errors.Is(err, ErrQueueFull) {
				answer = "queue-full"
			}
			return "err=" + answer + " " + queuedRuns(ctx, pool)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := Create(ctx, tx, newRun(), Grant{Kind: "header", Login: "alice"})
			return err
		},
		Want: fmt.Sprintf("err=queue-full queued=%d", queuedPerPerson),
	}
}

// stopCheck: alice's stop of her run waits for the run's row, whose holder, a worker's end, ends
// the run failed meanwhile. The stop reads the run's state under the row lock and leaves the
// ended run as it is.
func stopCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	pool := database.Pool
	run := createTestRun(t, pool, "alice")
	return database, storetest.CheckCase{
		Row:  "store/G2",
		Form: "WaitForRefusedTry",
		Lock: storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from going_runs where id = $1::uuid for update`, run.ID)
			return err
		}},
		Write: func(ctx context.Context) string {
			err := Stop(ctx, pool, run.ID, "alice", "checked")
			var state, reason string
			if readErr := pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`, run.ID).Scan(&state, &reason); readErr != nil {
				return fmt.Sprintf("err=%s state=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s state=%s reason=%s", storetest.CheckErr(err), state, reason)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := endRun(ctx, tx, run.ID, End{State: "failed", Reason: "worker-ended"})
			return err
		},
		Want: "err=nil state=failed reason=worker-ended",
	}
}
