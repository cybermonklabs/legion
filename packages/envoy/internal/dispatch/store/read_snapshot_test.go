//go:build testhooks

package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

type snapshotRead struct {
	scope, mapped, copied string
	argument              any
	scanned, between      func()
}

func (r snapshotRead) run(t *testing.T, ctx context.Context, pool *Pool) ([]string, error) {
	t.Helper()
	read := make([]string, 0, 3)
	first := &pgx.Batch{}
	var arguments []any
	if r.argument != nil {
		arguments = append(arguments, r.argument)
	}
	first.Queue(r.scope, arguments...).QueryRow(func(row pgx.Row) error {
		if r.scanned != nil {
			r.scanned()
		}
		var scope string
		if err := row.Scan(&scope); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		read = append(read, scope)
		return nil
	})
	snapshot, err := pool.ReadSnapshot(ctx, first)
	if err != nil {
		return read, err
	}
	defer snapshot.Rollback(ctx)
	var one int
	if err := pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Errorf("a pool read inside the snapshot: %v, want ErrNestedAcquire", err)
	}
	if read[0] == "" {
		return read, nil
	}
	if r.between != nil {
		r.between()
	}
	var mapped string
	if err := snapshot.QueryRow(ctx, r.mapped).Scan(&mapped); err != nil {
		return read, err
	}
	read = append(read, mapped)
	last := &pgx.Batch{}
	if r.copied != "" {
		last.Queue(r.copied).QueryRow(func(row pgx.Row) error {
			var copied string
			err := row.Scan(&copied)
			read = append(read, copied)
			return err
		})
	}
	err = snapshot.Commit(ctx, last)
	return read, err
}

func (r snapshotRead) runTo(t *testing.T, ctx context.Context, pool *Pool) (read []string, panicked any, err error) {
	t.Helper()
	defer func() { panicked = recover() }()
	read, err = r.run(t, ctx, pool)
	return read, nil, err
}

type panickingArgument struct{ value any }

func (p panickingArgument) Value() (driver.Value, error) { panic(p.value) }

type sentTrips struct {
	mu    sync.Mutex
	trips []string
	held  atomic.Int32
}

func (*sentTrips) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (s *sentTrips) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn != nil {
		s.held.Add(1)
	}
}

func (s *sentTrips) TraceRelease(*pgxpool.Pool, pgxpool.TraceReleaseData) { s.held.Add(-1) }

func (s *sentTrips) record(trip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trips = append(s.trips, trip)
}

func (s *sentTrips) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	trips := s.trips
	s.trips = nil
	return trips
}

func (s *sentTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.record("query: " + data.SQL)
	return ctx
}

func (s *sentTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, len(data.Batch.QueuedQueries))
	for index, queued := range data.Batch.QueuedQueries {
		statements[index] = queued.SQL
	}
	s.record("batch: " + strings.Join(statements, "; "))
	return ctx
}

func (s *sentTrips) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *sentTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *sentTrips) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	s.record("copy " + data.TableName.Sanitize())
	return ctx
}

func (s *sentTrips) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

const (
	snapshotBegin  = "begin isolation level repeatable read read only"
	snapshotScope  = "select 'scope'::text"
	snapshotMap    = "select 'map'::text"
	snapshotCopy   = "select 'copy'::text"
	snapshotFailed = "select (1 / 0)::text"
)

func TestReadOnlyBatchesReleaseTheConnectionOnEveryExit(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trips
	})
	pool := database.Pool
	failedSQL := func(err error) bool {
		return ReadSQLState(err).Is(pgerrcode.DivisionByZero)
	}
	fault := errors.New("the callback's own panic")
	panicOnScan := func() { panic(fault) }
	ownPanic := func(value any) bool { return value == any(fault) }
	anyPanic := func(value any) bool { return value != nil }
	cancelled, cancel := context.WithCancel(context.Background())
	for _, row := range []struct {
		name   string
		ctx    context.Context
		read   snapshotRead
		want   []string
		failed func(error) bool
		panics func(any) bool
		trips  []string
	}{
		{
			name: "a read with copies commits with them",
			read: snapshotRead{scope: snapshotScope, mapped: snapshotMap, copied: snapshotCopy},
			want: []string{"scope", "map", "copy"},
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope,
				"query: " + snapshotMap,
				"batch: " + snapshotCopy + "; commit",
			},
		},
		{
			name: "a read with no copy sends its COMMIT alone",
			read: snapshotRead{scope: snapshotScope, mapped: snapshotMap},
			want: []string{"scope", "map"},
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope,
				"query: " + snapshotMap,
				"query: commit",
			},
		},
		{
			name: "a scope that answers no row rolls back",
			read: snapshotRead{scope: snapshotScope + " where false", mapped: snapshotMap},
			want: []string{""},
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope + " where false",
				"query: rollback",
			},
		},
		{
			name:   "an SQL failure in the first group rolls back",
			read:   snapshotRead{scope: snapshotFailed, mapped: snapshotMap},
			want:   []string{},
			failed: failedSQL,
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotFailed,
				"query: rollback",
			},
		},
		{
			name:   "an SQL failure in the map's group rolls back",
			read:   snapshotRead{scope: snapshotScope, mapped: snapshotFailed},
			want:   []string{"scope"},
			failed: failedSQL,
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope,
				"query: " + snapshotFailed,
				"query: rollback",
			},
		},
		{
			name:   "an SQL failure in the copies' group rolls back",
			read:   snapshotRead{scope: snapshotScope, mapped: snapshotMap, copied: snapshotFailed},
			want:   []string{"scope", "map", ""},
			failed: failedSQL,
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope,
				"query: " + snapshotMap,
				"batch: " + snapshotFailed + "; commit",
				"query: rollback",
			},
		},
		{
			name: "a scan that fails in the first group rolls back",
			read: snapshotRead{scope: "select null::text", mapped: snapshotMap},
			want: []string{},
			failed: func(err error) bool {
				return err != nil && strings.Contains(err.Error(), "cannot scan NULL")
			},
			trips: []string{
				"batch: " + snapshotBegin + "; select null::text",
				"query: rollback",
			},
		},
		{
			name:   "a context cancelled between two groups rolls back on a context of its own",
			ctx:    cancelled,
			read:   snapshotRead{scope: snapshotScope, mapped: snapshotMap, between: cancel},
			want:   []string{"scope"},
			failed: func(err error) bool { return errors.Is(err, context.Canceled) },
			trips: []string{
				"batch: " + snapshotBegin + "; " + snapshotScope,
				"query: " + snapshotMap,
				"query: rollback",
			},
		},
		{
			name:   "a panic in the first group's callback gives the connection back",
			read:   snapshotRead{scope: snapshotScope, mapped: snapshotMap, scanned: panicOnScan},
			panics: ownPanic,
			trips:  []string{"batch: " + snapshotBegin + "; " + snapshotScope},
		},
		{
			name:   "a panic before the first group is sent gives the connection back, whatever panic pgx makes of it",
			read:   snapshotRead{scope: "select $1::text", mapped: snapshotMap, argument: panickingArgument{fault}},
			panics: anyPanic,
			trips:  []string{"batch: " + snapshotBegin + "; select $1::text"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := row.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			ctx = poolguard.WithTransactionTracking(ctx)
			before := snapshotBackendPID(t, pool)
			trips.take()
			read, panicked, err := row.read.runTo(t, ctx, pool)
			sent := trips.take()
			if row.panics == nil && panicked != nil {
				t.Fatalf("the read panicked with %v", panicked)
			}
			if row.panics != nil && !row.panics(panicked) {
				t.Errorf("the read panicked with %v, want its own panic", panicked)
			}
			if row.failed == nil && err != nil {
				t.Fatalf("the read failed: %v", err)
			}
			if row.failed != nil && !row.failed(err) {
				t.Fatalf("the read answered %v, want its failure", err)
			}
			if strings.Join(read, ",") != strings.Join(row.want, ",") {
				t.Errorf("the read's groups answered %q, want %q", read, row.want)
			}
			if !slices.Equal(sent, row.trips) {
				t.Errorf("the read sent %q, want %q", sent, row.trips)
			}
			if poolguard.HoldsPooledConnection(ctx) {
				t.Errorf("the caller's mark still holds a connection once the read ended")
			}
			if held := trips.held.Load(); held != 0 {
				t.Fatalf("the read ended and kept %d connections, want none", held)
			}
			var isolation, readOnly string
			var backend uint32
			if err := pool.QueryRow(poolguard.WithTransactionTracking(context.Background()), `
				select current_setting('transaction_isolation'), current_setting('transaction_read_only'), pg_backend_pid()
			`).Scan(&isolation, &readOnly, &backend); err != nil {
				t.Fatalf("the read after it: %v", err)
			}
			if isolation != "read committed" || readOnly != "off" {
				t.Errorf("the read after it ran at %s with read only %s, want a connection outside the snapshot: read committed, read only off", isolation, readOnly)
			}
			if row.panics == nil && backend != before {
				t.Errorf("the read after it ran on backend %d, want %d, the connection the read gave back", backend, before)
			}
			if row.panics != nil && backend == before {
				t.Errorf("the read after it ran on backend %d, whose batch was not read to its end", backend)
			}
		})
		if held := trips.held.Load(); held != 0 {
			t.Fatalf("%q kept the pool's one connection, so no later row can run", row.name)
		}
	}

	held, release := poolguard.HoldsConnection(context.Background())
	defer release()
	trips.take()
	if _, err := pool.ReadSnapshot(held, &pgx.Batch{}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("a snapshot for a caller holding a connection: %v, want ErrNestedAcquire", err)
	}
	if sent := trips.take(); len(sent) != 0 {
		t.Errorf("the refused snapshot sent %q, want nothing", sent)
	}
}

func TestAReadSnapshotInOneTripGivesItsConnectionBackOutsideTheSnapshot(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trips
	})
	pool := database.Pool
	own := errors.New("the callback's own refusal")
	scan := func(into *[]string) func(pgx.Row) error {
		return func(row pgx.Row) error {
			var value string
			err := row.Scan(&value)
			*into = append(*into, value)
			return err
		}
	}
	for _, tc := range []struct {
		name   string
		second string
		refuse error
		want   []string
		failed func(error) bool
		trips  []string
	}{
		{"a read that succeeds", snapshotMap, nil, []string{"scope", "map"}, func(err error) bool { return err == nil },
			[]string{"batch: " + snapshotBegin + "; " + snapshotScope + "; " + snapshotMap + "; commit"}},
		{"a statement that fails", snapshotFailed, nil, []string{"scope", ""}, func(err error) bool { return ReadSQLState(err).Is(pgerrcode.DivisionByZero) },
			[]string{"batch: " + snapshotBegin + "; " + snapshotScope + "; " + snapshotFailed + "; commit", "query: rollback"}},
		{"a callback that refuses", snapshotMap, own, []string{"scope"}, func(err error) bool { return err == own },
			[]string{"batch: " + snapshotBegin + "; " + snapshotScope + "; " + snapshotMap + "; commit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			before := snapshotBackendPID(t, pool)
			trips.take()
			var read []string
			batch := &pgx.Batch{}
			batch.Queue(snapshotScope).QueryRow(func(row pgx.Row) error {
				if err := scan(&read)(row); err != nil {
					return err
				}
				return tc.refuse
			})
			batch.Queue(tc.second).QueryRow(scan(&read))
			err := pool.ReadSnapshotInOneTrip(ctx, batch)
			sent := trips.take()
			if !tc.failed(err) || !slices.Equal(read, tc.want) {
				t.Errorf("it read %q and answered %v, want %q", read, err, tc.want)
			}
			if !slices.Equal(sent, tc.trips) {
				t.Errorf("it sent %q, want %q", sent, tc.trips)
			}
			if held := trips.held.Load(); held != 0 || poolguard.HoldsPooledConnection(ctx) {
				t.Fatalf("it ended and kept %d connections, and its caller holds one %t, want none", held, poolguard.HoldsPooledConnection(ctx))
			}
			var isolation string
			if err := pool.QueryRow(context.Background(), "select current_setting('transaction_isolation')").Scan(&isolation); err != nil || isolation != "read committed" {
				t.Errorf("the read after it ran at %q, %v, want read committed", isolation, err)
			}
			if after := snapshotBackendPID(t, pool); after != before {
				t.Errorf("the read after it ran on backend %d, want %d, the connection that it gave back", after, before)
			}
		})
	}
}

func snapshotBackendPID(t *testing.T, pool *Pool) uint32 {
	t.Helper()
	var backend uint32
	if err := pool.QueryRow(context.Background(), "select pg_backend_pid()").Scan(&backend); err != nil {
		t.Fatalf("read the pool's connection: %v", err)
	}
	return backend
}

func queueProbe(into *[]int) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(into) })
	return batch
}

func TestAReadSnapshotOfTheRequestPoolReadsByTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	background := context.Background()
	var resolved, committed atomic.Int64
	checked := WithViewerSource(background, func(context.Context) (*PreparedViewer, error) {
		return Prepare(Viewer{Sees: []string{"PUB", "PRIV"}})
	})
	revoked := WithTransactionViewerSource(checked, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		if options.IsoLevel != pgx.RepeatableRead || options.AccessMode != pgx.ReadOnly {
			return nil, nil, fmt.Errorf("wrong options: %+v", options)
		}
		prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
		return context.WithValue(ctx, transactionViewerTestKey{}, resolved.Add(1)), prepared, err
	})
	step := func(context.Context, pgx.Tx) error { committed.Add(1); return nil }
	ctx := poolguard.WithTransactionTracking(WithBeforeRequestWriteCommit(WithBeforeCommit(WithFenceStep(revoked, step), step), step))

	var first, last []int
	snapshot, err := request.ReadSnapshot(ctx, queueProbe(&first))
	if err != nil {
		t.Fatalf("open the snapshot: %v", err)
	}
	defer snapshot.Rollback(ctx)
	if !slices.Equal(first, []int{1}) {
		t.Errorf("the first batch of a snapshot whose reader lost PRIV read %v, want the public row alone", first)
	}
	if carried := TransactionContext(snapshot.Tx()); carried == nil || carried.Value(transactionViewerTestKey{}) != int64(1) {
		t.Errorf("the snapshot's transaction carries %v, want the context its viewer was resolved in", carried)
	}
	if later := readProbe(t, ctx, snapshot); !slices.Equal(later, []int{1}) {
		t.Errorf("a later read of the snapshot read %v, want the public row alone", later)
	}
	if err := snapshot.Commit(ctx, queueProbe(&last)); err != nil {
		t.Fatalf("commit with the last batch: %v", err)
	}
	if !slices.Equal(last, []int{1}) {
		t.Errorf("the last batch read %v, want the public row alone", last)
	}
	if resolved.Load() != 1 || committed.Load() != 0 {
		t.Errorf("the snapshot resolved its viewer %d times and took %d commit steps, want 1 and none", resolved.Load(), committed.Load())
	}
	if poolguard.HoldsPooledConnection(ctx) {
		t.Error("the caller's mark still holds a connection once the snapshot ended")
	}

	var whole []int
	if err := request.ReadSnapshotInOneTrip(ctx, queueProbe(&whole)); err != nil || !slices.Equal(whole, []int{1}) {
		t.Errorf("a snapshot in one trip read %v and answered %v, want the public row alone", whole, err)
	}
	if resolved.Load() != 2 || committed.Load() != 0 || poolguard.HoldsPooledConnection(ctx) {
		t.Errorf("a snapshot in one trip resolved its viewer %d times, took %d commit steps and left its caller a connection %t, want one more, none and none",
			resolved.Load(), committed.Load(), poolguard.HoldsPooledConnection(ctx))
	}

	var failed []int
	broken := queueProbe(&failed)
	broken.Queue("select 1/0")
	opened, err := request.ReadSnapshot(ctx, broken)
	if opened != nil {
		defer opened.Rollback(ctx)
	}
	if err == nil || poolguard.HoldsPooledConnection(ctx) {
		t.Errorf("a first batch that fails answered %v and the caller holds a connection %t, want its failure and none", err, poolguard.HoldsPooledConnection(ctx))
	}
	for _, refused := range []struct {
		name string
		ctx  context.Context
		want error
	}{{"no viewer", background, ErrNoViewer}, {"no viewer source for a transaction", checked, ErrNoTransactionViewer}} {
		var rows []int
		opened, err := request.ReadSnapshot(refused.ctx, queueProbe(&rows))
		if opened != nil {
			defer opened.Rollback(refused.ctx)
		}
		if !errors.Is(err, refused.want) || rows != nil {
			t.Errorf("a snapshot with %s read %v and answered %v, want no read and %v", refused.name, rows, err, refused.want)
		}
	}
	var every []int
	system, err := request.ReadSnapshot(WithSystemWork(background), queueProbe(&every))
	if err != nil {
		t.Fatalf("open a snapshot for the server's own work: %v", err)
	}
	system.Rollback(background)
	if !slices.Equal(every, []int{1, 2, 3}) {
		t.Errorf("the server's own work read %v in its snapshot, want every row", every)
	}
}
