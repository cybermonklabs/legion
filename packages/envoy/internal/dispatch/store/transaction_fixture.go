package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The transaction fixtures are the controlled transactions the authenticated test hook POST
// /api/v1/transactions/_test/fixture opens on a serving process's own connections, which only a
// process started with DISPATCH_TEST_HOOKS=1 mounts: each opens one way the server opens a
// transaction (the ways of internal/textcheck's inventory, transactionWays), or on one source of
// connections the inventory names, holds it open for as long as the test asks, and ends it, so a
// test of the real process proves that the transaction watch and its observer log it
// (scripts/e2e/dispatch-transaction-observer.sh). Each way is a function of its own, which a
// record's path names first, and each that can reads the transaction's identity, as the database
// names it, from inside the transaction itself.

// TransactionFixture is one transaction a test asks the serving process to open.
type TransactionFixture struct {
	// Way is how the transaction opens, a key of transactionFixtures.
	Way string
	// Hold is the minimum controlled time while the transaction is open.
	Hold time.Duration
	// Fail ends the transaction in a rollback: a transaction the fixture began rolls back, and a
	// statement, batch or copy sent with no begin fails at its end.
	Fail bool
	// Keep is the second length a way takes: how long the unread-response way leaves its answer
	// unread, how long the one-message way holds its second transaction, and how long the
	// held-observer way holds the observer's connection.
	Keep time.Duration
	// Registry takes the server process registry's one connection, for the way "registry"; nil
	// refuses that way.
	Registry func(context.Context) (*pgxpool.Conn, error)
}

// TransactionFixtureResult is what a fixture read of the transactions it opened, and of the
// observer's bound where it probed it.
type TransactionFixtureResult struct {
	// Transactions is each transaction the fixture read its identity from, in the order they ran.
	Transactions []FixtureTransaction
	// ProbeCode is the SQLSTATE of the way "observer-own-read"'s probe, a statement held past the
	// observer's statement_timeout: 57014 where the server ended it.
	ProbeCode string
}

// FixtureTransaction is one transaction as the database named it from inside it: its backend's
// pid and start and its virtual transaction id, and the identity those make (longtx.TxID), which
// every record of the transaction log names it by.
type FixtureTransaction struct {
	PID          int
	BackendStart time.Time
	VXID         string
	Tx           string
}

// ErrUnknownTransactionFixture is a fixture whose way transactionFixtures does not hold.
var ErrUnknownTransactionFixture = errors.New("no transaction fixture opens that way")

// transactionFixtureRun opens, holds and ends the transaction of one way.
type transactionFixtureRun func(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error

// transactionFixtures is each way a fixture opens its transaction, by the name the test hook takes.
var transactionFixtures = map[string]transactionFixtureRun{
	// The ways of the inventory, each as the store's tests open it (transaction_watch_test.go).
	"pool-begin":             fixtureBeginOnPool,
	"pool-begin-tx":          fixtureBeginTxOnPool,
	"acquired":               fixtureBeginOnAcquired,
	"rooms":                  fixtureBeginOnRooms,
	"dedicated":              fixtureBeginOnDedicated,
	"room-appends":           fixtureQueueBeginOnRoomAppends,
	"exec":                   fixtureExecAlone,
	"query":                  fixtureQueryAlone,
	"send-batch":             fixtureSendBatchAlone,
	"copy":                   fixtureCopyAlone,
	"cut":                    fixtureExecAtACut,
	"migration-runner":       fixtureBeginUnderTheMigrationRunner,
	"concurrent-index-build": fixtureBuildIndexConcurrently,
	// The other sources of connections, each a pool of its own or the registry's.
	"leases":     fixtureBeginOnLeases,
	"outbox":     fixtureBeginOnOutbox,
	"compaction": fixtureBeginOnCompaction,
	"text-trees": fixtureBeginOnTextTrees,
	"horizon":    fixtureBeginOnHorizon,
	"health":     fixtureBeginOnHealth,
	"registry":   fixtureBeginOnRegistry,
	// The cases of the observation contract.
	"one-message":           fixtureOneMessage,
	"commit-and-go-on":      fixtureBatchCommitsAndGoesOn,
	"unread-response":       fixtureUnreadResponse,
	"released-open":         fixtureReleasedOpen,
	"dedicated-closed-open": fixtureDedicatedClosedOpen,
	"observer-own-read":     fixtureObserverOwnRead,
	"observer-held":         fixtureBeginBesideAHeldObserver,
}

// RunTransactionFixture opens the transaction fixture names on this serving process's
// connections, holds it and ends it, and answers the identities it read. It refuses a way it does
// not know (ErrUnknownTransactionFixture) and a store no transaction watch follows. The error of a
// fixture asked to fail is the failure it was asked for. A fixture's transactions are the test's,
// never a write of the request that asked for them, so none takes a commit step ctx carries
// (WithoutBeforeCommit), such as a keyed request's mark of its key.
func (p *Pool) RunTransactionFixture(ctx context.Context, fixture TransactionFixture) (TransactionFixtureResult, error) {
	run, ok := transactionFixtures[fixture.Way]
	if !ok {
		return TransactionFixtureResult{}, fmt.Errorf("%w: %q", ErrUnknownTransactionFixture, fixture.Way)
	}
	if p.watch == nil {
		return TransactionFixtureResult{}, errors.New("a transaction fixture runs on a serving process's store (OpenServer), which this one is not")
	}
	var result TransactionFixtureResult
	err := run(WithoutBeforeCommit(ctx), p, fixture, &result)
	return result, err
}

// fixtureLiftFrom is the hold at and past which a fixture lifts its own transaction's whole-length
// deadline (liftTransactionDeadline). A bounded test store can explicitly set a 4 s timeout on
// its connections; shorter fixtures keep it and longer fixtures must outlast it.
const fixtureLiftFrom = 4 * time.Second

// liftTransactionDeadline lifts transaction_timeout, if configured, for the one transaction its
// statement runs in: set_config with is_local true is SET LOCAL, which the transaction's end
// undoes, and PostgreSQL stops the transaction's timer when the setting turns 0 inside it.
// No pool, session or other transaction keeps it. Only the transaction fixtures of the
// authenticated test hook run it, and only for a hold of fixtureLiftFrom or more. The serving
// process sets no server-wide whole-transaction timeout, but a bounded test store may set one.
const liftTransactionDeadline = "set_config('transaction_timeout', '0', true)"

// fixtureIdentityItems reads the identity of the transaction its statement runs in: the
// backend's pid, the backend's start in microseconds since the Unix epoch, as longtx.TxID counts
// it, and the virtual transaction id of the transaction's own lock, as the observer reads them.
const fixtureIdentityItems = `pg_backend_pid(),
	(select (extract(epoch from backend_start) * 1000000)::bigint from pg_stat_get_activity(pg_backend_pid())),
	(select virtualxid from pg_locks where locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted and pid = pg_backend_pid())`

// fixtureSelect is the select list a fixture's statement starts with: liftTransactionDeadline's
// item where hold needs it, then the identity's three.
func fixtureSelect(hold time.Duration) string {
	if hold >= fixtureLiftFrom {
		return "select " + liftTransactionDeadline + ", " + fixtureIdentityItems
	}
	return "select '', " + fixtureIdentityItems
}

// fixtureScan reads the identity fixtureSelect's statement answered from row, and after it each
// of rest, into result.
func fixtureScan(row pgx.Row, result *TransactionFixtureResult, rest ...any) error {
	var lifted string
	var pid int32
	var started int64
	var vxid string
	if err := row.Scan(append([]any{&lifted, &pid, &started, &vxid}, rest...)...); err != nil {
		return fmt.Errorf("read the fixture transaction's identity: %w", err)
	}
	result.add(int(pid), time.UnixMicro(started).UTC(), vxid)
	return nil
}

func (r *TransactionFixtureResult) add(pid int, backendStart time.Time, vxid string) {
	r.Transactions = append(r.Transactions, FixtureTransaction{PID: pid, BackendStart: backendStart, VXID: vxid,
		Tx: longtx.TxID(pid, backendStart, vxid)})
}

// fixtureHold reads tx's identity into result, lifting its deadline where needed, then holds
// the transaction for f.Hold before ending it. BEGIN and identity-read latency are not part of
// that hold. A wait cut short rolls tx back.
func fixtureHold(ctx context.Context, tx pgx.Tx, f TransactionFixture, result *TransactionFixtureResult) error {
	if err := fixtureScan(tx.QueryRow(ctx, fixtureSelect(f.Hold)), result); err != nil {
		fixtureRollback(ctx, tx)
		return err
	}
	if err := fixtureWait(ctx, time.Now().Add(f.Hold)); err != nil {
		fixtureRollback(ctx, tx)
		return err
	}
	if f.Fail {
		return tx.Rollback(ctx)
	}
	return tx.Commit(ctx)
}

// fixtureCleanupTimeout bounds a rollback or a close a fixture makes after its context ended.
const fixtureCleanupTimeout = 5 * time.Second

// fixtureRollback rolls tx back on a context that outlives ctx's cancellation, bounded, so a
// fixture cut short leaves no transaction open on a connection it gives back.
func fixtureRollback(ctx context.Context, tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), fixtureCleanupTimeout)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

// fixtureClose closes a connection of the fixture's own, bounded as fixtureRollback is.
func fixtureClose(ctx context.Context, conn *pgx.Conn) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), fixtureCleanupTimeout)
	defer cancel()
	_ = conn.Close(cleanup)
}

// fixtureWait waits until until, or until ctx ends.
func fixtureWait(ctx context.Context, until time.Time) error {
	return clock.Real().Sleep(ctx, time.Until(until))
}

// fixtureSeconds is d in seconds, as a literal a statement of the simple protocol carries.
func fixtureSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
}

func fixtureBeginOnPool(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginTxOnPool(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	tx, err := p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnAcquired(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnRooms(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	rooms, err := p.Rooms()
	if err != nil {
		return err
	}
	tx, err := rooms.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// FixtureDedicatedApplicationName is the application_name of the connections the dedicated
// fixtures take from Dedicated.
const FixtureDedicatedApplicationName = "dispatch-transaction-fixture"

func fixtureBeginOnDedicated(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Dedicated(ctx, FixtureDedicatedApplicationName)
	if err != nil {
		return err
	}
	defer fixtureClose(ctx, conn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureQueueBeginOnRoomAppends opens its transaction as the room appends do
// (docs/room_appends.go): a batch on a connection of the room-appends pool that queues a
// statement, then begin, then the transaction's first read, and a batch that ends it. A failure
// between the two gives the connection back with its transaction open, which the pool closes.
func fixtureQueueBeginOnRoomAppends(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	appends, err := p.RoomAppends()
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
	opening.Queue(fixtureSelect(f.Hold))
	opening.Queue(`select 2`)
	results := conn.SendBatch(ctx, opening)
	_, err = results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = fixtureScan(results.QueryRow(), result)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err := fixtureWait(ctx, time.Now().Add(f.Hold)); err != nil {
		return err
	}
	ending := &pgx.Batch{}
	if f.Fail {
		ending.Queue(`rollback`)
	} else {
		ending.Queue(`commit`)
	}
	return conn.SendBatch(ctx, ending).Close()
}

// fixtureStatement is a statement that runs for hold in the one transaction it opens: it reads
// its identity, lifting its deadline where hold needs it, sleeps, and where fail is set fails at
// its end. It answers one row, the identity and the sleep's empty text, or none where it fails.
func fixtureStatement(hold time.Duration, fail bool) (string, float64) {
	if fail {
		return fixtureSelect(hold) + `, (pg_sleep($1::float8)::text || 'x')::int::text`, hold.Seconds()
	}
	return fixtureSelect(hold) + `, pg_sleep($1::float8)::text`, hold.Seconds()
}

func fixtureExecAlone(ctx context.Context, p *Pool, f TransactionFixture, _ *TransactionFixtureResult) error {
	statement, seconds := fixtureStatement(f.Hold, f.Fail)
	_, err := p.Exec(ctx, statement, seconds)
	return err
}

func fixtureQueryAlone(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	statement, seconds := fixtureStatement(f.Hold, f.Fail)
	rows, err := p.Query(ctx, statement, seconds)
	if err != nil {
		return err
	}
	defer rows.Close()
	var slept string
	for rows.Next() {
		if err := fixtureScan(rows, result, &slept); err != nil {
			return err
		}
	}
	return rows.Err()
}

func fixtureSendBatchAlone(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	statement, seconds := fixtureStatement(f.Hold, f.Fail)
	batch := &pgx.Batch{}
	batch.Queue(`select 1`)
	batch.Queue(statement, seconds)
	results := p.SendBatch(ctx, batch)
	_, err := results.Exec()
	if err == nil {
		var slept string
		err = fixtureScan(results.QueryRow(), result, &slept)
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	return err
}

// fixtureCopyTable is the table the copy fixture writes, which it makes itself.
const fixtureCopyTable = "transaction_fixture_copy"

// fixturePrepareCopy makes a table whose row trigger holds COPY's transaction on the server.
// Waiting for the first client row would leave the deadline active while pgx buffers that row.
// Each row carries its own hold and failure, so concurrent fixtures do not share those inputs.
func fixturePrepareCopy(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, `create table if not exists `+fixtureCopyTable+` (hold_seconds float8, fail bool);
		create or replace function `+fixtureCopyTable+`_lift() returns trigger language plpgsql as $$
		begin
			if new.hold_seconds >= `+fixtureSeconds(fixtureLiftFrom)+` then
				perform `+liftTransactionDeadline+`;
			end if;
			perform pg_sleep(new.hold_seconds);
			if new.fail then
				raise exception 'the copy fixture fails, as it was asked to';
			end if;
			return new;
		end $$;
		create or replace trigger `+fixtureCopyTable+`_lift before insert on `+fixtureCopyTable+`
			for each row execute function `+fixtureCopyTable+`_lift()`)
	if err != nil {
		return fmt.Errorf("make the copy fixture's table: %w", err)
	}
	return nil
}

func fixtureCopyAlone(ctx context.Context, p *Pool, f TransactionFixture, _ *TransactionFixtureResult) error {
	if err := fixturePrepareCopy(ctx, p); err != nil {
		return err
	}
	_, err := p.CopyFrom(ctx, pgx.Identifier{fixtureCopyTable}, []string{"hold_seconds", "fail"},
		pgx.CopyFromRows([][]any{{f.Hold.Seconds(), f.Fail}}))
	return err
}

// fixtureExecAtACut runs its statement at a cut, which the pool runs in a read-only transaction it
// opens on pgx's pool itself (pool_cut.go) and rolls back.
func fixtureExecAtACut(ctx context.Context, p *Pool, f TransactionFixture, _ *TransactionFixtureResult) error {
	statement, seconds := fixtureStatement(f.Hold, f.Fail)
	_, err := p.Exec(asof.WithCut(ctx, asof.CutAt(time.Now())), statement, seconds)
	return err
}

// fixtureBeginUnderTheMigrationRunner opens its transaction under the mark the migration runner
// puts on its context, whose transactions the log leaves out.
func fixtureBeginUnderTheMigrationRunner(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	ctx = withoutTransactionWatch(ctx)
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureBuildTable is the table the concurrent index build's fixture builds its indexes on, and
// fixtureBuildFunction the function their expression calls, which the fixture makes itself
// (fixturePrepareBuild). The statements that write the table's rows name it literally, so a scan of
// the module's writes reads which table each writes.
const (
	fixtureBuildTable    = "transaction_fixture_build"
	fixtureBuildFunction = "transaction_fixture_held"
)

// fixturePrepareBuild makes fixtureBuildTable, each row of which carries one build's hold and
// failure, and fixtureBuildFunction, which sleeps a row's hold_seconds and then raises where its
// fail is set. The function says it is immutable, as an index expression's function must, so a
// build evaluates it once for each row it indexes.
func fixturePrepareBuild(ctx context.Context, p *Pool) error {
	_, err := p.Exec(ctx, `create table if not exists `+fixtureBuildTable+` (id bigint generated always as identity, hold_seconds float8, fail bool);
		create or replace function `+fixtureBuildFunction+`(hold_seconds float8, fail bool) returns float8
		language plpgsql immutable as $$
		begin
			perform pg_sleep(hold_seconds);
			if fail then
				raise exception 'the concurrent index build fixture fails, as it was asked to';
			end if;
			return hold_seconds;
		end $$`)
	if err != nil {
		return fmt.Errorf("make the concurrent index build fixture's table and function: %w", err)
	}
	return nil
}

// fixtureBuildIndexConcurrently sends its statements as the search index build sends its
// concurrent ones (buildOutlivingContext), under the mark whose statements the log leaves out: a
// CREATE INDEX CONCURRENTLY of an index over its own row of fixtureBuildTable alone, whose
// expression sleeps f.Hold and then, where f.Fail is set, raises, so the build fails and leaves its
// index INVALID; then a DROP INDEX CONCURRENTLY IF EXISTS of that index, built or left. Each run
// indexes its own row, so its hold and failure are its own; two builds of the table at once would
// wait for each other, as two concurrent builds of one table do, and the harness runs one at a
// time.
//
// Postgres opens and commits a concurrent build's transactions within its one statement, so no
// statement of the fixture can read an identity from inside them. It reads one in a statement of
// its own on the build's connection just before the build: that connection's backend, its pid and
// start, which every record of the build would name, and that statement's own virtual transaction
// id. The setup (the table, the function, the row), the identity read and the row's delete run
// unmarked, each a short statement the log watches. It lifts no deadline: the build runs in no
// transaction block that liftTransactionDeadline's SET LOCAL could reach, and the serving process
// sets no whole-transaction timeout.
func fixtureBuildIndexConcurrently(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	if err := fixturePrepareBuild(ctx, p); err != nil {
		return err
	}
	var id int64
	if err := p.QueryRow(ctx, `insert into transaction_fixture_build (hold_seconds, fail) values ($1, $2) returning id`, f.Hold.Seconds(), f.Fail).Scan(&id); err != nil {
		return fmt.Errorf("write the concurrent index build fixture's row: %w", err)
	}
	index := pgx.Identifier{fixtureBuildTable + "_" + strconv.FormatInt(id, 10)}.Sanitize()
	conn, buildErr := p.Acquire(ctx)
	if buildErr == nil {
		// fixtureSelect(0) is the identity alone: the read's own transaction needs no lift.
		buildErr = fixtureScan(conn.QueryRow(ctx, fixtureSelect(0)), result)
		if buildErr == nil {
			_, buildErr = conn.Exec(withoutTransactionWatch(ctx), `create index concurrently `+index+` on `+fixtureBuildTable+
				` ((`+fixtureBuildFunction+`(hold_seconds, fail))) where id = `+strconv.FormatInt(id, 10))
		}
		conn.Release()
	}
	// The build's connection is back in the pool before the drop and the delete take one, each on
	// a context that outlives ctx's cancellation, bounded as fixtureRollback is, so a build cut
	// short, whose connection pgx closes, leaves neither its index nor its row.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), fixtureCleanupTimeout)
	defer cancel()
	_, dropErr := p.Exec(withoutTransactionWatch(cleanup), `drop index concurrently if exists `+index)
	_, deleteErr := p.Exec(cleanup, `delete from transaction_fixture_build where id = $1`, id)
	return errors.Join(buildErr, dropErr, deleteErr)
}

// fixtureBeginOnLeases takes a connection of the lease pool without a reservation of its own
// (LeaseCallers.For): the pool's own bound still holds it, so it waits for a connection where the
// reserved callers hold them all, and the count Complete checks is untouched.
func fixtureBeginOnLeases(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	callers, err := p.Leases()
	if err != nil {
		return err
	}
	conn, err := callers.pool.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnOutbox(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	outbox, err := p.Outbox()
	if err != nil {
		return err
	}
	tx, err := outbox.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnCompaction(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	compaction, err := p.Compaction()
	if err != nil {
		return err
	}
	tx, err := compaction.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnTextTrees(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	trees, err := p.TextTrees()
	if err != nil {
		return err
	}
	tx, err := trees.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

func fixtureBeginOnHorizon(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	horizon, err := p.Horizon()
	if err != nil {
		return err
	}
	tx, err := horizon.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureBeginOnHealth holds the health probe's one connection: a probe meanwhile waits for it, up
// to its own bound, and answers once the fixture gives it back.
func fixtureBeginOnHealth(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	health, err := p.healthPool()
	if err != nil {
		return err
	}
	tx, err := health.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureBeginOnRegistry holds the server process registry's one connection
// (processes.Registration.AcquireForTestHook): a heartbeat meanwhile waits for it within its own
// bound, and the next one after the fixture stamps the row.
func fixtureBeginOnRegistry(ctx context.Context, _ *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	if f.Registry == nil {
		return errors.New("this process has no registration to hold a transaction on yet")
	}
	conn, err := f.Registry(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureOneMessage runs two transactions in one simple-protocol message, held f.Hold and then
// f.Keep: both carry the message's xact_start, and each its own virtual transaction id, which
// each reads from inside itself. It sends the message as pgx's Exec does with no arguments, and
// reads every result of it.
func fixtureOneMessage(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	message := "begin; " + fixtureSelect(f.Hold) + "; select pg_sleep(" + fixtureSeconds(f.Hold) + "); commit; " +
		"begin; " + fixtureSelect(f.Keep) + "; select pg_sleep(" + fixtureSeconds(f.Keep) + "); commit"
	results, err := conn.Conn().PgConn().Exec(ctx, message).ReadAll()
	if err != nil {
		return err
	}
	for _, answered := range results {
		if len(answered.FieldDescriptions) != 4 || len(answered.Rows) != 1 {
			continue
		}
		row := answered.Rows[0]
		pid, pidErr := strconv.Atoi(string(row[1]))
		started, startedErr := strconv.ParseInt(string(row[2]), 10, 64)
		if pidErr != nil || startedErr != nil {
			return fmt.Errorf("read an identity of the message's transactions: %w", errors.Join(pidErr, startedErr))
		}
		result.add(pid, time.UnixMicro(started).UTC(), string(row[3]))
	}
	return nil
}

// fixtureBatchCommitsAndGoesOn is one batch of two transactions, each held f.Hold: begin, its
// identity, the hold, commit, then a statement that holds in a transaction of its own.
func fixtureBatchCommitsAndGoesOn(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	held, seconds := fixtureStatement(f.Hold, false)
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(fixtureSelect(f.Hold))
	batch.Queue(`select pg_sleep($1::float8)`, seconds)
	batch.Queue(`commit`)
	batch.Queue(held, seconds)
	results := p.SendBatch(ctx, batch)
	_, err := results.Exec()
	if err == nil {
		err = fixtureScan(results.QueryRow(), result)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		var slept string
		err = fixtureScan(results.QueryRow(), result, &slept)
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	return err
}

// fixtureUnreadResponse sends one simple-protocol message of two statements and reads the first's
// row alone: the second, held f.Hold, ends its transaction on the server while its answer, the
// ReadyForQuery among it, waits unread in the socket for f.Keep after that first row.
func fixtureUnreadResponse(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	second := "select pg_sleep(" + fixtureSeconds(f.Hold) + ")"
	if f.Hold >= fixtureLiftFrom {
		second = "select " + liftTransactionDeadline + ", pg_sleep(" + fixtureSeconds(f.Hold) + ")"
	}
	rows, err := conn.Query(ctx, fixtureSelect(0)+", repeat('x', 65536); "+second, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return fmt.Errorf("read the first row of the unread response: %w", errors.Join(rows.Err(), errors.New("no row")))
	}
	var filler string
	if err := fixtureScan(rows, result, &filler); err != nil {
		return err
	}
	if err := fixtureWait(ctx, time.Now().Add(f.Keep)); err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

// fixtureReleasedOpen gives back a pooled connection with its transaction still open after the
// hold, which the pool closes rather than keep.
func fixtureReleasedOpen(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fixtureScan(tx.QueryRow(ctx, fixtureSelect(f.Hold)), result); err != nil {
		return err
	}
	return fixtureWait(ctx, time.Now().Add(f.Hold))
}

// fixtureDedicatedClosedOpen closes a connection of Dedicated with its transaction still open after
// the hold.
func fixtureDedicatedClosedOpen(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.Dedicated(ctx, FixtureDedicatedApplicationName)
	if err != nil {
		return err
	}
	defer fixtureClose(ctx, conn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fixtureScan(tx.QueryRow(ctx, fixtureSelect(f.Hold)), result); err != nil {
		return err
	}
	return fixtureWait(ctx, time.Now().Add(f.Hold))
}

// fixtureObserverOwnRead probes the observer's statement_timeout, then holds a transaction idle
// on the observer's own connection. Only the transaction deadline is lifted by fixtureHold;
// statement_timeout stays at the observer's normal value. The open transaction still reaches
// the watch's own-read coverage branch without a recursive observation.
func fixtureObserverOwnRead(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	conn, err := p.observer.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, probe := conn.Exec(ctx, "select pg_sleep("+fixtureSeconds(observerStatementTimeout+500*time.Millisecond)+")")
	var refused *pgconn.PgError
	switch {
	case errors.As(probe, &refused):
		result.ProbeCode = refused.Code
	case probe != nil:
		return probe
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	return fixtureHold(ctx, tx, f, result)
}

// fixtureBeginBesideAHeldObserver holds the transaction observer's one connection idle for f.Keep
// while a transaction of the shared pool holds f.Hold beside it: a read the transaction asks for
// meanwhile waits for the connection, up to the observer's own bound on a read, so it comes late
// or fails.
func fixtureBeginBesideAHeldObserver(ctx context.Context, p *Pool, f TransactionFixture, result *TransactionFixtureResult) error {
	held, err := p.observer.Acquire(ctx)
	if err != nil {
		return err
	}
	release := sync.OnceFunc(held.Release)
	timer := time.AfterFunc(f.Keep, release)
	defer func() {
		timer.Stop()
		release()
	}()
	opened := time.Now()
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	err = fixtureHold(ctx, tx, f, result)
	if waited := fixtureWait(ctx, opened.Add(f.Keep)); err == nil {
		err = waited
	}
	return err
}
