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
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAClassedTextNeverRunsWhatABorrowerPrepared(t *testing.T) {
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
		"a write that pgconn prepared under a cached read's name": {func(ctx context.Context, conn *pgx.Conn) error {
			_, dropped := conn.Exec(ctx, `deallocate `+cachedName(read))
			_, prepared := conn.PgConn().Prepare(ctx, cachedName(read), aliased, nil)
			return errors.Join(dropped, prepared)
		}, read},
		"a write that a DO block prepared under a cached read's name": {func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `do $$ begin
				execute 'deallocate `+cachedName(read)+`';
				execute 'prepare `+cachedName(read)+` (int) as `+aliased+`';
			end $$`)
			return err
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

func poolOf(t *testing.T, connections int32) *store.Pool {
	t.Helper()
	return poolOn(t, store.OpenTestStore(t), connections)
}

func poolOn(t *testing.T, database *store.Store, connections int32) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = connections, 0, 0
	}).Pool
}

func lendAll(t *testing.T, pool *store.Pool) (giveBack func()) {
	t.Helper()
	lent := make([]*pgxpool.Conn, pool.Config().MaxConns)
	for i := range lent {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		lent[i] = conn
	}
	return func() {
		for _, conn := range lent {
			conn.Release()
		}
	}
}

func TestEachRawLoanIsTheLastUseOfItsConnectionByTheStore(t *testing.T) {
	t.Parallel()
	pid := func(conn *pgxpool.Conn) int { return int(conn.Conn().PgConn().PID()) }
	for name, lend := range map[string]func(ctx context.Context, pool *store.Pool) (int, error){
		"Acquire": func(ctx context.Context, pool *store.Pool) (int, error) {
			conn, err := pool.Acquire(ctx)
			if err != nil {
				return 0, err
			}
			defer conn.Release()
			return pid(conn), nil
		},
		"AcquireFunc": func(ctx context.Context, pool *store.Pool) (lent int, err error) {
			err = pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
				lent = pid(conn)
				return nil
			})
			return lent, err
		},
		"AcquireAllIdle": func(ctx context.Context, pool *store.Pool) (lent int, err error) {
			for _, conn := range pool.AcquireAllIdle(ctx) {
				lent = pid(conn)
				conn.Release()
			}
			return lent, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := poolOf(t, 1)
			before := backendOf(t, pool)
			for range 2 {
				if lent, err := lend(ctx, pool); err != nil || lent != before {
					t.Fatalf("the loan is of backend %d, %v; want %d, which the pool holds", lent, err, before)
				}
			}
			if after := backendOf(t, pool); after == before {
				t.Error("a statement of the pool ran on a connection that it had lent")
			}
		})
	}
}

func TestAPoolWhoseConnectionsWereAllLentStillBegins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := poolOf(t, 2)
	giveBack := lendAll(t, pool)
	began := make(chan error, 2)
	open := make(chan pgx.Tx, 2)
	for range cap(began) {
		go func() {
			tx, err := pool.Begin(ctx)
			if err == nil {
				err = execOf(`select 1`)(ctx, tx)
				open <- tx
			}
			began <- err
		}()
	}
	giveBack()
	for range cap(began) {
		if err := testwait.Receive(t, "a begin behind raw loans of the whole pool", began); err != nil {
			t.Fatal(err)
		}
	}
	for range cap(open) {
		if err := (<-open).Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnAcquireBoundPassesOverALentConnection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t.Run("to an idle one", func(t *testing.T) {
		pool := poolOf(t, 2)
		first, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.AcquireFunc(ctx, func(*pgxpool.Conn) error { return first.Rollback(ctx) }); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.BeginTxWithAcquireBound(ctx, ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("a begin beside an idle connection: %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("to none", func(t *testing.T) {
		pool := poolOf(t, 1)
		lendAll(t, pool)()
		if _, err := pool.BeginTxWithAcquireBound(ctx, ctx, pgx.TxOptions{}); !errors.Is(err, store.ErrAcquireWait) {
			t.Errorf("a begin that needs a new connection: %v, want ErrAcquireWait", err)
		}
	})
}

func TestWhatTheStoreJudgesKeepsItsConnection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := poolOf(t, 1)
	before := backendOf(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var batch pgx.Batch
	batch.Queue(`select $1::text`, "batched")
	if err := errors.Join(
		tx.QueryRow(ctx, `select $1::int`, 1).Scan(new(int)),
		execOf(`set local standard_conforming_strings = off`)(ctx, tx),
		tx.Rollback(ctx),
		pool.SendBatch(ctx, &batch).Close(),
	); err != nil {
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
