package store_test

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// execer is the one call every pool this test reaches answers a statement through: a pgx pool, a
// store.Pool and a hijacked connection alike.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// recordedPool is one pool of the store's, as a request reaches it: send runs statements on it on
// ctx. A pool that runs the caller's SQL runs sql alone; a pool whose statements are its own (the
// health probe's read, the registry's admission) ignores sql and sends those, and fixed says so.
type recordedPool struct {
	send  func(ctx context.Context, sql string) error
	fixed bool
}

// TestEveryPoolOfTheStoreRecordsARequestsStatements holds the statement recorder to every pool the
// store opens: each pool field of store.Pool, which the structural read below lists so a pool
// added later fails here by name until it has a row, and the server process registry's pool,
// which processes.Register opens from the shared pool's configuration outside store.Pool.
//
// Each row sends statements on its pool from three contexts at once: two that carry recorders of
// their own, as two requests replayed side by side do, and one that carries none, as the server's
// lifetime does. Each recorder must hold exactly what its own context sent: the row's own SQL, or,
// for a pool whose statements are its own, exactly what one call recorded alone. Neither recorder
// holds a statement of the other's or of the context with none.
//
// A batch keeps each of its queries and a copy the statement pgx sends for it, and no recorder
// keeps an argument's value. TestAStatementWithNoRecorderAllocatesNothing holds the cost of a
// context with no recorder.
func TestEveryPoolOfTheStoreRecordsARequestsStatements(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	pool := database.Pool
	on := func(open func() (execer, error)) func(context.Context, string) error {
		return func(ctx context.Context, sql string) error {
			opened, err := open()
			if err != nil {
				return err
			}
			_, err = opened.Exec(ctx, sql)
			return err
		}
	}
	leases := storetest.RawLeases(t, pool)
	var registered struct {
		mu    sync.Mutex
		every []*processes.Registration
	}
	t.Cleanup(func() {
		registered.mu.Lock()
		defer registered.mu.Unlock()
		for _, registration := range registered.every {
			if err := registration.Deregister(context.Background()); err != nil {
				t.Errorf("deregister the test's server process: %v", err)
			}
		}
	})

	rows := map[string]recordedPool{
		"pool":        {send: on(func() (execer, error) { return pool, nil })},
		"rooms":       {send: on(func() (execer, error) { return pool.Rooms() })},
		"roomAppends": {send: on(func() (execer, error) { return pool.RoomAppends() })},
		"health": {fixed: true, send: func(ctx context.Context, _ string) error {
			_, err := pool.Healthy(ctx)
			return err
		}},
		"listen": {send: func(ctx context.Context, sql string) error {
			conn, err := pool.Listener(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close(context.Background()) }()
			_, err = conn.Exec(ctx, sql)
			return err
		}},
		"leases":     {send: on(func() (execer, error) { return leases, nil })},
		"outbox":     {send: on(func() (execer, error) { return pool.Outbox() })},
		"compaction": {send: on(func() (execer, error) { return pool.Compaction() })},
		"textTrees":  {send: on(func() (execer, error) { return pool.TextTrees() })},
		"horizon":    {send: on(func() (execer, error) { return pool.Horizon() })},
		"registry": {fixed: true, send: func(ctx context.Context, _ string) error {
			registration, err := processes.Register(ctx, pool, processes.Instance{SigningKeys: []string{"statement-recorder-key"}})
			if err != nil {
				return err
			}
			registered.mu.Lock()
			registered.every = append(registered.every, registration)
			registered.mu.Unlock()
			return nil
		}},
	}

	// The structural inventory: every *pgxpool.Pool field of store.Pool has a row of its own name.
	poolType := reflect.TypeFor[*pgxpool.Pool]()
	storeType := reflect.TypeFor[store.Pool]()
	var fields []string
	for index := range storeType.NumField() {
		if field := storeType.Field(index); field.Type == poolType {
			fields = append(fields, field.Name)
		}
	}
	for _, field := range fields {
		if _, listed := rows[field]; !listed {
			t.Errorf("store.Pool holds the pool %s, which this test has no row for: add one that sends a statement on it", field)
		}
	}
	for name := range rows {
		if name != "registry" && !slices.Contains(fields, name) {
			t.Errorf("the row %s names no pool field of store.Pool; fields: %v", name, fields)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		t.Run(name, func(t *testing.T) {
			// A pool whose statements are its own is held to what one call records alone.
			var alone []string
			if row.fixed {
				recorder := &store.StatementRecorder{}
				if err := row.send(store.RecordStatements(context.Background(), recorder), ""); err != nil {
					t.Fatalf("send %s's statements alone: %v", name, err)
				}
				if alone = recorder.Seal(); len(alone) == 0 {
					t.Fatalf("a call on %s with a recorder recorded nothing", name)
				}
			}
			first, second := &store.StatementRecorder{}, &store.StatementRecorder{}
			sends := []struct {
				ctx context.Context
				sql string
			}{
				{store.RecordStatements(context.Background(), first), fmt.Sprintf("select 'first request on %s'::text", name)},
				{store.RecordStatements(context.Background(), second), fmt.Sprintf("select 'second request on %s'::text", name)},
				{context.Background(), fmt.Sprintf("select 'no request on %s'::text", name)},
			}
			var sent sync.WaitGroup
			for _, send := range sends {
				sent.Go(func() {
					if err := row.send(send.ctx, send.sql); err != nil {
						t.Errorf("send %q on %s: %v", send.sql, name, err)
					}
				})
			}
			testwait.Returns(t, "the three sends on "+name+" to end", sent.Wait)
			for index, recorder := range []*store.StatementRecorder{first, second} {
				want := alone
				if !row.fixed {
					want = []string{sends[index].sql}
				}
				if got := recorder.Seal(); !slices.Equal(got, want) {
					t.Errorf("the %s recorder on %s holds %q, want exactly what its own context sent, %q", []string{"first", "second"}[index], name, got, want)
				}
			}
		})
	}

	t.Run("batch_copy_and_arguments", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `create table recorded_copy (n int, word text)`); err != nil {
			t.Fatalf("create the copy's table: %v", err)
		}
		recorder := &store.StatementRecorder{}
		ctx := store.RecordStatements(context.Background(), recorder)
		var echoed string
		if err := pool.QueryRow(ctx, `select $1::text`, "argument-value-kept-nowhere").Scan(&echoed); err != nil {
			t.Fatalf("read one argument back: %v", err)
		}
		batch := &pgx.Batch{}
		batch.Queue(`select 'first of the batch'::text`)
		batch.Queue(`select $1::text`, "batch-argument-kept-nowhere")
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("send the batch: %v", err)
		}
		if _, err := pool.CopyFrom(ctx, pgx.Identifier{"recorded_copy"}, []string{"n", "word"},
			pgx.CopyFromRows([][]any{{1, "copied-value-kept-nowhere"}})); err != nil {
			t.Fatalf("copy one row: %v", err)
		}
		got := recorder.Seal()
		want := []string{
			`select $1::text`,
			`select 'first of the batch'::text`,
			`select $1::text`,
			`copy "recorded_copy" ( "n", "word" ) from stdin binary;`,
		}
		if !slices.Equal(got, want) {
			t.Errorf("the recorder holds %q, want the read, both of the batch's queries and the copy's statement, %q", got, want)
		}
		for _, statement := range got {
			if strings.Contains(statement, "kept-nowhere") {
				t.Errorf("the recorder kept an argument's value: %q", statement)
			}
		}
		if _, err := pool.Exec(ctx, `select 'after the seal'::text`); err != nil {
			t.Fatalf("send a statement after the seal: %v", err)
		}
		if after := recorder.Seal(); !slices.Equal(after, want) {
			t.Errorf("after the seal the recorder holds %q, want what it held at the seal, %q", after, want)
		}
	})
}

// TestAStatementWithNoRecorderAllocatesNothing holds the store's tracer to costing a context with
// no recorder, as every request served outside a statements replay is, no allocation for a
// statement, a batch or a copy.
func TestAStatementWithNoRecorderAllocatesNothing(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts the allocations of every goroutine of the process,
	// and refuses to run in a parallel test.
	pool := store.OpenLatestMigratedTestStore(t).Pool
	tracer := pool.Config().ConnConfig.Tracer
	batches, batched := tracer.(pgx.BatchTracer)
	copies, copied := tracer.(pgx.CopyFromTracer)
	if !batched || !copied {
		t.Fatalf("the store's tracer %T traces no batch or no copy", tracer)
	}
	ctx := context.Background()
	query := pgx.TraceQueryStartData{SQL: `select 1`}
	batch := &pgx.Batch{}
	batch.Queue(`select 1`)
	start := pgx.TraceBatchStartData{Batch: batch}
	copying := pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"recorded_copy"}, ColumnNames: []string{"n"}}
	if allocations := testing.AllocsPerRun(100, func() {
		tracer.TraceQueryStart(ctx, nil, query)
		batches.TraceBatchStart(ctx, nil, start)
		copies.TraceCopyFromStart(ctx, nil, copying)
	}); allocations != 0 {
		t.Errorf("a statement, a batch and a copy on a context with no recorder allocate %v times, want none", allocations)
	}
}
