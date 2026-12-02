package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// boundsCallersTimeout is the bound a caller's transaction sets of its own in the tests below,
	// unlike both the role's default and any statement's own bound, so a statement that runs under
	// it after a bounded one shows that one gave the transaction back the bound it had.
	boundsCallersTimeout = 7 * time.Second
	// lockWaitRoleDefault is the role's default the two lock-wait tests give their database, short
	// enough that a wait it cut would fail at once, and long against the few-millisecond statements
	// on the paths around the wait.
	lockWaitRoleDefault = 200 * time.Millisecond
	// lockWaitPastTheDefault is how long the lock-wait tests hold the lock once its waiter has
	// queued behind it: past lockWaitRoleDefault, so a wait that default bounded would end first.
	lockWaitPastTheDefault = 500 * time.Millisecond
)

// A document version's insert runs under versionInsertStatementTimeout, not the role's default,
// in its write phase, and gives the transaction back its own bound after it, so the write's other
// statements keep theirs. A statement-level trigger on artifact_versions records the
// statement_timeout in force inside the insert; the step runs in a caller's transaction that set
// a bound of its own, which the transaction reads again once the step has run.
func TestAVersionInsertRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	seen := recordBoundsOn(t, database, "artifact_versions")

	tx := boundsCallersTransaction(t, database)
	_, insert, err := versionInsert(artifactID, "# Second\n", []model.Actor{storedOrderBob}, 2, time.Now(), false, nil, 0, RenderStamp{})
	if err != nil {
		t.Fatalf("build the version's insert: %v", err)
	}
	if err := write(ctx, tx, insert); err != nil {
		t.Fatalf("write the version: %v", err)
	}
	if got := seen(tx); !slices.Equal(got, []time.Duration{versionInsertStatementTimeout}) {
		t.Fatalf("the version's insert ran under statement_timeout %v, want its own bound, [%s]", got, versionInsertStatementTimeout)
	}
	if after := boundsTimeoutOn(t, tx, "in the caller's transaction after the insert"); after != boundsCallersTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the insert, want the caller's own %s back", after, boundsCallersTimeout)
	}
}

// The owed-document arm's read of the event that recorded a version (versionEventID) runs under
// versionEventStatementTimeout, not the role's default, and gives the arm's transaction back the
// bound it had. The bound is read in the read's own pipeline, just after the statement
// (boundsProbe), in a transaction that set a bound of its own.
func TestTheVersionEventReadRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	issue := "DOC-1"

	probe := &boundsProbe{Tx: boundsCallersTransaction(t, database)}
	if _, err := versionEventID(ctx, probe, artifactOwner{IssueKey: &issue}, artifactID, 1); err != nil {
		t.Fatalf("read the event of the version: %v", err)
	}
	if !slices.Equal(probe.seen, []time.Duration{versionEventStatementTimeout}) {
		t.Fatalf("the version event's read ran under statement_timeout %v, want its own bound, [%s]", probe.seen, versionEventStatementTimeout)
	}
	if after := boundsTimeoutOn(t, probe, "in the transaction after the read"); after != boundsCallersTimeout {
		t.Fatalf("statement_timeout = %s in the transaction after the read, want its own %s back", after, boundsCallersTimeout)
	}
}

// The whole-text retire pass reads a kind's window owners (listOwners) in the pipeline ownersRead
// builds, read-only under ownersStatementTimeout rather than the role's default. A read of the
// settings queued after the owners' read, in the same implicit transaction, reads them where that
// read ran. The pool's own are the role's default and read-write before and after: the settings
// end with the pipeline's transaction.
func TestTheWindowOwnersReadRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if before := boundsTimeoutOn(t, database.Pool, "on the pool before the read"); before != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool before the read, want the role's default %s, or this test reads nothing", before, store.RoleStatementTimeout)
	}

	keys := []string{"left from before"}
	batch := wholeTextOwners[0].ownersRead("", blockIndexRetireBatch, &keys)
	var milliseconds int64
	var readOnly string
	batch.Queue(`select (select setting::bigint from pg_settings where name = 'statement_timeout'), current_setting('transaction_read_only')`).
		QueryRow(func(row pgx.Row) error { return row.Scan(&milliseconds, &readOnly) })
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the owners read: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("the owners read listed %v on a store with no window, want none", keys)
	}
	if bound := time.Duration(milliseconds) * time.Millisecond; bound != ownersStatementTimeout || readOnly != "on" {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %s where the owners read ran, want its own bound, %s, and on",
			bound, readOnly, ownersStatementTimeout)
	}

	if after := boundsTimeoutOn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read, want the role's default %s: the bound must not follow a pooled connection",
			after, store.RoleStatementTimeout)
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `show transaction_read_only`).Scan(&after); err != nil || after != "off" {
		t.Fatalf("transaction_read_only = %s (%v) on the pool after the read, want off", after, err)
	}
}

// A booting process waits for the decision step's lock past the role's default statement_timeout:
// the holder, another process running the step, may hold it longer, and a wait that default cut
// would fail the boot during a roll. Here the role's default is lockWaitRoleDefault on the test's
// database, phase 1 owes an ask, and a second connection holds the step's lock for
// lockWaitPastTheDefault past the moment the boot queues behind it. The boot answers nil once the
// lock is let go, and the ask names its node.
func TestTheBootWaitsForTheDecisionStepsLockPastTheRolesDefault(t *testing.T) {
	// Not parallel: every statement of the boot runs under the role's default of 200 ms, a wall-clock
	// bound the parallel tests' load could push one of its statements around the wait past.
	ctx := context.Background()
	database := storetest.Open(t)
	ask, issue := seedUnmarkedAsk(t, database, "SLOW")
	slow := atRoleDefault(t, database, lockWaitRoleDefault)

	conn, err := slow.Pool.Dedicated(ctx, "test-decision-step-holder")
	if err != nil {
		t.Fatalf("open the connection that holds the step's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the step's lock: %v", err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, decisionStepLock); err != nil {
		t.Fatalf("take the step's lock: %v", err)
	}

	booted := make(chan error, 1)
	go func() { booted <- NewDecisionStep(slow, catchUpCommit, nil).Boot(ctx) }()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the session that holds the step's lock, want the boot's", waiting)
	}
	time.Sleep(lockWaitPastTheDefault)
	var released bool
	if err := holder.QueryRow(ctx, `select pg_advisory_unlock($1)`, decisionStepLock).Scan(&released); err != nil || !released {
		t.Fatalf("let the step's lock go: released %t (%v)", released, err)
	}
	if err := testwait.Receive(t, "the boot to answer once the step's lock was let go", booted); err != nil {
		t.Fatalf("the boot answered %v after waiting %s past the role's default of %s for the step's lock, want nil: the wait runs with no statement_timeout",
			err, lockWaitPastTheDefault, lockWaitRoleDefault)
	}
	if !askMarked(t, database, ask) {
		t.Fatalf("the ask of %s names no node after the boot, want its phase 1 to have marked it", issue)
	}
}

// A room's append waits for the document's lock past the role's default statement_timeout: the
// holder, a live write or a settlement of the document, may hold it longer, and a wait that
// default cut would fail the room, which evicts it with its run unstored. Here the role's default
// is lockWaitRoleDefault on the test's database, the room-appends pool's connections are opened
// again at it, and a transaction of the test's holds the document's lock for
// lockWaitPastTheDefault past the moment a keystroke's append queues behind it. Once the lock is
// let go, the append lands: the document moves by that one update and holds the edit.
func TestARoomsAppendWaitsForTheRoomsLockPastTheRolesDefault(t *testing.T) {
	// Not parallel: every statement of the append runs under the role's default of 200 ms, a
	// wall-clock bound the parallel tests' load could push one of its statements around the wait
	// past.
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	head := storedHead(t, service.store, artifactID)

	setRoleDefault(t, database, lockWaitRoleDefault)
	appends, err := service.store.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("take the room-appends pool: %v", err)
	}
	appends.Reset()
	if started := appendsTimeoutOn(t, appends); started != lockWaitRoleDefault {
		t.Fatalf("a connection of the room-appends pool starts at statement_timeout %s, want the role's default %s, or this test reads nothing", started, lockWaitRoleDefault)
	}

	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want the append's", waiting)
	}
	time.Sleep(lockWaitPastTheDefault)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	if moved := storedHead(t, service.store, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d once the room's lock was let go, want the keystroke's one append: its wait of %s past the role's default of %s must not have failed the room",
			head, moved, lockWaitPastTheDefault, lockWaitRoleDefault)
	}
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Second, bob.") {
		t.Fatalf("the stored document is %q, want the keystroke's edit in it", stored)
	}
}

// setRoleDefault gives the role of the test's login a default statement_timeout of d in
// database's own database (testdb.WithRoleStatementTimeout), which every session of the role
// opened there from now on starts with.
func setRoleDefault(t *testing.T, database *store.Store, d time.Duration) {
	t.Helper()
	ctx := context.Background()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, d)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", d, err)
	}
}

// atRoleDefault gives the role of the test's login a default statement_timeout of d in database's
// own database (setRoleDefault) and answers a store on that database whose pool opens every
// connection after, so each starts at d; it fails t unless one does.
func atRoleDefault(t *testing.T, database *store.Store, d time.Duration) *store.Store {
	t.Helper()
	setRoleDefault(t, database, d)
	reopened := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	if started := boundsTimeoutOn(t, reopened.Pool, "on a connection opened at the role's default"); started != d {
		t.Fatalf("a connection opened after the role's default was set starts at statement_timeout %s, want %s, or this test reads nothing", started, d)
	}
	return reopened
}

// appendsTimeoutOn reads the statement_timeout a connection of pool starts at.
func appendsTimeoutOn(t *testing.T, pool *pgxpool.Pool) time.Duration {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take a connection of the room-appends pool: %v", err)
	}
	defer conn.Release()
	return boundsTimeoutOn(t, conn, "on a connection of the room-appends pool")
}

// boundsCallersTransaction begins a transaction on database's pool that sets
// boundsCallersTimeout of its own, as a caller's transaction with a bound of its own does; t's
// cleanup rolls it back.
func boundsCallersTransaction(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(boundsCallersTimeout)); err != nil {
		t.Fatalf("bound the caller's transaction: %v", err)
	}
	return tx
}

// boundsTimeoutOn reads the statement_timeout in force on q, as pg_settings holds it in
// milliseconds; where says where for a failure.
func boundsTimeoutOn(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := q.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout %s: %v", where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

// recordBoundsOn puts on table, in the test's own database, a statement-level trigger that
// records the statement_timeout in force inside each statement that inserts, updates or deletes
// rows of it, and answers the function that reads, on q, what it recorded, in order.
func recordBoundsOn(t *testing.T, database *store.Store, table string) func(q pgx.Tx) []time.Duration {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table statement_timeouts_seen (seen bigserial primary key, milliseconds bigint not null)`,
		`create function record_statement_timeout() returns trigger language plpgsql as $$
		begin
			insert into statement_timeouts_seen (milliseconds)
			select setting::bigint from pg_settings where name = 'statement_timeout';
			return null;
		end $$`,
		`create trigger record_statement_timeout after insert or update or delete on ` + table +
			` for each statement execute function record_statement_timeout()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the statement_timeout of each statement on %s: %v", table, err)
		}
	}
	return func(q pgx.Tx) []time.Duration {
		t.Helper()
		var milliseconds []int64
		if err := q.QueryRow(ctx, `select coalesce(array_agg(milliseconds order by seen), '{}') from statement_timeouts_seen`).Scan(&milliseconds); err != nil {
			t.Fatalf("read the statement_timeouts recorded on %s: %v", table, err)
		}
		seen := make([]time.Duration, len(milliseconds))
		for index, each := range milliseconds {
			seen[index] = time.Duration(each) * time.Millisecond
		}
		return seen
	}
}

// boundsProbe is a transaction that sends each pipeline with a read of the statement_timeout in
// force queued just before each statement that gives a bounded statement's transaction its
// earlier bound back (store.RestoreStatementTimeout): what it reads, in seen, is the bound the
// statement before it ran under, read in the same transaction with nothing between them.
type boundsProbe struct {
	pgx.Tx
	seen []time.Duration
}

func (p *boundsProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	probed := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		if queued.SQL == store.RestoreStatementTimeout {
			probe := &pgx.QueuedQuery{SQL: `select setting::bigint from pg_settings where name = 'statement_timeout'`}
			probe.QueryRow(func(row pgx.Row) error {
				var milliseconds int64
				if err := row.Scan(&milliseconds); err != nil {
					return err
				}
				p.seen = append(p.seen, time.Duration(milliseconds)*time.Millisecond)
				return nil
			})
			probed.QueuedQueries = append(probed.QueuedQueries, probe)
		}
		probed.QueuedQueries = append(probed.QueuedQueries, queued)
	}
	return p.Tx.SendBatch(ctx, probed)
}
