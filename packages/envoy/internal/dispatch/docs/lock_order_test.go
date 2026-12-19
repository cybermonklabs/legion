package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// lockOrderServiceFor is a document service on database whose settle timer stays out of the test
// (Settle: time.Hour), shut down through the shared wait once the test ends (docstest.Shutdown).
// A shutdown that fails fails the test.
func lockOrderServiceFor(t *testing.T, database *store.Store) *Service {
	t.Helper()
	service := New(Deps{Store: database, Settle: time.Hour})
	stop := testwait.Context(t)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, stop, service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return service
}

func lockOrderService(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	id := createDocument(t, database, "")
	return database, lockOrderServiceFor(t, database), id
}

// waitForLockWait returns once a backend of the call under test - one running names
// (storetest.RunningStatements: the call's own statements, on the pool the test traces for it) -
// waits on a lock while it runs a statement matching like, and fails at once with the waiting
// operation's result if it returns first. A backend of any other call queued on the same lock, a
// settlement's or a room's appends, is never taken for the call's. The wait has no bound of its
// own: its one bound is the test binary's deadline less testwait's margin (testwait.Until). It
// reads the lock waits on ctx without ctx's deadline and cancel (context.WithoutCancel), so a
// caller's context that ends first cannot end the wait with a read error in place of the lock
// wait it names.
func waitForLockWait(t *testing.T, ctx context.Context, database *store.Store, running *storetest.RunningStatements, like string, returned <-chan error) {
	t.Helper()
	read := context.WithoutCancel(ctx)
	testwait.Until(t, "a backend of the call under test running a statement matching "+like+" to wait on a lock (the call's backends waiting)", func() (int, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the operation returned (%v) before a backend of it running a statement matching %s waited on a lock", err, like)
		default:
		}
		waiting := lockWaits(t, read, database, running.Backends(), like)
		return waiting, waiting > 0
	})
}

// lockWaits counts the backends of backends that wait on a lock (lockwaittest.Waiting) while they
// run a statement matching like (countLockWaits). It fails the test when it cannot read them.
func lockWaits(t *testing.T, ctx context.Context, database *store.Store, backends []uint32, like string) int {
	t.Helper()
	waiting, err := countLockWaits(ctx, database, backends, like)
	if err != nil {
		t.Fatal(err)
	}
	return waiting
}

// countLockWaits is lockWaits for a goroutine other than the test's, such as a settlement's hook:
// it answers its read's error rather than failing the test. It reads through the pool, never
// through a transaction, whose first read of pg_stat_activity freezes the view for the rest of it.
func countLockWaits(ctx context.Context, database *store.Store, backends []uint32, like string) (int, error) {
	if len(backends) == 0 {
		return 0, nil
	}
	var waiting int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and query like $1 and pid = any($2)
	`, like, backends).Scan(&waiting); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return waiting, nil
}

// roomAppendsOf names the backends of room's appends while they run (storetest.RunningStatements):
// the pipeline appendRoomTx opens each with, which takes the document's lock and reads the append
// gate of room (queueAppendGate), a read no other writer sends. A service on a pool this traces
// (storetest.TracedStore) hands it to its room-appends pool too, which is opened from that pool's
// configuration (store.Pool.RoomAppends).
func roomAppendsOf(room string) *storetest.RunningStatements {
	return storetest.NewRunningStatementsWhere(func(sql string, args []any) bool {
		return sql == appendGateStatement && len(args) > 0 && args[0] == room
	})
}

// roomLocksOf names the backends that run the statement taking room's transaction-level advisory
// lock on its own (lockDocumentRoom) while they run it: a catch-up's confirmation under that lock
// (historyReplacedUnderLock) and a closing room's bookkeeping (persistLastActor) send it, and so
// do a live write and a settlement, which a test that watches it keeps out of its window.
func roomLocksOf(room string) *storetest.RunningStatements {
	return storetest.NewRunningStatementsWhere(func(sql string, args []any) bool {
		return sql == `select pg_advisory_xact_lock(hashtext($1))` && len(args) > 0 && args[0] == room
	})
}

// ownerLocksOf names the backends that run a statement taking owner's lock while they run it: the
// owner lock statements, which name their result owner_lock (store.OwnerLockStatement), with
// owner's lock key among their arguments, alone or in the list of keys a read phase locks.
func ownerLocksOf(owner store.Owner) *storetest.RunningStatements {
	key := owner.LockKey()
	return storetest.NewRunningStatementsWhere(func(sql string, args []any) bool {
		if !strings.Contains(sql, "owner_lock") {
			return false
		}
		return slices.ContainsFunc(args, func(arg any) bool {
			switch arg := arg.(type) {
			case string:
				return arg == key
			case []string:
				return slices.Contains(arg, key)
			}
			return false
		})
	})
}

// roomLockWaiter is a backend waiting on a document's advisory lock, and the application_name it
// shows in pg_stat_activity.
type roomLockWaiter struct {
	pid         uint32
	application string
}

// roomLockWaiters is every backend of database's own database waiting on room's advisory lock -
// the key hashtext(room) that lockDocumentRoom, lockRoom and appendRoomTx take - in pid order. It
// reads pg_locks through the pool, a fresh read each time.
func roomLockWaiters(t *testing.T, database *store.Store, room string) []roomLockWaiter {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select l.pid::bigint, a.application_name from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and not l.granted and l.objsubid = 1
		  and l.database = (select oid from pg_database where datname = current_database())
		  and ((l.classid::bigint << 32) | l.objid::bigint) = hashtext($1)::bigint
		order by l.pid
	`, room)
	if err != nil {
		t.Fatalf("read the waiters on document %s's lock: %v", room, err)
	}
	waiters, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (roomLockWaiter, error) {
		var waiter roomLockWaiter
		var pid int64
		err := row.Scan(&pid, &waiter.application)
		waiter.pid = uint32(pid)
		return waiter, err
	})
	if err != nil {
		t.Fatalf("read the waiters on document %s's lock: %v", room, err)
	}
	return waiters
}

// roomLockWaitedBy reports whether one of backends waits on room's advisory lock (roomLockWaiters).
func roomLockWaitedBy(t *testing.T, database *store.Store, room string, backends []uint32) bool {
	t.Helper()
	return slices.ContainsFunc(roomLockWaiters(t, database, room), func(waiter roomLockWaiter) bool {
		return slices.Contains(backends, waiter.pid)
	})
}

// roomLockWaitedOn reports whether a connection of the pool open opens - a pool of database's
// own that the product opens for one kind of work alone and names (store.Pool.RoomAppends, a
// room's batches of browser updates; store.Pool.Compaction, a document's compactions) - waits on
// room's advisory lock (roomLockWaiters). The name is the one the pool's configuration gives each
// of its connections, so a connection of another pool waiting on the same lock - the shared
// pool's, a settlement's or a live write's - is never counted.
func roomLockWaitedOn(t *testing.T, database *store.Store, room string, open func() (*pgxpool.Pool, error)) bool {
	t.Helper()
	pool, err := open()
	if err != nil {
		t.Fatalf("open the pool whose connections' wait on document %s's lock is read: %v", room, err)
	}
	application := pool.Config().ConnConfig.RuntimeParams["application_name"]
	return slices.ContainsFunc(roomLockWaiters(t, database, room), func(waiter roomLockWaiter) bool {
		return waiter.application == application
	})
}

func TestConditionalEditDoesNotInvertTheRoomLockOrder(t *testing.T) {
	t.Parallel()
	// The code under test runs under the test's own context, which ends with the test and so after
	// the shared wait gives up (testwait.Context's deadline is that give-up). A writer or snapshot
	// that a lock-order inversion blocks then stays blocked until the wait below gives up and names
	// the inversion, where a context ending at that same moment would fail the test on a context
	// deadline instead.
	ctx := t.Context()
	database, service, id := lockOrderService(t)
	seedServiceText(t, service, id, "first\n\nsecond")
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}

	_, token, err := service.TextWithToken(ctx, id)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}

	txOne, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin first transaction: %v", err)
	}
	defer txOne.Rollback(context.Background())
	joinedOne, ledgerOne := service.Join(ctx, txOne)
	defer ledgerOne.Discard()
	if _, err := service.ApplyOps(joinedOne, id, []model.EditOp{{
		Op: "replace", Find: "first", With: "FIRST",
	}}, alice, &model.EditPrecondition{Document: token}); err != nil {
		t.Fatalf("first conditional edit: %v", err)
	}

	txTwo, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin second transaction: %v", err)
	}
	defer txTwo.Rollback(context.Background())
	secondBackend := txTwo.Conn().PgConn().PID()
	secondDone := make(chan error, 1)
	go func() {
		joinedTwo, ledgerTwo := service.Join(ctx, txTwo)
		_, err := service.ApplyOps(joinedTwo, id, []model.EditOp{{
			Op: "replace", Find: "second", With: "SECOND",
		}}, bob, &model.EditPrecondition{Document: token})
		ledgerTwo.Discard()
		secondDone <- err
	}()
	// The second edit takes the document owner's lock first (see liveWrite), so it waits there,
	// in the database, holding nothing of the document. The wait is for the second edit's own
	// backend behind the first transaction, so another session queued on the owner's lock (a
	// settlement of the service's own) cannot let the snapshot below start before the second edit
	// waits.
	if err, early := storetest.WaitForQueuedBehind(t, txOne, secondBackend, secondDone); early {
		t.Fatalf("the second edit returned (%v) before it queued behind the first transaction's owner lock", err)
	}

	snapshotDone := make(chan error, 1)
	go func() {
		_, err := service.SnapshotVersion(joinedOne, id, alice)
		snapshotDone <- err
	}()

	var snapshotErr error
	testwait.Until(t, "the snapshot to return while the second edit waits (a snapshot that never returns is the lock-order inversion: a conditional edit holding the document mutex while it waits for the advisory lock another writer holds)", func() (string, bool) {
		select {
		case snapshotErr = <-snapshotDone:
			return "the snapshot returned", true
		case err := <-secondDone:
			t.Fatalf("second edit returned before first transaction released its lock: %v", err)
		default:
		}
		return "the snapshot has not returned, and the second edit still waits", false
	})
	if snapshotErr != nil {
		t.Fatalf("snapshot while second edit waits: %v", snapshotErr)
	}

	// txTwo's connection belongs to the second edit until ApplyOps returns, so the deferred
	// rollback may not run under it. Ending the first transaction and its write lets the edit
	// through: its owner lock, then the writer slot, then the unchanged document's token.
	if err := txOne.Rollback(ctx); err != nil {
		t.Fatalf("roll back the first transaction: %v", err)
	}
	ledgerOne.Discard()
	if err := testwait.Receive(t, "the second edit to return once the first transaction ended", secondDone); err != nil {
		t.Fatalf("second edit once the first transaction ended: %v", err)
	}
}

// ownerLockedTransaction holds the document owner's lock for the duration of one test, and the
// owner's row as an event append's write phase holds it (events.lockEventOwner, `for no key
// update`), so neither may block a durable writer.
func ownerLockedTransaction(t *testing.T, ctx context.Context, database *store.Store, id string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner-locked transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, _, err := lockArtifactOwner(ctx, tx, id); err != nil {
		t.Fatalf("lock the document owner: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		select last_seq from artifacts where id = $1 and issue_key is null for no key update
	`, id); err != nil {
		t.Fatalf("hold the document owner's row: %v", err)
	}
	return tx
}

func lockOrderDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	id := createProjectDocument(t, database, "first")
	return database, lockOrderServiceFor(t, database), id
}

// awaitUnblocked runs op on the test's own context (t.Context()) and waits for it to return, with
// no span of its own. That context ends with the test and so after the shared wait's give-up, so a
// writer the document's owner lock blocks stays blocked until the wait gives up and names the
// lock-order inversion. subject names the writer in either failure.
func awaitUnblocked(t *testing.T, subject string, op func(ctx context.Context) error) {
	t.Helper()
	ctx := t.Context()
	var err error
	testwait.Returns(t, subject+" to return while the document's owner lock and row are held (a writer the owner lock blocks never returns: a lock-order inversion)", func() { err = op(ctx) })
	if err != nil {
		t.Fatalf("run %s while the owner's lock and row are held: %v", subject, err)
	}
}

// An owner-locked writer and a room-locked writer must not block each other. A settlement, an
// event append and a comment write all take the document owner's lock - for a project document
// that owner is the artifact itself - and an append then its row, while the durable writers take
// the room lock and then reach that same row through doc_updates', doc_snapshots' and
// doc_checkpoints' foreign keys. A `for update` row lock would conflict with those key-share
// checks, so the two would close a cycle that Postgres breaks with `deadlock detected` - a 500
// for an upload that races the settlement its own previous write armed. The owner lock is an
// advisory lock and the append's row lock is `for no key update`: they still serialise the
// writers that take them, including the event sequence allocation, and do not block a foreign key.
func TestDurableAppendIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	appending, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the appending transaction: %v", err)
	}
	defer appending.Rollback(context.Background())
	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	awaitUnblocked(t, "a durable append", func(ctx context.Context) error {
		_, err := service.persistence.AppendUpdateTx(
			ctx, appending, id, crdt.EncodeStateAsUpdateV1(doc, nil), true,
		)
		return err
	})
	if err := appending.Commit(context.Background()); err != nil {
		t.Fatalf("commit the append: %v", err)
	}
	// And the owner-locked transaction can still take the room lock behind it.
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the append: %v", err)
	}
}

func TestSnapshotIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	// CaptureSnapshot owns its transaction and takes the room lock on its own connection
	// before it can reach the artifact row, so it is the writer the owner lock could only
	// ever deadlock with rather than merely delay.
	awaitUnblocked(t, "a snapshot", func(ctx context.Context) error {
		_, err := service.persistence.(*PgVersioned).CaptureSnapshot(ctx, id, "live", []byte{0})
		return err
	})
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the snapshot: %v", err)
	}
}

// The live-document path is the same cycle with the worst loser. A browser edit reaches
// AppendRoomFlush through websocket.go - and AppendUpdatesWithCredit, the append this exercises,
// when its room recorded no class for it - which takes the room lock on its own connection
// and then the artifact row through doc_updates' foreign key; when the owner lock was
// `for update` and an event append held it, Postgres killed one of them, and on this path the
// loser is failRoom - it evicts the room and drops the in-flight update rather than returning
// an error to anyone.
func TestLiveUpdateIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	awaitUnblocked(t, "a live document update", func(ctx context.Context) error {
		_, err := service.persistence.(*PgVersioned).AppendUpdatesWithCredit(
			ctx, id, []BrowserUpdate{{Update: crdt.EncodeStateAsUpdateV1(doc, nil), ContentChanged: true}},
		)
		return err
	})
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the live update: %v", err)
	}
}
