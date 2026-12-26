package statementtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var copyItems = store.NewStatement("statementtest.copyItems", `copy typed_statement_items (id) from stdin`, store.Copy)

type wireTracer struct {
	mu   sync.Mutex
	sent []string
}

func (w *wireTracer) add(sent string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, sent)
}

func (w *wireTracer) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	sent := w.sent
	w.sent = nil
	return sent
}

func (w *wireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.add(data.SQL)
	return ctx
}

func (w *wireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *wireTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	items := make([]string, len(data.Batch.QueuedQueries))
	for i, item := range data.Batch.QueuedQueries {
		items[i] = item.SQL
	}
	w.add("batch: " + strings.Join(items, "; "))
	return ctx
}

func (w *wireTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (w *wireTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type poolEntry struct {
	name string
	run  func(context.Context, *store.Pool, store.Statement, ...any) error
}

func collected(rows pgx.Rows, err error) error {
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func scanned(row pgx.Row) error {
	var id int32
	err := row.Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

var singleEntries = []poolEntry{
	{"ExecStatement", func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
		_, err := db.ExecStatement(ctx, statement, args...)
		return err
	}},
	{"QueryStatement", func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
		return collected(db.QueryStatement(ctx, statement, args...))
	}},
	{"QueryRowStatement", func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
		return scanned(db.QueryRowStatement(ctx, statement, args...))
	}},
}

var lockWaitEntry = poolEntry{"ExecLockWaitStatement", func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
	return db.ExecLockWaitStatement(ctx, statement, args...)
}}

func tracedPool(t *testing.T, db *store.Store) (*store.Pool, *wireTracer) {
	t.Helper()
	wire := &wireTracer{}
	pool := storetest.Traced(t, db.Pool, wire, nil)
	return pool, wire
}

func TestATypedPoolEntrySendsWhatTheBarePoolCallSends(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	pool, wire := tracedPool(t, db)
	bare := map[string]func(context.Context, *store.Pool, store.Statement, ...any) error{
		"ExecStatement": func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
			_, err := db.Exec(ctx, statement.SQL(), args...)
			return err
		},
		"QueryStatement": func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
			return collected(db.Query(ctx, statement.SQL(), args...))
		},
		"QueryRowStatement": func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
			return scanned(db.QueryRow(ctx, statement.SQL(), args...))
		},
		"ExecLockWaitStatement": func(ctx context.Context, db *store.Pool, statement store.Statement, args ...any) error {
			return store.ExecLockWait(ctx, db, statement.SQL(), args...)
		},
	}
	next := 100
	compare := func(entry poolEntry, statement store.Statement, args func() []any) {
		t.Run(entry.name+"/"+statement.Name(), func(t *testing.T) {
			if err := bare[entry.name](ctx, pool, statement, args()...); err != nil {
				t.Fatal(err)
			}
			want := wire.take()
			if err := entry.run(ctx, pool, statement, args()...); err != nil {
				t.Fatal(err)
			}
			if got := wire.take(); len(want) != 1 || !slices.Equal(got, want) {
				t.Fatalf("the typed entry sent %q, want the bare call's %q, which is one command", got, want)
			}
		})
	}
	none := func() []any { return nil }
	for _, entry := range singleEntries {
		compare(entry, readItems, none)
		compare(entry, rowLock, none)
		compare(entry, returningItem, func() []any { next++; return []any{next} })
	}
	compare(lockWaitEntry, advisoryLock, none)
}

func TestATypedPoolEntryRefusesWhatItDoesNotNameBeforeAnySQL(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	pool, wire := tracedPool(t, db)
	ctx, attempt := store.WithAttempt(ctx)
	refuse := func(entry poolEntry, statement store.Statement, args ...any) {
		t.Run(entry.name+"/"+statement.Name(), func(t *testing.T) {
			err := entry.run(ctx, pool, statement, args...)
			var refused *store.PoolStatementError
			if !errors.As(err, &refused) || refused.Entry != entry.name || refused.Name != statement.Name() || refused.Class != statement.Class() {
				t.Fatalf("the entry answered %v, want its refusal of the named statement", err)
			}
			if sent := wire.take(); len(sent) != 0 {
				t.Fatalf("the refused statement sent %q", sent)
			}
		})
	}
	for _, entry := range append(slices.Clone(singleEntries), lockWaitEntry) {
		refuse(entry, writeQueue)
		refuse(entry, copyItems)
	}
	refuse(lockWaitEntry, insertItem, 1)
	refuse(lockWaitEntry, writingFunction)
	refuse(lockWaitEntry, readItems)
	for _, entry := range singleEntries {
		var mismatch *store.StatementClassError
		if err := entry.run(ctx, pool, incorrectRead, 1); !errors.As(err, &mismatch) || mismatch.Name != incorrectRead.Name() {
			t.Fatalf("%s answered %v for a Write declared Read, want its class refusal", entry.name, err)
		}
		if err := entry.run(ctx, pool, insertItem, rewritingArg{}); err == nil {
			t.Fatalf("%s took an argument that can rewrite its SQL", entry.name)
		}
	}
	if sent := wire.take(); len(sent) != 0 {
		t.Fatalf("a refused statement sent %q", sent)
	}
	if durable, reasons := attempt.Durable(); durable {
		t.Fatalf("a refused statement made its attempt durable: %q", reasons)
	}
	if ids := itemIDs(t, ctx, db); len(ids) != 0 {
		t.Fatalf("refused statements stored %v", ids)
	}
}

func TestATypedPoolWriteWithACommitStepIsRefused(t *testing.T) {
	t.Parallel()
	db, base := fixture(t)
	pool, wire := tracedPool(t, db)
	for _, step := range []struct {
		name string
		with func(context.Context, store.BeforeCommit) context.Context
	}{
		{"every commit", store.WithBeforeCommit},
		{"a request's write", store.WithBeforeRequestWriteCommit},
	} {
		for _, entry := range singleEntries {
			t.Run(step.name+"/"+entry.name, func(t *testing.T) {
				hooks := 0
				hooked := step.with(base, func(context.Context, pgx.Tx) error { hooks++; return nil })
				ctx, attempt := store.WithAttempt(hooked)
				for _, statement := range []store.Statement{returningItem, writingFunction} {
					var args []any
					if statement.Name() == returningItem.Name() {
						args = []any{1}
					}
					var refused *store.PoolStatementError
					if err := entry.run(ctx, pool, statement, args...); !errors.As(err, &refused) || !refused.CommitStep || refused.Name != statement.Name() {
						t.Fatalf("a Write with a commit step answered %v, want its refusal by name", err)
					}
				}
				if sent := wire.take(); len(sent) != 0 {
					t.Fatalf("the refused Write sent %q", sent)
				}
				for _, statement := range []store.Statement{readItems, rowLock} {
					if err := entry.run(ctx, pool, statement); err != nil {
						t.Fatalf("%s with a commit step: %v", statement.Name(), err)
					}
				}
				wire.take()
				if durable, reasons := attempt.Durable(); durable || hooks != 0 {
					t.Fatalf("durable = %q, commit steps run = %d; want none of either", reasons, hooks)
				}
				if err := entry.run(store.AsideFromAttempt(ctx), pool, returningItem, 10); err != nil {
					t.Fatalf("a Write aside from its attempt: %v", err)
				}
				wire.take()
				if ids := itemIDs(t, base, db); !slices.Equal(ids, []int32{10}) {
					t.Fatalf("stored %v, want only the Write made aside from the attempt", ids)
				}
				if _, err := db.Pool.Exec(base, `delete from typed_statement_items`); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	hooks := 0
	ctx := store.WithBeforeCommit(base, func(context.Context, pgx.Tx) error { hooks++; return nil })
	if err := pool.ExecLockWaitStatement(ctx, advisoryLock); err != nil || hooks != 0 {
		t.Fatalf("a lock wait with a commit step = %v after %d steps, want it taken and none run", err, hooks)
	}
}

func TestATypedPoolWriteThatPostgresRefusesLeavesItsAttemptDurable(t *testing.T) {
	t.Parallel()
	db, base := fixture(t)
	if _, err := db.Pool.Exec(base, `insert into typed_statement_items values (1)`); err != nil {
		t.Fatal(err)
	}
	for _, entry := range singleEntries {
		t.Run(entry.name, func(t *testing.T) {
			ctx, attempt := store.WithAttempt(base)
			if err := entry.run(ctx, db.Pool, readItems); err != nil {
				t.Fatal(err)
			}
			if err := entry.run(ctx, db.Pool, rowLock); err != nil {
				t.Fatal(err)
			}
			if durable, reasons := attempt.Durable(); durable {
				t.Fatalf("a read and a lock made the attempt durable: %q", reasons)
			}
			var refused *pgconn.PgError
			if err := entry.run(ctx, db.Pool, returningItem, 1); !errors.As(err, &refused) || refused.Code != "23505" {
				t.Fatalf("the repeated id answered %v, want SQLSTATE 23505", err)
			}
			if durable, _ := attempt.Durable(); !durable {
				t.Fatal("a Write that Postgres refused left its attempt free to run again")
			}
		})
	}
}

func TestATypedLockWaitIsRefusedAtACutBeforeAnySQL(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	pool, wire := tracedPool(t, db)
	atCut := asof.WithCut(ctx, asof.CutAt(time.Now()))
	var refused *store.RefusedAtCutError
	if err := pool.ExecLockWaitStatement(atCut, advisoryLock); !errors.As(err, &refused) {
		t.Fatalf("a lock wait at a cut = %v, want its refusal", err)
	}
	if sent := wire.take(); len(sent) != 0 {
		t.Fatalf("the refused lock wait sent %q", sent)
	}
}

func TestATypedLockWaitOnThePoolOutlastsTheSessionsDefaultAndHoldsNothing(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	pool := storetest.Traced(t, db.Pool, &wireTracer{}, map[string]string{"statement_timeout": "200ms"})
	for _, wait := range []struct {
		name string
		run  func() error
		cut  bool
	}{
		{"the lock-wait entry", func() error { return pool.ExecLockWaitStatement(ctx, advisoryLock) }, false},
		{"the plain entry", func() error { _, err := pool.ExecStatement(ctx, advisoryLock); return err }, true},
	} {
		t.Run(wait.name, func(t *testing.T) {
			holder := openTransaction(t, ctx, db)
			if _, err := advisoryLock.Exec(ctx, holder); err != nil {
				t.Fatal(err)
			}
			waited := make(chan error, 1)
			go func() { waited <- wait.run() }()
			storetest.HoldPastTheDefault(t)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var cut *pgconn.PgError
			err := testwait.Receive(t, "the wait to answer once the lock was let go", waited)
			if wait.cut && (!errors.As(err, &cut) || cut.Code != "57014") || !wait.cut && err != nil {
				t.Fatalf("the wait answered %v; want it cut by the default: %t", err, wait.cut)
			}
			next := openTransaction(t, ctx, db)
			var free bool
			if err := next.QueryRow(ctx, `select pg_try_advisory_xact_lock(7373, 1)`).Scan(&free); err != nil || !free {
				t.Fatalf("the lock after the wait answered is free = %t, %v; want true", free, err)
			}
		})
	}
}

var recordedStatements struct {
	sync.Mutex
	named map[string]store.RanStatement
}

func recordNamedStatements() {
	recordedStatements.named = map[string]store.RanStatement{}
	store.SetClassCensusForTest(&txrecord.Census{Record: func(statement txrecord.Statement, _ *txrecord.Observation) {
		if statement.Name == "" {
			return
		}
		recordedStatements.Lock()
		defer recordedStatements.Unlock()
		recordedStatements.named[statement.Name] = statement
	}})
}

var recordedRead = store.NewStatement("statementtest.recordedRead", `select id from typed_statement_items where id = 71`, store.Read)
var recordedWrite = store.NewStatement("statementtest.recordedWrite", `insert into typed_statement_items (id) values (72)`, store.Write)
var recordedLock = store.NewStatement("statementtest.recordedLock", `select id from typed_statement_items where id = 73 for update`, store.Lock)
var recordedWait = store.NewStatement("statementtest.recordedWait", `select pg_advisory_xact_lock(7373, 74)`, store.Lock)

func TestTheStatementRecordHoldsATypedPoolEntrysNameAndClass(t *testing.T) {
	t.Parallel()
	db, ctx := fixture(t)
	if err := collected(db.Pool.QueryStatement(ctx, recordedRead)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.ExecStatement(ctx, recordedWrite); err != nil {
		t.Fatal(err)
	}
	if err := scanned(db.Pool.QueryRowStatement(ctx, recordedLock)); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.ExecLockWaitStatement(ctx, recordedWait); err != nil {
		t.Fatal(err)
	}
	recordedStatements.Lock()
	defer recordedStatements.Unlock()
	for _, statement := range []store.Statement{recordedRead, recordedWrite, recordedLock, recordedWait} {
		want := store.RanStatement{Name: statement.Name(), SQL: statement.SQL(), Class: statement.Class()}
		if got := recordedStatements.named[statement.Name()]; got != want {
			t.Errorf("the record holds %+v, want %+v", got, want)
		}
	}
}
