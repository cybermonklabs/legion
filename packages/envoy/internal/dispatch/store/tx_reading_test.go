package store_test

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Each text is one string to a session of the default settings. With the setting beside it, a
// backslash ends the string sooner, and the text calls a function that writes.
const (
	hiddenByStrings  = `select '\'' || hidden_write() --'`
	hiddenByEncoding = `select E'Á\' || hidden_write() --'`
	stringsOff       = `set local standard_conforming_strings = off`
)

var queryModes = []pgx.QueryExecMode{
	pgx.QueryExecModeCacheStatement, pgx.QueryExecModeCacheDescribe, pgx.QueryExecModeDescribeExec,
	pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol,
}

// openHiddenWrite is a store whose hidden_write() writes a row that hiddenRows counts.
func openHiddenWrite(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `create table hidden_rows (id bigint generated always as identity);
		create function hidden_write() returns text language sql as 'insert into hidden_rows default values returning ''hidden'''`); err != nil {
		t.Fatal(err)
	}
	return database
}

func requireNoHiddenRow(t *testing.T, database *store.Store) {
	t.Helper()
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from hidden_rows`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d hidden rows are stored, %v; want none", stored, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `truncate hidden_rows`); err != nil {
		t.Fatal(err)
	}
}

func underTheCutDecorator(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	opened, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatalf("open the pool under the cut decorator: %v", err)
	}
	decorated := store.NewPool(opened, asof.Decorate)
	t.Cleanup(decorated.Close)
	return decorated
}

type sqlSender func(ctx context.Context, sql string, args ...any) error

type statements interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// statementSenders is each way that to sends one statement, in the pool's query mode and in each mode
// that an argument names.
func statementSenders(to statements) map[string]sqlSender {
	each := map[string]sqlSender{
		"Exec": func(ctx context.Context, sql string, args ...any) error {
			_, err := to.Exec(ctx, sql, args...)
			return err
		},
		"Query": func(ctx context.Context, sql string, args ...any) error {
			rows, err := to.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		},
		"QueryRow": func(ctx context.Context, sql string, args ...any) error {
			return to.QueryRow(ctx, sql, args...).Scan(new(any))
		},
	}
	for name, send := range maps.Clone(each) {
		for _, mode := range queryModes {
			each[name+" in "+mode.String()] = func(ctx context.Context, sql string, args ...any) error {
				return send(ctx, sql, append([]any{mode}, args...)...)
			}
		}
	}
	return each
}

func batchOfOne(send func(context.Context, *pgx.Batch) pgx.BatchResults) sqlSender {
	return func(ctx context.Context, sql string, args ...any) error {
		var batch pgx.Batch
		batch.Queue(sql, args...)
		return send(ctx, &batch).Close()
	}
}

type txLevel struct {
	name      string
	cut       bool
	savepoint bool
}

var txLevels = []txLevel{
	{"a transaction", false, false}, {"a savepoint", false, true},
	{"a transaction at a cut", true, false}, {"a savepoint at a cut", true, true},
}

// run opens a transaction of pool at the level, gives it to use and ends it with a commit, so that what
// use stored stays.
func (l txLevel) run(t *testing.T, pool *store.Pool, use func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	ctx := t.Context()
	if l.cut {
		ctx = asof.WithCut(ctx, asof.CutAt(time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)))
	}
	outer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outer.Rollback(context.WithoutCancel(ctx)) }()
	tx := outer
	if l.savepoint {
		if tx, err = outer.Begin(ctx); err != nil {
			t.Fatal(err)
		}
	}
	use(ctx, tx)
	if l.savepoint {
		_ = tx.Commit(ctx)
	}
	_ = outer.Commit(ctx)
}

func TestAStatementIsRefusedWhereItsConnectionReadsTextOtherwise(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	pool := underTheCutDecorator(t, database.Pool)
	for setting, hidden := range map[string]string{
		stringsOff: hiddenByStrings,
		`select set_config('standard_conforming_strings', 'off', true)`: hiddenByStrings,
		`set local client_encoding = 'SJIS'`:                            hiddenByEncoding,
	} {
		for _, level := range txLevels {
			t.Run(level.name+", "+setting, func(t *testing.T) {
				ways := []string{"SendBatch", "SendTxBatchInOneTrip"}
				ways = append(ways, slices.Sorted(maps.Keys(statementSenders(nil)))...)
				for _, way := range ways {
					level.run(t, pool, func(ctx context.Context, tx pgx.Tx) {
						senders := statementSenders(tx)
						for sender, send := range txBatchSenders(pool) {
							senders[sender] = batchOfOne(func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults { return send(ctx, tx, batch) })
						}
						if err := senders[way](ctx, hidden); err != nil && !errors.Is(err, pgx.ErrNoRows) {
							t.Errorf("%s under the default settings: %v", way, err)
						}
						if err := execOf(setting)(ctx, tx); err != nil {
							t.Fatal(err)
						}
						var refused *store.TextSettingError
						if err := senders[way](ctx, hidden); !errors.As(err, &refused) {
							t.Errorf("%s: %v, want a *store.TextSettingError", way, err)
						}
					})
				}
				if !level.cut {
					level.run(t, pool, func(ctx context.Context, tx pgx.Tx) {
						if err := execOf(setting)(ctx, tx); err != nil {
							t.Fatal(err)
						}
						var refused *store.TextSettingError
						if _, err := tx.CopyFrom(ctx, pgx.Identifier{"hidden_rows"}, nil, pgx.CopyFromRows([][]any{{}})); !errors.As(err, &refused) {
							t.Errorf("CopyFrom: %v, want a *store.TextSettingError", err)
						}
					})
				}
				requireNoHiddenRow(t, database)
			})
		}
	}
}

func TestThePoolReplacesAConnectionThatReadsTextOtherwise(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	pool := storetest.SingleConnection(t, database).Pool
	ways := statementSenders(pool)
	ways["SendBatch"] = batchOfOne(pool.SendBatch)
	ways["SendBatchInOneTrip"] = batchOfOne(pool.SendBatchInOneTrip)
	ways["Begin"] = func(ctx context.Context, sql string, _ ...any) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		return errors.Join(execOf(sql)(ctx, tx), tx.Commit(ctx))
	}
	ways["CopyFrom"] = func(ctx context.Context, _ string, _ ...any) error {
		_, err := pool.CopyFrom(ctx, pgx.Identifier{"copied_rows"}, []string{"note"}, pgx.CopyFromRows([][]any{{"copied"}}))
		return err
	}
	if _, err := pool.Exec(t.Context(), `create table copied_rows (note text, backend integer default pg_backend_pid())`); err != nil {
		t.Fatal(err)
	}
	for setting, hidden := range map[string]string{
		`set standard_conforming_strings = off`: hiddenByStrings,
		`set client_encoding = 'SJIS'`:          hiddenByEncoding,
	} {
		for way, send := range ways {
			t.Run(way+", "+setting, func(t *testing.T) {
				ctx := t.Context()
				var before, after int
				if err := pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&before); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `delete from copied_rows; `+setting); err != nil {
					t.Fatal(err)
				}
				if err := send(ctx, hidden); err != nil {
					t.Errorf("the send: %v, want it to run on another connection", err)
				}
				var copied bool
				if err := pool.QueryRow(ctx, `select pg_backend_pid(), exists (select from copied_rows where backend = $1)`, before).Scan(&after, &copied); err != nil || after == before || copied {
					t.Errorf("backend %d follows %d, %v, and that one took the copy: %t; want another one for both", after, before, err, copied)
				}
			})
		}
	}
	requireNoHiddenRow(t, database)
}

func TestABatchIsSentOnlyWherePostgresParsesItWholeFirst(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	batch := func() *pgx.Batch {
		var batch pgx.Batch
		batch.Queue(`select set_config($1, $2, true)`, "standard_conforming_strings", "off")
		batch.Queue(hiddenByStrings)
		return &batch
	}
	for _, mode := range queryModes {
		reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.DefaultQueryExecMode = mode })
		pool := underTheCutDecorator(t, reopened.Pool)
		judge := func(t *testing.T, err error) {
			t.Helper()
			switch {
			case mode == pgx.QueryExecModeCacheStatement:
				if err != nil {
					t.Errorf("the batch: %v", err)
				}
			case !refusedMethod(err):
				t.Errorf("the batch answered %v, want a *store.RefusedMethodError", err)
			}
			requireNoHiddenRow(t, database)
		}
		t.Run("Pool.SendBatch in "+mode.String(), func(t *testing.T) { judge(t, pool.SendBatch(t.Context(), batch()).Close()) })
		t.Run("Pool.SendBatchInOneTrip in "+mode.String(), func(t *testing.T) {
			judge(t, pool.SendBatchInOneTrip(t.Context(), batch()).Close())
		})
		for _, level := range txLevels {
			for sender, send := range txBatchSenders(pool) {
				t.Run(sender+" on "+level.name+" in "+mode.String(), func(t *testing.T) {
					var err error
					level.run(t, pool, func(ctx context.Context, tx pgx.Tx) { err = send(ctx, tx, batch()).Close() })
					if !level.cut {
						judge(t, err)
						return
					}
					requireNoHiddenRow(t, database)
					// At a cut SendBatch sends each statement alone, and a one-trip batch prepares nothing.
					if sender == "SendBatch" && mode == pgx.QueryExecModeSimpleProtocol {
						if !refusedMethod(err) {
							t.Errorf("the batch at a cut answered %v, want its argument refused", err)
						}
						return
					}
					var setting *store.TextSettingError
					var readOnly *pgconn.PgError
					if !errors.As(err, &setting) && (!errors.As(err, &readOnly) || readOnly.Code != pgerrcode.ReadOnlySQLTransaction) ||
						(setting != nil) != (sender == "SendBatch") {
						t.Errorf("the batch at a cut answered %v, want the setting refused, or by Postgres the write in a read-only transaction", err)
					}
				})
			}
		}
	}
}

func TestADatabaseURLWithAnotherQueryModeIsRefused(t *testing.T) {
	t.Parallel()
	for _, mode := range append(queryModes, -1) {
		address := url.URL{Scheme: "postgres", Host: "db.example", Path: "/dispatch"}
		name := strings.ReplaceAll(mode.String(), " ", "_")
		if mode >= 0 {
			address.RawQuery = url.Values{"default_query_exec_mode": {name}}.Encode()
		}
		_, poolErr := store.PoolConfig(address.String())
		_, connErr := store.ConnConfig(address.String())
		for reader, err := range map[string]error{"PoolConfig": poolErr, "ConnConfig": connErr} {
			if safe := mode < 0 || mode == pgx.QueryExecModeCacheStatement; safe != (err == nil) || !safe && !strings.Contains(err.Error(), "default_query_exec_mode="+name) {
				t.Errorf("%s of %s: %v; want it refused by its mode: %t", reader, address.String(), err, !safe)
			}
		}
	}
}

type unnamedOneTrips struct{ store.Conn }

func (c unnamedOneTrips) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	return c.SendTxBatchUnnamed(ctx, tx, batch)
}

func TestAnUnnamedBatchNeedsATransactionThatStaysReadOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openHiddenWrite(t)
	opened, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	pool := store.NewPool(opened, func(inner store.Conn) store.Conn { return unnamedOneTrips{inner} })
	for _, savepoint := range []bool{false, true} {
		for _, access := range []pgx.TxAccessMode{"", pgx.ReadWrite, pgx.ReadOnly} {
			for _, first := range []string{
				stringsOff, `set transaction read write`, `set local transaction_read_only = off`, `set session characteristics as transaction read write`,
			} {
				outer, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: access})
				if err != nil {
					t.Fatal(err)
				}
				tx := outer
				if savepoint {
					if tx, err = outer.Begin(ctx); err != nil {
						t.Fatal(err)
					}
				}
				var batch pgx.Batch
				batch.Queue(first)
				batch.Queue(hiddenByStrings)
				err = pool.SendTxBatchInOneTrip(ctx, tx, &batch).Close()
				var refused *pgconn.PgError
				if byPostgres := errors.As(err, &refused) && refused.Code == pgerrcode.ReadOnlySQLTransaction; !byPostgres && !refusedMethod(err) || byPostgres != (access == pgx.ReadOnly && first == stringsOff) {
					t.Errorf("a savepoint %t, access %q, %s: %v; want the type's refusal, or Postgres's for a write that a read-only transaction hid", savepoint, access, first, err)
				}
				_ = outer.Commit(ctx)
				requireNoHiddenRow(t, database)
			}
		}
	}
}

func TestATransactionThatBeganReadOnlyStaysSo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := openHiddenWrite(t).Pool
	flips := []string{
		`set transaction read write`, `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ WRITE`, `set local transaction_read_only = off`,
		`set "transaction_read_only" to default`, `set U&"transaction_read_only" = off`, `select 1; set transaction read write`,
		`set transaction snapshot '00000003-00000001-1'; set transaction read write`,
	}
	for _, savepoint := range []bool{false, true} {
		outer, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = outer.Rollback(ctx) }()
		tx := outer
		if savepoint {
			if tx, err = outer.Begin(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for _, flip := range flips {
			for way, send := range map[string]func(context.Context, pgx.Tx) error{"Exec": execOf(flip), "SendBatch": batchOf(`select 1`, flip)} {
				if err := send(ctx, tx); !refusedMethod(err) {
					t.Errorf("%s of %q, a savepoint %t: %v, want it refused", way, flip, savepoint, err)
				}
			}
		}
		if err := execOf(`set local statement_timeout = 5000`)(ctx, tx); err != nil {
			t.Errorf("another setting after the refusals: %v", err)
		}
	}
	importing, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = importing.Rollback(ctx) }()
	if err := execOf(`set local statement_timeout = 5000; set transaction snapshot '00000003-00000001-1'`)(ctx, importing); err == nil || refusedMethod(err) {
		t.Errorf("a setting before a snapshot's import: %v, want Postgres's own answer for a snapshot that nobody exported", err)
	}
	writable, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writable.Rollback(ctx) }()
	if err := execOf(`set transaction isolation level repeatable read`)(ctx, writable); err != nil {
		t.Errorf("a transaction that may write set its isolation level: %v", err)
	}
}

func TestThePoolRefusesTransactionControl(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	database := openHiddenWrite(t)
	pool := storetest.SentStore(t, database, sent).Pool
	batches := map[string]func(context.Context, *pgx.Batch) pgx.BatchResults{"SendBatch": pool.SendBatch, "SendBatchInOneTrip": pool.SendBatchInOneTrip}
	ways := statementSenders(pool)
	for name, send := range batches {
		ways[name] = batchOfOne(send)
		ways[name+", last"] = func(ctx context.Context, sql string, args ...any) error {
			var batch pgx.Batch
			batch.Queue(`select 'first'`)
			batch.Queue(sql, args...)
			return send(ctx, &batch).Close()
		}
	}
	queued := func(statements ...string) *pgx.Batch {
		var batch pgx.Batch
		for _, sql := range statements {
			batch.Queue(sql)
		}
		return &batch
	}
	const write = `insert into hidden_rows default values`
	before := len(sent.Statements())
	for way, send := range ways {
		for _, sql := range []string{
			`begin; ` + write + `; commit`, `/* first */ begin`, `start transaction`, `select 1; commit`, `rollback`, `savepoint s`, `commit prepared 'gid'`,
		} {
			var refused *store.TransactionControlError
			if err := send(ctx, sql); !errors.As(err, &refused) {
				t.Errorf("%s of %q: %v, want a *store.TransactionControlError", way, sql, err)
			}
		}
		if err := send(ctx, `select @n`, pgx.NamedArgs{"n": 1}); err == nil {
			t.Errorf("%s sent a statement that an argument rewrites", way)
		}
	}
	for name, send := range batches {
		for _, batch := range []*pgx.Batch{
			queued(`begin`, write, `commit`), queued(`begin`, `copy hidden_rows from stdin`, `commit`), queued(`begin`, `select 1`), queued(`select 1`, `commit`),
			queued(`begin`, `select 1`, `commit`, `select 2`), queued(`begin`, `begin`, `commit`), queued(`begin isolation level serializable`, `select 1`, `commit`),
		} {
			var refused *store.TransactionControlError
			if err := send(ctx, batch).Close(); !errors.As(err, &refused) {
				t.Errorf("%s of %q first of %d: %v, want a *store.TransactionControlError", name, batch.QueuedQueries[1].SQL, batch.Len(), err)
			}
		}
	}
	if after := sent.Statements()[before:]; len(after) != 0 {
		t.Errorf("the refusals sent %v, want nothing", after)
	}
	requireNoHiddenRow(t, database)
	for name, send := range batches {
		if err := send(ctx, queued(`begin`, `lock table hidden_rows in share mode`, `select 1`, `commit`)).Close(); err != nil {
			t.Errorf("%s of a transaction of its own that locks and reads: %v", name, err)
		}
		if err := send(ctx, queued(write)).Close(); err != nil {
			t.Errorf("%s of a write: %v", name, err)
		}
	}
}

func TestABeginSentWithTextOfItsOwnIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent).Pool
	begins := map[string]func(pgx.TxOptions) (pgx.Tx, error){
		"BeginTx":                 func(options pgx.TxOptions) (pgx.Tx, error) { return pool.BeginTx(ctx, options) },
		"BeginTxWithAcquireBound": func(options pgx.TxOptions) (pgx.Tx, error) { return pool.BeginTxWithAcquireBound(ctx, ctx, options) },
	}
	before := len(sent.Statements())
	for _, options := range []pgx.TxOptions{
		{BeginQuery: `begin`},
		{BeginQuery: `begin; set local statement_timeout = 5000`},
		{CommitQuery: `commit`},
		{IsoLevel: `read committed; select 1`},
		{IsoLevel: `READ COMMITTED`},
		{AccessMode: `read write; set local standard_conforming_strings = off`},
		{DeferrableMode: `not deferrable; create table begun (id int); commit; begin`},
	} {
		for name, begin := range begins {
			tx, err := begin(options)
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			if !refusedMethod(err) {
				t.Errorf("%s with %+v: %v, want a *store.RefusedMethodError", name, options, err)
			}
		}
	}
	if after := sent.Statements()[before:]; len(after) != 0 {
		t.Errorf("the refused begins sent %v, want nothing", after)
	}
	for _, isolation := range []pgx.TxIsoLevel{"", pgx.Serializable, pgx.RepeatableRead, pgx.ReadCommitted, pgx.ReadUncommitted} {
		for _, access := range []pgx.TxAccessMode{"", pgx.ReadWrite, pgx.ReadOnly} {
			for _, deferrable := range []pgx.TxDeferrableMode{"", pgx.Deferrable, pgx.NotDeferrable} {
				options := pgx.TxOptions{IsoLevel: isolation, AccessMode: access, DeferrableMode: deferrable}
				tx, err := pool.BeginTx(ctx, options)
				if err != nil {
					t.Errorf("BeginTx with %+v: %v", options, err)
					continue
				}
				var level, readOnly, deferred string
				err = tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only'), current_setting('transaction_deferrable')`).Scan(&level, &readOnly, &deferred)
				if want := string(isolation); err != nil || want != "" && level != want || (readOnly == "on") != (access == pgx.ReadOnly) || (deferred == "on") != (deferrable == pgx.Deferrable) {
					t.Errorf("BeginTx with %+v began %s, read-only %s, deferrable %s, %v", options, level, readOnly, deferred, err)
				}
				_ = tx.Rollback(ctx)
			}
		}
	}
}

func TestBeginSetSendsItsSettingsWithTheBegin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent, storetest.SentStoreWithMaxConns(1)).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (note text)`); err != nil {
		t.Fatal(err)
	}
	before, trips := len(sent.Statements()), sent.RoundTripCount()
	settings := store.StatementTimeoutSetting(7*time.Second) + `; set local lock_timeout = 300`
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if began := sent.Statements()[before:]; sent.RoundTripCount() != trips+1 || began[0].SQL != `begin isolation level repeatable read; `+settings {
		t.Errorf("the begin took %d round trips for %v, want one with the settings behind it", sent.RoundTripCount()-trips, began)
	}
	var isolation, statement, lock string
	if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('statement_timeout'), current_setting('lock_timeout')`).Scan(&isolation, &statement, &lock); err != nil ||
		isolation != "repeatable read" || statement != "7s" || lock != "300ms" {
		t.Errorf("the transaction runs %s under %s and %s, %v; want repeatable read under 7s and 300ms", isolation, statement, lock, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	before = len(sent.Statements())
	begin := func(options pgx.TxOptions, settings string) error {
		tx, err := pool.BeginSet(ctx, options, settings)
		if err != nil {
			return err
		}
		return tx.Rollback(ctx)
	}
	var control *store.TransactionControlError
	if err := begin(pgx.TxOptions{}, `set local lock_timeout = 300; `+recordedWrite+`; commit; begin`); !errors.As(err, &control) {
		t.Errorf("settings that end the transaction: %v, want a *store.TransactionControlError", err)
	}
	if err := begin(pgx.TxOptions{}, preparingBlock); !refusedMethod(err) {
		t.Errorf("settings that run a DO block: %v, want them refused", err)
	}
	if err := begin(pgx.TxOptions{AccessMode: pgx.ReadOnly}, `set transaction read write`); !refusedMethod(err) {
		t.Errorf("settings that make a read-only transaction writable: %v, want them refused", err)
	}
	if after := sent.Statements()[before:]; len(after) != 0 {
		t.Errorf("the refused settings sent %v, want nothing", after)
	}
	if err := begin(pgx.TxOptions{}, `set local lock_timeout = 'no bound'`); err == nil {
		t.Error("a setting that Postgres refuses began a transaction")
	}
	testwait.Eventually(t, "the refused begin's connection to leave the pool", func() bool { return pool.Stat().AcquiredConns() == 0 })

	stepped := false
	writing, err := pool.BeginSet(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
		stepped = true
		return nil
	}), pgx.TxOptions{}, recordedWrite)
	if err != nil {
		t.Fatal(err)
	}
	if err := writing.Commit(ctx); err != nil || !stepped {
		t.Errorf("the commit after settings that wrote took its step: %t, %v; want true", stepped, err)
	}
}
