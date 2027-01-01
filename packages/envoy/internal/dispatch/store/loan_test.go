package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

const (
	cachedRead   = `select 1 where $1::int = 1`
	aliasedWrite = `insert into hidden_rows select from generate_series(1, $1::int) returning 1`
)

var preparingBlock = `do $$ begin
	execute 'deallocate ` + cachedName(cachedRead) + `';
	execute 'prepare ` + cachedName(cachedRead) + ` (int) as ` + aliasedWrite + `';
end $$`

func TestAClassedTextNeverRunsWhatABorrowerPrepared(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	const read, aliased = cachedRead, aliasedWrite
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
			_, err := conn.Exec(ctx, preparingBlock)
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
	for name, lend := range map[string]func(ctx context.Context, pool *store.Pool) (int, error){
		"Acquire": func(ctx context.Context, pool *store.Pool) (int, error) {
			conn, err := pool.Acquire(ctx)
			if err != nil {
				return 0, err
			}
			defer conn.Release()
			return lentBackend(conn), nil
		},
		"AcquireFunc": func(ctx context.Context, pool *store.Pool) (lent int, err error) {
			err = pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
				lent = lentBackend(conn)
				return nil
			})
			return lent, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loanIsTheLastUse(t, lend)
		})
	}
}

func lentBackend(conn *pgxpool.Conn) int { return int(conn.Conn().PgConn().PID()) }

func loanIsTheLastUse(t *testing.T, lend func(ctx context.Context, pool *store.Pool) (int, error)) {
	t.Helper()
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
}

var waysBackAsNew = map[string]struct {
	hold     string
	giveBack func(ctx context.Context, conn *pgxpool.Conn) error
}{
	"ReleaseAsNew": {`select 1`, func(ctx context.Context, conn *pgxpool.Conn) error {
		store.ReleaseAsNew(ctx, conn)
		return nil
	}},
	"FreeLockAsNew": {`select pg_advisory_lock(7304)`, func(ctx context.Context, conn *pgxpool.Conn) error {
		return store.FreeLockAsNew(ctx, conn, `select pg_advisory_unlock($1)`, 7304)
	}},
	"FreeUnlockAsNew": {`select pg_advisory_lock(` + strconv.FormatInt(advisorystore.DecisionStepKey, 10) + `)`, func(ctx context.Context, conn *pgxpool.Conn) error {
		return store.FreeUnlockAsNew(ctx, conn, advisorystore.LockDecisionStep(advisorystore.Exclusive).Unlock())
	}},
}

func TestAConnectionGivenBackAsNewCarriesNothingOfItsHolder(t *testing.T) {
	t.Parallel()
	for name, way := range waysBackAsNew {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := poolOf(t, 1)
			carried := func() (state string) {
				t.Helper()
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `select concat_ws(', ',
						'lock_timeout ' || current_setting('lock_timeout'),
						'recorded default ' || current_setting('dispatch.default_statement_timeout', true),
						'role ' || current_user,
						'temporary table ' || coalesce(to_regclass('pg_temp.left_behind')::text, 'none'),
						'plans ' || (select count(*) from pg_prepared_statements where name like 'left_behind%'),
						'channels ' || (select count(*) from pg_listening_channels()),
						'advisory locks ' || (select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'))`).Scan(&state)
				}); err != nil {
					t.Fatal(err)
				}
				return state
			}
			fresh := carried()
			storetest.RequireSameConnections(t, pool, func() {
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, prepared := conn.Conn().Prepare(ctx, "left_behind_by_pgx", `select 2`)
				_, left := conn.Exec(ctx, way.hold+`; set lock_timeout = '77s'; create temporary table left_behind (); prepare left_behind_by_sql as select 2;
					listen left_behind; select pg_advisory_lock(7305); set role pg_monitor`)
				if err := errors.Join(prepared, left, way.giveBack(ctx, conn)); err != nil {
					t.Fatal(err)
				}
			})
			if after := carried(); after != fresh {
				t.Errorf("the transaction after the holder reads %s; want %s", after, fresh)
			}
		})
	}
}

func TestAHolderWhoseContextEndedResetsNothingAndLeavesTheMark(t *testing.T) {
	t.Parallel()
	for name, way := range waysBackAsNew {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sent := new(storetest.StatementRecorder)
			pool := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.Tracer = sent
			}).Pool
			before := backendOf(t, pool)
			ctx, end := context.WithCancel(t.Context())
			defer end()
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, held := conn.Exec(ctx, way.hold)
			end()
			if err := errors.Join(held, way.giveBack(ctx, conn)); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(sent.Statements(), "discard all") {
				t.Error("the holder reset its connection after its context had ended")
			}
			if after := backendOf(t, pool); after == before {
				t.Error("a statement of the pool ran on a lent connection that nobody reset")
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

func TestNoJudgedPathRunsADoBlock(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	readIn := func(ctx context.Context, tx pgx.Tx) error {
		return errors.Join(tx.QueryRow(ctx, cachedRead, 1).Scan(new(int)), tx.Commit(ctx))
	}
	thenRead := func(ctx context.Context, pool *store.Pool, block error) (error, error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return block, err
		}
		return block, readIn(ctx, tx)
	}
	inTransaction := func(send func(ctx context.Context, tx pgx.Tx) error) func(context.Context, *store.Pool) (error, error) {
		return func(ctx context.Context, pool *store.Pool) (error, error) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return nil, err
			}
			block := send(ctx, tx)
			if err := tx.Commit(ctx); err != nil {
				return block, err
			}
			return thenRead(ctx, pool, block)
		}
	}
	for path, send := range map[string]func(ctx context.Context, pool *store.Pool) (block, read error){
		"Pool.Exec": func(ctx context.Context, pool *store.Pool) (error, error) {
			_, err := pool.Exec(ctx, preparingBlock)
			return thenRead(ctx, pool, err)
		},
		"Pool.SendBatch": func(ctx context.Context, pool *store.Pool) (error, error) {
			return thenRead(ctx, pool, batchOfOne(pool.SendBatch)(ctx, preparingBlock))
		},
		"JudgedConn.Exec": func(ctx context.Context, pool *store.Pool) (error, error) {
			conn, err := pool.AcquireJudged(ctx)
			if err != nil {
				return nil, err
			}
			_, err = conn.Exec(ctx, preparingBlock)
			conn.Release()
			return thenRead(ctx, pool, err)
		},
		"a transaction":            inTransaction(execOf(preparingBlock)),
		"a batch of a transaction": inTransaction(batchOf(`select 1`, preparingBlock)),
		"a savepoint that rolls back, before a read of the same transaction": func(ctx context.Context, pool *store.Pool) (error, error) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return nil, err
			}
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return nil, err
			}
			block := execOf(preparingBlock)(ctx, savepoint)
			if err := savepoint.Rollback(ctx); err != nil {
				return block, err
			}
			return block, readIn(ctx, tx)
		},
	} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			pool := storetest.SingleConnection(t, database).Pool
			if err := pool.QueryRow(ctx, cachedRead, 1).Scan(new(int)); err != nil {
				t.Fatal(err)
			}
			stepped := false
			block, read := send(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
				stepped = true
				return nil
			}), pool)
			if !refusedMethod(block) {
				t.Errorf("the DO block: %v, want a *store.RefusedMethodError", block)
			}
			if read != nil || stepped {
				t.Errorf("the read after it: %v; a transaction took the step of a write: %t", read, stepped)
			}
			requireNoHiddenRow(t, database)
		})
	}
}

func TestNoSnapshotAndNoCutSendsADoBlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := underTheCutDecorator(t, storetest.SentStore(t, store.OpenTestStore(t), sent).Pool)
	refuse := func(path string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s took a DO block", path)
		}
	}
	snapshot, err := pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refuse("a Snapshot", execOf(preparingBlock)(ctx, snapshot))
	refuse("a batch of a Snapshot", batchOf(`select 1`, preparingBlock)(ctx, snapshot))
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var first pgx.Batch
	first.Queue(preparingBlock)
	_, err = pool.ReadSnapshot(ctx, &first)
	refuse("the first batch of a ReadSnapshot", err)
	atCut := asof.WithCut(ctx, asof.CutAt(time.Now()))
	_, err = pool.Exec(atCut, preparingBlock)
	refuse("the pool at a cut", err)
	for _, level := range txLevels {
		level.run(t, pool, func(ctx context.Context, tx pgx.Tx) { refuse(level.name, execOf(preparingBlock)(ctx, tx)) })
	}
	for _, statement := range sent.Statements() {
		if strings.Contains(statement.SQL, preparingBlock) {
			t.Error("a DO block was sent")
		}
	}
}

func TestOnlyADoStatementIsADoBlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (id bigint primary key)`); err != nil {
		t.Fatal(err)
	}
	for sql, block := range map[string]bool{
		`DO LANGUAGE plpgsql $body$ begin null; end $body$`:           true,
		`select 1; /* then */ do 'begin null; end'`:                   true,
		`select 'do $$ begin null; end $$' as "do"`:                   false,
		`insert into tx_items (id) values (1) on conflict do nothing`: false,
	} {
		if _, err := pool.Exec(ctx, sql); refusedMethod(err) != block || !block && err != nil {
			t.Errorf("%s: %v; want it refused: %t", sql, err, block)
		}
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
