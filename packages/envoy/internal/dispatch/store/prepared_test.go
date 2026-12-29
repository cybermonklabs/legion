package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Under the default settings the text is one string and a condition. With the setting off it calls a
// function that writes.
const hiddenWithArgument = `select '\'' || hidden_write() --'
	where $1::int = 1`

// cachedName is the name that pgx's statement cache gives sql.
func cachedName(sql string) string {
	digest := sha256.Sum256([]byte(sql))
	return "stmtcache_" + hex.EncodeToString(digest[:24])
}

func backendOf(t *testing.T, pool *store.Pool) (pid int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestATransactionNeverRunsWhatABorrowerPrepared(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	const read = `select 1 where $1::int = 1`
	const aliased = `insert into hidden_rows select from generate_series(1, $1::int) returning 1`
	underOff := func(ctx context.Context, conn *pgx.Conn, prepare func() error) error {
		_, off := conn.Exec(ctx, `set standard_conforming_strings = off`)
		prepared := prepare()
		_, on := conn.Exec(ctx, `set standard_conforming_strings = on; truncate hidden_rows`)
		return errors.Join(off, prepared, on)
	}
	for name, borrow := range map[string]struct {
		leave func(ctx context.Context, conn *pgx.Conn) error
		text  string
	}{
		"a write under a read's text": {func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Prepare(ctx, read, aliased)
			return err
		}, read},
		"a write that replaced a cached read": {func(ctx context.Context, conn *pgx.Conn) error {
			_, replaced := conn.Exec(ctx, `deallocate `+cachedName(read)+`; prepare `+cachedName(read)+` (int) as `+aliased)
			return replaced
		}, read},
		"a query under other text settings": {func(ctx context.Context, conn *pgx.Conn) error {
			return underOff(ctx, conn, func() error { return conn.QueryRow(ctx, hiddenWithArgument, 1).Scan(new(any)) })
		}, hiddenWithArgument},
		"a batch under other text settings": {func(ctx context.Context, conn *pgx.Conn) error {
			var batch pgx.Batch
			batch.Queue(hiddenWithArgument, 1)
			return underOff(ctx, conn, func() error { return conn.SendBatch(ctx, &batch).Close() })
		}, hiddenWithArgument},
		"a statement prepared under other text settings": {func(ctx context.Context, conn *pgx.Conn) error {
			return underOff(ctx, conn, func() error {
				_, err := conn.Prepare(ctx, hiddenWithArgument, hiddenWithArgument)
				return err
			})
		}, hiddenWithArgument},
	} {
		for way, use := range map[string]func(ctx context.Context, pool *store.Pool, text string) error{
			"Begin": func(ctx context.Context, pool *store.Pool, text string) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				return errors.Join(tx.QueryRow(ctx, text, 1).Scan(new(any)), tx.Commit(ctx))
			},
			"a batch of a savepoint": func(ctx context.Context, pool *store.Pool, text string) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				savepoint, err := tx.Begin(ctx)
				if err != nil {
					return err
				}
				var batch pgx.Batch
				batch.Queue(text, 1)
				return errors.Join(savepoint.SendBatch(ctx, &batch).Close(), savepoint.Commit(ctx), tx.Commit(ctx))
			},
			"Pool.QueryRow": func(ctx context.Context, pool *store.Pool, text string) error {
				return pool.QueryRow(ctx, text, 1).Scan(new(any))
			},
		} {
			t.Run(name+", then "+way, func(t *testing.T) {
				ctx := t.Context()
				pool := storetest.SingleConnection(t, database).Pool
				before := backendOf(t, pool)
				if err := pool.QueryRow(ctx, read, 1).Scan(new(int)); err != nil {
					t.Fatal(err)
				}
				if err := pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error { return borrow.leave(ctx, conn.Conn()) }); err != nil {
					t.Fatal(err)
				}
				stepped := false
				err := use(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
					stepped = true
					return nil
				}), pool, borrow.text)
				if err != nil || stepped {
					t.Errorf("the read after the borrower: %v; its transaction took the step of a write: %t", err, stepped)
				}
				if after := backendOf(t, pool); after == before {
					t.Error("the read ran on the borrower's connection")
				}
				requireNoHiddenRow(t, database)
			})
		}
	}
}

func TestTheAcquireBoundRefusesABorrowersPreparedStatements(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.SingleConnection(t, store.OpenTestStore(t)).Pool
	if err := pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		_, err := conn.Conn().Prepare(ctx, `select 1`, `select 2`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.BeginTxWithAcquireBound(ctx, ctx, pgx.TxOptions{}); !errors.Is(err, store.ErrAcquireWait) {
		t.Errorf("a begin on the borrower's connection: %v, want ErrAcquireWait", err)
	}
}

func TestAnOrdinaryBorrowerKeepsItsConnectionInThePool(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.SingleConnection(t, store.OpenTestStore(t)).Pool
	before := backendOf(t, pool)
	if err := pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		var batch pgx.Batch
		batch.Queue(`select $1::text`, "batched")
		_, prepared := conn.Conn().Prepare(ctx, `select 'by its own text'`, `select 'by its own text'`)
		_, set := conn.Exec(ctx, `begin; set local standard_conforming_strings = off; rollback`)
		return errors.Join(conn.QueryRow(ctx, `select $1::int`, 1).Scan(new(int)), conn.SendBatch(ctx, &batch).Close(), prepared, set)
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tx.QueryRow(ctx, `select $1::int`, 1).Scan(new(int)), execOf(`set local standard_conforming_strings = off`)(ctx, tx), tx.Rollback(ctx)); err != nil {
		t.Fatal(err)
	}
	if after := backendOf(t, pool); after != before {
		t.Errorf("backend %d follows %d, want the same connection", after, before)
	}
}

func TestAPrepareUnderAPgxNameIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		`prepare ` + cachedName(`select 1`) + ` as select 2`, `select 1; PREPARE "stmt_` + cachedName(`select 1`)[10:] + `" as select 2`, `prepare U&"\0073tmt_x" as select 2`,
	} {
		_, bare := pool.Exec(ctx, sql)
		for way, err := range map[string]error{"the pool": bare, "a transaction": execOf(sql)(ctx, tx), "a batch": batchOf(sql)(ctx, tx)} {
			if !refusedMethod(err) {
				t.Errorf("%s took %q: %v", way, sql, err)
			}
		}
	}
	if err := execOf(`prepare a_plan as select 2; execute a_plan; deallocate a_plan`)(ctx, tx); err != nil {
		t.Errorf("a statement prepared under another name: %v", err)
	}
}
