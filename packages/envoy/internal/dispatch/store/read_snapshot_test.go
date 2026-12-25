package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/poolguard"
)

// snapshotRead is a read of three dependent groups in one ReadSnapshot, as the question-map route
// reads a source's scope, its document's map and that map's copies: scope is the first group's
// statement, read with the snapshot's BEGIN; mapped the second's, sent once the first has answered;
// copied the last's, sent with the COMMIT, or "" for a COMMIT alone. A scope that answers no row
// ends the read there, as a source on no document does. between runs once the first group has
// answered.
type snapshotRead struct {
	scope, mapped, copied string
	between               func()
}

// run is the read on pool under ctx, and what each group's statement answered. While the snapshot
// is open, the pool refuses ctx a second connection.
func (r snapshotRead) run(t *testing.T, ctx context.Context, pool *Pool) ([]string, error) {
	t.Helper()
	read := make([]string, 0, 3)
	first := &pgx.Batch{}
	first.Queue(r.scope).QueryRow(func(row pgx.Row) error {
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

// sentTrips records each round trip a pool's connections start, a statement sent on its own as
// "query: <sql>" and a batch as "batch: <sql>; <sql>", in order.
type sentTrips struct {
	mu    sync.Mutex
	trips []string
}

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

const (
	snapshotBegin  = "begin isolation level repeatable read read only"
	snapshotScope  = "select 'scope'::text"
	snapshotMap    = "select 'map'::text"
	snapshotCopy   = "select 'copy'::text"
	snapshotFailed = "select (1 / 0)::text"
	// snapshotIssues names a table a cut shadows (asof.Bind), so a statement of a read at a cut is
	// sent bound, behind the shadow's WITH list.
	snapshotIssues = "select count(*)::text from issues"
)

// Every way a ReadSnapshot ends gives its connection back to the pool outside any transaction and
// clears the caller's mark, so the caller's next read takes a clean connection: a read that
// commits, with copies or a COMMIT alone; a scope that answers no row; an SQL failure in the first
// group, the map's or the copies'; a scan that fails while the first group's rows are read; and the
// caller's context cancelled between two groups. The pool holds one connection, so the next read
// takes the very connection the case gave back, and each case keeps it, rolled back where it had
// not committed. The snapshot sends its BEGIN with the first group and its COMMIT with the last.
// A read at a cut, and one whose context carries a commit step, open the pool's existing
// transaction instead, statement by statement, so the cut binds each statement and the step runs
// before the COMMIT. A caller already holding a connection is refused before anything is sent.
func TestReadOnlyBatchesReleaseTheConnectionOnEveryExit(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trips
	})
	pool := database.Pool
	failedSQL := func(err error) bool {
		var refused *pgconn.PgError
		return errors.As(err, &refused) && refused.Code == "22012"
	}
	var stepped, requestStepped int
	cancelled, cancel := context.WithCancel(context.Background())
	for _, row := range []struct {
		name   string
		ctx    context.Context
		read   snapshotRead
		want   []string
		failed func(error) bool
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
			name: "a read at a cut takes the existing transaction, each statement bound",
			ctx:  asof.WithCut(context.Background(), asof.CutAt(time.Now())),
			read: snapshotRead{scope: snapshotIssues, mapped: snapshotIssues, copied: snapshotIssues},
			want: []string{"0", "0", "0"},
			trips: []string{
				"query: " + snapshotBegin,
				"query: with " + snapshotIssues,
				"query: with " + snapshotIssues,
				"query: with " + snapshotIssues,
				"query: commit",
			},
		},
		{
			name: "a read with a commit step takes the existing transaction, which runs it",
			ctx: WithBeforeCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				stepped++
				_, err := tx.Exec(ctx, "select 'step'")
				return err
			}),
			read: snapshotRead{scope: snapshotScope, mapped: snapshotMap, copied: snapshotCopy},
			want: []string{"scope", "map", "copy"},
			trips: []string{
				"query: " + snapshotBegin,
				"batch: " + snapshotScope,
				"query: " + snapshotMap,
				"batch: " + snapshotCopy,
				"query: select 'step'",
				"query: commit",
			},
		},
		{
			name: "a read with a request-write commit step takes the existing transaction",
			ctx: WithBeforeRequestWriteCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				requestStepped++
				_, err := tx.Exec(ctx, "select 'request step'")
				return err
			}),
			read: snapshotRead{scope: snapshotScope, mapped: snapshotMap, copied: snapshotCopy},
			want: []string{"scope", "map", "copy"},
			trips: []string{
				"query: " + snapshotBegin,
				"batch: " + snapshotScope,
				"query: " + snapshotMap,
				"batch: " + snapshotCopy,
				"query: select 'request step'",
				"query: commit",
			},
		},
	} {
		// Sequential: the rows share the pool's one connection, whose state each row reads.
		t.Run(row.name, func(t *testing.T) {
			ctx := row.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			ctx = poolguard.WithTransactionTracking(ctx)
			before := backendOf(t, pool)
			trips.take()
			read, err := row.read.run(t, ctx, pool)
			sent := trips.take()
			if row.failed == nil && err != nil {
				t.Fatalf("the read failed: %v", err)
			}
			if row.failed != nil && !row.failed(err) {
				t.Fatalf("the read answered %v, want its failure", err)
			}
			if strings.Join(read, ",") != strings.Join(row.want, ",") {
				t.Errorf("the read's groups answered %q, want %q", read, row.want)
			}
			if !sameTrips(sent, row.trips) {
				t.Errorf("the read sent %q, want %q", sent, row.trips)
			}
			if poolguard.HoldsPooledConnection(ctx) {
				t.Errorf("the caller's mark still holds a connection once the read ended")
			}
			if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
				t.Errorf("the pool has %d connections out once the read ended, want none", acquired)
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
			if backend != before {
				t.Errorf("the read after it ran on backend %d, want %d, the connection the read gave back", backend, before)
			}
		})
	}
	if stepped != 1 {
		t.Errorf("the commit step ran %d times, want once, in the one read whose context carries it", stepped)
	}
	if requestStepped != 1 {
		t.Errorf("the request-write commit step ran %d times, want once", requestStepped)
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

// sameTrips is whether sent is want, a want of "query: with <sql>" matching a statement sent bound
// at a cut: a WITH list of shadows, then <sql>.
func sameTrips(sent, want []string) bool {
	if len(sent) != len(want) {
		return false
	}
	for index, trip := range want {
		if bound, ok := strings.CutPrefix(trip, "query: with "); ok {
			if !strings.HasPrefix(sent[index], "query: with ") || !strings.HasSuffix(sent[index], "\n"+bound) {
				return false
			}
			continue
		}
		if sent[index] != trip {
			return false
		}
	}
	return true
}

// backendOf is the process id of the connection pool's next read takes.
func backendOf(t *testing.T, pool *Pool) uint32 {
	t.Helper()
	var backend uint32
	if err := pool.QueryRow(context.Background(), "select pg_backend_pid()").Scan(&backend); err != nil {
		t.Fatalf("read the pool's connection: %v", err)
	}
	return backend
}
