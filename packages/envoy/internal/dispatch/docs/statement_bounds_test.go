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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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

// A booting process waits for the decision step's lock past the role's default statement_timeout:
// the holder, another process running the step, may hold it longer, and a wait that default cut
// would fail the boot during a roll. Here phase 1 owes an ask, and a second connection holds the
// step's lock until the boot queues behind it. The boot's wait records the statement_timeout it
// runs under, which must be none, where the role's default is in force around it: its sessions find
// a pg_advisory_lock of the test's before Postgres's own, which records the setting and then takes
// the real lock (recordedLockWaits). Their search_path names pg_catalog after the test's schema, since
// Postgres searches pg_catalog first where a path does not name it. The boot answers nil once the
// lock is let go, and the ask names its node.
func TestTheBootWaitsForTheDecisionStepsLockPastTheRolesDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	ask, issue := seedUnmarkedAsk(t, database, "SLOW")
	bounds := recordLockWaits(t, database)
	traced := bounds.store(t, nil)
	requireSessionTimeouts(t, traced.Pool, "a session of the step's pool", store.RoleStatementTimeout)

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

	booted := make(chan error, 1)
	go func() { booted <- NewDecisionStep(traced, catchUpCommit, nil).Boot(ctx) }()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the session that holds the step's lock, want the boot's", waiting)
	}
	var released bool
	if err := holder.QueryRow(ctx, `select pg_advisory_unlock($1)`, decisionStepLock).Scan(&released); err != nil || !released {
		t.Fatalf("let the step's lock go: released %t (%v)", released, err)
	}
	if err := testwait.Receive(t, "the boot to answer once the step's lock was let go", booted); err != nil {
		t.Fatalf("the boot answered %v after waiting for the step's lock, want nil", err)
	}
	bounds.requireNone(t, "the boot's wait for the step's lock")
	if !askMarked(t, database, ask) {
		t.Fatalf("the ask of %s names no node after the boot, want its phase 1 to have marked it", issue)
	}
}

// A room's append waits for the document's lock past the role's default statement_timeout: the
// holder, a live write or a settlement of the document, may hold it longer, and a wait that
// default cut would fail the room, which evicts it with its run unstored. Here a transaction of the
// test's holds the document's lock until a keystroke's append queues behind it. The append's own
// batch then reads the statement_timeout its wait ran under (lockWaitBounds), which must be none,
// where the role's default is in force around it. Once the lock is let go, the append lands: the
// document moves by that one update and holds the edit.
func TestARoomsAppendWaitsForTheRoomsLockPastTheRolesDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	bounds := &lockWaitBounds{lock: `select pg_advisory_xact_lock(hashtext($1))`}
	deps := testServiceDeps(storetest.TracedStore(t, database, bounds))
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	head := storedHead(t, service.store, artifactID)

	appends, err := service.store.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("take the room-appends pool: %v", err)
	}
	requireSessionTimeouts(t, appends, "a connection of the room-appends pool", store.RoleStatementTimeout)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	bounds.forget()
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want the append's", waiting)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	bounds.requireNone(t, "the append's wait for the room's lock")
	if moved := storedHead(t, service.store, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d once the room's lock was let go, want the keystroke's one append",
			head, moved)
	}
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Second, bob.") {
		t.Fatalf("the stored document is %q, want the keystroke's edit in it", stored)
	}
}

// A waiting room lock (withRoomTx with wait true: its writers and a failed room's eviction through
// passRoomLock or writeCompaction) waits for its holder past the role's default statement_timeout,
// and its transaction's later statements run under the bound it had before. Here the role's default
// is storetest.LockWaitRoleDefault on the test's database, a second transaction holds the room's
// advisory lock for storetest.LockWaitPastTheDefault past the moment withRoomTx queues behind it,
// and once the lock is let go withRoomTx answers nil and its callback reads LockWaitRoleDefault in
// its transaction.
//
//nolint:paralleltest // every statement runs under the 200 ms role default atRoleDefault sets (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAWaitingRoomLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	slow := atRoleDefault(t, database, storetest.LockWaitRoleDefault)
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
		waited <- persistence.withRoomTx(ctx, artifactID, true, persistence.pool(), func(ctx context.Context, tx pgx.Tx) error {
			var milliseconds int64
			if err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
				return err
			}
			inside = time.Duration(milliseconds) * time.Millisecond
			return nil
		})
	}()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want withRoomTx's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}
	if err := testwait.Receive(t, "withRoomTx to answer once the room's lock was let go", waited); err != nil {
		t.Fatalf("withRoomTx answered %v after waiting %s past the role's default of %s, want nil: its waiting lock lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if inside != storetest.LockWaitRoleDefault {
		t.Fatalf("statement_timeout = %s in withRoomTx's transaction after the wait, want the %s in force before it back", inside, storetest.LockWaitRoleDefault)
	}
}

// A prune's room lock (PruneAfter, a session lock on a connection of its own) waits for its holder
// past the role's default statement_timeout. Here the role's default is
// storetest.LockWaitRoleDefault on the test's database, a transaction holds the room's lock for
// storetest.LockWaitPastTheDefault past the moment the prune's connection queues behind it, and once
// the lock is let go the prune answers nil and the stored history stands at the prune's target.
//
//nolint:paralleltest // every statement runs under the 200 ms role default atRoleDefault sets (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAPrunesRoomLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Line 1.\n")
	writer := newProofHistory(t, 991)
	appendUpdates(t, NewPgVersioned(database), artifactID,
		writer.write("Line 1.\n"),
		writer.write("Line 1.\n\nLine 2.\n"))
	slow := atRoleDefault(t, database, storetest.LockWaitRoleDefault)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the room's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}

	pruned := make(chan error, 1)
	go func() { pruned <- NewPgVersioned(slow).PruneAfter(ctx, artifactID, 1, nil) }()
	if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
		t.Fatalf("%d backends wait behind the transaction that holds the room's lock, want the prune's", waiting)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the room's lock go: %v", err)
	}
	if err := testwait.Receive(t, "the prune to answer once the room's lock was let go", pruned); err != nil {
		t.Fatalf("the prune answered %v after waiting %s past the role's default of %s, want nil: its room lock lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if head := storedHead(t, database, artifactID); head != 1 {
		t.Fatalf("the stored history stands at %d after the prune, want its target 1", head)
	}
}

// A settlement runs every statement of its transaction under wholeVersionStatementTimeout, not the
// role's default: its reads, its inserts into graph_nodes and document_blocks, and the statements
// after one that keeps a bound of its own, which gives the settlement's back. The settlement writes
// a version that adds two paragraphs and an ask block, whose ask.opened it appends after the
// version's tuple append. A transaction of the test's holds document_blocks in access exclusive mode
// until a read of the settlement's queues behind the lock. The statement_timeout that read waited
// under is read as the read ends, on its connection and in its transaction (readBounds). The role
// keeps its default, so nothing outside the settlement's transaction runs under a shorter bound than
// in production. Once the lock is let go the settlement commits its version and opens the ask, and a
// statement-level trigger on each table below shows the statement_timeout in force inside each
// insert the settlement's transaction made, and its backend, which is the one that queued.
func TestASettlementRunsEveryStatementUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	inserts := recordInsertTimeouts(t, database, "artifact_versions", "graph_nodes", "document_blocks", "graph_tuples", "events")
	bounds := &readBounds{}
	traced := storetest.TracedStore(t, database, bounds)
	requireSessionTimeouts(t, traced.Pool, "a session of the service's pool", store.RoleStatementTimeout)
	service := newTestServiceOn(t, traced)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "alice"})
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n\nThird.\n\n"+
		":::ask{#bounded-ask urgency=\"med\" multiple=\"false\"}\nWhich bound does the settlement keep?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	before, _, _ := latestDocumentVersion(t, database, artifactID)

	queued := holdDocumentBlocks(t, database, "the settlement", 0, bounds, func() { settleNow(service, artifactID) })
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	if after, _, _ := latestDocumentVersion(t, database, artifactID); after != before+1 {
		t.Fatalf("the settlement left the document at version %d, want %d", after, before+1)
	}
	if ask := blockAskIn(t, database, artifactID, "bounded-ask"); ask.State != "open" {
		t.Fatalf("the settled ask block's ask reads %s, want open", ask.State)
	}
	recorded := transactionInserts(t, inserts(), "artifact_versions")
	bounds.requireFirst(t, "the settlement's read behind the held document_blocks", recorded[0].PID, wholeVersionStatementTimeout)
	if !requireWholeVersionInserts(t, "the settlement", recorded, queued) {
		t.Fatalf("no insert of the settlement ran under its %s right after one under a bound of its own (the tuple append's), so none shows that bound giving the settlement's back: %+v",
			wholeVersionStatementTimeout, recorded)
	}
}

func blockAskIn(t *testing.T, database *store.Store, document, blockID string) model.Ask {
	t.Helper()
	ask, err := ScanAsk(database.Pool.QueryRow(context.Background(),
		`select `+AskColumns+` from asks a where a.block_artifact_id = $1 and a.block_id = $2`, document, blockID))
	if err != nil {
		t.Fatalf("read the ask of %s: %v", blockID, err)
	}
	return ask
}

// The block-index reconciliation's pass over an owed document (indexOwedDocument) runs every
// statement of its transaction under wholeVersionStatementTimeout, not the role's default, as a
// settlement does: a document whose write left its blocks to the pass (deferBlockIndexBlocks) is
// indexed in that transaction alone. A transaction of the test's holds document_blocks in access
// exclusive mode until a read of the pass's queues behind the lock. The statement_timeout that read
// waited under is read as the read ends, on its connection and in its transaction (readBounds). The
// role keeps its default, so a statement of the tick outside the pass's transaction may take as long
// as it does in production. The inserts of the pass's transaction ran under the same bound, on the
// backend that queued.
func TestTheBlockIndexReconciliationRunsEveryStatementUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	inserts := recordInsertTimeouts(t, database, "graph_nodes", "document_blocks", "graph_tuples", "events")
	bounds := &readBounds{}
	traced := storetest.TracedStore(t, database, bounds)
	requireSessionTimeouts(t, traced.Pool, "a session of the service's pool", store.RoleStatementTimeout)
	service := blockIndexServiceAtTheGiveUp(t, database, traced)
	owed := createOwedDocument(t, database, service, "CORE-1", "", "bounded", "First.\n\nSecond.\n\nThird.\n", "")
	settle(t, database, owed)

	var tick BlockIndexTick
	var tickErr error
	queued := holdDocumentBlocks(t, database, "the block-index tick", 0, bounds, func() {
		tick, tickErr = service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{}, liveAheadDocuments{})
	})
	if tickErr != nil || tick.Documents != 1 {
		t.Fatalf("the block-index tick indexed %d document(s) (%v), want the owed one", tick.Documents, tickErr)
	}
	switch at := blockIndexAt(t, database, owed); {
	case at == nil:
		t.Fatal("the document still owes its block index after the tick, want it indexed at version 1")
	case *at != 1:
		t.Fatalf("the document's blocks are indexed at version %d after the tick, want 1", *at)
	}
	recorded := transactionInserts(t, inserts(), "document_blocks")
	bounds.requireFirst(t, "the pass's read behind the held document_blocks", recorded[0].PID, wholeVersionStatementTimeout)
	requireWholeVersionInserts(t, "the block-index pass", recorded, queued)
}

// The index of a whole version in a transaction that wholeVersionBeginQuery did not begin - the
// decisions step's restore, whose writes run at once (joinAtOnce), and a request's write, whose
// writes are queued for its write phase (Join) - runs its reads and its writes under
// wholeVersionStatementTimeout and gives the transaction back the bound it had, so the
// transaction's other statements and its lock waits keep theirs. The index runs in a caller's
// transaction that set a bound of its own, boundsCallersTimeout. A transaction of the test's holds
// document_blocks in access exclusive mode until a read of the index queues behind the lock. The
// statement_timeout that read waited under is read as the read ends, on its connection and in its
// transaction (readBounds). A statement-level trigger on document_blocks records the
// statement_timeout in force inside each insert of the index, and the caller's transaction reads
// its own bound again once the index, its write phase included (indexStoredVersion runs it), has
// run.
func TestAWholeVersionsIndexRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		join func(*Service, context.Context, pgx.Tx) (context.Context, *Ledger)
	}{
		{"its writes run at once, as the decisions step's restore runs them", (*Service).joinAtOnce},
		{"its writes queued for the write phase, as a request's are", (*Service).Join},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service := blockIndexService(t)
			owed := createOwedDocument(t, database, service, "CORE-1", "", "bounded", "First.\n\nSecond.\n\nThird.\n", "")
			settle(t, database, owed)
			markdown, blocks, _, err := service.textWithBlocksAndState(ctx, owed)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			seen := storetest.RecordStatementTimeouts(t, database, "document_blocks", "insert")

			bounds := &readBounds{}
			tx := storetest.BoundedTransaction(t, storetest.TracedStore(t, database, bounds), boundsCallersTimeout)
			joined, ledger := row.join(service, ctx, tx)
			defer ledger.Discard()
			issue := "CORE-1"
			var indexed error
			queued := holdDocumentBlocks(t, database, "the index", tx.Conn().PgConn().PID(), bounds, func() {
				_, indexed = service.indexStoredVersion(joined, tx, artifactOwner{IssueKey: &issue}, owed, 1, time.Now(), markdown, blocks, nil)
			})
			if indexed != nil {
				t.Fatalf("the index answered %v after its read waited for document_blocks, want nil", indexed)
			}
			if pid := tx.Conn().PgConn().PID(); !slices.Contains(queued, pid) {
				t.Fatalf("the backends whose reads queued behind the held document_blocks are %v, want the caller's, backend %d, among them", queued, pid)
			}
			bounds.requireFirst(t, "the index's read behind the held document_blocks", tx.Conn().PgConn().PID(), wholeVersionStatementTimeout)
			got := seen(tx)
			if len(got) == 0 || slices.ContainsFunc(got, func(bound time.Duration) bool { return bound != wholeVersionStatementTimeout }) {
				t.Fatalf("the index's inserts into document_blocks ran under statement_timeout %v, want each under %s", got, wholeVersionStatementTimeout)
			}
			if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the index"); after != boundsCallersTimeout {
				t.Fatalf("statement_timeout = %s in the caller's transaction after the index, want the caller's own %s back", after, boundsCallersTimeout)
			}
		})
	}
}

func holdDocumentBlocks(t *testing.T, database *store.Store, who string, pid uint32, bounds *readBounds, what func()) []uint32 {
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
	bounds.armed.Store(true)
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
		case insert.Timeout == store.RoleStatementTimeout:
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
	ctx := testwait.ReadingContext(t)
	type reading struct {
		Queued []uint32
		Ended  bool
		Err    error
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
			return reading{Err: err}, false
		}
		queued, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			return reading{Err: err}, false
		}
		return reading{Queued: queued}, len(queued) > 0
	})
	return read.Queued
}

func atRoleDefault(t *testing.T, database *store.Store, d time.Duration) *store.Store {
	t.Helper()
	storetest.SetRoleDefault(t, database, d)
	reopened := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	ctx := context.Background()
	var milliseconds int64
	if err := storetest.WithoutStatementTimeout(ctx, reopened.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select reset_val::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds)
	}); err != nil {
		t.Fatalf("read the session's default statement_timeout outside that bound: %v", err)
	}
	if started := time.Duration(milliseconds) * time.Millisecond; started != d {
		t.Fatalf("a connection opened after the role's default was set starts at statement_timeout %s, want %s, or this test reads nothing", started, d)
	}
	return reopened
}

func blockIndexServiceAtTheGiveUp(t *testing.T, database, traced *store.Store) *Service {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	service := New(Deps{Store: traced, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(testwait.Context(t))
	})
	return service
}

type recordedLockWaits struct{ database *store.Store }

func recordLockWaits(t *testing.T, database *store.Store) recordedLockWaits {
	t.Helper()
	for _, statement := range []string{
		`create schema lock_wait_bounds`,
		`create table lock_wait_bounds.waits (wait bigserial primary key, milliseconds bigint not null)`,
		`create function lock_wait_bounds.pg_advisory_lock(key bigint) returns void language plpgsql as $$
		begin
			insert into lock_wait_bounds.waits (milliseconds)
			select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout';
			perform pg_catalog.pg_advisory_lock(key);
		end $$`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("record the statement_timeout of each lock wait: %v", err)
		}
	}
	return recordedLockWaits{database: database}
}

func (w recordedLockWaits) store(t *testing.T, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = tracer
		config.ConnConfig.RuntimeParams["search_path"] = "lock_wait_bounds, pg_catalog, public"
	})
}

func (w recordedLockWaits) requireNone(t *testing.T, what string) {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), `select milliseconds from lock_wait_bounds.waits order by wait`)
	if err != nil {
		t.Fatalf("read the recorded lock waits: %v", err)
	}
	seen, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (time.Duration, error) {
		var milliseconds int64
		err := row.Scan(&milliseconds)
		return time.Duration(milliseconds) * time.Millisecond, err
	})
	if err != nil {
		t.Fatalf("read the recorded lock waits: %v", err)
	}
	if !slices.Equal(seen, []time.Duration{0}) {
		t.Fatalf("%s ran under statement_timeout %v, want one wait, under none", what, seen)
	}
}

type lockWaitBounds struct {
	lock string
	mu   sync.Mutex
	seen []time.Duration
}

func (*lockWaitBounds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*lockWaitBounds) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *lockWaitBounds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	data.Batch.QueuedQueries = storetest.ProbeAfter(data.Batch, w.lock, func(bound time.Duration) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.seen = append(w.seen, bound)
	}).QueuedQueries
	return ctx
}

func (*lockWaitBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*lockWaitBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (w *lockWaitBounds) forget() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = nil
}

func (w *lockWaitBounds) requireNone(t *testing.T, what string) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.seen, []time.Duration{0}) {
		t.Fatalf("%s ran under statement_timeout %v, want one wait, under none", what, w.seen)
	}
}

type readBounds struct {
	armed atomic.Bool
	mu    sync.Mutex
	ended []endedQuery
}

type endedQuery struct {
	PID   uint32
	SQL   string
	Bound time.Duration
	Err   error
}

type endedQuerySQL struct{}

func (r *readBounds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, endedQuerySQL{}, data.SQL)
}

func (r *readBounds) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if !r.armed.Load() || conn.PgConn().TxStatus() != 'T' {
		return
	}
	ended := endedQuery{PID: conn.PgConn().PID()}
	ended.SQL, _ = ctx.Value(endedQuerySQL{}).(string)
	if read := conn.PgConn().ExecParams(ctx, `select setting from pg_settings where name = 'statement_timeout'`, nil, nil, nil, nil).Read(); read.Err != nil {
		ended.Err = read.Err
	} else {
		milliseconds, err := strconv.ParseInt(string(read.Rows[0][0]), 10, 64)
		ended.Bound, ended.Err = time.Duration(milliseconds)*time.Millisecond, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = append(r.ended, ended)
}

func (r *readBounds) requireFirst(t *testing.T, what string, pid uint32, want time.Duration) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	first := slices.IndexFunc(r.ended, func(ended endedQuery) bool { return ended.PID == pid })
	if first < 0 {
		t.Fatalf("%s: no query of backend %d ended in a transaction: %+v", what, pid, r.ended)
	}
	if got := r.ended[first]; got.Err != nil || got.Bound != want || !strings.Contains(got.SQL, "document_blocks") {
		t.Fatalf("%s ran under statement_timeout %s (%v), want %s and a read of document_blocks: %s", what, got.Bound, got.Err, want, got.SQL)
	}
}

type boundsProbe struct {
	pgx.Tx
	seen []time.Duration
}

func (p *boundsProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return p.Tx.SendBatch(ctx, storetest.ProbeRestores(batch, &p.seen))
}
