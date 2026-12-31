package store

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASnapshotReadKeepsItsConnectionWhenItsClientLeavesDuringAStatement(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name string
		read func(ctx context.Context, pool *Pool, sleep string) error
	}{
		{"in the batch of its begin", func(ctx context.Context, pool *Pool, sleep string) error {
			snapshot, err := pool.ReadSnapshot(ctx, batchOf(sleep, "select 1"))
			if err == nil {
				snapshot.Rollback(ctx)
			}
			return err
		}},
		{"in a statement between", func(ctx context.Context, pool *Pool, sleep string) error {
			snapshot, err := pool.ReadSnapshot(ctx, batchOf("select 1"))
			if err != nil {
				return err
			}
			defer snapshot.Rollback(ctx)
			rows, err := snapshot.Query(ctx, sleep)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"in the batch of its commit", func(ctx context.Context, pool *Pool, sleep string) error {
			snapshot, err := pool.ReadSnapshot(ctx, batchOf("select 1"))
			if err != nil {
				return err
			}
			defer snapshot.Rollback(ctx)
			return snapshot.Commit(ctx, batchOf(sleep))
		}},
	} {
		for name, open := range oneConnectionPools {
			t.Run(row.name+", on "+name, func(t *testing.T) {
				pool := open(t, database)
				warmConnections(t, pool.pool, 1)
				before := pool.pool.Stat().NewConnsCount()
				marker := "snapshot abort, " + row.name + ", on " + name
				request := aborttest.Serve(t, func(ctx context.Context) error {
					return row.read(WithViewer(ctx, Viewer{}), pool, "select pg_sleep(30) /* "+marker+" */")
				})
				backend := awaitRunning(t, database.Pool, marker, false, 1, request)[0]
				request.End()
				requireKeptByTheAbort(t, pool.pool, backend, before, request.Answer(t, "the closed snapshot read"))
				requireNextOutsideTheSnapshot(t, pool.pool, backend, before)
			})
		}
	}
}

func TestASnapshotReadKeepsItsConnectionWhenItsClientLeftBeforeItsCommit(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name string
		last *pgx.Batch
	}{
		{"a bare commit", batchOf()},
		{"a commit behind a last statement", batchOf("select 1")},
	} {
		for name, open := range oneConnectionPools {
			t.Run(row.name+", on "+name, func(t *testing.T) {
				pool := open(t, database)
				warmConnections(t, pool.pool, 1)
				before := pool.pool.Stat().NewConnsCount()
				opened := make(chan uint32, 1)
				request := aborttest.Serve(t, func(ctx context.Context) error {
					ctx = WithViewer(ctx, Viewer{})
					var backend uint32
					first := &pgx.Batch{}
					first.Queue("select pg_backend_pid()").QueryRow(func(r pgx.Row) error { return r.Scan(&backend) })
					snapshot, err := pool.ReadSnapshot(ctx, first)
					opened <- backend
					if err != nil {
						return err
					}
					defer snapshot.Rollback(ctx)
					<-ctx.Done()
					return snapshot.Commit(ctx, row.last)
				})
				backend := <-opened
				request.End()
				if err := request.Answer(t, "the snapshot whose client left"); err == nil {
					t.Fatal("the commit of a snapshot whose client had left answered no error")
				}
				requireNextOutsideTheSnapshot(t, pool.pool, backend, before)
			})
		}
	}
}

var oneConnectionPools = map[string]func(t *testing.T, database *Store) *Pool{
	"the system pool":  systemPoolOfOne,
	"the request pool": requestPoolOfOne,
}

func systemPoolOfOne(t *testing.T, database *Store) *Pool {
	t.Helper()
	return abortPool(t, database, func(config *pgxpool.Config) { config.MaxConns = 1 })
}

func requestPoolOfOne(t *testing.T, database *Store) *Pool {
	t.Helper()
	requests, err := OpenRequestPoolForTest(context.Background(), systemPoolOfOne(t, database))
	if err != nil {
		t.Fatalf("open the request pool of one connection: %v", err)
	}
	return requests
}

type slowRollback struct {
	net.Conn
	t      *testing.T
	slowed *atomic.Bool
}

func (c slowRollback) Write(sent []byte) (int, error) {
	if bytes.Contains(sent, []byte("rollback")) {
		c.slowed.Store(true)
		testwait.Span(c.t, 1500*time.Millisecond, "the bound of a snapshot's rollback is a real deadline on its connection, which no fake clock moves and no state shows before it passes, so the rollback itself must take longer than a second")
	}
	return c.Conn.Write(sent)
}

//nolint:paralleltest // its rollback takes 1.5 s of the 3 s that AbortedStatementBound gives it, a wall-clock bound parallel tests' load could push past.
func TestASnapshotKeepsItsConnectionWhenItsRollbackTakesLongerThanASecond(t *testing.T) {
	database := openEmptyTestStore(t)
	var slowed atomic.Bool
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return slowRollback{Conn: conn, t: t, slowed: &slowed}, nil
		}
	})
	warmConnections(t, pool.pool, 1)
	before := pool.pool.Stat().NewConnsCount()
	var backend uint32
	first := &pgx.Batch{}
	first.Queue("select pg_backend_pid()").QueryRow(func(r pgx.Row) error { return r.Scan(&backend) })
	snapshot, err := pool.ReadSnapshot(t.Context(), first)
	if err != nil {
		t.Fatalf("open the snapshot: %v", err)
	}
	snapshot.Rollback(t.Context())
	if !slowed.Load() {
		t.Fatal("no rollback was held for longer than a second, so this test reads nothing")
	}
	requireNextOutsideTheSnapshot(t, pool.pool, backend, before)
}

func batchOf(statements ...string) *pgx.Batch {
	batch := &pgx.Batch{}
	for _, statement := range statements {
		batch.Queue(statement)
	}
	return batch
}

func requireNextOutsideTheSnapshot(t *testing.T, pool *pgxpool.Pool, backend uint32, before int64) {
	t.Helper()
	var next uint32
	var isolation, readOnly string
	if err := pool.QueryRow(context.Background(), `select pg_backend_pid(), current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&next, &isolation, &readOnly); err != nil {
		t.Fatalf("the next statement on the kept connection: %v", err)
	}
	if after := pool.Stat().NewConnsCount(); next != backend || after != before || isolation != "read committed" || readOnly != "off" {
		t.Fatalf("the next statement ran on backend %d (%d dialed), isolation %s, read only %s; want backend %d, none, read committed, off", next, after-before, isolation, readOnly, backend)
	}
}
