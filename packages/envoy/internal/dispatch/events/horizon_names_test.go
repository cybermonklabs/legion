package events

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// horizonWire is what a store's one connection did on the wire: its round trips, one at the first
// read after a write, the statements it sent PostgreSQL to parse (Parse), and the errors
// PostgreSQL answered with (ErrorResponse), each message one line of pgx's protocol trace
// (pgproto3.Frontend.Trace).
type horizonWire struct {
	trips, parses, errors atomic.Int64
}

func (w *horizonWire) Write(line []byte) (int, error) {
	switch {
	case bytes.HasPrefix(line, []byte("F\tParse\t")):
		w.parses.Add(1)
	case bytes.HasPrefix(line, []byte("B\tErrorResponse\t")):
		w.errors.Add(1)
	}
	return len(line), nil
}

// wireCounts is what a horizonWire counted while one call ran.
type wireCounts struct {
	trips, parses, errors int64
}

// during is what w counted while call ran.
func (w *horizonWire) during(call func()) wireCounts {
	trips, parses, errors := w.trips.Load(), w.parses.Load(), w.errors.Load()
	call()
	return wireCounts{w.trips.Load() - trips, w.parses.Load() - parses, w.errors.Load() - errors}
}

// wireTripsConn is a connection's net.Conn, counting its round trips into wire.
type wireTripsConn struct {
	net.Conn
	wire  *horizonWire
	wrote atomic.Bool
}

func (c *wireTripsConn) Write(b []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(b)
}

func (c *wireTripsConn) Read(b []byte) (int, error) {
	if c.wrote.Swap(false) {
		c.wire.trips.Add(1)
	}
	return c.Conn.Read(b)
}

// wiredHorizon is a Horizon on a store of database's of one connection, the store, and what that
// connection does on the wire (horizonWire). The pool never pings the connection before it hands
// it out, which pgxpool does by default to one idle past a second, so a count is the horizon's own.
func wiredHorizon(t *testing.T, database *store.Store) (*Horizon, *store.Store, *horizonWire) {
	t.Helper()
	wire := &horizonWire{}
	single := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &wireTripsConn{Conn: conn, wire: wire}, nil
		}
		build := config.ConnConfig.BuildFrontend
		config.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
			frontend := build(r, w)
			frontend.Trace(wire, pgproto3.TracerOptions{SuppressTimestamps: true})
			return frontend
		}
	})
	return NewHorizon(single.Pool), single, wire
}

// singleConn runs use with the one connection of single.
func singleConn(t *testing.T, single *store.Store, use func(*pgx.Conn)) {
	t.Helper()
	conn, err := single.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take the single connection: %v", err)
	}
	defer conn.Release()
	use(conn.Conn())
}

// requirePrepared fails t unless the one connection of single is marked as holding horizonNames
// exactly where want says.
func requirePrepared(t *testing.T, single *store.Store, want bool, after string) {
	t.Helper()
	singleConn(t, single, func(conn *pgx.Conn) {
		if got := horizonNames.Prepared(conn); got != want {
			t.Fatalf("%s the connection is marked as holding the horizon's statements: %t, want %t", after, got, want)
		}
	})
}

// observeInOneTrip runs an observation and then a mark on horizon, and fails t unless each
// answered in one round trip that sent nothing to parse and drew no error.
func observeInOneTrip(t *testing.T, horizon *Horizon, wire *horizonWire, connection string) {
	t.Helper()
	var err error
	if got := wire.during(func() { _, err = horizon.Safe(t.Context()) }); err != nil || got != (wireCounts{trips: 1}) {
		t.Fatalf("the observation %s answered %v in %+v; want it in one round trip with no parse and no error", connection, err, got)
	}
	if got := wire.during(func() { _, err = horizon.Mark(t.Context()) }); err != nil || got != (wireCounts{trips: 1}) {
		t.Fatalf("the mark %s answered %v in %+v; want it in one round trip with no parse and no error", connection, err, got)
	}
}

// holdEventLog takes the event log ACCESS EXCLUSIVE in a transaction of database's, as a migration
// that rewrites it holds it, which the test's end rolls back where the test has not.
func holdEventLog(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table public.events in access exclusive mode`); err != nil {
		t.Fatalf("hold the event log: %v", err)
	}
	return holder
}

// requireEndedAtBound runs call under a caller that gives up at 7 s, past horizonTransactionBound,
// so a call with no bound in force at its wait answers the caller's end, and fails t unless
// PostgreSQL ended it with 57014 before horizonTransactionBound. It answers what wire counted.
func requireEndedAtBound(t *testing.T, wire *horizonWire, what string, call func(context.Context) error) wireCounts {
	t.Helper()
	caller, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	var err error
	started := time.Now()
	sent := wire.during(func() { err = call(caller) })
	elapsed := time.Since(started)
	if store.ReadSQLState(err).Code() != "57014" || elapsed >= horizonTransactionBound {
		t.Fatalf("%s behind the held event log answered after %s with %v; want PostgreSQL to end it at its %s bound with 57014, within %s",
			what, elapsed, err, horizonStatementBound, horizonTransactionBound)
	}
	t.Logf("%s behind the held event log ended after %s with %v, in %+v", what, elapsed, err, sent)
	return sent
}

// An observation on a connection that has never observed sends no batch of named statements: the
// connection is not marked, so the observation prepares its statements there, in a transaction
// whose BEGIN carries the horizon's bounds (horizonBegin), and PostgreSQL parses each under them.
// While another transaction holds the event log ACCESS EXCLUSIVE, as a migration that rewrites it
// does, the parse of markSQL waits for the log, and PostgreSQL ends it at its bound with 57014,
// which ends the transaction well within 5 s. The connection is left unmarked; once the log is
// free, an observation prepares the statements and answers, and each observation and mark after
// it is one round trip.
func TestAnObservationOnAConnectionThatNeverObservedEndsAtItsBoundAndThenObservesInOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	before := commitHorizonEvent(ctx, t, database)
	horizon, single, wire := wiredHorizon(t, database)
	holder := holdEventLog(t, database)
	requireEndedAtBound(t, wire, "the first observation on a fresh connection", func(caller context.Context) error {
		_, err := horizon.Safe(caller)
		return err
	})
	requirePrepared(t, single, false, "after the observation the held log ended,")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the event log go: %v", err)
	}
	if safe, err := horizon.Safe(ctx); err != nil || safe < before {
		t.Fatalf("the observation once the log is free = %d, %v; want at least %d", safe, err, before)
	}
	requirePrepared(t, single, true, "after the observation that answered,")
	observeInOneTrip(t, horizon, wire, "after the connection's first observation that answered")
}

// An observation or a mark on a connection that observed before is one round trip that sends
// nothing to parse: horizonBounds and its reads, sent by the names the connection's first
// observation prepared them under, in one batch. While another transaction holds the event log
// ACCESS EXCLUSIVE, markSQL waits for the log as it binds, after the bounds have run, and
// PostgreSQL ends it at its bound with 57014, in that one round trip.
func TestAnObservationOnAConnectionThatObservedBeforeIsOneRoundTripAndEndsAtItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	commitHorizonEvent(ctx, t, database)
	horizon, _, wire := wiredHorizon(t, database)
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("the connection's first observation: %v", err)
	}
	holdEventLog(t, database)
	for what, call := range map[string]func(context.Context) error{
		"the observation on the connection that observed before": func(caller context.Context) error {
			_, err := horizon.Safe(caller)
			return err
		},
		"the mark on the connection that observed before": func(caller context.Context) error {
			_, err := horizon.Mark(caller)
			return err
		},
	} {
		if sent := requireEndedAtBound(t, wire, what, call); sent != (wireCounts{trips: 1, errors: 1}) {
			t.Fatalf("%s ended at its bound in %+v, want one round trip with no parse and the one error", what, sent)
		}
	}
}

// An observation on a connection that has never observed draws no error from PostgreSQL: the
// connection is not marked, so the observation sends no batch that names a statement the
// connection has not prepared, and prepares them in its transaction instead. It marks the
// connection, and each observation and mark after it is one round trip.
func TestAnObservationOnAConnectionThatNeverObservedDrawsNoErrorAndThenObservesInOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	before := commitHorizonEvent(ctx, t, database)
	horizon, single, wire := wiredHorizon(t, database)
	var safe int64
	var err error
	if got := wire.during(func() { safe, err = horizon.Safe(ctx) }); err != nil || safe < before || got.errors != 0 {
		t.Fatalf("the connection's first observation = %d, %v, in %+v; want at least %d and no error from PostgreSQL", safe, err, got, before)
	}
	requirePrepared(t, single, true, "after the connection's first observation,")
	observeInOneTrip(t, horizon, wire, "after the connection's first observation")
}

// An observation on a connection marked as holding the horizon's statements whose names have gone
// since still answers: PostgreSQL answers the batch that a name does not exist (26000) where a
// deallocate behind pgx's back dropped it, and pgx sends the name as a statement's text, which
// PostgreSQL cannot parse (42601), where pgx's own list was emptied with the server's. The batch
// marks its connection stale and the observation runs once in the transaction that prepares the
// names, which deallocates them first, so pgx prepares them again rather than answer from its
// list, and marks the connection prepared again: each observation and mark after it is one round
// trip.
func TestAnObservationWhoseStatementsWereDeallocatedObservesThroughTheTransactionThatPreparesThem(t *testing.T) {
	t.Parallel()
	for _, gone := range []struct {
		name       string
		deallocate func(context.Context, *pgx.Conn) error
	}{
		{"behind pgx's back", func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "deallocate "+horizonMarkStatement)
			return err
		}},
		{"with pgx's own list", func(ctx context.Context, conn *pgx.Conn) error { return conn.DeallocateAll(ctx) }},
	} {
		t.Run(gone.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			horizon, single, wire := wiredHorizon(t, database)
			if _, err := horizon.Safe(ctx); err != nil {
				t.Fatalf("the connection's first observation: %v", err)
			}
			requirePrepared(t, single, true, "after the connection's first observation,")
			singleConn(t, single, func(conn *pgx.Conn) {
				if err := gone.deallocate(ctx, conn); err != nil {
					t.Fatalf("deallocate the horizon's statements %s: %v", gone.name, err)
				}
			})
			newest := commitHorizonEvent(ctx, t, database)
			var safe int64
			var err error
			if got := wire.during(func() { safe, err = horizon.Safe(ctx) }); err != nil || safe < newest || got.errors != 1 {
				t.Fatalf("the observation after its statements were deallocated %s = %d, %v, in %+v; want at least %d, and only the batch's error from PostgreSQL",
					gone.name, safe, err, got, newest)
			}
			requirePrepared(t, single, true, "after the observation that prepared the names again,")
			observeInOneTrip(t, horizon, wire, "after the observation that prepared the names again")
		})
	}
}

// An observation on a connection whose session the store reset since its first observation (the
// reset after a session key, here WithClickHouseMigrationKey's) draws no error from PostgreSQL:
// the reset drops the connection's prepared statements and pgx's list of them, and the
// connection's mark with them (store.SessionMarkPrefix), so the observation prepares its
// statements again in its transaction rather than send a batch naming statements the reset
// dropped. Each observation and mark after it is one round trip.
func TestAnObservationAfterItsConnectionsSessionWasResetDrawsNoErrorAndThenObservesInOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	horizon, single, wire := wiredHorizon(t, database)
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("the connection's first observation: %v", err)
	}
	if err := single.WithClickHouseMigrationKey(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("hold and give back a session key, whose release resets the connection's session: %v", err)
	}
	newest := commitHorizonEvent(ctx, t, database)
	var safe int64
	var err error
	if got := wire.during(func() { safe, err = horizon.Safe(ctx) }); err != nil || safe < newest || got.errors != 0 {
		t.Fatalf("the observation after the session reset = %d, %v, in %+v; want at least %d and no error from PostgreSQL", safe, err, got, newest)
	}
	observeInOneTrip(t, horizon, wire, "after the observation that prepared the names again")
}
