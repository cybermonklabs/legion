package docs

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const boundsCallersTimeout = 7 * time.Second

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
	seen := storetest.RecordStatementTimeouts(t, database, "artifact_versions", "insert or update or delete")

	tx := storetest.BoundedTransaction(t, database, boundsCallersTimeout)
	_, insert, err := versionInsert(artifactID, "# Second\n", []model.Actor{storedOrderBob}, 2, time.Now(), false, nil, 0, RenderStamp{}, pmdoc.SchemaVersion(), nil)
	if err != nil {
		t.Fatalf("build the version's insert: %v", err)
	}
	if err := write(ctx, tx, insert); err != nil {
		t.Fatalf("write the version: %v", err)
	}
	if got := seen(tx); !slices.Equal(got, []time.Duration{versionInsertStatementTimeout}) {
		t.Fatalf("the version's insert ran under statement_timeout %v, want its own bound, [%s]", got, versionInsertStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the insert"); after != boundsCallersTimeout {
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

	probe := &boundsProbe{Tx: storetest.BoundedTransaction(t, database, boundsCallersTimeout)}
	if _, err := versionEventID(ctx, probe, artifactOwner{IssueKey: &issue}, artifactID, 1); err != nil {
		t.Fatalf("read the event of the version: %v", err)
	}
	if !slices.Equal(probe.seen, []time.Duration{versionEventStatementTimeout}) {
		t.Fatalf("the version event's read ran under statement_timeout %v, want its own bound, [%s]", probe.seen, versionEventStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, probe, "in the transaction after the read"); after != boundsCallersTimeout {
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
	if before := storetest.StatementTimeoutIn(t, database.Pool, "on the pool before the read"); before != store.RoleStatementTimeout {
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

	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read, want the role's default %s: the bound must not follow a pooled connection",
			after, store.RoleStatementTimeout)
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `show transaction_read_only`).Scan(&after); err != nil || after != "off" {
		t.Fatalf("transaction_read_only = %s (%v) on the pool after the read, want off", after, err)
	}
}

// A booting process waits for the decision step's lock past the default statement_timeout its
// connection starts at: the holder, another process running the step, may hold it longer, and a
// wait that default cut would fail the boot during a roll. Here each connection of the step's store
// starts at storetest.LockWaitRoleDefault and runs at store.RoleStatementTimeout until the boot
// sends its wait for the step's lock: the test puts that connection back to its starting default
// just before the wait and lifts it again once the wait ends (subjectAtDefault), so no other
// statement of the boot runs under the short default. Phase 1 owes an ask, and a connection of the
// test's holds the step's lock for storetest.LockWaitPastTheDefault past the moment the boot queues
// behind it. The boot answers nil once the lock is let go, and the ask names its node.
//
//nolint:paralleltest // the boot's wait for the step's lock starts at the 200 ms storetest.LockWaitRoleDefault, a wall-clock bound parallel tests' load could push the statement that lifts it past.
func TestTheBootWaitsForTheDecisionStepsLockPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	ask, issue := seedUnmarkedAsk(t, database, "SLOW")
	wait := &subjectAtDefault{bound: storetest.LockWaitRoleDefault, opens: func(sql string) bool { return sql == `select pg_advisory_lock($1)` }}
	slow := wait.reopen(t, database)

	conn, err := database.Pool.Dedicated(ctx, "test-decision-step-holder")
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

	wait.armed.Store(true)
	booted := make(chan error, 1)
	go func() { booted <- NewDecisionStep(slow, catchUpCommit, nil).Boot(ctx) }()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the session that holds the step's lock, want the boot's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	var released bool
	if err := holder.QueryRow(ctx, `select pg_advisory_unlock($1)`, decisionStepLock).Scan(&released); err != nil || !released {
		t.Fatalf("let the step's lock go: released %t (%v)", released, err)
	}
	if err := testwait.Receive(t, "the boot to answer once the step's lock was let go", booted); err != nil {
		t.Fatalf("the boot answered %v after waiting %s past its connection's default of %s for the step's lock, want nil: the wait lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	wait.require(t, 0)
	if !askMarked(t, database, ask) {
		t.Fatalf("the ask of %s names no node after the boot, want its phase 1 to have marked it", issue)
	}
}

// A room's append waits for the document's lock past the default statement_timeout its connection
// starts at: the holder, a live write or a settlement of the document, may hold it longer, and a
// wait that default cut would fail the room, which evicts it with its run unstored. Here each
// connection of the service's store, the room-appends pool's among them, starts at
// storetest.LockWaitRoleDefault and runs at store.RoleStatementTimeout until a keystroke's append
// sends its wait for the room's lock: the test puts that connection back to its starting default
// just before the wait and lifts it again once the append's transaction ends (subjectAtDefault), so
// no other statement of the test runs under the short default. A transaction of the test's holds
// the document's lock for storetest.LockWaitPastTheDefault past the moment the append queues behind
// it. Once the lock is let go, the append lands: the document moves by that one update and holds
// the edit.
//
//nolint:paralleltest // the append's transaction runs at the 200 ms storetest.LockWaitRoleDefault, a wall-clock bound parallel tests' load could push one of its statements around the wait past.
func TestARoomsAppendWaitsForTheRoomsLockPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	keystroke := &subjectAtDefault{bound: storetest.LockWaitRoleDefault, opens: func(sql string) bool { return sql == `select pg_advisory_lock(hashtext($1))` }, closes: endsTransaction}
	deps := testServiceDeps(keystroke.reopen(t, database))
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	head := storedHead(t, service.store, artifactID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	keystroke.armed.Store(true)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want the append's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	keystroke.require(t, 0)
	if moved := storedHead(t, service.store, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d once the room's lock was let go, want the keystroke's one append: its wait of %s past its connection's default of %s must not have failed the room",
			head, moved, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Second, bob.") {
		t.Fatalf("the stored document is %q, want the keystroke's edit in it", stored)
	}
}

// A waiting room lock (lockRoom with wait true: withRoomLock writers and a failed room's eviction
// through passRoomLock or writeCompaction) waits for its holder past the default statement_timeout
// its connection starts at, and the connection's later statements run under the bound it had
// before. Here each connection of lockRoom's store starts at storetest.LockWaitRoleDefault
// (atSessionDefault), a store no other statement of the test runs on, a second transaction holds the
// room's advisory lock for storetest.LockWaitPastTheDefault past the moment withRoomLock queues
// behind it, and once the lock is let go withRoomLock answers nil and its callback reads
// LockWaitRoleDefault on its connection.
//
//nolint:paralleltest // every statement of lockRoom's store runs at the 200 ms storetest.LockWaitRoleDefault atSessionDefault starts it at, a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAWaitingRoomLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	slow := atSessionDefault(t, database, storetest.LockWaitRoleDefault)
	persistence := NewPgVersioned(slow)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}

	var inside time.Duration
	waited := make(chan error, 1)
	go func() {
		waited <- persistence.withRoomLock(ctx, artifactID, func(conn *pgxpool.Conn) error {
			var milliseconds int64
			if err := conn.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
				return err
			}
			inside = time.Duration(milliseconds) * time.Millisecond
			return nil
		})
	}()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want lockRoom's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}
	if err := testwait.Receive(t, "lockRoom to answer once the room's lock was let go", waited); err != nil {
		t.Fatalf("lockRoom answered %v after waiting %s past its connection's default of %s, want nil: its waiting lock lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if inside != storetest.LockWaitRoleDefault {
		t.Fatalf("statement_timeout = %s on lockRoom's connection after the wait, want the %s in force before it back", inside, storetest.LockWaitRoleDefault)
	}
}

// A settlement runs every statement of its transaction under wholeVersionStatementTimeout, not the
// default its connection starts at: its reads, its inserts into graph_nodes and document_blocks,
// and the statements after one that keeps a bound of its own, which gives the settlement's back.
// Here each connection of the service's store starts at storetest.LockWaitRoleDefault and runs at
// store.RoleStatementTimeout until the settlement begins its transaction on it: the test puts that
// connection back to its starting default just before the begin and lifts it again once the
// transaction ends (subjectAtDefault), so no other statement of the test runs under the short
// default. The settlement writes a version that adds two paragraphs and an ask block, whose
// ask.opened it appends after the version's tuple append. A transaction of the test's holds
// document_blocks in access exclusive mode, so a read of the settlement's queues behind the lock,
// and the test holds it for storetest.LockWaitPastTheDefault past that moment: a read the starting
// default bounded fails the settlement. Once the lock is let go the settlement commits its version
// and opens the ask, and a statement-level trigger on each table below shows the statement_timeout
// in force inside each insert the settlement's transaction made, and its backend, which is the one
// that queued.
//
//nolint:paralleltest // the settlement's transaction begins at the 200 ms storetest.LockWaitRoleDefault, a wall-clock bound parallel tests' load could push the statements that begin it past.
func TestASettlementRunsEveryStatementUnderItsOwnBound(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	inserts := recordInsertTimeouts(t, database, "artifact_versions", "graph_nodes", "document_blocks", "graph_tuples", "events")
	settlement := &subjectAtDefault{bound: storetest.LockWaitRoleDefault, opens: beginsWholeVersion, closes: endsTransaction}
	slow := settlement.reopen(t, database)
	service := newTestServiceOn(t, slow)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "alice"})
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n\nThird.\n\n"+
		":::ask{#bounded-ask urgency=\"med\" multiple=\"false\"}\nWhich bound does the settlement keep?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	before, _, _ := latestDocumentVersion(t, database, artifactID)

	settlement.armed.Store(true)
	queued := holdDocumentBlocksPastTheDefault(t, database, "the settlement", 0, func() { settleNow(service, artifactID) })
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	if after, _, _ := latestDocumentVersion(t, database, artifactID); after != before+1 {
		t.Fatalf("the settlement left the document at version %d, want %d: its read waited %s past its connection's default of %s, which must not have ended it",
			after, before+1, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if ask := blockAskOn(t, service, artifactID, "bounded-ask"); ask.State != "open" {
		t.Fatalf("the settled ask block's ask reads %s, want open", ask.State)
	}
	recorded := transactionInserts(t, inserts(), "artifact_versions")
	settlement.require(t, recorded[0].PID)
	if !requireWholeVersionInserts(t, "the settlement", recorded, queued) {
		t.Fatalf("no insert of the settlement ran under its %s right after one under a bound of its own (the tuple append's), so none shows that bound giving the settlement's back: %+v",
			wholeVersionStatementTimeout, recorded)
	}
}

// The block-index reconciliation's pass over an owed document (indexOwedDocument) runs every
// statement of its transaction under wholeVersionStatementTimeout, not the default its connection
// starts at, as a settlement does: a document whose write left its blocks to the pass
// (deferBlockIndexBlocks) is indexed in that transaction alone. Here each connection of the
// service's store starts at storetest.LockWaitRoleDefault and runs at the role's production
// default, store.RoleStatementTimeout, until the pass begins its transaction on it: the test then
// puts that connection back to its starting default just before the begin and lifts it again once
// the transaction ends (subjectAtDefault), so no other statement of the tick runs under the short
// default. A transaction of the test's holds document_blocks in access exclusive mode, so a read
// of the pass's queues behind the lock, and the test holds it for storetest.LockWaitPastTheDefault
// past that moment. Once the lock is let go the tick indexes the document, and the inserts its
// transaction made ran under the pass's bound, on the backend that queued.
//
//nolint:paralleltest // the pass's transaction begins at the 200 ms storetest.LockWaitRoleDefault, a wall-clock bound parallel tests' load could push the statements that begin it past.
func TestTheBlockIndexReconciliationRunsEveryStatementUnderItsOwnBound(t *testing.T) {
	database := storetest.Open(t)
	inserts := recordInsertTimeouts(t, database, "graph_nodes", "document_blocks", "graph_tuples", "events")
	pass := &subjectAtDefault{bound: storetest.LockWaitRoleDefault, opens: beginsWholeVersion, closes: endsTransaction}
	slow := pass.reopen(t, database)
	service := blockIndexServiceOn(t, slow)
	owed := createOwedDocument(t, slow, service, "CORE-1", "", "bounded", "First.\n\nSecond.\n\nThird.\n", "")
	settle(t, slow, owed)

	var tick BlockIndexTick
	var tickErr error
	pass.armed.Store(true)
	queued := holdDocumentBlocksPastTheDefault(t, database, "the block-index tick", 0, func() {
		tick, tickErr = service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{}, liveAheadDocuments{})
	})
	if tickErr != nil || tick.Documents != 1 {
		t.Fatalf("the block-index tick indexed %d document(s) (%v), want the owed one: its read waited %s past its connection's default of %s, which must not have ended it",
			tick.Documents, tickErr, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	switch at := blockIndexAt(t, slow, owed); {
	case at == nil:
		t.Fatal("the document still owes its block index after the tick, want it indexed at version 1")
	case *at != 1:
		t.Fatalf("the document's blocks are indexed at version %d after the tick, want 1", *at)
	}
	recorded := transactionInserts(t, inserts(), "document_blocks")
	pass.require(t, recorded[0].PID)
	requireWholeVersionInserts(t, "the block-index pass", recorded, queued)
}

func beginsWholeVersion(sql string) bool { return sql == wholeVersionBeginQuery }

func endsTransaction(sql string) bool { return sql == "commit" || sql == "rollback" }

type subjectAtDefault struct {
	bound         time.Duration
	opens, closes func(sql string) bool
	also          interface {
		pgx.QueryTracer
		pgx.BatchTracer
	}
	armed atomic.Bool

	mu              sync.Mutex
	conn            *pgx.Conn
	reset           time.Duration
	setErr, liftErr error
	ended           bool
}

type endsAtDefault struct{}

type harnessStatement struct{}

func asHarness(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, endsAtDefault{}, false), harnessStatement{}, true)
}

func fromHarness(ctx context.Context) bool {
	harness, _ := ctx.Value(harnessStatement{}).(bool)
	return harness
}

var liftedToRoleDefault = "set statement_timeout = " + strconv.FormatInt(store.RoleStatementTimeout.Milliseconds(), 10) + "; " + store.RecordDefaultStatementTimeoutQuery

func (s *subjectAtDefault) reopen(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(s.bound.Milliseconds(), 10)
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if connected != nil {
				if err := connected(ctx, conn); err != nil {
					return err
				}
			}
			_, err := conn.Exec(asHarness(ctx), liftedToRoleDefault)
			return err
		}
		config.ConnConfig.Tracer = s
	})
}

func (s *subjectAtDefault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = s.start(ctx, conn, data.SQL)
	if s.also != nil && !fromHarness(ctx) {
		ctx = s.also.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (s *subjectAtDefault) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if s.also != nil && !fromHarness(ctx) {
		s.also.TraceQueryEnd(ctx, conn, data)
	}
	s.end(ctx, conn)
}

func (s *subjectAtDefault) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, queued.SQL)
	}
	ctx = s.start(ctx, conn, statements...)
	if s.also != nil && !fromHarness(ctx) {
		ctx = s.also.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (s *subjectAtDefault) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if s.also != nil && !fromHarness(ctx) {
		s.also.TraceBatchQuery(ctx, conn, data)
	}
}

func (s *subjectAtDefault) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if s.also != nil && !fromHarness(ctx) {
		s.also.TraceBatchEnd(ctx, conn, data)
	}
	s.end(ctx, conn)
}

func (s *subjectAtDefault) start(ctx context.Context, conn *pgx.Conn, statements ...string) context.Context {
	if slices.ContainsFunc(statements, s.opens) && s.armed.CompareAndSwap(true, false) {
		var reset int64
		err := conn.QueryRow(asHarness(ctx), `select reset_val::bigint from pg_settings where name = 'statement_timeout'`).Scan(&reset)
		if err == nil {
			_, err = conn.Exec(asHarness(ctx), "set statement_timeout = default; "+store.RecordDefaultStatementTimeoutQuery)
		}
		s.mu.Lock()
		s.conn, s.reset, s.setErr = conn, time.Duration(reset)*time.Millisecond, err
		s.mu.Unlock()
		if s.closes == nil {
			return context.WithValue(ctx, endsAtDefault{}, true)
		}
		return ctx
	}
	if s.closes == nil || !slices.ContainsFunc(statements, s.closes) {
		return ctx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn != s.conn || s.ended {
		return ctx
	}
	return context.WithValue(ctx, endsAtDefault{}, true)
}

func (s *subjectAtDefault) end(ctx context.Context, conn *pgx.Conn) {
	if ends, _ := ctx.Value(endsAtDefault{}).(bool); !ends {
		return
	}
	_, err := conn.Exec(asHarness(ctx), liftedToRoleDefault)
	s.mu.Lock()
	s.ended, s.liftErr = true, err
	s.mu.Unlock()
}

func (s *subjectAtDefault) require(t *testing.T, backend uint32) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.conn == nil:
		t.Fatal("no statement opened the subject at its connection's starting default, or this test reads nothing")
	case backend != 0 && s.conn.PgConn().PID() != backend:
		t.Fatalf("the subject opened at the starting default on backend %d, and its writes ran on backend %d", s.conn.PgConn().PID(), backend)
	case s.setErr != nil:
		t.Fatalf("put the subject's connection back to its starting default: %v", s.setErr)
	case s.reset != s.bound:
		t.Fatalf("the subject's connection starts at statement_timeout %s, want %s, or this test reads nothing", s.reset, s.bound)
	case !s.ended || s.liftErr != nil:
		t.Fatalf("the subject ended %t, and its connection was lifted to %s again with %v, want ended and nil", s.ended, store.RoleStatementTimeout, s.liftErr)
	}
}

// The index of a whole version in a transaction that wholeVersionBeginQuery did not begin - the
// decisions step's restore, whose writes run at once (joinAtOnce), and a request's write, whose
// writes are queued for its write phase (Join) - runs its reads and its writes under
// wholeVersionStatementTimeout and gives the transaction back the bound it had, so the
// transaction's other statements and its lock waits keep theirs. The index runs in a caller's
// transaction that set a bound of its own, storetest.LockWaitRoleDefault. A transaction of the
// test's holds document_blocks in access exclusive mode, so a read of the index queues behind the
// lock, and holds it for storetest.LockWaitPastTheDefault past that moment: a read the caller's
// bound held fails the index. A statement-level trigger on document_blocks records the
// statement_timeout in force inside each insert of the index, and the caller's transaction reads
// its own bound again once the index, its write phase included (indexStoredVersion runs it), has
// run.
//
//nolint:paralleltest // the caller's statements around the index run under its own 200 ms bound (storetest.BoundedTransaction at storetest.LockWaitRoleDefault), a wall-clock bound parallel tests' load could push one of them past.
func TestAWholeVersionsIndexRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	for _, row := range []struct {
		name string
		join func(*Service, context.Context, pgx.Tx) (context.Context, *Ledger)
	}{
		{"its writes run at once, as the decisions step's restore runs them", (*Service).joinAtOnce},
		{"its writes queued for the write phase, as a request's are", (*Service).Join},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database, service := blockIndexService(t)
			owed := createOwedDocument(t, database, service, "CORE-1", "", "bounded", "First.\n\nSecond.\n\nThird.\n", "")
			settle(t, database, owed)
			markdown, blocks, _, err := service.textWithBlocksAndState(ctx, owed)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			seen := storetest.RecordStatementTimeouts(t, database, "document_blocks", "insert")

			tx := storetest.BoundedTransaction(t, database, storetest.LockWaitRoleDefault)
			joined, ledger := row.join(service, ctx, tx)
			defer ledger.Discard()
			issue := "CORE-1"
			var indexed error
			queued := holdDocumentBlocksPastTheDefault(t, database, "the index", tx.Conn().PgConn().PID(), func() {
				_, indexed = service.indexStoredVersion(joined, tx, artifactOwner{IssueKey: &issue}, owed, 1, time.Now(), markdown, blocks, nil)
			})
			if indexed != nil {
				t.Fatalf("the index answered %v after its read waited %s past the caller's own bound of %s, want nil",
					indexed, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
			}
			if pid := tx.Conn().PgConn().PID(); !slices.Contains(queued, pid) {
				t.Fatalf("the backends whose reads queued behind the held document_blocks are %v, want the caller's, backend %d, among them", queued, pid)
			}
			got := seen(tx)
			if len(got) == 0 || slices.ContainsFunc(got, func(bound time.Duration) bool { return bound != wholeVersionStatementTimeout }) {
				t.Fatalf("the index's inserts into document_blocks ran under statement_timeout %v, want each under %s", got, wholeVersionStatementTimeout)
			}
			if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the index"); after != storetest.LockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the caller's transaction after the index, want the caller's own %s back", after, storetest.LockWaitRoleDefault)
			}
		})
	}
}

func holdDocumentBlocksPastTheDefault(t *testing.T, database *store.Store, who string, pid uint32, what func()) []uint32 {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds document_blocks: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.ExecLockWait(ctx, holder, `lock table document_blocks in access exclusive mode`); err != nil {
		t.Fatalf("hold document_blocks: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		what()
	}()
	queued := readsBehind(t, database, holder, pid, ended)
	if queued == nil {
		t.Fatalf("%s ended before any read of document_blocks queued behind the held lock: %s reads it before it writes", who, who)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let document_blocks go: %v", err)
	}
	testwait.Receive(t, who+" to end once document_blocks was let go", ended)
	return queued
}

func requireWholeVersionInserts(t *testing.T, who string, recorded []recordedInsert, queued []uint32) (givenBack bool) {
	t.Helper()
	if !slices.Contains(queued, recorded[0].PID) {
		t.Fatalf("the backends whose reads queued behind the held document_blocks are %v, want %s's, backend %d, among them", queued, who, recorded[0].PID)
	}
	for index, insert := range recorded {
		own := insert.Timeout != wholeVersionStatementTimeout
		switch {
		case insert.Timeout == storetest.LockWaitRoleDefault:
			t.Fatalf("%s's insert into %s ran under the role's default %s, want %s or a bound of its own: %+v",
				who, insert.Table, insert.Timeout, wholeVersionStatementTimeout, recorded)
		case own && insert.Table != "graph_tuples":
			t.Fatalf("%s's insert into %s ran under statement_timeout %s, want %s: %+v",
				who, insert.Table, insert.Timeout, wholeVersionStatementTimeout, recorded)
		case !own && index > 0 && recorded[index-1].Timeout != wholeVersionStatementTimeout:
			givenBack = true
		}
	}
	for _, table := range []string{"graph_nodes", "document_blocks"} {
		if !slices.ContainsFunc(recorded, func(insert recordedInsert) bool { return insert.Table == table }) {
			t.Fatalf("%s made no insert into %s, want the version's: %+v", who, table, recorded)
		}
	}
	return givenBack
}

type recordedInsert struct {
	Xact    string
	PID     uint32
	Table   string
	Timeout time.Duration
}

func recordInsertTimeouts(t *testing.T, database *store.Store, tables ...string) func() []recordedInsert {
	t.Helper()
	ctx := context.Background()
	statements := []string{
		`create table insert_timeouts_seen (seen bigserial primary key, xact text not null, pid integer not null, tbl text not null, milliseconds bigint not null)`,
		`create function record_insert_timeout() returns trigger language plpgsql as $$
		begin
			insert into insert_timeouts_seen (xact, pid, tbl, milliseconds)
			select pg_current_xact_id()::text, pg_backend_pid(), tg_table_name, setting::bigint from pg_settings where name = 'statement_timeout';
			return null;
		end $$`,
	}
	for _, table := range tables {
		statements = append(statements, `create trigger record_insert_timeout after insert on `+table+
			` for each statement execute function record_insert_timeout()`)
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the statement_timeout of each insert: %v", err)
		}
	}
	return func() []recordedInsert {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select xact, pid, tbl, milliseconds from insert_timeouts_seen order by seen`)
		if err != nil {
			t.Fatalf("read the recorded inserts: %v", err)
		}
		recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedInsert, error) {
			var insert recordedInsert
			var milliseconds int64
			err := row.Scan(&insert.Xact, &insert.PID, &insert.Table, &milliseconds)
			insert.Timeout = time.Duration(milliseconds) * time.Millisecond
			return insert, err
		})
		if err != nil {
			t.Fatalf("read the recorded inserts: %v", err)
		}
		return recorded
	}
}

func transactionInserts(t *testing.T, recorded []recordedInsert, table string) []recordedInsert {
	t.Helper()
	for index := len(recorded) - 1; index >= 0; index-- {
		if recorded[index].Table == table {
			xact := recorded[index].Xact
			return slices.DeleteFunc(slices.Clone(recorded), func(insert recordedInsert) bool { return insert.Xact != xact })
		}
	}
	t.Fatalf("no insert into %s was recorded: %+v", table, recorded)
	return nil
}

func readsBehind(t *testing.T, database *store.Store, holder pgx.Tx, pid uint32, ended <-chan struct{}) []uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Queued []uint32
		Ended  bool
	}
	read := testwait.Until(t, "a read of document_blocks to queue behind the held lock", func() (reading, bool) {
		select {
		case <-ended:
			return reading{Ended: true}, true
		default:
		}
		rows, err := database.Pool.Query(ctx, `
			select l.pid from pg_locks l
			where l.locktype = 'relation' and not l.granted and l.mode = 'AccessShareLock'
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.relation = 'document_blocks'::regclass and $1::integer = any(pg_blocking_pids(l.pid))
			  and ($2::integer = 0 or l.pid = $2::integer)
		`, int32(holder.Conn().PgConn().PID()), int32(pid))
		if err != nil {
			t.Fatalf("read the reads of document_blocks behind the held lock: %v", err)
		}
		queued, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the reads of document_blocks behind the held lock: %v", err)
		}
		return reading{Queued: queued}, len(queued) > 0
	})
	return read.Queued
}

func atSessionDefault(t *testing.T, database *store.Store, d time.Duration) *store.Store {
	t.Helper()
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(d.Milliseconds(), 10)
	})
	ctx := context.Background()
	var milliseconds int64
	if err := storetest.WithoutStatementTimeout(ctx, reopened.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select reset_val::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds)
	}); err != nil {
		t.Fatalf("read the session's default statement_timeout outside that bound: %v", err)
	}
	if started := time.Duration(milliseconds) * time.Millisecond; started != d {
		t.Fatalf("a connection of the reopened store starts at statement_timeout %s, want %s, or this test reads nothing", started, d)
	}
	return reopened
}

type boundsProbe struct {
	pgx.Tx
	seen []time.Duration
}

func (p *boundsProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return p.Tx.SendBatch(ctx, storetest.ProbeRestores(batch, &p.seen))
}
