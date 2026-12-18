package freezetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readOnce is a Harness Wait that reads its condition once and fails where it does not hold.
func readOnce(_ context.Context, what string, ready func() (bool, error)) error {
	done, err := ready()
	if err == nil && !done {
		err = errors.New(what + " is not ready")
	}
	return err
}

// pollUntil is a Harness Wait that reads its condition until it holds. Other tests share the
// server, so it waits out their short transactions as the proof does.
func pollUntil(t *testing.T) func(context.Context, string, func() (bool, error)) error {
	return func(_ context.Context, what string, ready func() (bool, error)) error {
		var err error
		testwait.Until(t, what, func() (string, bool) {
			var done bool
			done, err = ready()
			return what, done || err != nil
		})
		return err
	}
}

// Case e's open snapshot must bound its pass's cutoff above freeze_proof.first's relfrozenxid. A
// transaction in another database that began before the table was made holds both: the table's
// relfrozenxid and every new snapshot's xmin count it, so a VACUUM under case e's snapshot could
// advance nothing and log no new frozen xid. quietHorizon waits for that transaction to end.
func TestCaseEWaitsUntilNoOtherDatabaseHoldsTheTablesHorizon(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	other := storetest.Open(t)
	tx, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// An xid and no snapshot: an idle read committed transaction shows backend_xid alone.
	var held string
	if err = tx.QueryRow(ctx, `select (pg_current_xact_id()::text::bigint % 4294967296)::text`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`create schema freeze_proof`,
		`create table freeze_proof.first (id integer)`,
		`insert into freeze_proof.first values (1)`,
	} {
		if _, err = db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Control: the other database's transaction holds the new table's relfrozenxid and a new
	// snapshot's xmin in this database at least as old as its own xid.
	var frozenHeld, xminHeld bool
	if err = db.Pool.QueryRow(ctx, `select age(relfrozenxid) >= age($1::xid) from pg_class where oid = 'freeze_proof.first'::regclass`, held).Scan(&frozenHeld); err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	err = snapshot.QueryRow(ctx, `select age((pg_snapshot_xmin(pg_current_snapshot())::text::bigint % 4294967296)::text::xid) >= age($1::xid)`, held).Scan(&xminHeld)
	_ = snapshot.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !frozenHeld || !xminHeld {
		t.Fatalf("the open transaction %s held relfrozenxid=%t, snapshot xmin=%t; the fixture needs both", held, frozenHeld, xminHeld)
	}
	once := Harness{DB: db, Wait: readOnce}
	if err = once.quietHorizon(ctx, "freeze_proof.first"); err == nil {
		t.Fatalf("the horizon read quiet while transaction %s in another database held it", held)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	polling := Harness{DB: db, Wait: pollUntil(t)}
	if err = polling.quietHorizon(ctx, "freeze_proof.first"); err != nil {
		t.Fatalf("the horizon did not read quiet once transaction %s ended: %v", held, err)
	}
}

// A pass a case judges freezes a heap no further than the oldest xmin of its database's sessions,
// and while a transaction of another database, or a prepared one, holds an xid, every snapshot
// has that xid or an older one for xmin. quiet waits before such a pass until none holds an xid as
// old as half the threshold.
func TestQuietWaitsUntilNoTransactionHoldsAnXidAsOldAsHalfTheThreshold(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	other := storetest.Open(t)
	const threshold = 200
	aging := Harness{DB: db}
	if err := aging.exec(ctx, `create schema freeze_proof`, `create table freeze_proof.xids (id bigint)`); err != nil {
		t.Fatal(err)
	}
	holds := []struct {
		name string
		// hold takes an xid in other and returns what ends its transaction.
		hold func(t *testing.T) (xid string, end func() error)
	}{
		{"a transaction of another database", func(t *testing.T) (string, func() error) {
			tx, err := other.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			var xid string
			if err = tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
				t.Fatal(err)
			}
			return xid, func() error { return tx.Commit(ctx) }
		}},
		{"a prepared transaction", func(t *testing.T) (string, func() error) {
			var allowed int
			if err := other.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::int`).Scan(&allowed); err != nil {
				t.Fatalf("read max_prepared_transactions: %v", err)
			}
			if allowed == 0 {
				t.Skip("the server runs with max_prepared_transactions = 0, so PREPARE TRANSACTION fails; " +
					"start it with -c max_prepared_transactions=10 to run this test")
			}
			gid := fmt.Sprintf("freezetest-quiet-%d", os.Getpid())
			conn, err := other.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			var xid string
			if _, err = conn.Exec(ctx, `begin`); err == nil {
				err = conn.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid)
			}
			if err == nil {
				_, err = conn.Exec(ctx, `prepare transaction '`+gid+`'`)
			}
			if err != nil {
				t.Fatalf("prepare a transaction holding an xid: %v", err)
			}
			// A prepared transaction outlives its session and keeps its database from being dropped.
			t.Cleanup(func() { _, _ = other.Pool.Exec(context.Background(), `rollback prepared '`+gid+`'`) })
			return xid, func() error {
				_, err := other.Pool.Exec(ctx, `commit prepared '`+gid+`'`)
				return err
			}
		}},
	}
	for _, held := range holds {
		t.Run(held.name, func(t *testing.T) {
			xid, end := held.hold(t)
			if err := aging.age(ctx, threshold); err != nil {
				t.Fatal(err)
			}
			once := Harness{DB: db, Wait: readOnce}
			if err := once.quiet(ctx, threshold); err == nil {
				t.Fatalf("the horizon read quiet while xid %s, older than %d transactions, ran", xid, threshold)
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			polling := Harness{DB: db, Wait: pollUntil(t)}
			if err := polling.quiet(ctx, threshold); err != nil {
				t.Fatalf("the horizon did not read quiet once xid %s ended: %v", xid, err)
			}
		})
	}
}
