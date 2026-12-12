package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMeaningVectorReindexSessionRequiresIdleConnection(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.closeAndDrop(ctx, conn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.locking.PinConcurrentIndexSession(ctx, conn.Conn()); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatal("control: an open transaction was accepted")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.locking.PinConcurrentIndexSession(ctx, conn.Conn()); err != nil {
		t.Fatal(err)
	}
	var statementTimeout, transactionTimeout, workers string
	if err := conn.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('transaction_timeout'), current_setting('max_parallel_maintenance_workers')`).Scan(&statementTimeout, &transactionTimeout, &workers); err != nil {
		t.Fatal(err)
	}
	if statementTimeout != "0" || transactionTimeout != "0" || workers != "0" {
		t.Fatalf("concurrent session settings: statement=%s transaction=%s workers=%s", statementTimeout, transactionTimeout, workers)
	}
}

func TestMeaningVectorReindexRejectsIdentifierWithoutChangingSession(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.closeAndDrop(ctx, conn)
	if _, err := conn.Exec(ctx, `set statement_timeout = '123s'`); err != nil {
		t.Fatal(err)
	}
	if err := db.locking.ExecConcurrentReindexOutlivingCancel(ctx, conn.Conn(), pgx.Identifier{"unqualified"}, func() {}); err == nil {
		t.Fatal("invalid index identifier was accepted")
	}
	var timeout string
	if err := conn.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&timeout); err != nil || timeout != "123s" {
		t.Fatalf("invalid identifier changed session: timeout=%q error=%v", timeout, err)
	}
}
