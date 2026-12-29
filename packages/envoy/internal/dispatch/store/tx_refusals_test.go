package store_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type rowScanner func(pgx.Rows) error

func (s rowScanner) ScanRow(rows pgx.Rows) error { return s(rows) }

const threeRows = `select generate_series(1, 3) as id`

type rowsWay struct {
	name string
	read func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error
}

type batchSender func(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults

func txBatchSenders(pool *store.Pool) map[string]batchSender {
	return map[string]batchSender{
		"SendBatch": func(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
			return tx.SendBatch(ctx, batch)
		},
		"SendTxBatchInOneTrip": func(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
			return pool.SendTxBatchInOneTrip(ctx, tx, batch)
		},
	}
}

func scanRows(rows pgx.Rows, see func(pgx.Rows) error) error {
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(rowScanner(see)); err != nil {
			return err
		}
	}
	rows.Close()
	return rows.Err()
}

// waysToRows is each way that a transaction lets its caller see rows, each of which gives them to see
// once.
func waysToRows(pool *store.Pool) []rowsWay {
	ways := []rowsWay{
		{"Query", func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error {
			rows, err := tx.Query(ctx, threeRows)
			if err != nil {
				return err
			}
			defer rows.Close()
			return see(rows)
		}},
		{"a RowScanner of Query", func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error {
			rows, err := tx.Query(ctx, threeRows)
			if err != nil {
				return err
			}
			return scanRows(rows, see)
		}},
		{"a RowScanner of QueryRow", func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error {
			return tx.QueryRow(ctx, threeRows).Scan(rowScanner(see))
		}},
	}
	ofResults := map[string]func(pgx.BatchResults, func(pgx.Rows) error) error{
		"Query": func(results pgx.BatchResults, see func(pgx.Rows) error) error {
			rows, err := results.Query()
			if err != nil {
				return err
			}
			defer rows.Close()
			return see(rows)
		},
		"a RowScanner of Query": func(results pgx.BatchResults, see func(pgx.Rows) error) error {
			rows, err := results.Query()
			if err != nil {
				return err
			}
			return scanRows(rows, see)
		},
		"a RowScanner of QueryRow": func(results pgx.BatchResults, see func(pgx.Rows) error) error {
			return results.QueryRow().Scan(rowScanner(see))
		},
	}
	ofCallbacks := map[string]func(*pgx.QueuedQuery, func(pgx.Rows) error){
		"QueuedQuery.Query": func(item *pgx.QueuedQuery, see func(pgx.Rows) error) { item.Query(see) },
		"a RowScanner of QueuedQuery.Query": func(item *pgx.QueuedQuery, see func(pgx.Rows) error) {
			item.Query(func(rows pgx.Rows) error { return scanRows(rows, see) })
		},
		"a RowScanner of QueuedQuery.QueryRow": func(item *pgx.QueuedQuery, see func(pgx.Rows) error) {
			item.QueryRow(func(row pgx.Row) error { return row.Scan(rowScanner(see)) })
		},
	}
	for name, read := range ofResults {
		ofCallbacks["a Fn set by hand, "+name] = func(item *pgx.QueuedQuery, see func(pgx.Rows) error) {
			item.Fn = func(results pgx.BatchResults) error { return read(results, see) }
		}
	}
	for sender, send := range txBatchSenders(pool) {
		for _, name := range slices.Sorted(maps.Keys(ofResults)) {
			ways = append(ways, rowsWay{sender + ", " + name, func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error {
				var batch pgx.Batch
				batch.Queue(threeRows)
				results := send(ctx, tx, &batch)
				return errors.Join(ofResults[name](results, see), results.Close())
			}})
		}
		for _, name := range slices.Sorted(maps.Keys(ofCallbacks)) {
			ways = append(ways, rowsWay{sender + ", " + name, func(ctx context.Context, tx pgx.Tx, see func(pgx.Rows) error) error {
				var batch pgx.Batch
				ofCallbacks[name](batch.Queue(threeRows), see)
				return send(ctx, tx, &batch).Close()
			}})
		}
	}
	return ways
}

// eachTransaction runs test on a transaction and on a savepoint of one, each opened now and at a cut.
func eachTransaction(t *testing.T, pool *store.Pool, test func(t *testing.T, ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	now := t.Context()
	for when, ctx := range map[string]context.Context{
		"now": now, "at a cut": asof.WithCut(now, asof.CutAt(time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC))),
	} {
		outer, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", when, err)
		}
		defer func() { _ = outer.Rollback(now) }()
		t.Run("a transaction "+when, func(t *testing.T) { test(t, ctx, outer) })
		savepoint, err := outer.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a savepoint %s: %v", when, err)
		}
		t.Run("a savepoint "+when, func(t *testing.T) { test(t, ctx, savepoint) })
	}
}

func TestTheRowsOfATransactionNeverGiveItsConnection(t *testing.T) {
	t.Parallel()
	pool := underTheCutDecorator(t, store.OpenTestStore(t).Pool)
	ways := waysToRows(pool)
	eachTransaction(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		for _, way := range ways {
			t.Run(way.name, func(t *testing.T) {
				seen := 0
				err := way.read(ctx, tx, func(rows pgx.Rows) error {
					seen++
					if !refusedByPanic(func() { rows.Conn() }) {
						t.Error("the rows gave their connection")
					}
					return nil
				})
				if err != nil || seen != 1 {
					t.Errorf("the rows were seen %d times, %v; want once", seen, err)
				}
			})
		}
	})
}

func TestTheRowsOfATransactionReadAsPgxReadsThem(t *testing.T) {
	t.Parallel()
	pool := underTheCutDecorator(t, store.OpenTestStore(t).Pool)
	ways := waysToRows(pool)
	stop := errors.New("the caller stops at this row")
	eachTransaction(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		usable := func(t *testing.T, after string) {
			t.Helper()
			if err := execOf(`select 1`)(ctx, tx); err != nil {
				t.Errorf("the transaction after %s: %v", after, err)
			}
		}
		for _, way := range ways {
			t.Run("the caller's error, "+way.name, func(t *testing.T) {
				if err := way.read(ctx, tx, func(pgx.Rows) error { return stop }); !errors.Is(err, stop) {
					t.Errorf("the read answered %v, want the caller's error", err)
				}
				usable(t, "the caller's error")
			})
		}
		t.Run("a RowScanner's error ends the rows", func(t *testing.T) {
			rows, err := tx.Query(ctx, threeRows)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			if !rows.Next() {
				t.Fatalf("no row: %v", rows.Err())
			}
			if err := rows.Scan(rowScanner(func(pgx.Rows) error { return stop })); err != stop || rows.Err() != stop || rows.Next() {
				t.Errorf("Scan = %v, then Err = %v; want the scanner's error from both and no further row", err, rows.Err())
			}
			usable(t, "rows that a scanner's error ended")
		})
		collect := func(t *testing.T, rows pgx.Rows) error {
			t.Helper()
			if ids, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(ids, []int{1, 2, 3}) {
				t.Errorf("CollectRows = %v, %v; want 1, 2 and 3", ids, err)
			}
			return nil
		}
		for sender, send := range txBatchSenders(pool) {
			t.Run("CollectRows, "+sender, func(t *testing.T) {
				var batch pgx.Batch
				batch.Queue(threeRows)
				batch.Queue(threeRows)
				batch.Queue(threeRows).Query(func(rows pgx.Rows) error { return collect(t, rows) })
				results := send(ctx, tx, &batch)
				rows, err := results.Query()
				if err != nil {
					t.Fatal(err)
				}
				_ = collect(t, rows)
				rows, err = results.Query()
				if err != nil {
					t.Fatal(err)
				}
				if maps, err := pgx.CollectRows(rows, pgx.RowToMap); err != nil || len(maps) != 3 || maps[2]["id"] != int32(3) {
					t.Errorf("CollectRows to maps = %v, %v; want the ids 1, 2 and 3", maps, err)
				}
				if err := results.Close(); err != nil {
					t.Errorf("close the batch: %v", err)
				}
			})
		}
	})
}

func TestABatchWhoseSendFailedGivesNoRows(t *testing.T) {
	t.Parallel()
	refused := errors.New("the send failed")
	results := store.FailedTxResultsForTest(refused)
	if rows, err := results.Query(); rows != nil || err != refused {
		t.Errorf("Query = %T, %v; want no rows and the send's error", rows, err)
	}
	if err := results.QueryRow().Scan(new(int)); err != refused {
		t.Errorf("the row's Scan = %v, want the send's error", err)
	}
}

func TestACallbackSetAfterTheSendIsNeverCalled(t *testing.T) {
	t.Parallel()
	pool := underTheCutDecorator(t, store.OpenTestStore(t).Pool)
	eachTransaction(t, pool, func(t *testing.T, ctx context.Context, tx pgx.Tx) {
		for sender, send := range txBatchSenders(pool) {
			t.Run(sender, func(t *testing.T) {
				var batch pgx.Batch
				item := batch.Queue(threeRows)
				results := send(ctx, tx, &batch)
				item.Query(func(rows pgx.Rows) error {
					t.Errorf("a callback set after the send was called; its rows refuse their connection: %t", refusedByPanic(func() { rows.Conn() }))
					return nil
				})
				if err := results.Close(); err != nil {
					t.Errorf("close the batch: %v", err)
				}
			})
		}
	})
}

func TestABatchThatBeginsATransactionIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent).Pool
	outer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outer.Rollback(ctx) }()
	savepoint, err := outer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	senders := map[string]func(context.Context, *pgx.Batch) pgx.BatchResults{
		"Pool.SendBatch": pool.SendBatch, "Pool.SendBatchInOneTrip": pool.SendBatchInOneTrip,
	}
	for level, tx := range map[string]pgx.Tx{"a transaction": outer, "a savepoint": savepoint} {
		for sender, send := range txBatchSenders(pool) {
			senders[sender+" on "+level] = func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults { return send(ctx, tx, batch) }
		}
	}
	const beside = `select 'beside the begin'`
	for name, send := range senders {
		t.Run(name, func(t *testing.T) {
			var opening pgx.Batch
			opening.BeginTx(pgx.TxOptions{})
			opening.Queue(beside)
			results := send(ctx, &opening)
			began := results.Tx()
			if err := results.Close(); !refusedMethod(err) {
				t.Errorf("the batch answered %v, want a *store.RefusedMethodError", err)
			}
			if began != nil {
				t.Errorf("the batch gave the transaction that it began, a %T", began)
				_ = began.Rollback(ctx)
			}
			if slices.ContainsFunc(sent.Statements(), func(statement storetest.SentStatement) bool { return statement.SQL == beside }) {
				t.Error("the refused batch was sent")
			}
		})
	}
}

func TestABeginThatIsNotPlainIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (id bigint generated always as identity, note text not null)`); err != nil {
		t.Fatal(err)
	}
	const hidden = `; ` + recordedWrite + `; commit; begin`
	for name, options := range map[string]pgx.TxOptions{
		"a comment hides a commit":           {BeginQuery: `begin /* ; select 1 -- */` + hidden},
		"a quote hides a commit":             {BeginQuery: `select '; --'` + hidden},
		"begin in capitals":                  {BeginQuery: `BEGIN`},
		"a blank before the begin":           {BeginQuery: ` begin`},
		"a start transaction":                {BeginQuery: `start transaction; select 1`},
		"an isolation level with a commit":   {IsoLevel: pgx.ReadCommitted + hidden},
		"an access mode with a comment":      {AccessMode: pgx.ReadWrite + ` /* ; select 1 -- */` + hidden},
		"a deferrable mode with a statement": {DeferrableMode: pgx.NotDeferrable + hidden},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(sent.Statements())
			tx, err := pool.BeginTx(ctx, options)
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			var control *store.TransactionControlError
			if !refusedMethod(err) && !errors.As(err, &control) {
				t.Errorf("BeginTx with %+v: %v, want it refused", options, err)
			}
			if after := sent.Statements()[before:]; len(after) != 0 {
				t.Errorf("the refused begin sent %v, want nothing", after)
			}
			var stored int
			if err := pool.QueryRow(ctx, `select count(*) from tx_items`).Scan(&stored); err != nil || stored != 0 {
				t.Errorf("the refused begin query stored %d rows, %v; want none", stored, err)
			}
		})
	}
}
