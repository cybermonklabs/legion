package freezetest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	once := Harness{DB: db, Wait: func(_ context.Context, what string, ready func() (bool, error)) error {
		done, err := ready()
		if err == nil && !done {
			err = errors.New(what + " is not ready")
		}
		return err
	}}
	if err = once.quietHorizon(ctx, "freeze_proof.first"); err == nil {
		t.Fatalf("the horizon read quiet while transaction %s in another database held it", held)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Other tests share the server, so wait out their short transactions as the proof does.
	polling := Harness{DB: db, Wait: func(ctx context.Context, what string, ready func() (bool, error)) error {
		var err error
		testwait.Until(t, what, func() (string, bool) {
			var done bool
			done, err = ready()
			return what, done || err != nil
		})
		return err
	}}
	if err = polling.quietHorizon(ctx, "freeze_proof.first"); err != nil {
		t.Fatalf("the horizon did not read quiet once transaction %s ended: %v", held, err)
	}
}
