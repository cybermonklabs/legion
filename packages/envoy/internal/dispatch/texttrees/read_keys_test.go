package texttrees

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// wireWatch is what a store's one connection did on the wire: its round trips, one at the first
// read after a write, as the transaction watch counts a span's (store's wireConn), and the errors
// PostgreSQL answered its statements with, each an ErrorResponse message pgx's protocol trace
// (pgproto3.Frontend.Trace) writes as one line.
type wireWatch struct {
	trips  atomic.Int64
	errors atomic.Int64
}

func (w *wireWatch) Write(line []byte) (int, error) {
	if bytes.HasPrefix(line, []byte("B\tErrorResponse\t")) {
		w.errors.Add(1)
	}
	return len(line), nil
}

// wireTrips is a connection's net.Conn under any TLS, counting its round trips into watch.
type wireTrips struct {
	net.Conn
	watch *wireWatch
	wrote atomic.Bool
}

func (c *wireTrips) Write(b []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(b)
}

func (c *wireTrips) Read(b []byte) (int, error) {
	if c.wrote.Swap(false) {
		c.watch.trips.Add(1)
	}
	return c.Conn.Read(b)
}

// tripCountedStore is a store on database's database of one connection, which watch watches
// (wireWatch). Its pool never pings the connection before it hands it out, which pgxpool does by
// default to one idle past a second, so a count is the read's own.
func tripCountedStore(t *testing.T, database *store.Store) (*store.Store, *wireWatch) {
	t.Helper()
	watch := &wireWatch{}
	counted := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &wireTrips{Conn: conn, watch: watch}, nil
		}
		build := config.ConnConfig.BuildFrontend
		config.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
			frontend := build(r, w)
			frontend.Trace(watch, pgproto3.TracerOptions{SuppressTimestamps: true})
			return frontend
		}
	})
	return counted, watch
}

// tripsOf is how many round trips watch counted while read ran.
func tripsOf(watch *wireWatch, read func()) int64 {
	before := watch.trips.Load()
	read()
	return watch.trips.Load() - before
}

// markOf is the mark of the one connection of single (sliceNamesKey).
func markOf(t *testing.T, single *store.Store) any {
	t.Helper()
	conn, err := single.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the single connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().CustomData()[sliceNamesKey]
}

// storedTreeKey stores the tree of text in the body mode on database and answers its key.
func storedTreeKey(t *testing.T, database *store.Store, text string) Key {
	t.Helper()
	if err := New(database.Pool).Store(context.Background(), pmdoc.DisplayBody, text); err != nil {
		t.Fatalf("store the tree: %v", err)
	}
	return Key{Sum: pmdoc.TextSum(text), Mode: pmdoc.DisplayBody}
}

// holdTextTrees takes text_trees ACCESS EXCLUSIVE in a transaction of database's, which the test's
// end rolls back where the test has not.
func holdTextTrees(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `lock table text_trees in access exclusive mode`); err != nil {
		t.Fatalf("hold text_trees: %v", err)
	}
	return holder
}

// readBesideTheHeldTable reads key on reader while text_trees is held, under a caller that gives up
// at 7 s, past the client's deadline (readKeysDeadline), so a read with no bound in force at its
// wait answers the caller's end; it fails the test unless PostgreSQL ended the read at its bound
// with 57014, before that deadline. It answers the read's round trips.
func readBesideTheHeldTable(t *testing.T, reader Table, trips *wireWatch, key Key, connection string) int64 {
	t.Helper()
	caller, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	var err error
	started := time.Now()
	sent := tripsOf(trips, func() { _, err = reader.ReadKeys(caller, []Key{key}) })
	elapsed := time.Since(started)
	if store.ReadSQLState(err).Code() != "57014" || elapsed >= readKeysDeadline {
		t.Fatalf("the read %s beside the held table answered after %s with %v; want PostgreSQL to end it at its %s bound with 57014, before the client's %s deadline",
			connection, elapsed, err, readKeysBound, readKeysDeadline)
	}
	t.Logf("the read %s beside the held table ended after %s, in %d round trips, with %v", connection, elapsed, sent, err)
	return sent
}

// readInOneTrip reads key on reader and fails the test unless the read answered its tree in one
// round trip.
func readInOneTrip(t *testing.T, reader Table, trips *wireWatch, key Key, connection string) {
	t.Helper()
	var stored map[Key]json.RawMessage
	var err error
	if sent := tripsOf(trips, func() { stored, err = reader.ReadKeys(context.Background(), []Key{key}) }); err != nil || len(stored) != 1 || sent != 1 {
		t.Fatalf("the read %s = %d trees, %v, in %d round trips; want the one stored, in one round trip", connection, len(stored), err, sent)
	}
}

// A read of stored trees on a connection that has read them before is one round trip: its bound
// and its statement, which the connection's first read prepared there, sent by name in one batch.
// While another transaction holds text_trees ACCESS EXCLUSIVE, the statement waits for the table
// as it binds, after the bound has run, and PostgreSQL ends it at the bound with 57014, in that
// one round trip.
func TestAReadOnAConnectionThatReadBeforeIsOneRoundTripAndEndsAtItsBound(t *testing.T) {
	database := storetest.Open(t)
	key := storedTreeKey(t, database, "A text whose tree the steady read test reads.")
	counted, trips := tripCountedStore(t, database)
	reader := New(counted.Pool)
	if stored, err := reader.ReadKeys(context.Background(), []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the connection's first read = %d trees, %v; want the one stored", len(stored), err)
	}
	readInOneTrip(t, reader, trips, key, "on the connection that read before")
	holdTextTrees(t, database)
	if sent := readBesideTheHeldTable(t, reader, trips, key, "on the connection that read before"); sent != 1 {
		t.Fatalf("the read on the connection that read before ended at its bound in %d round trips, want one", sent)
	}
}

// A read of stored trees on a connection that has never read them sends no batch: the connection
// is not marked, so the read prepares its statements there, in a read-only transaction whose BEGIN
// carries its bound, and PostgreSQL parses the statement under the bound. While another
// transaction holds text_trees ACCESS EXCLUSIVE, the parse waits for the table, and PostgreSQL ends
// it at the bound with 57014. Once the table is free, a read prepares them and answers, and the
// connection keeps them, so the read after it is one round trip.
func TestAReadOnAConnectionThatNeverReadEndsAtItsBoundAndThenReadsInOneRoundTrip(t *testing.T) {
	database := storetest.Open(t)
	key := storedTreeKey(t, database, "A text whose tree the first-read test reads.")
	counted, trips := tripCountedStore(t, database)
	reader := New(counted.Pool)
	holder := holdTextTrees(t, database)
	readBesideTheHeldTable(t, reader, trips, key, "on a connection that never read")
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let text_trees go: %v", err)
	}
	var stored map[Key]json.RawMessage
	var err error
	sent := tripsOf(trips, func() { stored, err = reader.ReadKeys(context.Background(), []Key{key}) })
	if err != nil || len(stored) != 1 {
		t.Fatalf("the read once the table is free = %d trees, %v; want the one stored", len(stored), err)
	}
	t.Logf("the read once the table is free, on the connection that had prepared nothing, answered in %d round trips", sent)
	readInOneTrip(t, reader, trips, key, "after the connection's first read that answered")
}

// A read of stored trees on a connection that has never read them draws no error from PostgreSQL:
// the connection is not marked, so the read sends no batch that names a statement the connection
// has not prepared, and prepares the statements in its transaction instead. It marks the connection,
// and the read after it is one round trip.
func TestAReadOnAConnectionThatNeverReadDrawsNoErrorAndThenReadsInOneRoundTrip(t *testing.T) {
	database := storetest.Open(t)
	key := storedTreeKey(t, database, "A text whose tree the first-read error test reads.")
	counted, watch := tripCountedStore(t, database)
	reader := New(counted.Pool)
	if stored, err := reader.ReadKeys(context.Background(), []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the connection's first read = %d trees, %v; want the one stored", len(stored), err)
	}
	if drawn := watch.errors.Load(); drawn != 0 {
		t.Fatalf("the connection's first read drew %d errors from PostgreSQL, want none", drawn)
	}
	if mark := markOf(t, counted); mark != sliceNamesPrepared {
		t.Fatalf("the connection's first read left its mark %v, want %v", mark, sliceNamesPrepared)
	}
	readInOneTrip(t, reader, watch, key, "after the connection's first read")
}

// A read on a connection marked prepared whose names have gone since still answers: PostgreSQL
// answers the batch that a name does not exist (26000) where a deallocate behind pgx's back
// dropped it, and pgx sends the name as a statement's text, which PostgreSQL cannot parse (42601),
// where pgx's own list was emptied with the server's. The batch marks its connection stale and the
// read runs once in the transaction that prepares the names, which deallocates them first, so pgx
// prepares them again rather than answer from its list, and marks the connection prepared again:
// the read after it is one round trip.
func TestAReadWhoseStatementsWereDeallocatedReadsThroughTheTransactionThatPreparesThem(t *testing.T) {
	for _, gone := range []struct {
		name       string
		deallocate func(context.Context, *pgx.Conn) error
	}{
		{"behind pgx's back", func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "deallocate "+readKeysStatement)
			return err
		}},
		{"with pgx's own list", func(ctx context.Context, conn *pgx.Conn) error { return conn.DeallocateAll(ctx) }},
	} {
		t.Run(gone.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			key := storedTreeKey(t, database, "A text whose tree the deallocate test reads.")
			counted, watch := tripCountedStore(t, database)
			reader := New(counted.Pool)
			if stored, err := reader.ReadKeys(ctx, []Key{key}); err != nil || len(stored) != 1 {
				t.Fatalf("the connection's first read = %d trees, %v; want the one stored", len(stored), err)
			}
			conn, err := counted.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the single connection: %v", err)
			}
			if mark := conn.Conn().PgConn().CustomData()[sliceNamesKey]; mark != sliceNamesPrepared {
				conn.Release()
				t.Fatalf("the connection's first read left its mark %v, want %v", mark, sliceNamesPrepared)
			}
			err = gone.deallocate(ctx, conn.Conn())
			conn.Release()
			if err != nil {
				t.Fatalf("deallocate the read's statement %s: %v", gone.name, err)
			}
			before := watch.errors.Load()
			stored, err := reader.ReadKeys(ctx, []Key{key})
			if err != nil || len(stored) != 1 {
				t.Fatalf("the read after its statement was deallocated %s = %d trees, %v; want the one stored", gone.name, len(stored), err)
			}
			if drawn := watch.errors.Load() - before; drawn != 1 {
				t.Fatalf("the read after its statement was deallocated %s drew %d errors from PostgreSQL, want the batch's one", gone.name, drawn)
			}
			if mark := markOf(t, counted); mark != sliceNamesPrepared {
				t.Fatalf("the read after its statement was deallocated %s left its connection's mark %v, want %v", gone.name, mark, sliceNamesPrepared)
			}
			readInOneTrip(t, reader, watch, key, "after the read that prepared the names again")
		})
	}
}

// A read on a connection whose session the store reset since its first read (the reset after a
// session key, here WithClickHouseMigrationKey's) draws no error from PostgreSQL: the reset drops
// the connection's prepared statements and pgx's list of them, and the connection's mark with them
// (store.SessionMarkPrefix), so the read prepares its statements again in its transaction rather
// than send a batch naming statements the reset dropped. The read after it is one round trip.
func TestAReadAfterItsConnectionsSessionWasResetDrawsNoErrorAndThenReadsInOneRoundTrip(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	key := storedTreeKey(t, database, "A text whose tree the session reset test reads.")
	counted, watch := tripCountedStore(t, database)
	reader := New(counted.Pool)
	if stored, err := reader.ReadKeys(ctx, []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the connection's first read = %d trees, %v; want the one stored", len(stored), err)
	}
	if err := counted.WithClickHouseMigrationKey(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("hold and give back a session key, whose release resets the connection's session: %v", err)
	}
	before := watch.errors.Load()
	if stored, err := reader.ReadKeys(ctx, []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the read after the session reset = %d trees, %v; want the one stored", len(stored), err)
	}
	if drawn := watch.errors.Load() - before; drawn != 0 {
		t.Fatalf("the read after the session reset drew %d errors from PostgreSQL, want none", drawn)
	}
	readInOneTrip(t, reader, watch, key, "after the read that prepared the names again")
}

// A read of stored trees whose batch a failover cuts reads again, in the transaction that prepares
// its statements, on the connection the pool opens in place of the cut one. The batch here waits
// for a held text_trees as its statement binds, its backend is terminated, as a failover ends each
// one (57P01), and the table is let go: the read answers the tree.
func TestAReadWhoseBatchAFailoverCutsReadsAgainOnANewConnection(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	key := storedTreeKey(t, database, "A text whose tree the failover test reads.")
	single := storetest.SingleConnection(t, database)
	reader := New(single.Pool)
	if stored, err := reader.ReadKeys(ctx, []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the connection's first read = %d trees, %v; want the one stored", len(stored), err)
	}
	conn, err := single.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the single connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	holder := holdTextTrees(t, database)
	type answer struct {
		stored map[Key]json.RawMessage
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		stored, err := reader.ReadKeys(ctx, []Key{key})
		answered <- answer{stored, err}
	}()
	if early, before := storetest.WaitForQueuedBehind(t, holder, pid, answered); before {
		t.Fatalf("the read answered %d trees, %v, before it queued behind the held table", len(early.stored), early.err)
	}
	var terminated bool
	if err := database.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, int32(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the read's backend %d: %t, %v", pid, terminated, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let text_trees go: %v", err)
	}
	if got := testwait.Receive(t, "the read's answer", answered); got.err != nil || len(got.stored) != 1 {
		t.Fatalf("the read whose batch the failover cut answered %d trees, %v; want it read again and the one stored", len(got.stored), got.err)
	}
}

// readKeysStatements records the arguments of each statement of ReadKeys a traced pool sends at the
// present, by its name, in the batch or in the transaction that prepares it.
type readKeysStatements struct {
	mu   sync.Mutex
	args [][]any
}

func (s *readKeysStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.record(data.SQL, data.Args)
	return ctx
}

func (*readKeysStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*readKeysStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *readKeysStatements) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.record(data.SQL, data.Args)
}

func (s *readKeysStatements) record(sql string, args []any) {
	if sql != readKeysStatement {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.args = append(s.args, args)
}

func (*readKeysStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// readKeysStatementPages is the most pages one statement of ReadKeys may touch and still end cold
// within its own bound, readKeysBound, inside the 5 s each transaction keeps, at the 0.687 ms Cloud
// SQL took in production for each page read.
const readKeysStatementPages = float64(readKeysBound / (687 * time.Microsecond))

// A read of stored trees touches pages in step with its keys, not with the table: each key is a
// descent of the primary key's index to a leaf of its own and a heap page, wherever its sum falls
// among the table's rows. So a read is sent in statements of at most readKeysSlice keys, and each
// touches at most readKeysStatementPages pages, counted by EXPLAIN (ANALYZE, BUFFERS) as hit or
// read: the pages a cold cache reads from storage, at most. 3,000 trees asked for among 600,000
// stored, every two hundredth, are read whole, and one statement over all of them touches more
// than that. Each statement is explained with sequential scans off: on a table as large as
// production's PostgreSQL reads the keys through the primary key's index, and this table is small
// enough that it might scan it whole instead.
func TestEachStatementOfAReadOfStoredTreesStaysWithinItsPages(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const stored, every = 600_000, 200
	var keys []Key
	for n := 0; n < stored; n += every {
		keys = append(keys, Key{Sum: sha256.Sum256(fmt.Appendf(nil, "stored text %d", n)), Mode: pmdoc.DisplayBody})
	}
	// text_trees is partitioned by version, so the rows go in as a store puts them: through the
	// insert that makes the version's partition first (store.InsertTextTrees).
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.InsertTextTrees(ctx, database.Pool, version, func(ctx context.Context) error {
		_, err := database.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree)
			select sha256(convert_to('stored text ' || n, 'UTF8')), $1, $2, '{"type":"doc"}'
			from generate_series(0, $3 - 1) n`, int16(pmdoc.DisplayBody), version, stored)
		return err
	}); err != nil {
		t.Fatalf("store the trees: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze text_trees`); err != nil {
		t.Fatal(err)
	}
	statements := &readKeysStatements{}
	read, err := New(storetest.TracedStore(t, database, statements).Pool).ReadKeys(ctx, keys)
	if err != nil || len(read) != len(keys) {
		t.Fatalf("the read of %d trees answered %d, %v; want every one", len(keys), len(read), err)
	}
	pages := func(args []any) float64 {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		var plan []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+ReadStatement, args...).Scan(&plan); err != nil {
			t.Fatalf("explain the read: %v", err)
		}
		var parsed []struct {
			Plan struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
			t.Fatalf("decode the plan: %v", err)
		}
		return parsed[0].Plan.Hit + parsed[0].Plan.Read
	}
	if len(statements.args) == 0 {
		t.Fatal("the read sent no statement the test saw")
	}
	for at, args := range statements.args {
		asked := len(args[1].([][]byte))
		touched := pages(args)
		if touched > readKeysStatementPages {
			t.Errorf("statement %d of the read asked for %d trees and touched %.0f pages, want at most %.0f", at, asked, touched, readKeysStatementPages)
		}
		t.Logf("statement %d of the read asked for %d trees and touched %.0f pages, %.1f a tree", at, asked, touched, touched/float64(asked))
	}
	whole := make([][]byte, len(keys))
	modes := make([]int16, len(keys))
	for n, key := range keys {
		sum := key.Sum
		whole[n], modes[n] = sum[:], int16(key.Mode)
	}
	if touched := pages([]any{pmdoc.DisplayTreeVersionNow(), whole, modes}); touched <= readKeysStatementPages {
		t.Errorf("one statement over all %d trees touched %.0f pages, at most %.0f: the test shows nothing a statement of fewer trees holds", len(keys), touched, readKeysStatementPages)
	} else {
		t.Logf("one statement over all %d trees touched %.0f pages", len(keys), touched)
	}
}
