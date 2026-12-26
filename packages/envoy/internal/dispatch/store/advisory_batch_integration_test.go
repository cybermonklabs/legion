package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRegistryBatchesUseTheStorePoolRootAndSavepointSenders(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	for _, name := range []string{"pool", "root", "savepoint"} {
		t.Run(name, func(t *testing.T) {
			pool := storetest.SingleConnection(t, database).Pool
			var sender advisorystore.BatchSender = pool
			if name != "pool" {
				root := begin(t, ctx, pool)
				sender = root
				if name == "savepoint" {
					sender = begin(t, ctx, root)
				}
			}
			for _, take := range []advisorystore.Take{advisorystore.LockIssueRank(name), advisorystore.TryBuildAnnounce()} {
				var batch pgx.Batch
				var locks advisorystore.Batch
				sql, args := take.SQL()
				called := false
				query := batch.Queue(sql, args...)
				query.Query(func(rows pgx.Rows) error {
					called = true
					requireRefusalPanic(t, func() { _ = rows.Conn() })
					for rows.Next() {
					}
					return rows.Err()
				})
				locks.Track(query, take)
				batch.Queue("select 42").QueryRow(func(row pgx.Row) error {
					var got int
					if err := row.Scan(&got); err != nil {
						return err
					}
					if got != 42 {
						t.Fatalf("following callback read %d, want 42", got)
					}
					return nil
				})
				if err := locks.Send(ctx, sender, &batch).Close(); err != nil {
					t.Fatal(err)
				}
				if !called {
					t.Fatal("the guarded take callback did not run")
				}
			}
		})
	}
}

func TestRegistryPreparationRecordsMatchTheWireAndKeepSavedWritesPrecise(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	for _, row := range []struct {
		name                                     string
		parentWrite, childWrite, release, marked bool
	}{
		{name: "cold lock only"},
		{name: "prepared write rolled back", childWrite: true},
		{name: "parent write survives preparation", parentWrite: true, childWrite: true, marked: true},
		{name: "child write released", childWrite: true, release: true, marked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			wire := new(storetest.SentStatements)
			pool := storetest.SentStore(t, database, wire, storetest.SentStoreWithMaxConns(1)).Pool
			var records []store.RanStatement
			marks := 0
			attemptCtx, attempt := store.WithAttempt(store.ObserveStatements(ctx, func(s store.RanStatement) { records = append(records, s) }))
			attemptCtx = store.WithBeforeCommit(attemptCtx, func(context.Context, pgx.Tx) error { marks++; return nil })
			root := begin(t, attemptCtx, pool)
			if row.parentWrite {
				execute(t, ctx, root, writeItem, 101)
			}
			child := begin(t, ctx, root)
			fromRecord, fromWire := len(records), wire.RoundTripCount()
			var batch pgx.Batch
			restore := store.QueueLiftDefaultStatementTimeout(&batch)
			batch.Queue("select pg_advisory_xact_lock(7304001)")
			if row.childWrite {
				batch.Queue(writeItem, 102)
			}
			restore()
			if err := child.SendBatch(ctx, &batch).Close(); err != nil {
				t.Fatal(err)
			}
			var prepared, controls, executed []string
			for _, statement := range records[fromRecord:] {
				switch statement.Phase {
				case store.StatementPrepare:
					prepared = append(prepared, statement.SQL)
				case store.StatementPrepareControl:
					controls = append(controls, statement.SQL)
				case "":
					if statement.SQL != "" {
						executed = append(executed, statement.SQL)
					}
				default:
					t.Fatalf("unknown physical phase %q", statement.Phase)
				}
			}
			var wirePrepared, wireControls, wireExecuted []string
			for _, trip := range wire.RoundTripsSince(fromWire) {
				if len(trip.Statements) == 0 {
					wirePrepared = append(wirePrepared, trip.Prepared...)
				}
				if trip.Kind == storetest.RoundTripSimple {
					if len(trip.Statements) != 0 {
						wireControls = append(wireControls, trip.Statements[0].SQL)
					}
					continue
				}
				for _, statement := range trip.Statements {
					wireExecuted = append(wireExecuted, statement.SQL)
				}
			}
			if !slices.Equal(prepared, wirePrepared) || !slices.Equal(controls, wireControls) || !slices.Equal(executed, wireExecuted) {
				t.Fatalf("record versus wire: prepared %q / %q; controls %q / %q; executed %q / %q", prepared, wirePrepared, controls, wireControls, executed, wireExecuted)
			}
			if len(controls) != 2 || len(prepared) != batch.Len() || (row.childWrite && !slices.Contains(prepared, writeItem)) {
				t.Fatalf("cold preparation records %q, controls %q, want every span text and its temporary savepoint scope", prepared, controls)
			}
			if row.release {
				commit(t, ctx, child)
			} else if err := store.RollbackAndRelease(ctx, child); err != nil {
				t.Fatal(err)
			}
			commit(t, ctx, root)
			if (marks == 1) != row.marked || attempt.MadeDurable() != row.marked {
				t.Fatalf("marks %d, durable %t, want saved write %t", marks, attempt.MadeDurable(), row.marked)
			}
			wantTransactions := 0
			if row.parentWrite || row.childWrite {
				wantTransactions = 1
			}
			if got := attempt.WritingTransactions(); got != wantTransactions {
				t.Fatalf("writing transactions %d, want %d; preparation must start none", got, wantTransactions)
			}
			if blind := wire.Blind(); len(blind) != 0 {
				t.Fatalf("wire recorder missed %v", blind)
			}
			execute(t, ctx, database.Pool, "truncate classed_items")
		})
	}
}

type unchangedSideEffectRewriter struct{ called bool }

func (r *unchangedSideEffectRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	r.called = true
	_, err := conn.Exec(ctx, "insert into classed_items values (7304999)")
	return sql, args, err
}

func TestRegistryMetadataNeverAdmitsASideEffectingUnchangedSQLRewriter(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	wire := new(storetest.SentStatements)
	pool := storetest.SentStore(t, database, wire, storetest.SentStoreWithMaxConns(1)).Pool
	if err := pool.QueryRow(ctx, "select 1").Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pool", "root", "savepoint"} {
		t.Run(name, func(t *testing.T) {
			var sender advisorystore.BatchSender = pool
			if name != "pool" {
				sender = begin(t, ctx, pool)
				if name == "savepoint" {
					sender = begin(t, ctx, sender.(pgx.Tx))
				}
			}
			for _, shape := range []string{"plain", "lift", "take"} {
				rewriter := new(unchangedSideEffectRewriter)
				var batch pgx.Batch
				var locks advisorystore.Batch
				restore := func() {}
				if shape == "lift" {
					restore = store.QueueLiftDefaultStatementTimeout(&batch)
				}
				if shape == "take" {
					locks.Queue(&batch, advisorystore.TryBuildAnnounce())
				}
				batch.Queue("select 1", rewriter)
				restore()
				before := wire.RoundTripCount()
				requireRefusal(t, locks.Send(ctx, sender, &batch).Close())
				if rewriter.called || wire.RoundTripCount() != before {
					t.Fatalf("%s: refused rewriter ran=%t or sent wire work", shape, rewriter.called)
				}
			}
		})
	}
}

func TestMalformedRegistryLiftSpansFailBeforeAnyWireWork(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	wire := new(storetest.SentStatements)
	pool := storetest.SentStore(t, database, wire, storetest.SentStoreWithMaxConns(1)).Pool
	if err := pool.QueryRow(ctx, "select 1").Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	for _, shape := range []string{"missing restore", "changed lift", "extra metadata argument", "control in span"} {
		t.Run(shape, func(t *testing.T) {
			var batch pgx.Batch
			restore := store.QueueLiftDefaultStatementTimeout(&batch)
			batch.Queue("select 1")
			restore()
			switch shape {
			case "missing restore":
				batch.QueuedQueries = batch.QueuedQueries[:batch.Len()-1]
			case "changed lift":
				batch.QueuedQueries[1].SQL = "select 9"
			case "extra metadata argument":
				batch.QueuedQueries[0].Arguments = append(batch.QueuedQueries[0].Arguments, 9)
			case "control in span":
				batch.QueuedQueries[2].SQL = "commit"
			}
			before := wire.RoundTripCount()
			if err := pool.SendBatch(ctx, &batch).Close(); err == nil {
				t.Fatal("malformed or unauthorized lift span succeeded")
			}
			if wire.RoundTripCount() != before {
				t.Fatal("malformed or unauthorized span sent wire work")
			}
		})
	}
}

var _ pgx.QueryRewriter = (*unchangedSideEffectRewriter)(nil)
