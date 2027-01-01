package store_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// pgx's own reader of a text takes the e of where'\' for the start of an escape string, so it finds a
// parameter where Postgres reads a string, and a value that it writes there ends the string.
const (
	misreadText   = `select 1 where'\' = '$1'`
	escapingValue = `; commit; insert into hidden_rows default values; --`
)

func TestPgxWritesNoArgumentIntoAText(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	pool := underTheCutDecorator(t, database.Pool)
	simple := underTheCutDecorator(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	}).Pool)
	modes := map[string]struct {
		pool *store.Pool
		args []any
	}{
		"the mode an argument":          {pool, []any{pgx.QueryExecModeSimpleProtocol, escapingValue}},
		"the mode behind a format":      {pool, []any{pgx.QueryResultFormats{0}, pgx.QueryExecModeSimpleProtocol, escapingValue}},
		"a format behind the mode":      {pool, []any{pgx.QueryExecModeSimpleProtocol, pgx.QueryResultFormats{0}, escapingValue}},
		"the mode of the connection":    {simple, []any{escapingValue}},
		"the mode before another value": {pool, []any{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol, escapingValue}},
	}
	senders := func(to statements) map[string]sqlSender {
		return map[string]sqlSender{"Exec": statementSenders(to)["Exec"], "Query": statementSenders(to)["Query"], "QueryRow": statementSenders(to)["QueryRow"]}
	}
	refuse := func(t *testing.T, way string, send sqlSender, ctx context.Context, args []any) {
		t.Helper()
		if err := send(ctx, misreadText, args...); !refusedMethod(err) {
			t.Errorf("%s: %v, want a *store.RefusedMethodError", way, err)
		}
	}
	for name, mode := range modes {
		t.Run(name+", on the pool", func(t *testing.T) {
			for way, send := range senders(mode.pool) {
				refuse(t, way, send, t.Context(), mode.args)
			}
			requireNoHiddenRow(t, database)
		})
		for _, level := range txLevels {
			t.Run(name+", on "+level.name, func(t *testing.T) {
				level.run(t, mode.pool, func(ctx context.Context, tx pgx.Tx) {
					for way, send := range senders(tx) {
						refuse(t, way, send, ctx, mode.args)
					}
					if err := execOf(`select 1`)(ctx, tx); err != nil {
						t.Errorf("the transaction after the refusals: %v", err)
					}
				})
				requireNoHiddenRow(t, database)
			})
		}
	}
	for name, batched := range map[string]struct {
		text    string
		args    []any
		oneTrip bool
	}{
		"a batch of one":                     {misreadText, []any{escapingValue}, true},
		"a batch of one behind another mode": {`select $1::int where'\' = '$2'`, []any{pgx.QueryExecModeExec, escapingValue}, false},
	} {
		t.Run(name, func(t *testing.T) {
			refuseBatch := func(way string, send sqlSender, ctx context.Context) {
				if err := send(ctx, batched.text, batched.args...); !refusedMethod(err) {
					t.Errorf("%s: %v, want a *store.RefusedMethodError", way, err)
				}
			}
			refuseBatch("Pool.SendBatch", batchOfOne(simple.SendBatch), t.Context())
			if batched.oneTrip {
				refuseBatch("Pool.SendBatchInOneTrip", batchOfOne(simple.SendBatchInOneTrip), t.Context())
			}
			for _, level := range txLevels[:2] {
				level.run(t, simple, func(ctx context.Context, tx pgx.Tx) {
					for sender, send := range txBatchSenders(simple) {
						if sender == "SendTxBatchInOneTrip" && !batched.oneTrip {
							continue
						}
						refuseBatch(sender+" on "+level.name, batchOfOne(func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults { return send(ctx, tx, batch) }), ctx)
					}
				})
			}
			requireNoHiddenRow(t, database)
		})
	}
	t.Run("without arguments the mode stays", func(t *testing.T) {
		for _, send := range []sqlSender{senders(pool)["QueryRow"], batchOfOne(simple.SendBatch)} {
			if err := send(t.Context(), `select 'whole'`); err != nil {
				t.Error(err)
			}
		}
		if err := senders(pool)["QueryRow"](t.Context(), `select 'whole'`, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Error(err)
		}
	})
}

func TestWithLiteralsWritesEachValueWherePostgresReadsAParameter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	const sql = `select $1::text, $2::text[], $3::int, $4::text, '$1', $q$ $1 $q$, "$1" -- $1
		from (select 5 as "$1") named where'\' = $5::text /* $2 */`
	text, err := store.WithLiterals(sql, `it's a \ and $1`, []string{`a"b`, `c'd\e`}, 7, nil, `\`)
	if err != nil {
		t.Fatal(err)
	}
	var note, quoted, dollars string
	var list []string
	var number, column int
	var none *string
	if err := pool.QueryRow(ctx, text).Scan(&note, &list, &number, &none, &quoted, &dollars, &column); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if note != `it's a \ and $1` || !slices.Equal(list, []string{`a"b`, `c'd\e`}) || number != 7 || none != nil || quoted != "$1" || dollars != " $1 " || column != 5 {
		t.Errorf("Postgres read %q, %q, %d, %v, %q, %q and %d from\n%s", note, list, number, none, quoted, dollars, column, text)
	}
	for sql, args := range map[string][]any{
		misreadText:              {escapingValue},
		`select $2`:              {1},
		`select $0`:              {1},
		`select $1, 'unclosed`:   {1},
		`select $1::text`:        {1, 2},
		`select $1 as "no type"`: {struct{ hidden int }{1}},
	} {
		if text, err := store.WithLiterals(sql, args...); err == nil {
			t.Errorf("WithLiterals(%q, %v) = %q, want an error", sql, args, text)
		}
	}
}

type encodedArgument struct{ encode func() (driver.Value, error) }

func (a encodedArgument) Value() (driver.Value, error) { return a.encode() }

func TestAnArgumentCannotMoveTheTransactionThatSendsIt(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	pool := database.Pool
	if _, err := pool.Exec(t.Context(), `create table tx_notes (note text)`); err != nil {
		t.Fatal(err)
	}
	const write = `insert into tx_notes (note) values ($1::text)`
	sends := map[string]func(ctx context.Context, tx pgx.Tx, argument any) error{
		"Exec": func(ctx context.Context, tx pgx.Tx, argument any) error {
			_, err := tx.Exec(ctx, write, argument)
			return err
		},
		"Query": func(ctx context.Context, tx pgx.Tx, argument any) error {
			rows, err := tx.Query(ctx, write+` returning note`, argument)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		},
		"QueryRow": func(ctx context.Context, tx pgx.Tx, argument any) error {
			return tx.QueryRow(ctx, write+` returning note`, argument).Scan(new(string))
		},
		"CopyFrom": func(ctx context.Context, tx pgx.Tx, argument any) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"tx_notes"}, []string{"note"}, pgx.CopyFromRows([][]any{{argument}}))
			return err
		},
	}
	for sender, send := range txBatchSenders(pool) {
		sends[sender] = func(ctx context.Context, tx pgx.Tx, argument any) error {
			var batch pgx.Batch
			batch.Queue(write, argument)
			return send(ctx, tx, &batch).Close()
		}
	}
	moves := map[string]func(ctx context.Context, outer, savepoint pgx.Tx) error{
		"rolls the savepoint back":   func(ctx context.Context, _, savepoint pgx.Tx) error { return savepoint.Rollback(ctx) },
		"rolls it back and releases": func(ctx context.Context, _, savepoint pgx.Tx) error { return store.RollbackAndRelease(ctx, savepoint) },
		"releases the savepoint":     func(ctx context.Context, _, savepoint pgx.Tx) error { return savepoint.Commit(ctx) },
		"rolls the transaction back": func(ctx context.Context, outer, _ pgx.Tx) error { return outer.Rollback(ctx) },
		"commits the transaction":    func(ctx context.Context, outer, _ pgx.Tx) error { return outer.Commit(ctx) },
		"opens a savepoint":          func(ctx context.Context, _, savepoint pgx.Tx) error { _, err := savepoint.Begin(ctx); return err },
		"changes a text setting":     func(ctx context.Context, outer, _ pgx.Tx) error { return execOf(stringsOff)(ctx, outer) },
		"sends a batch":              func(ctx context.Context, _, savepoint pgx.Tx) error { return batchOf(stringsOff)(ctx, savepoint) },
	}
	for sender, send := range sends {
		for move, act := range moves {
			for _, keep := range []bool{true, false} {
				name := sender + ", an argument that " + move
				if !keep {
					name += ", then a rollback to the savepoint"
				}
				t.Run(name, func(t *testing.T) {
					ctx := t.Context()
					stepped := false
					outer, err := pool.Begin(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
						stepped = true
						return nil
					}))
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = outer.Rollback(ctx) }()
					savepoint, err := outer.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					encoded := 0
					if err := send(ctx, savepoint, encodedArgument{func() (driver.Value, error) {
						encoded++
						if err := act(ctx, outer, savepoint); !refusedMethod(err) {
							t.Errorf("the argument's call answered %v, want a *store.RefusedMethodError", err)
						}
						return "written", nil
					}}); err != nil || encoded == 0 {
						t.Fatalf("the send encoded its argument %d times: %v", encoded, err)
					}
					end := savepoint.Rollback
					if keep {
						end = savepoint.Commit
					}
					if err := errors.Join(end(ctx), outer.Commit(ctx)); err != nil {
						t.Fatal(err)
					}
					var stored int
					if err := pool.QueryRow(ctx, `with gone as (delete from tx_notes returning note) select count(*) from gone`).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					if stepped != keep || (stored == 1) != keep {
						t.Errorf("%d rows are stored and the commit took its step: %t; want both: %t", stored, stepped, keep)
					}
				})
			}
		}
	}
}

func TestASendThatFailsLeavesItsTransactionOpenToTheNextCall(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	failing := errors.New("the argument does not encode")
	for name, argument := range map[string]struct {
		encode func(cancel context.CancelFunc) (driver.Value, error)
		panics bool
	}{
		"an argument's error":  {encode: func(context.CancelFunc) (driver.Value, error) { return nil, failing }},
		"a cancelled context":  {encode: func(cancel context.CancelFunc) (driver.Value, error) { cancel(); return "x", nil }},
		"an argument's panic":  {encode: func(context.CancelFunc) (driver.Value, error) { panic(failing) }, panics: true},
		"Postgres's own error": {encode: func(context.CancelFunc) (driver.Value, error) { return "no number", nil }},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sending, cancel := context.WithCancel(ctx)
			defer cancel()
			err = func() (err error) {
				defer func() {
					if recovered := recover(); recovered != nil {
						err = recovered.(error)
					}
				}()
				_, err = tx.Exec(sending, `select $1::text::int`, encodedArgument{func() (driver.Value, error) { return argument.encode(cancel) }})
				return err
			}()
			if err == nil {
				t.Error("the send answered no error")
			}
			if err := tx.Rollback(ctx); refusedMethod(err) || errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("the rollback after it: %v", err)
			}
			testwait.Eventually(t, "the transaction's connection to come back", func() bool { return pool.Stat().AcquiredConns() == 0 })
		})
	}
}

func TestASavepointLeftOpenSendsNothingOnceItsTransactionEnded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.SingleConnection(t, store.OpenTestStore(t)).Pool
	outer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	savepoint, err := outer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := outer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The next borrower's setting shows whether the savepoint still reads the connection.
	if err := pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		if _, err := conn.Exec(ctx, `set standard_conforming_strings = off`); err != nil {
			return err
		}
		for way, err := range map[string]error{
			"Exec":      execOf(`select 1`)(ctx, savepoint),
			"QueryRow":  savepoint.QueryRow(ctx, `select 1`).Scan(new(int)),
			"SendBatch": batchOf(`select 1`)(ctx, savepoint),
			"CopyFrom": func() error {
				_, err := savepoint.CopyFrom(ctx, pgx.Identifier{"issues"}, []string{"key"}, pgx.CopyFromRows(nil))
				return err
			}(),
			"Begin":              func() error { _, err := savepoint.Begin(ctx); return err }(),
			"Commit":             savepoint.Commit(ctx),
			"RollbackAndRelease": store.RollbackAndRelease(ctx, savepoint),
		} {
			var setting *store.TextSettingError
			var answered *pgconn.PgError
			if !errors.Is(err, pgx.ErrTxClosed) || errors.As(err, &setting) || errors.As(err, &answered) {
				t.Errorf("%s: %v, want pgx.ErrTxClosed", way, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
