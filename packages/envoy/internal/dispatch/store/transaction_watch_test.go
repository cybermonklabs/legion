package store

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/longtx/longtxtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transactionWatchCapture names a file the transaction log's tests append to, as the server's text
// handler writes them, the records of the Pool.Begin way of each of their cases and of the
// observer's own cases that open their store to capture: how longtx/testdata/local-dispatch.slog
// was captured (its README names the command). Empty, as every run but that one leaves it,
// captures nothing.
var transactionWatchCapture = flag.String("transaction-watch-capture", "", "append the transaction log's records of the Pool.Begin way of each case, and of the observer's capturing cases, to this file")

// captured is the file transactionWatchCapture names, opened at its first line, and the lock its
// writers share.
var captured struct {
	once sync.Once
	mu   sync.Mutex
	file *os.File
	err  error
}

// capturedWriter is a writer to the capture file.
type capturedWriter struct{}

func (capturedWriter) Write(p []byte) (int, error) {
	captured.once.Do(func() {
		captured.file, captured.err = os.OpenFile(*transactionWatchCapture, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	})
	if captured.err != nil {
		return 0, captured.err
	}
	captured.mu.Lock()
	defer captured.mu.Unlock()
	return captured.file.Write(p)
}

// watchedLog is the log a store of openWatched writes its transaction lines to: as text, as the
// server's text handler writes it to stderr, and as the records the logger was handed.
type watchedLog struct {
	text    *logtest.Buffer
	records *logtest.Recorder
}

// openWatched is a watched test store on databaseURL whose transaction watch writes to a logger of
// the store's own and writes no lifecycle record, opened with opts, and which closes when t ends.
// capture also writes its text to the capture file, where one is named (transactionWatchCapture).
func openWatched(t *testing.T, databaseURL string, capture bool, opts ...OpenOption) (*Store, *watchedLog) {
	t.Helper()
	log := &watchedLog{text: &logtest.Buffer{}, records: &logtest.Recorder{}}
	var text io.Writer = log.text
	if capture && *transactionWatchCapture != "" {
		text = io.MultiWriter(log.text, capturedWriter{})
	}
	logger := slog.New(slog.NewMultiHandler(slog.NewTextHandler(text, nil), log.records))
	store, err := openWith(context.Background(), databaseURL, opts, newTransactionWatch(logger, 0))
	if err != nil {
		t.Fatalf("open a watched store: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the watched store's pools to come back, so they close", store.Pool.Close)
	})
	return store, log
}

// watchedDatabase is a database of the test's own, dropped when it ends, holding the table the
// copy way writes (copyAlone), and the one-row table and the function a concurrent index build's
// way builds its index over (buildIndexConcurrently).
func watchedDatabase(t *testing.T) string {
	t.Helper()
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create table transaction_watch_copy (n int)`); err != nil {
		t.Fatalf("create the copy's table: %v", err)
	}
	// The function sleeps seconds, then raises where fail is set. It says it is immutable, as an
	// index expression's function must, so a build of an index over it sleeps once for each row it
	// indexes.
	if _, err := conn.Exec(ctx, `create table transaction_watch_build (seconds float8, fail boolean);
		insert into transaction_watch_build values (0, false);
		create function transaction_watch_held(seconds float8, fail boolean) returns float8
		language plpgsql immutable as $$
		begin
			perform pg_sleep(seconds);
			if fail then
				raise exception 'the test''s concurrent index build fails';
			end if;
			return seconds;
		end $$`); err != nil {
		t.Fatalf("create the concurrent index build's table and function: %v", err)
	}
	return databaseURL
}

// A transactionWay opens a transaction one way the server opens one, holds it open for hold, and
// ends it: it commits, or where fail is set rolls back, or for a statement, batch or copy sent
// outside a transaction ends in an error.
type transactionWay struct {
	name string
	// opener opens and ends the transaction. A path the transaction log writes names it first.
	opener string
	open   func(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error
	// ends is how its transaction ends where it does not fail: commit, but rollback for a read at
	// a cut, which the pool always rolls back.
	ends string
	// failsWithError is whether a failing run returns an error: a statement, batch or copy sent
	// outside a transaction does, a rollback does not.
	failsWithError bool
	// application is the application_name its connection carries, where its pool names one.
	application string
	// unwatched is a way the transaction log leaves out: the migration runner's, and a concurrent
	// index build's.
	unwatched bool
}

// transactionWays is every way the server opens a transaction, the inventory's
// (internal/textcheck's transactionWays).
var transactionWays = []transactionWay{
	{name: "Pool.Begin", opener: "beginOnPool", open: beginOnPool, ends: longtx.Commit},
	{name: "Pool.BeginTx", opener: "beginTxOnPool", open: beginTxOnPool, ends: longtx.Commit},
	{name: "Pool.RunReadOnly", opener: "readOnlyOnPool", open: readOnlyOnPool, ends: longtx.Rollback, failsWithError: true},
	{name: "Pool.BeginHolding", opener: "beginHoldingOnPool", open: beginHoldingOnPool, ends: longtx.Commit},
	{name: "Pool.Acquire", opener: "beginOnAcquired", open: beginOnAcquired, ends: longtx.Commit},
	{name: "Pool.Rooms", opener: "beginOnRooms", open: beginOnRooms, ends: longtx.Commit, application: roomsApplicationName},
	{name: "Pool.Dedicated", opener: "beginOnDedicated", open: beginOnDedicated, ends: longtx.Commit, application: dedicatedApplicationName},
	{name: "queued begin", opener: "queueBeginOnRoomAppends", open: queueBeginOnRoomAppends, ends: longtx.Commit, application: roomAppendsApplicationName},
	{name: "Pool.Exec", opener: "execAlone", open: execAlone, ends: longtx.Commit, failsWithError: true},
	{name: "Pool.Query", opener: "queryAlone", open: queryAlone, ends: longtx.Commit, failsWithError: true},
	{name: "Pool.SendBatch", opener: "sendBatchAlone", open: sendBatchAlone, ends: longtx.Commit, failsWithError: true},
	{name: "Pool.CopyFrom", opener: "copyAlone", open: copyAlone, ends: longtx.Commit, failsWithError: true},
	{name: "a read at a cut", opener: "execAtACut", open: execAtACut, ends: longtx.Rollback, failsWithError: true},
	{name: "the migration runner", opener: "beginUnderTheMigrationRunner", open: beginUnderTheMigrationRunner, ends: longtx.Commit, unwatched: true},
	{name: "a concurrent index build", opener: "buildIndexConcurrently", open: buildIndexConcurrently, ends: longtx.Commit, failsWithError: true, unwatched: true},
}

// dedicatedApplicationName is the name beginOnDedicated's connection takes.
const dedicatedApplicationName = "dispatch-test-dedicated"

// holdFor holds its caller for hold, the span a way keeps its transaction open, or until ctx ends.
func holdFor(ctx context.Context, hold time.Duration) {
	select {
	case <-time.After(hold):
	case <-ctx.Done():
	}
}

// holdThenEnd holds tx open for hold, then rolls it back where fail is set and commits it
// otherwise.
func holdThenEnd(ctx context.Context, tx pgx.Tx, hold time.Duration, fail bool) error {
	holdFor(ctx, hold)
	if fail {
		return tx.Rollback(ctx)
	}
	return tx.Commit(ctx)
}

func beginOnPool(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

func beginTxOnPool(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

// readOnlyOnPool opens its transaction as a read that may run again does (Pool.RunReadOnly),
// which rolls it back whether its read answers or fails.
func readOnlyOnPool(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	return pool.RunReadOnly(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(pgx.Tx) error {
		holdFor(ctx, hold)
		if fail {
			return errors.New("the test's read fails")
		}
		return nil
	})
}

func beginHoldingOnPool(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(RoomKey("transaction-watch-held-room")))
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

func beginOnAcquired(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

func beginOnRooms(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	rooms, err := pool.Rooms()
	if err != nil {
		return err
	}
	tx, err := rooms.Begin(ctx)
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

func beginOnDedicated(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	conn, err := pool.Dedicated(ctx, dedicatedApplicationName)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return holdThenEnd(ctx, tx, hold, fail)
}

// queueBeginOnRoomAppends opens its transaction as the room appends do (docs/room_appends.go): a
// batch on a connection of the room-appends pool that queues a statement, then begin, then the
// transaction's first read, and a batch that ends it.
func queueBeginOnRoomAppends(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	appends, err := pool.RoomAppends()
	if err != nil {
		return err
	}
	conn, err := appends.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	opening := &pgx.Batch{}
	opening.Queue(`select 1`)
	opening.Queue(`begin`)
	opening.Queue(`select 2`)
	if err := conn.SendBatch(ctx, opening).Close(); err != nil {
		return err
	}
	holdFor(ctx, hold)
	ending := &pgx.Batch{}
	if fail {
		ending.Queue(`rollback`)
	} else {
		ending.Queue(`commit`)
	}
	return conn.SendBatch(ctx, ending).Close()
}

// heldStatement is a statement that runs for hold, and fails at its end where fail is set.
func heldStatement(hold time.Duration, fail bool) (string, float64) {
	if fail {
		return `select (pg_sleep($1::float8)::text || 'x')::int`, hold.Seconds()
	}
	return `select pg_sleep($1::float8)`, hold.Seconds()
}

func execAlone(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	statement, seconds := heldStatement(hold, fail)
	_, err := pool.Exec(ctx, statement, seconds)
	return err
}

func queryAlone(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	statement, seconds := heldStatement(hold, fail)
	rows, err := pool.Query(ctx, statement, seconds)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	rows.Close()
	return rows.Err()
}

func sendBatchAlone(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	statement, seconds := heldStatement(hold, fail)
	batch := &pgx.Batch{}
	batch.Queue(`select 1`)
	batch.Queue(statement, seconds)
	return pool.SendBatch(ctx, batch).Close()
}

// heldRows is a copy's one row, which comes hold after the copy starts, or a failure there where
// fail is set; ctx is the copy's, whose end ends the hold.
type heldRows struct {
	ctx  context.Context
	hold time.Duration
	fail bool
	sent bool
}

func (r *heldRows) Next() bool {
	if r.sent {
		return false
	}
	holdFor(r.ctx, r.hold)
	r.sent = true
	return !r.fail
}

func (r *heldRows) Values() ([]any, error) { return []any{1}, nil }

func (r *heldRows) Err() error {
	if r.fail {
		return errors.New("the test's copy fails")
	}
	return nil
}

func copyAlone(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	_, err := pool.CopyFrom(ctx, pgx.Identifier{"transaction_watch_copy"}, []string{"n"}, &heldRows{ctx: ctx, hold: hold, fail: fail})
	return err
}

// execAtACut runs its statement at a cut, which the pool runs in a read-only transaction it opens
// on pgx's pool itself (pool_cut.go) and rolls back.
func execAtACut(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	statement, seconds := heldStatement(hold, fail)
	_, err := pool.Exec(asof.WithCut(ctx, asof.CutAt(time.Now())), statement, seconds)
	return err
}

// beginUnderTheMigrationRunner opens its transaction under the mark the migration runner puts on
// its context (migrateThrough), whose transactions the log leaves out.
func beginUnderTheMigrationRunner(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	return beginOnPool(withoutTransactionWatch(ctx), pool, hold, fail)
}

// buildIndexConcurrently sends its statements as the search index build and the meaning-vector
// index build send their concurrent ones (buildOutlivingContext), under the mark whose statements
// the log leaves out: a CREATE INDEX CONCURRENTLY of an index over transaction_watch_build's one
// row, whose expression sleeps hold and then, where fail is set, raises, so the build fails and
// leaves its index INVALID (watchedDatabase); then a DROP INDEX CONCURRENTLY of that index, built
// or left, so the next build starts from none. The update that sets the row's hold and failure is
// no part of the build and runs unmarked, a short statement the log watches.
func buildIndexConcurrently(ctx context.Context, pool *Pool, hold time.Duration, fail bool) error {
	if _, err := pool.Exec(ctx, `update transaction_watch_build set seconds = $1, fail = $2`, hold.Seconds(), fail); err != nil {
		return err
	}
	building := withoutTransactionWatch(ctx)
	_, buildErr := pool.Exec(building, `create index concurrently transaction_watch_build_held
		on transaction_watch_build ((transaction_watch_held(seconds, fail)))`)
	_, dropErr := pool.Exec(building, `drop index concurrently if exists transaction_watch_build_held`)
	return errors.Join(buildErr, dropErr)
}

// wayRun is one way's run in one case: its store's log, when it opened its transaction and when
// its call returned, what it returned, and, in a case that reads the log before the end, the log
// as it read then.
type wayRun struct {
	way      transactionWay
	store    *Store
	log      *watchedLog
	opened   time.Time
	returned time.Time
	err      error
	before   string
}

// transactionCase is one case of the transaction log's tests, which every way runs: a transaction
// held open for hold that fails where fail is set, and, where readAt is set, a read of each log
// that long after the transaction opened, before it ends, when atRead, where set, runs too, given a
// connection of the test's own to the test's database, opened before the ways open theirs, and a
// channel closed once every way's call has returned. evidenceAfter, where set, is each store's
// evidence threshold (WithTransactionEvidenceAfter).
type transactionCase struct {
	hold          time.Duration
	fail          bool
	readAt        time.Duration
	evidenceAfter time.Duration
	atRead        func(t *testing.T, reader *pgx.Conn, returned <-chan struct{})
	// check holds each watched way's lines, as the log reads whole (longtx.Read), to the case.
	check func(t *testing.T, run wayRun, lines []longtx.Line)
}

// runTransactionCase runs every way through c side by side, each on a store of its own over one
// database of the test's own, and checks each: the text of its log reads back (longtx.Read) as
// exactly the lines its logger was handed, a way the log leaves out wrote none, and c's own
// check. It then reads each watched way's log for the span from just before its transaction
// opened to 5.5 s after, and holds that read to every line of the log in the span, and to the
// same read of the export of Cloud Logging (longtx/testdata/cloud-logging-export.json) with the
// lines put in it as its entries.
func runTransactionCase(t *testing.T, c transactionCase) []wayRun {
	t.Helper()
	database := watchedDatabase(t)
	var opts []OpenOption
	if c.evidenceAfter > 0 {
		opts = append(opts, WithTransactionEvidenceAfter(c.evidenceAfter))
	}
	runs := make([]wayRun, len(transactionWays))
	for i, way := range transactionWays {
		runs[i].way = way
		// The capture file holds the transaction log as a server writes it with no evidence
		// threshold set, as every deployment runs.
		runs[i].store, runs[i].log = openWatched(t, database, way.name == "Pool.Begin" && c.evidenceAfter == 0, opts...)
	}
	var reader *pgx.Conn
	if c.atRead != nil {
		// Opened now, so no read waits for a connection of its own while the ways hold theirs.
		connected, err := pgx.Connect(context.Background(), database)
		if err != nil {
			t.Fatalf("connect a reader of the test's own to its database: %v", err)
		}
		t.Cleanup(func() { connected.Close(context.Background()) })
		reader = connected
	}
	var opened, ended sync.WaitGroup
	for i := range runs {
		run := &runs[i]
		opened.Add(1)
		ended.Go(func() {
			run.opened = time.Now()
			opened.Done()
			run.err = run.way.open(context.Background(), run.store.Pool, c.hold, c.fail)
			run.returned = time.Now()
		})
	}
	returned := make(chan struct{})
	go func() {
		ended.Wait()
		close(returned)
	}()
	if c.readAt > 0 {
		opened.Wait()
		latest := runs[0].opened
		for _, run := range runs {
			if run.opened.After(latest) {
				latest = run.opened
			}
		}
		testwait.Span(t, time.Until(latest.Add(c.readAt)), "the logs are read this far into the ways' transactions, a moment of the transactions' own time that no state of the run reports")
		for i := range runs {
			runs[i].before = runs[i].log.text.String()
		}
		if c.atRead != nil {
			c.atRead(t, reader, returned)
		}
	}
	<-returned
	for _, run := range runs {
		switch {
		case c.fail && run.way.failsWithError:
			if run.err == nil {
				t.Errorf("%s: a failing run returned no error", run.way.name)
			}
		case run.err != nil:
			t.Errorf("%s: %v", run.way.name, run.err)
		}
		lines := readLines(t, run.log.text.String(), time.Time{}, endOfTime)
		if err := sameLines(lines, recordedLines(run.log.records.Records(), time.Time{}, endOfTime)); err != nil {
			t.Errorf("%s: the log reads back otherwise than its logger was handed it: %v", run.way.name, err)
		}
		if run.way.unwatched {
			if faults := unwatchedFaults(lines); len(faults) > 0 {
				t.Errorf("%s: %s:\n%s", run.way.name, strings.Join(faults, "; "), run.log.text.String())
			}
			continue
		}
		c.check(t, run, lines)
		checkSpan(t, run, run.opened, run.opened.Add(5500*time.Millisecond))
	}
	return runs
}

// unwatchedFaults is how lines, the log of a store whose one transaction is a way the log leaves
// out, differ from what that store may write: nothing of that transaction. Its observer still reads
// on a connection of its own, and a loaded runner can hold such a read past observerReadTimeout,
// which leaves that read's failed record (observerReadPastLimit). That record is the observer's,
// not the way's, so the check takes it and nothing else.
func unwatchedFaults(lines []longtx.Line) []string {
	var faults []string
	for _, line := range lines {
		if !observerReadPastLimit(line) {
			faults = append(faults, fmt.Sprintf("logged %+v of a transaction the log leaves out", line))
		}
	}
	return faults
}

// observerReadPastLimit is whether line is the failed coverage record of a read for the
// observer's own connection that ran past observerReadTimeout: the observer's application, and the
// read's deadline error, bare or as pgconn words it where the deadline ended the read's dial
// ("timeout: context deadline exceeded").
func observerReadPastLimit(line longtx.Line) bool {
	return line.Kind == longtx.CoverageLine && line.Reason == longtx.ReasonFailed &&
		line.Application == observerApplicationName && strings.HasSuffix(line.Error, context.DeadlineExceeded.Error())
}

// A read for the observer's own connection that runs past observerReadTimeout writes a failed
// coverage record with the read's deadline error, and the check of a way the log leaves out takes
// that record alone (unwatchedFaults): the same record of another connection, with another error or
// of another reason, any record of a transaction, and that record beside another, each fail. The
// test opens a transaction on the observer's connection and closes the connection, which retires its
// candidate and asks for a read of its backend, and the observer's reader then waits for its
// context, so that read ends at the observer's own deadline. The test takes the connection only once
// the observer's start-up read has returned, and judges the records of that connection's backend
// alone: a loaded runner can hold the start-up read past its limit too, which leaves a record of
// another backend.
func TestAWayTheLogLeavesOutTakesOnlyTheObserversOwnReadPastItsLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	text := &logtest.Buffer{}
	watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 0)
	var stalled, warmed atomic.Bool
	read := watch.observer.read
	watch.observer.readBackends = func(ctx context.Context, pids []int32) (map[uint32]backendView, error) {
		if stalled.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		defer warmed.Store(true)
		return read(ctx, pids)
	}
	store, err := openWith(ctx, watchedDatabase(t), nil, watch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store's pools to come back, so they close", store.Pool.Close)
	})
	testwait.Until(t, "the observer's start-up read to return", func() (bool, bool) {
		return warmed.Load(), warmed.Load()
	})
	conn, err := store.Pool.observer.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := int(conn.Conn().PgConn().PID())
	own, _ := conn.Conn().PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if own == nil || !own.own {
		conn.Release()
		t.Fatalf("the observer's connection carries no watch of its own connection: %+v", own)
	}
	if _, err := conn.Exec(ctx, "begin"); err != nil {
		conn.Release()
		t.Fatalf("open a transaction on the observer's connection: %v", err)
	}
	stalled.Store(true)
	closeErr := conn.Conn().Close(ctx)
	conn.Release()
	if closeErr != nil {
		t.Fatalf("close the observer's connection: %v", closeErr)
	}
	lines := testwait.Until(t, "the read for the observer's retired connection to fail", func() ([]longtx.Line, bool) {
		var records []longtx.Line
		for _, line := range readLines(t, text.String(), time.Time{}, endOfTime) {
			if line.PID == pid {
				records = append(records, line)
			}
		}
		return records, len(records) > 0
	})
	stalled.Store(false)
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonFailed ||
		lines[0].Application != observerApplicationName || lines[0].Error != context.DeadlineExceeded.Error() {
		t.Fatalf("the read for the observer's retired connection, held past its limit, logged %+v; want one failed record of the observer's application with the read's deadline error", lines)
	}
	reportFaults(t, unwatchedFaults(lines))
	pastLimit := lines[0]
	dialPastLimit := pastLimit
	dialPastLimit.Error = "timeout: " + context.DeadlineExceeded.Error()
	reportFaults(t, unwatchedFaults([]longtx.Line{dialPastLimit}))
	otherError, otherConnection, otherReason := pastLimit, pastLimit, pastLimit
	otherError.Error = "read tcp: connection reset by peer"
	otherConnection.Application = dedicatedApplicationName
	otherReason.Reason = longtx.ReasonUnresolved
	open := longtx.Line{Kind: longtx.OpenLine, Tx: "1@2#3/4", AgeMs: 5001, Application: dedicatedApplicationName}
	for what, lines := range map[string][]longtx.Line{
		"a failed record with another error":          {otherError},
		"a failed record of another connection":       {otherConnection},
		"an unresolved record of the observer":        {otherReason},
		"a transaction's open record":                 {open},
		"the observer's read past its limit and more": {pastLimit, open},
	} {
		requireFails(t, what, unwatchedFaults(lines))
	}
}

// endOfTime is past every line a test reads.
var endOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// readLines is what the reading program reads of text, the lines of one test's log, in [from, to].
func readLines(t *testing.T, text string, from, to time.Time) []longtx.Line {
	t.Helper()
	lines, err := longtx.Read(strings.NewReader(text), testSource, from, to)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	return lines
}

// testSource is the source the tests read a local log as, and the pod they put its lines in an
// export under, so the two reads answer the same lines.
const testSource = "dispatch-transaction-watch-test"

// recordedLines is each of the transaction log's records of records in [from, to], as the
// reading program should read it: at its time to the millisecond, as the text handler writes it.
func recordedLines(records []slog.Record, from, to time.Time) []longtx.Line {
	kinds := map[string]longtx.Kind{
		longtx.OpenMessage: longtx.OpenLine, longtx.EndMessage: longtx.EndLine, longtx.ShortMessage: longtx.ShortLine, longtx.CoverageMessage: longtx.CoverageLine,
		longtx.StartedMessage: longtx.StartedLine, longtx.CoveredMessage: longtx.CoveredLine, longtx.StoppedMessage: longtx.StoppedLine,
	}
	var lines []longtx.Line
	for _, record := range records {
		line := longtx.Line{Time: record.Time.Truncate(time.Millisecond), Source: testSource}
		kind, ok := kinds[record.Message]
		if !ok {
			continue
		}
		line.Kind = kind
		if line.Time.Before(from) || line.Time.After(to) {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case longtx.ProcessKey:
				line.Process = attr.Value.String()
			case longtx.TxKey:
				line.Tx = attr.Value.String()
			case longtx.PathKey:
				line.Path = attr.Value.String()
			case longtx.PIDKey:
				line.PID = int(attr.Value.Int64())
			case longtx.BackendStartKey:
				line.BackendStart = attr.Value.String()
			case longtx.VXIDKey:
				line.VXID = attr.Value.String()
			case longtx.XactStartKey:
				line.XactStart = attr.Value.String()
			case longtx.EarliestStartKey:
				line.EarliestStart, _ = time.Parse(time.RFC3339Nano, attr.Value.String())
			case longtx.ApplicationKey:
				line.Application = attr.Value.String()
			case longtx.AgeKey:
				line.AgeMs = attr.Value.Int64()
			case longtx.LengthKey:
				line.LengthMs = attr.Value.Int64()
			case longtx.LengthMinKey:
				line.LengthMinMs = attr.Value.Int64()
			case longtx.EndKey:
				line.End = attr.Value.String()
			case longtx.SeenKey:
				line.Seen = attr.Value.String()
			case longtx.ClosedKey:
				line.Closed = attr.Value.Bool()
			case longtx.ReasonKey:
				line.Reason = attr.Value.String()
			case longtx.FromKey:
				line.From, _ = time.Parse(time.RFC3339Nano, attr.Value.String())
			case longtx.ErrorKey:
				line.Error = attr.Value.String()
			case longtx.ObservationsKey:
				line.Observations = attr.Value.Int64()
			case longtx.FailuresKey:
				line.Failures = attr.Value.Int64()
			case longtx.IncompleteKey:
				line.Incomplete = attr.Value.Int64()
			case longtx.CandidatesKey:
				line.Candidates = attr.Value.String()
			case longtx.StateChangeKey:
				line.StateChange = attr.Value.String()
			case longtx.BoundKey:
				line.BoundMs = attr.Value.Int64()
			case longtx.UnresolvedKey:
				line.Unresolved = attr.Value.Int64()
			case longtx.IntervalKey:
				line.IntervalMs = attr.Value.Int64()
			}
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// sameLines says how got differs from want, line by line, or nil where it does not.
func sameLines(got, want []longtx.Line) error {
	var faults []string
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			faults = append(faults, fmt.Sprintf("line %d missing: %+v", i, want[i]))
		case i >= len(want):
			faults = append(faults, fmt.Sprintf("line %d not wanted: %+v", i, got[i]))
		default:
			g, w := got[i], want[i]
			gotTime, wantTime := g.Time, w.Time
			g.Time, w.Time = time.Time{}, time.Time{}
			if !gotTime.Equal(wantTime) || g != w {
				faults = append(faults, fmt.Sprintf("line %d is %+v at %s, want %+v at %s", i, g, gotTime, w, wantTime))
			}
		}
	}
	if len(faults) > 0 {
		return errors.New(strings.Join(faults, "; "))
	}
	return nil
}

// checkSpan holds the reading program's read of run's log in [from, to] to every line its logger
// was handed in the span, and to its read of the Cloud Logging export that holds the log's lines
// as entries, and answers the lines.
func checkSpan(t *testing.T, run wayRun, from, to time.Time) []longtx.Line {
	t.Helper()
	text := run.log.text.String()
	lines := readLines(t, text, from, to)
	if err := sameLines(lines, recordedLines(run.log.records.Records(), from, to)); err != nil {
		t.Errorf("%s: the read of %s to %s: %v", run.way.name, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), err)
	}
	exported, err := longtx.Read(bytes.NewReader(exportOf(t, text)), "", from, to)
	if err != nil {
		t.Fatalf("%s: read the export: %v", run.way.name, err)
	}
	if err := sameLines(exported, lines); err != nil {
		t.Errorf("%s: the export's read of %s to %s differs from the local log's: %v", run.way.name, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), err)
	}
	return lines
}

// cloudLoggingExport is the export of Cloud Logging the tests put their lines in.
const cloudLoggingExport = "../longtx/testdata/cloud-logging-export.json"

// exportOf is the export of Cloud Logging (cloudLoggingExport), its entries as captured, with each
// line of text after them as an entry of its own in the form of the export's first: its
// textPayload the line, its timestamp the line's own time, and its pod testSource.
func exportOf(t *testing.T, text string) []byte {
	t.Helper()
	captured, err := os.ReadFile(cloudLoggingExport)
	if err != nil {
		t.Fatalf("read the export: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(captured, &entries); err != nil || len(entries) == 0 {
		t.Fatalf("the export holds no entries: %v", err)
	}
	template, err := json.Marshal(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(template, &entry); err != nil {
			t.Fatal(err)
		}
		written, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
		entry["insertId"] = fmt.Sprintf("transaction-watch-test-%d", i)
		entry["textPayload"] = line
		entry["timestamp"] = written
		entry["receiveTimestamp"] = written
		entry["resource"].(map[string]any)["labels"].(map[string]any)["pod_name"] = testSource
		entries = append(entries, entry)
	}
	export, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return export
}

// checkLine holds line to what every line of run's transaction says: its path names the way's
// opener first, in this file, and its pid and application are its connection's.
func checkLine(t *testing.T, run wayRun, line longtx.Line) {
	t.Helper()
	if want := "dispatch/store." + run.way.opener + " transaction_watch_test.go:"; !strings.HasPrefix(line.Path, want) {
		t.Errorf("%s: the path %q does not start %q", run.way.name, line.Path, want)
	}
	if line.PID <= 0 {
		t.Errorf("%s: pid %d", run.way.name, line.PID)
	}
	application := run.way.application
	if application == "" {
		application = run.store.Pool.Config().ConnConfig.RuntimeParams["application_name"]
	}
	if line.Application != application {
		t.Errorf("%s: application %q, want %q", run.way.name, line.Application, application)
	}
}

// checkOpenThenEnd holds lines to one transaction's open line, at 5 s or past it, and its end
// line, at least hold long and no longer than the call that held it, ending as end says. A read
// of the observer can find the transaction ended on the server before the client reads the
// server's answer, and the end line then says end=unknown seen=observed, written before the call
// returned.
func checkOpenThenEnd(t *testing.T, run wayRun, lines []longtx.Line, hold time.Duration, end string) {
	t.Helper()
	if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[1].Kind != longtx.EndLine {
		t.Errorf("%s: want an open line and an end line, got %+v", run.way.name, lines)
		return
	}
	open, ended := lines[0], lines[1]
	if open.Tx == "" || open.Tx != ended.Tx {
		t.Errorf("%s: the open line's tx %q and the end line's %q", run.way.name, open.Tx, ended.Tx)
	}
	if open.AgeMs < 5000 {
		t.Errorf("%s: the open line's age_ms %d, under 5000", run.way.name, open.AgeMs)
	}
	if took := run.returned.Sub(run.opened); ended.LengthMs < hold.Milliseconds() || ended.LengthMs > took.Milliseconds() {
		t.Errorf("%s: length_ms %d, want %d to %d, the hold to the call's own time", run.way.name, ended.LengthMs, hold.Milliseconds(), took.Milliseconds())
	}
	observedFirst := ended.End == longtx.Unknown && ended.Seen == longtx.SeenObserved && !ended.Time.After(run.returned)
	if ended.Closed || ended.End != end && !observedFirst {
		t.Errorf("%s: the end line at %s says end=%s seen=%s closed=%t, want end=%s, or end=%s seen=%s before the call returned at %s",
			run.way.name, ended.Time.Format(time.RFC3339Nano), ended.End, ended.Seen, ended.Closed, end, longtx.Unknown, longtx.SeenObserved, run.returned.Format(time.RFC3339Nano))
	}
	for _, line := range lines {
		checkLine(t, run, line)
	}
}

// pastThresholdHold is how long the cases of a transaction past 5 s hold it open. The watch proves
// a transaction long only by a read of the observer that still finds it open past 5 s, and a loaded
// runner can make that read late: one that comes after the transaction ended leaves it unresolved
// coverage, as the watch must (the store's README, "The transaction observer reads a candidate on
// each side of 5 s"). So the hold leaves that read a second past 5 s, as
// TestATransactionOpenPast16sLogsALineEach5sUnderOneID leaves the line of each later mark.
// TestTheObserverLooksBeforeAndAfterTheThreshold and
// TestAnEndBetweenTheThresholdLooksRemainsUnresolved hold the reads just past 5 s on a clock the
// test moves.
const pastThresholdHold = 6 * time.Second

// A transaction held open past 5 s (pastThresholdHold) and then committed has the line written
// after 5 s, with its id, path and age, and the end line with its length and end=commit (rollback
// for a read at a cut, which the pool rolls back), on every way the server opens one. Each way
// runs beside the others, on a store of its own, so the case takes the hold once.
func TestATransactionOpenPast5sThenCommittedLogsItsLineAndItsEnd(t *testing.T) {
	t.Parallel()
	runTransactionCase(t, transactionCase{hold: pastThresholdHold, check: func(t *testing.T, run wayRun, lines []longtx.Line) {
		checkOpenThenEnd(t, run, lines, pastThresholdHold, run.way.ends)
	}})
}

// A transaction held open past 5 s (pastThresholdHold) and then rolled back, or a statement, batch
// or copy sent alone that fails after that hold, has the line and the end line with end=rollback,
// on every way.
func TestATransactionOpenPast5sThenRolledBackLogsItsLineAndItsEnd(t *testing.T) {
	t.Parallel()
	runTransactionCase(t, transactionCase{hold: pastThresholdHold, fail: true, check: func(t *testing.T, run wayRun, lines []longtx.Line) {
		checkOpenThenEnd(t, run, lines, pastThresholdHold, longtx.Rollback)
	}})
}

// A transaction held open 4.6 s and then committed logs nothing, on every way: with no evidence
// threshold set, as every deployment runs, no evidence record either. The hold ends after the
// observer's first look, at 4.5 s, and leaves a way's call 400 ms past it to return within 5 s: a
// loaded runner can take even the fastest way's call 100 ms past its hold. The hold is a client
// sleep between round trips, so a way's call can still return 5 s or more after it began, and its
// transaction was then not known short: a correct watch logs it as one transaction of at least
// 5 s, or, where its reads proved neither side of 5 s, as a late look leaves a transaction that
// ended before 5 s (longtxtest.LateLookFaults). The test holds such a way to either, and fails
// where no way's call returned within 5 s.
func TestATransactionThatEndsWithin5sLogsNothing(t *testing.T) {
	t.Parallel()
	const hold = 4600 * time.Millisecond
	runs := runTransactionCase(t, transactionCase{hold: hold, check: func(t *testing.T, run wayRun, lines []longtx.Line) {
		if took := run.returned.Sub(run.opened); took >= 5*time.Second {
			if len(longtxtest.LateLookFaults(lines)) > 0 {
				checkOpenThenEnd(t, run, lines, hold, run.way.ends)
			}
		} else if len(lines) > 0 {
			t.Errorf("%s: a transaction of %s, whose call returned after %s, logged %+v", run.way.name, hold, took, lines)
		}
		if evidence := evidenceEntries(t, run.log.text.String()); len(evidence) > 0 {
			t.Errorf("%s: with no evidence threshold set, a transaction of %s logged the evidence records %+v", run.way.name, hold, evidence)
		}
	}})
	short := 0
	for _, run := range runs {
		if !run.way.unwatched && run.returned.Sub(run.opened) < 5*time.Second {
			short++
		}
	}
	if short == 0 {
		t.Errorf("no watched way's call returned within 5 s, so no way held a short transaction")
	}
}

// With the evidence threshold at 2.5 s, a transaction held open 3 s has one evidence record on
// every way, and nothing the transaction log's reader reads. The record names the transaction by
// the identity Postgres gives it: from 2 s after the ways opened until every way's call has
// returned, the test reads, on a connection it opened before them (openTransactionsWhile), the
// backend's pid and start and the virtual transaction id of every transaction of its database then
// open 2 s or more, as the fixtures read their own (fixtureIdentityItems), and each way's record
// names one of them that no other way's names. A way's transaction begins once its connection is
// open, which on a loaded machine can be a second or more after its call, so no one moment finds
// every way's transaction between 2 s old and its end. Its age is at least the threshold and
// within a second of the hold, its path and application are its way's, and its initiating_path
// starts with its path's first frame. Each way's observer made every read, its evidence looks among
// them, on the one connection its pool holds.
func TestATransactionOpenPastTheEvidenceThresholdHasOneEvidenceRecordOnEveryWay(t *testing.T) {
	t.Parallel()
	const threshold, hold, older = 2500 * time.Millisecond, 3 * time.Second, 2 * time.Second
	var open map[string]bool
	ways := map[string]string{}
	runs := runTransactionCase(t, transactionCase{hold: hold, readAt: older, evidenceAfter: threshold,
		atRead: func(t *testing.T, reader *pgx.Conn, returned <-chan struct{}) {
			open = openTransactionsWhile(t, reader, older, returned)
		},
		check: func(t *testing.T, run wayRun, lines []longtx.Line) {
			if len(lines) > 0 {
				t.Errorf("%s: a transaction of 3 s logged %+v", run.way.name, lines)
			}
			evidence := evidenceEntries(t, run.log.text.String())
			if len(evidence) != 1 {
				t.Errorf("%s: %d evidence records %+v, want one", run.way.name, len(evidence), evidence)
				return
			}
			attributes := evidence[0].Attributes
			for _, fault := range evidenceFaults(evidence[0], threshold) {
				t.Errorf("%s: %s", run.way.name, fault)
			}
			tx := attributes[longtx.TxKey]
			if !open[tx] {
				t.Errorf("%s: the evidence record names %s, none of the transactions Postgres named open 2 s or more while the ways ran: %v", run.way.name, tx, open)
			}
			if other, named := ways[tx]; named {
				t.Errorf("%s: the evidence record names %s, as %s's does", run.way.name, tx, other)
			}
			ways[tx] = run.way.name
			if age, _ := strconv.ParseInt(attributes[longtx.AgeKey], 10, 64); age > hold.Milliseconds()+1000 {
				t.Errorf("%s: age_ms %d, more than a second past the %s hold", run.way.name, age, hold)
			}
			pid, _ := strconv.Atoi(attributes[longtx.PIDKey])
			checkLine(t, run, longtx.Line{Path: attributes[longtx.PathKey], PID: pid, Application: attributes[longtx.ApplicationKey]})
		}})
	for _, run := range runs {
		if run.way.unwatched {
			continue
		}
		observer := run.store.Pool.observer
		if connections, opened := observer.Config().MaxConns, observer.Stat().NewConnsCount(); connections != observerPoolSize || opened != 1 {
			t.Errorf("%s: the observer's pool holds at most %d connections and opened %d, want %d and the one", run.way.name, connections, opened, observerPoolSize)
		}
	}
}

// With the evidence threshold at 2.5 s, a transaction held open 2 s and then committed has no
// evidence record, and nothing the transaction log's reader reads, on every way.
func TestATransactionThatEndsBeforeTheEvidenceThresholdHasNoEvidenceRecord(t *testing.T) {
	t.Parallel()
	runTransactionCase(t, transactionCase{hold: 2 * time.Second, evidenceAfter: 2500 * time.Millisecond,
		check: func(t *testing.T, run wayRun, lines []longtx.Line) {
			if evidence := evidenceEntries(t, run.log.text.String()); len(lines) > 0 || len(evidence) > 0 {
				t.Errorf("%s: a transaction of 2 s logged %+v and the evidence records %+v", run.way.name, lines, evidence)
			}
		}})
}

// evidenceEntries is each evidence record (longtx.EvidenceMessage) of text, a test's log, as
// longtx.Each reads it.
func evidenceEntries(t *testing.T, text string) []longtx.Entry {
	t.Helper()
	var entries []longtx.Entry
	if err := longtx.Each(strings.NewReader(text), testSource, func(entry longtx.Entry) {
		if entry.Message == longtx.EvidenceMessage {
			entries = append(entries, entry)
		}
	}); err != nil {
		t.Fatalf("read the log: %v", err)
	}
	return entries
}

// evidenceFaults is how entry, an evidence record, falls short of one of a transaction proven open
// at least threshold: its tx the identity its pid, backend start and virtual transaction id make
// (longtx.TxID), its age_ms at least threshold, its threshold_ms threshold, and its
// initiating_path starting with its path's first frame, by name.
func evidenceFaults(entry longtx.Entry, threshold time.Duration) []string {
	attributes := entry.Attributes
	var faults []string
	pid, pidErr := strconv.Atoi(attributes[longtx.PIDKey])
	started, startErr := time.Parse(time.RFC3339Nano, attributes[longtx.BackendStartKey])
	if vxid := attributes[longtx.VXIDKey]; pidErr != nil || startErr != nil || vxid == "" || attributes[longtx.TxKey] != longtx.TxID(pid, started, vxid) {
		faults = append(faults, fmt.Sprintf("tx %q is not the identity of pid %q, backend_start %q and vxid %q",
			attributes[longtx.TxKey], attributes[longtx.PIDKey], attributes[longtx.BackendStartKey], vxid))
	}
	if age, err := strconv.ParseInt(attributes[longtx.AgeKey], 10, 64); err != nil || age < threshold.Milliseconds() {
		faults = append(faults, fmt.Sprintf("age_ms %q, want at least %d", attributes[longtx.AgeKey], threshold.Milliseconds()))
	}
	if want := strconv.FormatInt(threshold.Milliseconds(), 10); attributes[longtx.ThresholdKey] != want {
		faults = append(faults, fmt.Sprintf("threshold_ms %q, want %s", attributes[longtx.ThresholdKey], want))
	}
	if opener, _, _ := strings.Cut(attributes[longtx.PathKey], " "); opener == "" || !strings.HasPrefix(attributes[longtx.InitiatingPathKey], opener) {
		faults = append(faults, fmt.Sprintf("initiating_path %q does not start with the first frame of path %q", attributes[longtx.InitiatingPathKey], attributes[longtx.PathKey]))
	}
	return faults
}

// openTransactionReadEvery is how far apart openTransactionsWhile's reads start: each is one
// statement, and a tenth of the second a transaction of the evidence case spends between 2 s old
// and its end, so several reads land in that second.
const openTransactionReadEvery = 100 * time.Millisecond

// openTransactionsWhile is the identity (longtx.TxID) of each transaction of reader's database
// that one of its reads found open at least older, reading every openTransactionReadEvery until
// returned is closed, each read one statement on reader, a connection of the test's own, which no
// watch follows: the backend's pid and start and the virtual transaction id of the transaction's
// own lock, as the fixtures read them from inside a transaction (fixtureIdentityItems).
func openTransactionsWhile(t *testing.T, reader *pgx.Conn, older time.Duration, returned <-chan struct{}) map[string]bool {
	t.Helper()
	ctx := context.Background()
	open := map[string]bool{}
	for {
		rows, err := reader.Query(ctx, `select a.pid, (extract(epoch from a.backend_start) * 1000000)::bigint, l.virtualxid
			from pg_stat_activity a join pg_locks l
			  on l.pid = a.pid and l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
			where a.datname = current_database() and a.pid <> pg_backend_pid()
			  and a.xact_start <= clock_timestamp() - $1::float8 * interval '1 second'`, older.Seconds())
		if err != nil {
			t.Fatalf("read the open transactions: %v", err)
		}
		var pid int32
		var started int64
		var vxid string
		if _, err := pgx.ForEachRow(rows, []any{&pid, &started, &vxid}, func() error {
			open[longtx.TxID(int(pid), time.UnixMicro(started), vxid)] = true
			return nil
		}); err != nil {
			t.Fatalf("read the open transactions: %v", err)
		}
		select {
		case <-returned:
			return open
		case <-time.After(openTransactionReadEvery):
		}
	}
}

// A transaction still open 6.2 s after it opened has its line in the log then, before it ends
// at 7 s, on every way, and its end line after.
func TestATransactionStillOpenPast6sHasItsLineInTheLogBeforeItEnds(t *testing.T) {
	t.Parallel()
	runTransactionCase(t, transactionCase{hold: 7 * time.Second, readAt: 6200 * time.Millisecond, check: func(t *testing.T, run wayRun, lines []longtx.Line) {
		before := readLines(t, run.before, time.Time{}, endOfTime)
		if len(before) != 1 || before[0].Kind != longtx.OpenLine || before[0].AgeMs < 5000 {
			t.Errorf("%s: 6.2 s after the transaction opened the log reads %+v, want its one open line", run.way.name, before)
		}
		checkOpenThenEnd(t, run, lines, 7*time.Second, run.way.ends)
	}})
}

// A transaction held open 16.2 s has a line at about 5 s, 10 s and 15 s, each with the one id
// and its age, at its marks from the transaction's start, then its end line, on every way. The
// reading program's read from 9 s to 14.5 s after it opened, which starts after its first line and
// ends before its third, answers its line at about 10 s alone.
func TestATransactionOpenPast16sLogsALineEach5sUnderOneID(t *testing.T) {
	t.Parallel()
	hold := 16200 * time.Millisecond
	runs := runTransactionCase(t, transactionCase{hold: hold, check: func(t *testing.T, run wayRun, lines []longtx.Line) {
		if len(lines) != 4 {
			t.Errorf("%s: want three open lines and an end line, got %+v", run.way.name, lines)
			return
		}
		for i, line := range lines[:3] {
			mark := int64(i+1) * 5000
			if line.Kind != longtx.OpenLine || line.Tx != lines[0].Tx || line.AgeMs < mark || line.AgeMs >= mark+1000 {
				t.Errorf("%s: line %d is %+v, want an open line of tx %s at age_ms %d to %d", run.way.name, i, line, lines[0].Tx, mark, mark+1000)
			}
			checkLine(t, run, line)
		}
		ended := lines[3]
		if ended.Kind != longtx.EndLine || ended.Tx != lines[0].Tx || ended.LengthMs < hold.Milliseconds() || ended.End != run.way.ends {
			t.Errorf("%s: the last line is %+v, want tx %s's end, at least %d ms, end=%s", run.way.name, ended, lines[0].Tx, hold.Milliseconds(), run.way.ends)
		}
	}})
	for _, run := range runs {
		if run.way.unwatched {
			continue
		}
		lines := checkSpan(t, run, run.opened.Add(9*time.Second), run.opened.Add(14500*time.Millisecond))
		if len(lines) != 1 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs < 10000 || lines[0].AgeMs >= 11000 {
			t.Errorf("%s: the read from 9 s to 14.5 s answers %+v, want the line at about 10 s alone", run.way.name, lines)
		}
	}
}

// keptPastThresholdWhy is the reason a test keeps a short query's rows past the log's threshold.
const keptPastThresholdWhy = "the rows are kept past the log's 5 s threshold after the server's transaction ended, the stimulus the log must not take for a long transaction; nothing reports a line that is not written"

// A query whose server transaction has ended must not become a long transaction just because
// its caller retains buffered rows. This regression exposes the pgx QueryTracer observability
// limit: the trace currently ends only when the rows close.
func TestAShortQueryWhoseRowsAreHeldPast5sLogsNothing(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false)
	rows, err := store.Pool.Query(context.Background(), `select generate_series(1, 3)`)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if !rows.Next() {
			t.Fatalf("the query answered fewer than 3 rows: %v", rows.Err())
		}
	}
	testwait.Span(t, 5500*time.Millisecond, keptPastThresholdWhy)
	if rows.Next() {
		t.Fatal("the query answered more than 3 rows")
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if text := log.text.String(); text != "" {
		t.Errorf("a query of 3 rows held 5.5 s logged:\n%s", text)
	}
}

// A batch that commits a transaction and then runs a statement is two transactions, as the server
// runs it: begin, a sleep past 5 s (pastThresholdHold), commit, then the same sleep outside a
// transaction logs two transactions of about that length each, each with its own id, not one of
// twice it. PostgreSQL returns a pipelined batch's replies at its Sync, so the first COMMIT's reply
// reaches the client only after the second transaction's 5 s line is due: the observer sees the
// first transaction end on the server, but not its outcome, so its end claims neither commit nor
// rollback. The second ends at the Sync's ReadyForQuery, which carries every reply, with no error:
// committed.
func TestABatchThatCommitsAndGoesOnLogsEachTransactionApart(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false)
	held := fmt.Sprintf(`select pg_sleep(%v)`, pastThresholdHold.Seconds())
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(held)
	batch.Queue(`commit`)
	batch.Queue(held)
	if err := store.Pool.SendBatch(context.Background(), batch).Close(); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if len(lines) != 4 {
		t.Fatalf("want two transactions' open and end lines, got %+v", lines)
	}
	ends := []struct{ end, seen string }{{longtx.Unknown, longtx.SeenObserved}, {longtx.Commit, longtx.SeenReady}}
	for i := 0; i < 4; i += 2 {
		open, ended := lines[i], lines[i+1]
		want := ends[i/2]
		if open.Kind != longtx.OpenLine || ended.Kind != longtx.EndLine || open.Tx != ended.Tx ||
			ended.LengthMs < pastThresholdHold.Milliseconds() || ended.LengthMs >= pastThresholdHold.Milliseconds()+1000 || ended.End != want.end || ended.Seen != want.seen || ended.Closed {
			t.Errorf("transaction %d: %+v and %+v, want an open line and an end line of about %s, end=%s seen=%s", i/2, open, ended, pastThresholdHold, want.end, want.seen)
		}
	}
	if lines[0].Tx == lines[2].Tx {
		t.Errorf("the two transactions share the id %s", lines[0].Tx)
	}
}

// A transaction whose connection closes while it is open ends there, closed: a pooled connection
// released with it open, which the pool closes, and a connection of Dedicated that its holder
// closes, each pastThresholdHold after the transaction opened, logs its line and its end line with
// end=rollback and closed=true, its length the hold to the close.
func TestATransactionWhoseConnectionClosesLogsItsEndClosed(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	hold := pastThresholdHold
	released, releasedLog := openWatched(t, database, false)
	dedicated, dedicatedLog := openWatched(t, database, false)
	var ended sync.WaitGroup
	var releasedErr, dedicatedErr error
	ended.Go(func() {
		conn, err := released.Pool.Acquire(context.Background())
		if err != nil {
			releasedErr = err
			return
		}
		if _, err := conn.Begin(context.Background()); err != nil {
			conn.Release()
			releasedErr = err
			return
		}
		select {
		case <-time.After(hold):
		case <-t.Context().Done():
		}
		conn.Release()
	})
	ended.Go(func() {
		conn, err := dedicated.Pool.Dedicated(context.Background(), dedicatedApplicationName)
		if err != nil {
			dedicatedErr = err
			return
		}
		if _, err := conn.Begin(context.Background()); err != nil {
			_ = conn.Close(context.Background())
			dedicatedErr = err
			return
		}
		select {
		case <-time.After(hold):
		case <-t.Context().Done():
		}
		dedicatedErr = conn.Close(context.Background())
	})
	ended.Wait()
	if releasedErr != nil || dedicatedErr != nil {
		t.Fatalf("hold the transactions: %v, %v", releasedErr, dedicatedErr)
	}
	for name, log := range map[string]*watchedLog{"released": releasedLog, "Dedicated": dedicatedLog} {
		// The released connection's end is written at its release; the closed connection of
		// Dedicated's is found by the observation its Terminate asks for at once
		// (watchedConn.terminating).
		logtest.AwaitLogged(t, log.text, name+"'s end line", longtx.EndMessage)
		lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
		if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[1].Kind != longtx.EndLine {
			t.Errorf("%s: want an open line and an end line, got %+v", name, lines)
			continue
		}
		if ended := lines[1]; !ended.Closed || ended.End != longtx.Rollback || ended.LengthMs < hold.Milliseconds() || ended.LengthMs >= hold.Milliseconds()+1000 {
			t.Errorf("%s: the end line is %+v, want closed=true end=rollback after about %d ms", name, ended, hold.Milliseconds())
		}
	}
}

// Every pool the store opens carries the transaction watch. everyPool opens each pool a field of
// Pool holds, so a newly added pool fails this inventory until everyPool opens it too. The source
// inventory in internal/textcheck accounts for pools outside Pool.
func TestEveryPoolTheStoreOpensCarriesTheTransactionWatch(t *testing.T) {
	t.Parallel()
	store, _ := openWatched(t, watchedDatabase(t), false)
	pool := store.Pool
	ctx := context.Background()
	for name, opened := range everyPool(t, pool) {
		if !holdsWatch(opened.Config().ConnConfig.Tracer) {
			t.Errorf("the %s pool's tracer holds no transaction watch", name)
		}
		conn, err := opened.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection of the %s pool: %v", name, err)
		}
		if !watched(conn.Conn()) {
			t.Errorf("a connection of the %s pool has no transaction watch", name)
		}
		conn.Release()
	}
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(ctx)
	if !watched(listener) {
		t.Error("Listener's connection is not watched")
	}
	conn, err := pool.Dedicated(ctx, dedicatedApplicationName)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if !watched(conn) {
		t.Error("Dedicated's connection is not watched")
	}
}

// everyPool opens each pool a field of Pool holds (poolFields) the way the server opens it, and
// answers it under the field's name. It fails t on a field it has no way to open, so a pool added
// to Pool is judged by each test that reads this inventory.
func everyPool(t *testing.T, pool *Pool) map[string]*pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	opens := map[string]func() (*pgxpool.Pool, error){
		"pool":        func() (*pgxpool.Pool, error) { return pool.pool, nil },
		"rooms":       pool.Rooms,
		"roomAppends": pool.RoomAppends,
		"compaction":  pool.Compaction,
		"horizon":     pool.Horizon,
		"health":      pool.healthPool,
		"observer":    func() (*pgxpool.Pool, error) { return pool.observer, nil },
		"listen": func() (*pgxpool.Pool, error) {
			conn, err := pool.Listener(ctx)
			if err != nil {
				return nil, err
			}
			defer conn.Close(ctx)
			return pool.listen, nil
		},
		"leases": func() (*pgxpool.Pool, error) {
			if _, err := pool.Leases(); err != nil {
				return nil, err
			}
			return pool.leases, nil
		},
		"outbox": func() (*pgxpool.Pool, error) {
			outbox, err := pool.Outbox()
			if err != nil {
				return nil, err
			}
			return outbox.pool, nil
		},
		"textTrees": func() (*pgxpool.Pool, error) {
			trees, err := pool.TextTrees()
			if err != nil {
				return nil, err
			}
			return trees.pool, nil
		},
		"githubGraphQLBulk":     func() (*pgxpool.Pool, error) { return pool.githubGraphQLPool(true) },
		"githubGraphQLTargeted": func() (*pgxpool.Pool, error) { return pool.githubGraphQLPool(false) },
		"relay": func() (*pgxpool.Pool, error) {
			if err := pool.OpenRelay(); err != nil {
				return nil, err
			}
			return pool.relay.Load(), nil
		},
	}
	pools := make(map[string]*pgxpool.Pool, len(opens))
	for _, field := range poolFields() {
		open, ok := opens[field]
		if !ok {
			t.Errorf("Pool holds the pool %s, which everyPool does not open: add it", field)
			continue
		}
		opened, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", field, err)
		}
		if opened == nil {
			t.Fatalf("the %s pool is not open on this store", field)
		}
		pools[field] = opened
	}
	return pools
}

// poolFields is the name of each field of Pool that holds a pgx pool, directly or in an atomic
// pointer.
func poolFields() []string {
	var fields []string
	pool := reflect.TypeFor[Pool]()
	for i := range pool.NumField() {
		field := pool.Field(i)
		if field.Type == reflect.TypeFor[*pgxpool.Pool]() || field.Type == reflect.TypeFor[atomic.Pointer[pgxpool.Pool]]() {
			fields = append(fields, field.Name)
		}
	}
	return fields
}

// holdsWatch is whether tracer is a transactionWatch or a multitracer holding one.
func holdsWatch(tracer pgx.QueryTracer) bool {
	switch tracer := tracer.(type) {
	case *transactionWatch:
		return true
	case *multitracer.Tracer:
		for _, inner := range tracer.QueryTracers {
			if holdsWatch(inner) {
				return true
			}
		}
	}
	return false
}

// watched is whether conn's query tracer holds the transaction watch.
func watched(conn *pgx.Conn) bool {
	return holdsWatch(conn.Config().Tracer)
}

// DISPATCH_TEST_TLS_DATABASE_URL names an optional Postgres test server with TLS and
// SCRAM-SHA-256-PLUS, with the CA settings that reach it; the test skips without it. The shared
// test server has TLS off, so this check runs against a TLS server of its own rather than change
// the shared server's settings. It creates a database of its own there and requires
// channel_binding=require on the store's connections: a connection that succeeds proves that the
// frontend observer did not hide pgconn's TLS transport from SCRAM.
func TestATLSBufferedQueryKeepsChannelBindingAndLogsNothing(t *testing.T) {
	t.Parallel()
	server := os.Getenv("DISPATCH_TEST_TLS_DATABASE_URL")
	if server == "" {
		t.Skip("DISPATCH_TEST_TLS_DATABASE_URL must name a TLS Postgres server with SCRAM channel binding")
	}
	databaseURL := testdb.DatabaseOn(t, server, "", "dispatch_tls_test", "channel_binding=require")
	store, log := openWatched(t, databaseURL, false)
	conn, err := store.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if conn.Conn().Config().ChannelBinding != "require" {
		t.Fatal("the connection does not require channel binding")
	}
	transport, ok := conn.Conn().PgConn().Conn().(*tls.Conn)
	if !ok || !transport.ConnectionState().HandshakeComplete {
		t.Fatal("the connection is not a completed TLS transport")
	}
	rows, err := conn.Query(context.Background(), `select generate_series(1, 3)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for range 3 {
		if !rows.Next() {
			t.Fatalf("read 3 buffered rows: %v", rows.Err())
		}
	}
	testwait.Span(t, 5500*time.Millisecond, keptPastThresholdWhy)
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if text := log.text.String(); text != "" {
		t.Errorf("a short TLS query with retained buffered rows logged:\n%s", text)
	}
}

// A response left entirely in the socket is not observable by BuildFrontend until pgx reads.
// This regression checks the server's actual idle state before retaining that response, so a
// failure distinguishes an observer false positive from a genuinely long server transaction.
func TestAnUnreadImplicitResponseDoesNotBecomeALongTransaction(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false)
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	rows, err := conn.Query(ctx, `select repeat('x', 65536); select pg_sleep(0.2)`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("read the first row: %v", rows.Err())
	}
	testwait.Until(t, "the server transaction to end while the client retains its unread response", func() (bool, bool) {
		var idle bool
		if err := store.Pool.QueryRow(ctx, `select xact_start is null and state = 'idle' from pg_stat_activity where pid = $1`, pid).Scan(&idle); err != nil {
			t.Fatal(err)
		}
		return idle, idle
	})
	testwait.Span(t, 5500*time.Millisecond, keptPastThresholdWhy)
	rows.Close()
	if text := log.text.String(); text != "" {
		t.Errorf("the server was idle, but retaining its unread response logged:\n%s", text)
	}
}

// The protocol scanners read messages split at any byte: the client's untyped startup message,
// then a prepare that ends with its own ReadyForQuery('I'), which closes its candidate, so the
// execution after it opens a candidate of its own rather than being taken for finished.
func TestTheProtocolObserverHandlesFragmentedFramesAndPrepareCompletion(t *testing.T) {
	t.Parallel()
	watch := newTransactionWatch(slog.New(slog.DiscardHandler), 0)
	conn := &watchedConn{watch: watch, own: true}
	conn.connected.Store(true)
	writer := protocolWriter{Writer: io.Discard, conn: conn, headerFilled: 1}
	reader := protocolReader{conn: conn}
	write := func(message ...byte) {
		for _, b := range message {
			writer.scan([]byte{b})
		}
	}
	read := func(message ...byte) {
		for _, b := range message {
			reader.scan([]byte{b})
		}
	}
	// StartupMessage has only a length, unlike the typed messages that follow it.
	write(0, 0, 0, 8, 0, 3, 0, 0)
	if conn.active.Load() || conn.pending.Load() != 0 {
		t.Fatalf("the startup message opened a candidate (%t) or counted a Sync (%d)", conn.active.Load(), conn.pending.Load())
	}
	write('P', 0, 0, 0, 4, 'S', 0, 0, 0, 4)
	if !conn.active.Load() || conn.pending.Load() != 1 {
		t.Fatalf("a prepare and its Sync: candidate open %t, Syncs unanswered %d, want true and 1", conn.active.Load(), conn.pending.Load())
	}
	read('1', 0, 0, 0, 4, 'D', 0, 0, 0, 5, 'Z', 'Z', 0, 0, 0, 5, 'I')
	if conn.active.Load() || conn.pending.Load() != 0 {
		t.Fatalf("the prepare's fragmented ReadyForQuery('I'): candidate open %t, Syncs unanswered %d, want false and 0", conn.active.Load(), conn.pending.Load())
	}
	write('B', 0, 0, 0, 4, 'E', 0, 0, 0, 4, 'S', 0, 0, 0, 4)
	conn.mu.Lock()
	seq, open := conn.cand.seq, conn.cand.open
	conn.mu.Unlock()
	if !open || seq != 2 {
		t.Fatalf("the execution after the prepare: candidate open %t, number %d, want a second candidate open", open, seq)
	}
	read('C', 0, 0, 0, 11, 'C', 'O', 'M', 'M', 'I', 'T', 0)
	if conn.lastTag.Load() != tagCommit || conn.tags.Load() != 1 || !conn.quiet.Load() {
		t.Fatalf("a fragmented COMMIT answer: last tag %d, %d answers, quiet %t, want COMMIT, 1 and true", conn.lastTag.Load(), conn.tags.Load(), conn.quiet.Load())
	}
	read('Z', 0, 0, 0, 5, 'T')
	if !conn.active.Load() || conn.tags.Load() != 0 {
		t.Fatalf("ReadyForQuery('T'): candidate open %t, %d answers counted, want the candidate open and the count started again", conn.active.Load(), conn.tags.Load())
	}
}
