package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The same helper and bound used by the site tests reject a waiter that begins first and
// then takes its advisory owner lock. Such a lock assigns no xid: only xact_start catches it.
func TestHeldWaitCheckRejectsALockWaitInsideItsTransaction(t *testing.T) {
	// Not parallel: checks the waiter's transaction age over the 5.5 s HeldWaitSpan.
	database := Open(t)
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	waiter := store.NewPool(pool)
	conn, err := waiter.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	owner := store.IssueOwner("NEGATIVE-CONTROL")
	got, samples := HoldPastTries(t, database, pid, HeldOwner(owner, store.OwnerHoldStatement), func() error {
		ctx := store.WithTransactionTracking(context.Background())
		tx, err := waiter.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if got != nil {
		t.Fatal(got)
	}
	failure := samples.Check(store.OwnerHoldStatement)
	if failure == nil || !strings.Contains(failure.Error(), "waited inside its transaction") {
		t.Fatalf("the negative control's check = %v, want an old-transaction failure (samples %+v)", failure, samples)
	}
	if samples.Longest <= 5*time.Second {
		t.Fatalf("oldest transaction = %v, want over 5s", samples.Longest)
	}
	t.Logf("expected helper rejection: %v (%d waiting samples across %v)", failure, samples.Waiting, samples.Span)
}

// With the same holder and sampler, BeginHolding retries outside the transaction and commits
// its real write. This also tests the helper without depending on an API or room fixture.
func TestHeldWaitCheckAcceptsBoundedPreBeginTries(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	database := Open(t)
	owner := store.ProjectOwner("HLP")
	got, samples := HoldPastTries(t, database, 0, HeldOwner(owner, store.OwnerHoldStatement), func() error {
		ctx := store.WithTransactionTracking(context.Background())
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(owner))
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('HLP', 'Held helper', 'alice')`); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got != nil {
		t.Fatal(got)
	}
	var name string
	if err := database.Pool.QueryRow(context.Background(), `select name from projects where key = 'HLP'`).Scan(&name); err != nil || name != "Held helper" {
		t.Fatalf("stored helper write = %q, %v", name, err)
	}
}
