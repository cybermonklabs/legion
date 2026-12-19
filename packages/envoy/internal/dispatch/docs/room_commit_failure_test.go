package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A writer records the versions it is about to store in flight on its room's cursor before it
// commits, because the document's advisory lock passes on at that commit (appendRoomTx,
// Ledger.takeRoomCursors, commitSettlement). A commit that fails never stores them, so they are
// dropped: nothing may be left holding a version the store did not take, or another process's
// update committed at that number would be hidden from the room for good. The tests here fail
// one commit of a document and read what each writer that meets the failure does.

// commitFailure fails the commit of one transaction that stores an update of a document. It is a
// deferred constraint trigger on doc_updates, which fires when a transaction commits rather than
// when it writes: for an armed document the trigger takes an advisory lock of its own, K, which
// the test holds shared, and then raises for the backends a table of the test names. So a commit
// of the document waits in the trigger, the test names that backend and lets K go, and that
// commit alone fails; every other commit of the document passes the trigger and stores its rows.
// A test that only needs such a commit held between its writes and its commit waits for it
// (awaitWaitingCommit) and frees K naming no backend (freeLock), and that commit goes through.
type commitFailure struct {
	database   *store.Store
	artifactID string
	holder     *pgxpool.Conn
	holderPID  uint32
	freed      sync.Once
}

// armCommitFailure installs the trigger on database and arms it for artifactID, with the test
// holding K shared. The trigger stays behind for the database's other documents to pass through;
// the test's cleanup frees K and the connection that holds it.
func armCommitFailure(t *testing.T, database *store.Store, artifactID string) *commitFailure {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table if not exists failing_commit_documents (artifact_id uuid primary key)`,
		`create table if not exists failing_commit_backends (artifact_id uuid not null, pid int not null)`,
		`create or replace function fail_the_named_commit() returns trigger language plpgsql as $$
			begin
				if not exists (select 1 from failing_commit_documents where artifact_id = new.artifact_id) then
					return new;
				end if;
				perform pg_advisory_xact_lock(hashtext('commit-failure:' || new.artifact_id::text));
				if exists (select 1 from failing_commit_backends
					where artifact_id = new.artifact_id and pid = pg_backend_pid()) then
					raise exception 'the test fails this commit of document %', new.artifact_id;
				end if;
				return new;
			end $$`,
		`drop trigger if exists fail_the_named_commit on doc_updates`,
		`create constraint trigger fail_the_named_commit after insert on doc_updates
			deferrable initially deferred for each row execute function fail_the_named_commit()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the commit failure's trigger: %v", err)
		}
	}
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection that holds the commit failure's lock: %v", err)
	}
	failure := &commitFailure{database: database, artifactID: artifactID, holder: holder}
	testcleanup.Add(t, func() {
		failure.freeLock(t)
		holder.Release()
	})
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&failure.holderPID); err != nil {
		t.Fatalf("read the backend that holds the commit failure's lock: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`select pg_advisory_lock_shared(hashtext('commit-failure:' || $1::text))`, artifactID); err != nil {
		t.Fatalf("hold the commit failure's lock: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`insert into failing_commit_documents (artifact_id) values ($1) on conflict do nothing`, artifactID); err != nil {
		t.Fatalf("arm the commit failure for the document: %v", err)
	}
	return failure
}

// awaitWaitingCommit waits for a commit of the document to wait in the trigger - the one backend
// K blocks (lockwaittest.Waiting, pg_blocking_pids) - and answers that backend.
func (f *commitFailure) awaitWaitingCommit(t *testing.T) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, "a commit of the document to wait in the test's trigger", func() (uint32, bool) {
		var waiting uint32
		err := f.database.Pool.QueryRow(ctx, `
			select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, f.holderPID).Scan(&waiting)
		if err != nil {
			t.Fatalf("read the commits waiting in the test's trigger: %v", err)
		}
		return waiting, waiting != 0
	})
}

// failTheWaitingCommit waits for a commit of the document to wait in the trigger, names it, and
// frees K, so that commit alone fails. It answers that backend.
func (f *commitFailure) failTheWaitingCommit(t *testing.T) uint32 {
	t.Helper()
	pid := f.awaitWaitingCommit(t)
	if _, err := f.database.Pool.Exec(context.Background(),
		`insert into failing_commit_backends (artifact_id, pid) values ($1, $2)`, f.artifactID, pid); err != nil {
		t.Fatalf("name the backend whose commit fails: %v", err)
	}
	f.freeLock(t)
	return pid
}

// disarm leaves every later commit of the document alone: the named backends go, and so does the
// document, so a connection the pool hands out again commits as any other.
func (f *commitFailure) disarm(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`delete from failing_commit_backends where artifact_id = $1`,
		`delete from failing_commit_documents where artifact_id = $1`,
	} {
		if _, err := f.database.Pool.Exec(ctx, statement, f.artifactID); err != nil {
			t.Fatalf("disarm the commit failure: %v", err)
		}
	}
}

func (f *commitFailure) freeLock(t *testing.T) {
	f.freed.Do(func() {
		if _, err := f.holder.Exec(context.Background(),
			`select pg_advisory_unlock_shared(hashtext('commit-failure:' || $1::text))`, f.artifactID); err != nil {
			t.Errorf("free the commit failure's lock: %v", err)
		}
	})
}

// watchFailedCommits reports on failed each failed commit of room's own appends and holds that
// append on its failure path - the commit has failed, the room is not failed yet and the run's
// in-flight versions are not dropped yet (appendRoomTx) - until release is called. A test that
// needs no hold there calls release before the failure.
func watchFailedCommits(t *testing.T, service *Service, room string) (failed <-chan error, release func()) {
	t.Helper()
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no failure path of its own", service.persistence)
	}
	causes := make(chan error, 8)
	held := make(chan struct{})
	var closed sync.Once
	release = func() { closed.Do(func() { close(held) }) }
	testcleanup.Add(t, release)
	appends.afterAppendCommitFailed = func(name string, cause error) {
		if name != room {
			return
		}
		causes <- cause
		<-held
	}
	return causes, release
}

// inFlightVersions is what cursor holds in flight, which is nothing once every writer's commit
// has answered.
func inFlightVersions(cursor *roomCursor) []int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return slices.Clone(cursor.inFlight)
}

// loadReservations is what the record of room's load holds of this process's writes: appended,
// the versions a commit landed, which the instance the load leaves behind folds in
// (roomLoad.start), and reserved, the versions no commit has answered for yet.
func loadReservations(t *testing.T, service *Service, room string) (appended, reserved []int64) {
	t.Helper()
	value, ok := service.roomLoads.Load(room)
	if !ok {
		t.Fatal("the room has no load record")
	}
	load := value.(*roomLoad)
	load.mu.Lock()
	defer load.mu.Unlock()
	return slices.Clone(load.appended), slices.Clone(load.reserved)
}

// failedRoomMarkdown renders live, a room document, through its own tree: a read through the
// service would wait for the eviction of a room these tests fail and hold (awaitRoomRecovery).
func failedRoomMarkdown(t *testing.T, live *crdt.Doc) string {
	t.Helper()
	tree, err := treeOf(live)
	if err != nil {
		t.Fatalf("read the room's tree: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the room: %v", err)
	}
	return markdown
}

// requireNoFailedVersionHeld fails unless the room's cursor holds neither the version a failed
// commit was to store nor any version in flight: a catch-up skips the rows a cursor names
// (catchUpRoom), so a version left there hides another process's row at that number.
func requireNoFailedVersionHeld(t *testing.T, cursor *roomCursor, failedAt int64) {
	t.Helper()
	if waiting := inFlightVersions(cursor); len(waiting) != 0 {
		t.Errorf("the room's cursor holds %v in flight after the commit failed, want none", waiting)
	}
	through, above := cursor.held()
	if through >= failedAt {
		t.Errorf("the room's cursor stands at %d after a commit that stored nothing at %d", through, failedAt)
	}
	for _, version := range above {
		if version == failedAt {
			t.Errorf("the room's cursor holds the failed version %d, which the store never took", failedAt)
		}
	}
}

// holdFirst is a hook that holds the first call it gets for room until release is called and
// lets every other call through; entered closes once that call is held. release is also a
// cleanup, so nothing stays held past the test.
func holdFirst(t *testing.T, room string) (hook func(name string), entered <-chan struct{}, release func()) {
	t.Helper()
	held, at := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	release = func() { closed.Do(func() { close(held) }) }
	testcleanup.Add(t, release)
	hook = func(name string) {
		first := false
		if name == room {
			once.Do(func() { first = true })
		}
		if !first {
			return
		}
		close(at)
		<-held
	}
	return hook, at, release
}

// holdFailedEviction holds the eviction of service's failed room of room until release is
// called, so a test can read the failed room's cursor and catch it up while it still stands.
func holdFailedEviction(t *testing.T, service *Service, room string) (evicting <-chan struct{}, release func()) {
	t.Helper()
	service.beforeFailedEviction, evicting, release = holdFirst(t, room)
	return evicting, release
}

// watchRoomFailed reports, each time it is called, whether service failed its room of room: the
// room still reads failed, or its failed room's eviction has begun, which clears the failure the
// room reads. A check made after the writer that failed the room answers can find the eviction
// already done, so it reads both, and holds nothing.
func watchRoomFailed(t *testing.T, service *Service, room string) func() bool {
	t.Helper()
	var evicted atomic.Bool
	service.beforeFailedEviction = func(name string) {
		if name == room {
			evicted.Store(true)
		}
	}
	return func() bool { return service.roomFailure(room) != nil || evicted.Load() }
}

// holdAppendRelease holds room's next append once it has given back everything it held
// (PgVersioned.afterAppendRelease), until release is called: its in-flight versions are landed or
// dropped, its transaction, connection and in-process lock are gone, and the call that made it has
// not learned its result yet, so a room that call fails on that result is not failed by it yet.
// gaveBack closes once the append is held there.
func holdAppendRelease(t *testing.T, service *Service, room string) (gaveBack <-chan struct{}, release func()) {
	t.Helper()
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no release of its own", service.persistence)
	}
	appends.afterAppendRelease, gaveBack, release = holdFirst(t, room)
	return gaveBack, release
}

// holdFailedSettlement holds the settlement of room whose commit fails once it has dropped the
// versions that commit had in flight and before it learns of the failure
// (Service.afterSettleCommitFailed), until release is called. failing closes once it is held.
func holdFailedSettlement(t *testing.T, service *Service, room string) (failing <-chan struct{}, release func()) {
	t.Helper()
	service.afterSettleCommitFailed, failing, release = holdFirst(t, room)
	return failing, release
}

// requireCommitFailed fails unless failed reports the commit failure the test armed, which
// armCommitFailure's trigger raises, as what put the room's append on its failure path.
func requireCommitFailed(t *testing.T, what string, failed <-chan error) {
	t.Helper()
	if cause := testwait.Receive(t, what, failed); cause == nil || !strings.Contains(cause.Error(), "the test fails this commit") {
		t.Fatalf("the append took its failure path for %v, not for the commit failure the test armed", cause)
	}
}

// requireInFlightOnFailurePath fails unless cursor holds version, the one the room's append was
// to store, in flight while watchFailedCommits holds that append on its failure path. It reads
// the cursor alone: a flush holds the room's state there.
func requireInFlightOnFailurePath(t *testing.T, cursor *roomCursor, version int64) {
	t.Helper()
	if waiting := inFlightVersions(cursor); !slices.Equal(waiting, []int64{version}) {
		t.Errorf("the room's cursor holds %v in flight on the append's failure path, want the failed version %d", waiting, version)
	}
}

// storedMarkRecord reports whether the stored document's marks map holds a record under markID.
func storedMarkRecord(t *testing.T, database *store.Store, artifactID, markID string) bool {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode the stored document: %v", err)
	}
	_, held := doc.GetMap(marksMapName).Get(markID)
	return held
}

// A room's batch whose commit fails fails its room, and the versions that commit had in flight
// are dropped rather than held. Postgres ends the failed transaction, and the document's lock
// with it, before the client reads the error, so the writer queued on that lock takes it while
// the batch is still on its failure path: it waits there for those versions (roomCursor.resolved)
// and then reads the room's committed run, with the room already failed. Nothing it writes holds
// text the store does not hold after it, nothing stores the failed batch's updates twice, and the
// room reloads at the stored head, where the browser's keystroke is stored once it syncs again.
// A settlement whose own commit fails fails its room before it drops its versions in the same
// way, so the writer queued behind it stores nothing of a room holding a repair the store never
// got, nor the keystrokes the room took after that repair.
func TestARoomBatchWhoseCommitFailsFailsItsRoom(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}

	// newFailingBatchRoom is a service holding a settled document in a resident room, with the
	// commit failure armed for it and one batch of its room held where its run is read.
	newFailingBatchRoom := func(t *testing.T) (*Service, string, *commitFailure, *heldBatchWindow, <-chan error, func()) {
		t.Helper()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)
		window := holdBatchWindow(t, service, artifactID)
		failed, releaseFailure := watchFailedCommits(t, service, artifactID)
		return service, artifactID, failure, window, failed, releaseFailure
	}

	// requireRecovered fails unless the room recovered at the stored head and the peer's
	// keystroke is stored exactly once after the browser syncs again, with the stored history
	// replaying into the text it holds.
	requireRecovered := func(t *testing.T, service *Service, artifactID string, peer *crdt.Doc, text string) {
		t.Helper()
		resendUntilStored(t, service, artifactID, 1, bob, peer)
		stored := storedMarkdown(t, service.store, artifactID)
		if count := strings.Count(stored, text); count != 1 {
			t.Errorf("the stored document holds %q %d times, want once:\n%s", text, count, stored)
		}
		if checked := assertStoredOrder(t, service, artifactID); checked.UpdatesChecked == 0 {
			t.Fatal("the check compared no update, so a clean result means nothing")
		}
	}

	t.Run("a joined write queued behind the batch", func(t *testing.T) {
		service, artifactID, failure, window, failed, releaseFailure := newFailingBatchRoom(t)
		roomFailed := watchRoomFailed(t, service, artifactID)
		gaveBack, releaseBatch := holdAppendRelease(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)

		peer := typeInRoom(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
		testwait.Receive(t, "the batch to read its run", window.measured)
		written := make(chan error, 1)
		go func() {
			written <- joinedWrite(service, func(ctx context.Context) error {
				return service.ProjectMark(ctx, artifactID, "mark-behind-the-batch", MarkRecord{
					Kind: "comment", By: "user:carol", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
				}, model.Actor{Kind: "user", ID: "carol"})
			})
		}()
		waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", written)
		window.releaseMeasure()
		// Only the measure point is held here: the batch below fails its commit, and the room's
		// commits after it - the browser's resent keystroke - run through.
		window.releaseCommit()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the batch's commit to fail", failed)
		failure.disarm(t)

		// Postgres ended the batch's transaction with its commit, and the joined write took the
		// document's lock: it waits for the batch's version, in flight while the batch is held on
		// its failure path.
		waitForResolutionWaiters(t, service, artifactID, 1, written)
		requireInFlightOnFailurePath(t, cursor, head+1)
		releaseFailure()
		// The batch has dropped its version, which woke the joined write, and its call has not
		// learned the failure yet: the room is failed here only if the batch failed it first.
		testwait.Receive(t, "the failed batch to give back what it held", gaveBack)
		if !roomFailed() {
			t.Error("the room is not failed once its failed batch dropped its version, so the joined write woke to a room standing where the store may not")
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		// So the joined write meets the failed room and is refused, with nothing of it stored:
		// neither its mark nor the failed batch's update its flush stores ahead of the mark.
		if err := testwait.Receive(t, "the joined write queued behind the batch to answer", written); !errors.Is(err, ErrServiceUnavailable) {
			t.Errorf("the joined write queued behind the failed batch answered %v, want the failed room's refusal", err)
		}
		if storedMarkRecord(t, service.store, artifactID, "mark-behind-the-batch") {
			t.Error("the joined write queued behind the failed batch stored its mark record")
		}
		if stored := storedHead(t, service.store, artifactID); stored != head {
			t.Errorf("the document's head is %d once the joined write queued behind the failed batch answered, want %d", stored, head)
		}
		releaseBatch()
		requireRecovered(t, service, artifactID, peer, "Bob's paragraph.")
	})

	t.Run("a settlement queued behind the batch", func(t *testing.T) {
		service, artifactID, failure, window, failed, releaseFailure := newFailingBatchRoom(t)
		roomFailed := watchRoomFailed(t, service, artifactID)
		gaveBack, releaseBatch := holdAppendRelease(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)
		versions := storedVersions(t, service.store, artifactID)

		peer := typeInRoom(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
		testwait.Receive(t, "the batch to read its run", window.measured)
		state := service.lockState(artifactID)
		generation := state.roomGeneration
		service.unlockState(artifactID, state)
		var outcome settleOutcome
		settled := make(chan error, 1)
		go func() {
			outcome = service.settleRoomWithin(context.Background(), artifactID, generation, false)
			settled <- outcome.err
		}()
		waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", settled)
		window.releaseMeasure()
		window.releaseCommit()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the batch's commit to fail", failed)
		failure.disarm(t)

		waitForResolutionWaiters(t, service, artifactID, 1, settled)
		requireInFlightOnFailurePath(t, cursor, head+1)
		releaseFailure()
		testwait.Receive(t, "the failed batch to give back what it held", gaveBack)
		if !roomFailed() {
			t.Error("the room is not failed once its failed batch dropped its version, so the settlement woke to a room standing where the store may not")
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		// The settlement reads the room it woke to as failed and ends there: its transaction, which
		// stored the failed batch's update under the committed run, rolls back with no version.
		err := testwait.Receive(t, "the settlement queued behind the batch to answer", settled)
		if err != nil || outcome.next != settleEnded {
			t.Errorf("the settlement queued behind the failed batch ended as %d (%v), want it ended with nothing to retry", outcome.next, err)
		}
		if after := storedVersions(t, service.store, artifactID); after != versions {
			t.Errorf("the settlement queued behind the failed batch left %d versions, want the %d before it: it versioned a failed room", after, versions)
		}
		releaseBatch()
		requireRecovered(t, service, artifactID, peer, "Bob's paragraph.")
	})

	t.Run("a second batch of the room", func(t *testing.T) {
		service, artifactID, failure, window, failed, releaseFailure := newFailingBatchRoom(t)
		releaseFailure()
		roomFailed := watchRoomFailed(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)

		peer := typeInRoom(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
		testwait.Receive(t, "the batch to read its run", window.measured)
		// The room's next keystroke waits in the room's persistence, which hands the room's
		// updates on one at a time, until the first batch's call has returned, by which time that
		// batch has failed the room. The store holds the keystroke once, after its browser sends
		// it again to the room that recovers.
		second := typeInRoom(t, service, artifactID, 2, model.Actor{Kind: "user", ID: "carol"},
			appendBlocks(t, "Carol's paragraph.\n"))
		if !service.hasPendingUpdates(artifactID) {
			t.Fatal("the room's persistence took the next keystroke while the first batch's call was held, so nothing here is tested")
		}
		window.releaseMeasure()
		window.releaseCommit()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the batch's commit to fail", failed)
		failure.disarm(t)

		testwait.Eventually(t, "the room to fail", roomFailed)
		requireNoFailedVersionHeld(t, cursor, head+1)
		requireRecovered(t, service, artifactID, peer, "Bob's paragraph.")
		resendUntilStored(t, service, artifactID, 2, model.Actor{Kind: "user", ID: "carol"}, second)
		if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Carol's paragraph.") != 1 {
			t.Errorf("the stored document holds Carol's paragraph %d times, want once:\n%s",
				strings.Count(stored, "Carol's paragraph."), stored)
		}
	})

	t.Run("a parked append", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)
		failed, releaseFailure := watchFailedCommits(t, service, artifactID)
		roomFailed := watchRoomFailed(t, service, artifactID)
		live := service.srv.GetDoc(artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)

		// A peer's update that only parks: the room's drain queues the parked bytes, and the
		// peer's read loop stores them on their own once ygo has applied the update
		// (onPeerUpdate, storeParked).
		if err := crdt.ApplyUpdateV1(live, parkedUpdate(431), "peer"); err != nil {
			t.Fatalf("apply the peer's update that parks: %v", err)
		}
		state := service.lockState(artifactID)
		queued := len(state.parked)
		service.unlockState(artifactID, state)
		if queued != 1 {
			t.Fatalf("the room queued %d parked appends, want the peer's one, so nothing here is tested", queued)
		}
		stored := make(chan struct{})
		go func() {
			defer close(stored)
			service.storeParked(artifactID)
		}()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the parked append's commit to fail", failed)
		failure.disarm(t)
		// The parked bytes are gated on the cursor of the instance that parked them, which
		// storeParked marks their append with, so their version stands in flight there.
		requireInFlightOnFailurePath(t, cursor, head+1)
		releaseFailure()
		testwait.Receive(t, "the store of the parked bytes to return", stored)
		requireNoFailedVersionHeld(t, cursor, head+1)
		if !roomFailed() {
			t.Error("the room whose parked append failed is not failed by the append's caller (storeParked)")
		}
	})

	t.Run("an update no class was recorded for", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)
		failed, releaseFailure := watchFailedCommits(t, service, artifactID)
		roomFailed := watchRoomFailed(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)

		// The room never took this update, so its observer recorded no class for it, and the
		// room's persistence stores it on its own (StoreUpdateStored, unrecordedClass).
		update := newProofHistory(t, 432).write("An update no class holds.\n")
		adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
		given := make(chan error, 1)
		go func() {
			_, err := adapter.StoreUpdateStored(context.Background(), artifactID, update)
			given <- err
		}()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the append's commit to fail", failed)
		failure.disarm(t)
		// Held on its failure path, the append has dropped nothing yet: an update no class names
		// carries no cursor, so it recorded no version in flight on the room's instance.
		if waiting := inFlightVersions(cursor); len(waiting) != 0 {
			t.Errorf("the room's cursor holds %v in flight for an update no class names, want none", waiting)
		}
		releaseFailure()
		if err := testwait.Receive(t, "the store of the update no class names to answer", given); err == nil {
			t.Fatal("the store of an update no class names whose commit failed answered no error")
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		if !roomFailed() {
			t.Error("the room whose append of an update no class names failed is not failed (StoreUpdateStored)")
		}
	})

	t.Run("a settlement whose own commit fails", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		// The browser's paragraph repeats the first block's id, so the settlement owes the
		// document a stamp: it writes that repair into the room and stores it in its own
		// transaction (storeRepair), which is the append whose commit fails here. Its own
		// append has landed before the failure is armed, so the settlement's commit is the
		// next one the trigger meets.
		first := liveTree(t, service, artifactID).Children[0].Attrs.BlockID.Value()
		if first == "" {
			t.Fatal("the document's first block has no id to repeat")
		}
		peer := typeInRoom(t, service, artifactID, 1, bob,
			appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
		waitForLandedAppends(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)
		roomFailed := watchRoomFailed(t, service, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)

		state := service.lockState(artifactID)
		generation := state.roomGeneration
		service.unlockState(artifactID, state)
		var outcome settleOutcome
		settled := make(chan error, 1)
		go func() {
			outcome = service.settleRoomWithin(context.Background(), artifactID, generation, false)
			settled <- outcome.err
		}()
		failure.failTheWaitingCommit(t)
		err := testwait.Receive(t, "the settlement to answer", settled)
		failure.disarm(t)

		// The settlement's own repair and the room updates it stored around it were recorded in
		// flight, so a failed commit fails the room, which cannot tell whether it holds what its
		// cursor says, and drops them before the settlement answers.
		if err == nil || outcome.next != settleRoomFailed {
			t.Errorf("the settlement whose own commit failed ended as %d (%v), want it ended on the room it failed", outcome.next, err)
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		if !roomFailed() {
			t.Error("the room whose settlement's commit failed is not failed")
		}
		requireRecovered(t, service, artifactID, peer, "A paragraph repeating the first block's id.")
	})

	t.Run("a version queued behind a settlement whose own commit fails", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		// The settlement owes the document a stamp, as above, and its commit is the next one
		// the trigger meets.
		first := liveTree(t, service, artifactID).Children[0].Attrs.BlockID.Value()
		if first == "" {
			t.Fatal("the document's first block has no id to repeat")
		}
		peer := typeInRoom(t, service, artifactID, 1, bob,
			appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
		waitForLandedAppends(t, service, artifactID)
		roomFailed := watchRoomFailed(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		head := storedHead(t, service.store, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)
		failing, releaseSettlement := holdFailedSettlement(t, service, artifactID)
		var atCommit <-chan struct{}
		var releaseCommit func()
		service.beforeSettleCommit, atCommit, releaseCommit = holdFirst(t, artifactID)

		state := service.lockState(artifactID)
		generation := state.roomGeneration
		service.unlockState(artifactID, state)
		var outcome settleOutcome
		settled := make(chan error, 1)
		go func() {
			outcome = service.settleRoomWithin(context.Background(), artifactID, generation, false)
			settled <- outcome.err
		}()
		// The settlement is about to commit, its stamp in the room and the versions it stored in
		// flight. The room takes Carol's keystroke after that stamp, which its persistence holds
		// behind the stamp's own update while the settlement holds the stamp's slot
		// (consumeSuppressedPersistence), and a version capture queues on the owner's lock the
		// settlement holds.
		testwait.Receive(t, "the settlement to reach its commit", atCommit)
		carol := model.Actor{Kind: "user", ID: "carol"}
		behind := typeInRoom(t, service, artifactID, 2, carol, appendBlocks(t, "Carol's keystroke after the stamp.\n"))
		captured := make(chan error, 1)
		go func() {
			captured <- joinedWrite(service, func(ctx context.Context) error {
				_, err := service.NamedVersion(ctx, artifactID, "a version behind the settlement", model.Actor{Kind: "session", ID: "versioner"})
				return err
			})
		}()
		waitForLockWait(t, context.Background(), service.store, "%owner_lock%", captured)
		releaseCommit()
		failure.failTheWaitingCommit(t)
		testwait.Receive(t, "the failed settlement to drop the versions its commit had in flight", failing)
		failure.disarm(t)

		// The settlement is held past its drop and has not learned the failure, so the room is
		// failed here only if the commit failed it before the drop. The capture took the locks
		// the failed transaction let go and waited for those versions: it must meet the failed
		// room and store nothing of it, Carol's keystroke least of all, which the room took after
		// a stamp the store never got.
		err := testwait.Receive(t, "the version queued behind the failed settlement to answer", captured)
		if !roomFailed() {
			t.Error("the room is not failed once its settlement's failed commit dropped its versions")
		}
		if !errors.Is(err, ErrServiceUnavailable) {
			t.Errorf("the version queued behind the failed settlement answered %v, want the failed room's refusal", err)
		}
		if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "Carol's keystroke after the stamp.") {
			t.Errorf("the store holds the keystroke the room took after the failed settlement's stamp, which the store never got:\n%s", stored)
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		releaseSettlement()
		if err := testwait.Receive(t, "the settlement to answer", settled); err == nil || outcome.next != settleRoomFailed {
			t.Errorf("the settlement whose own commit failed ended as %d (%v), want it ended on the room it failed", outcome.next, err)
		}

		requireRecovered(t, service, artifactID, peer, "A paragraph repeating the first block's id.")
		resendUntilStored(t, service, artifactID, 2, carol, behind)
		if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Carol's keystroke after the stamp.") != 1 {
			t.Errorf("the stored document holds Carol's keystroke %d times, want once:\n%s",
				strings.Count(stored, "Carol's keystroke after the stamp."), stored)
		}
	})

	t.Run("a block-id backfill queued behind a settlement whose own commit fails", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		first := liveTree(t, service, artifactID).Children[0].Attrs.BlockID.Value()
		if first == "" {
			t.Fatal("the document's first block has no id to repeat")
		}
		peer := typeInRoom(t, service, artifactID, 1, bob,
			appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
		waitForLandedAppends(t, service, artifactID)
		roomFailed := watchRoomFailed(t, service, artifactID)
		cursor := residentCursor(t, service, artifactID)
		// The room's persistence worker is held in Alice's keystroke once its append has committed
		// and given everything back, so the room's later updates - the settlement's stamp, Carol's
		// keystroke and the backfill's stamp - wait behind it, and only the writers below store
		// any of them.
		gaveBack, releaseWorker := holdAppendRelease(t, service, artifactID)
		typeInRoom(t, service, artifactID, 3, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "Alice's keystroke.\n"))
		testwait.Receive(t, "the room's worker to hold Alice's committed keystroke", gaveBack)
		head := storedHead(t, service.store, artifactID)
		failure := armCommitFailure(t, service.store, artifactID)
		var atCommit <-chan struct{}
		var releaseCommit func()
		service.beforeSettleCommit, atCommit, releaseCommit = holdFirst(t, artifactID)

		state := service.lockState(artifactID)
		generation := state.roomGeneration
		service.unlockState(artifactID, state)
		var outcome settleOutcome
		settled := make(chan error, 1)
		go func() {
			outcome = service.settleRoomWithin(context.Background(), artifactID, generation, false)
			settled <- outcome.err
		}()
		// The settlement is about to commit, its stamp in the room. Carol's keystroke after that
		// stamp repeats the first block's id too, so the block-id backfill stamps it into the room
		// and queues on the document's lock the settlement holds, to store its stamp with every
		// update of the room before it (storeRepair).
		testwait.Receive(t, "the settlement to reach its commit", atCommit)
		carol := model.Actor{Kind: "user", ID: "carol"}
		behind := typeInRoom(t, service, artifactID, 2, carol,
			appendBlockWithCraftedID(t, "Carol's keystroke after the stamp.\n", first))
		var report BlockIDBackfill
		backfilled := make(chan error, 1)
		go func() {
			report = service.backfillBlockIDs(context.Background(), artifactID)
			backfilled <- report.Err
		}()
		waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", backfilled)
		releaseCommit()
		failure.failTheWaitingCommit(t)

		// The backfill took the lock the failed transaction let go and waited for the versions
		// that commit had in flight. The room it then stores from holds a stamp the store never
		// got, so it must store nothing of it: not its own stamp, and not Carol's keystroke, which
		// the room took after the settlement's stamp.
		err := testwait.Receive(t, "the backfill queued behind the failed settlement to answer", backfilled)
		failure.disarm(t)
		if !roomFailed() {
			t.Error("the room is not failed once its settlement's failed commit dropped its versions")
		}
		if !errors.Is(err, ErrServiceUnavailable) {
			t.Errorf("the backfill queued behind the failed settlement reported %+v, want the failed room's refusal", report)
		}
		if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "Carol's keystroke after the stamp.") {
			t.Errorf("the store holds the keystroke the room took after the failed settlement's stamp, which the store never got:\n%s", stored)
		}
		if stored := storedHead(t, service.store, artifactID); stored != head {
			t.Errorf("the document's head is %d once the backfill queued behind the failed settlement answered, want %d", stored, head)
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		releaseWorker()
		if err := testwait.Receive(t, "the settlement to answer", settled); err == nil || outcome.next != settleRoomFailed {
			t.Errorf("the settlement whose own commit failed ended as %d (%v), want it ended on the room it failed", outcome.next, err)
		}

		requireRecovered(t, service, artifactID, peer, "A paragraph repeating the first block's id.")
		resendUntilStored(t, service, artifactID, 2, carol, behind)
		if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Carol's keystroke after the stamp.") != 1 {
			t.Errorf("the stored document holds Carol's keystroke %d times, want once:\n%s",
				strings.Count(stored, "Carol's keystroke after the stamp."), stored)
		}
	})

	t.Run("a live write committing while its room loads", func(t *testing.T) {
		for _, commits := range []bool{true, false} {
			name := "a good commit"
			if !commits {
				name = "a failed commit"
			}
			t.Run(name, func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
				closeDocumentRoom(t, service, artifactID)
				var failure *commitFailure
				if !commits {
					failure = armCommitFailure(t, service.store, artifactID)
				}

				// The load is held where ygo has read the store and the hook that starts the
				// room's instance has not run, so the write's versions reach the load's record.
				entered, release := make(chan struct{}), make(chan struct{})
				var once, closed sync.Once
				releaseLoad := func() { closed.Do(func() { close(release) }) }
				testcleanup.Add(t, releaseLoad)
				load := service.srv.OnLoadDocument
				service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
					if room == artifactID {
						once.Do(func() {
							close(entered)
							<-release
						})
					}
					return load(ctx, room, doc)
				}
				loaded := make(chan error, 1)
				go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
				testwait.Receive(t, "the room's load to reach the window it is held in", entered)

				read := storedHead(t, service.store, artifactID)
				ctx := context.Background()
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the write's transaction: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
					t.Fatalf("lock document owner: %v", err)
				}
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
					{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
				}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
					t.Fatalf("apply the write while the room loads: %v", err)
				}
				committed := make(chan error, 1)
				go func() { committed <- ledger.commit(ctx) }()
				if !commits {
					failure.failTheWaitingCommit(t)
				}
				err = testwait.Receive(t, "the write's commit to answer", committed)
				if commits && err != nil {
					t.Fatalf("commit the write while the room loads: %v", err)
				}
				if !commits {
					if err == nil {
						t.Fatal("the write's commit answered no error, so nothing here is tested")
					}
					failure.disarm(t)
				}

				// The load's record is where the write's versions went: no instance exists yet,
				// so the commit landed them into the versions start folds in, or dropped them.
				appended, reserved := loadReservations(t, service, artifactID)
				if len(reserved) != 0 {
					t.Errorf("the load's record holds %v reserved once the commit answered, want none", reserved)
				}
				if commits && len(appended) != 1 {
					t.Errorf("the load's record holds %v landed, want the write's one version", appended)
				}
				if !commits && len(appended) != 0 {
					t.Errorf("the load's record holds %v landed after a commit that stored nothing, want none", appended)
				}

				releaseLoad()
				loadErr := testwait.Receive(t, "the room to load", loaded)
				if commits {
					if loadErr != nil {
						t.Fatalf("load the room while the write committed: %v", loadErr)
					}
					cursor := residentCursor(t, service, artifactID)
					if waiting := inFlightVersions(cursor); len(waiting) != 0 {
						t.Errorf("the room that loaded holds %v in flight, want none", waiting)
					}
					if roomBehind(t, service, artifactID) {
						t.Error("the room that loaded while this process's write committed stands behind the head")
					}
					ledger.publish()
					return
				}
				// The failed commit failed the room it wrote (Ledger.fail), which the load in
				// flight meets; the room that loads after that eviction stands at the head the
				// store holds, which the failed commit never moved.
				if err := service.awaitRoomRecovery(ctx, artifactID); err != nil {
					t.Fatalf("wait for the failed room's eviction: %v", err)
				}
				if err := service.warmLiveDocument(ctx, artifactID); err != nil {
					t.Fatalf("load the room again after the failed commit: %v", err)
				}
				cursor := residentCursor(t, service, artifactID)
				if through := cursor.heldThrough(); through != read {
					t.Errorf("the room stands at %d after a commit that stored nothing, want the head it read, %d", through, read)
				}
				requireNoFailedVersionHeld(t, cursor, read+1)
			})
		}
	})

	// The reviewer's cases, each on two processes with task A's room sync stopped: a version the
	// other process commits at the number a failed commit left free must reach task A's room.
	t.Run("another process commits at the failed version", func(t *testing.T) {
		t.Run("a catch-up applies it", func(t *testing.T) {
			pair := newProcessPair(t)
			pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "B's first paragraph.\n")
			service, artifactID := pair.taskA, pair.artifactID
			cursor := residentCursor(t, service, artifactID)
			behindAt := cursor.heldThrough()
			failure := armCommitFailure(t, pair.database, artifactID)
			window := holdBatchWindow(t, service, artifactID)
			failed, releaseFailure := watchFailedCommits(t, service, artifactID)
			releaseFailure()
			// The failed room's eviction is held, so the catch-up below reads the very cursor
			// the failed commit left behind.
			evicting, releaseEviction := holdFailedEviction(t, service, artifactID)

			typeInRoom(t, service, artifactID, 2, model.Actor{Kind: "user", ID: "alice-on-task-a"},
				appendBlocks(t, "A's paragraph.\n"))
			testwait.Receive(t, "task A's batch to read its run", window.measured)
			window.releaseMeasure()
			window.releaseCommit()
			failedAt := storedHead(t, pair.database, artifactID) + 1
			failure.failTheWaitingCommit(t)
			requireCommitFailed(t, "task A's batch's commit to fail", failed)
			failure.disarm(t)
			testwait.Receive(t, "task A's failed room to reach its eviction", evicting)
			requireNoFailedVersionHeld(t, cursor, failedAt)

			// Task B stores its own update at the number task A's failed commit left free.
			editAsBrowserPeer(t, pair.taskB, artifactID, 3, model.Actor{Kind: "user", ID: "bob-on-task-b"},
				appendBlocks(t, "B's second paragraph.\n"))
			waitForLandedAppends(t, pair.taskB, artifactID)
			if head := storedHead(t, pair.database, artifactID); head != failedAt {
				t.Fatalf("the document's head is %d, want %d: task B did not take the number the failed commit left", head, failedAt)
			}

			live := service.srv.GetDoc(artifactID)
			outcome, err := service.catchUpRoom(context.Background(), pair.database.Pool, artifactID, live)
			if err != nil || outcome != catchUpApplied {
				t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
			}
			// Rendered from the room document itself: a read through the service would wait for
			// the failed room's eviction, which this test holds (allowInject, awaitRoomRecovery).
			markdown := failedRoomMarkdown(t, live)
			for _, want := range []string{"B's first paragraph.", "B's second paragraph."} {
				if !strings.Contains(markdown, want) {
					t.Errorf("task A's room renders %q after its catch-up, want %q: the failed version hid task B's row", markdown, want)
				}
			}
			if through := cursor.heldThrough(); through != failedAt || through == behindAt {
				t.Errorf("task A's cursor stands at %d after its catch-up, want the head %d", through, failedAt)
			}
			releaseEviction()
		})

		t.Run("a version capture reads the store", func(t *testing.T) {
			pair := newProcessPair(t)
			service, artifactID := pair.taskA, pair.artifactID
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load task A's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			instance := service.instanceOf(live)
			cursor := residentCursor(t, service, artifactID)
			failure := armCommitFailure(t, pair.database, artifactID)
			// The append is held on its failure path, so its versions are still in flight while
			// task B stores its own update at that number and the capture takes the lock.
			failed, releaseFailure := watchFailedCommits(t, service, artifactID)
			failedAt := storedHead(t, pair.database, artifactID) + 1

			parked := make(chan error, 1)
			go func() {
				ctx := withRoomCursor(context.Background(), &instance.cursor)
				_, err := service.persistence.AppendParkedUpdate(ctx, artifactID, parkedUpdate(433))
				parked <- err
			}()
			failure.failTheWaitingCommit(t)
			requireCommitFailed(t, "task A's parked append to fail its commit", failed)
			failure.disarm(t)
			if waiting := inFlightVersions(cursor); len(waiting) != 1 || waiting[0] != failedAt {
				t.Fatalf("task A's cursor holds %v in flight on the failure path, want the failed version %d", waiting, failedAt)
			}

			// Task B stores its own update at the number task A's failed commit left free.
			editAsBrowserPeer(t, pair.taskB, artifactID, 3, model.Actor{Kind: "user", ID: "bob-on-task-b"},
				appendBlocks(t, "B's paragraph.\n"))
			waitForLandedAppends(t, pair.taskB, artifactID)
			if head := storedHead(t, pair.database, artifactID); head != failedAt {
				t.Fatalf("the document's head is %d, want %d: task B did not take the number the failed commit left", head, failedAt)
			}

			// The capture takes the document's lock before any catch-up of task A's room. The
			// versions in flight are dropped once it waits for them (roomCursor.resolved), or
			// once it has answered without waiting, which is what the control that counts an
			// unresolved version as held does: the version it saves is read either way.
			captured := make(chan error, 1)
			var answered atomic.Bool
			go func() {
				_, err := namedVersion(t, service, artifactID, "the capture's version",
					model.Actor{Kind: "session", ID: "versioner-a"})
				answered.Store(true)
				captured <- err
			}()
			waiters := residentCursor(t, service, artifactID)
			testwait.Eventually(t, "the version capture to wait for the in-flight version or answer without it", func() bool {
				return waiters.resolutionWaiters() > 0 || answered.Load()
			})
			releaseFailure()
			if err := testwait.Receive(t, "task A's parked append to answer", parked); err == nil {
				t.Fatal("the parked append whose commit failed answered no error")
			}
			if err := testwait.Receive(t, "the version capture to answer", captured); err != nil {
				t.Fatalf("name a version while the failed versions were dropped: %v", err)
			}
			markdown, at := latestVersionOf(t, pair.database, artifactID)
			if !strings.Contains(markdown, "B's paragraph.") {
				t.Errorf("the saved version = %q at %d, want task B's paragraph, which the store holds at %d", markdown, at, failedAt)
			}
			requireNoFailedVersionHeld(t, cursor, failedAt)
		})

		t.Run("a live write whose commit fails", func(t *testing.T) {
			pair := newProcessPair(t)
			pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "B's first paragraph.\n")
			service, artifactID := pair.taskA, pair.artifactID
			cursor := residentCursor(t, service, artifactID)
			failure := armCommitFailure(t, pair.database, artifactID)
			evicting, releaseEviction := holdFailedEviction(t, service, artifactID)
			failedAt := storedHead(t, pair.database, artifactID) + 1

			written := make(chan error, 1)
			go func() {
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{
					{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
				}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
				written <- err
			}()
			failure.failTheWaitingCommit(t)
			if err := testwait.Receive(t, "the live write to answer", written); err == nil {
				t.Fatal("the live write whose commit failed answered no error")
			}
			failure.disarm(t)
			testwait.Receive(t, "task A's failed room to reach its eviction", evicting)
			requireNoFailedVersionHeld(t, cursor, failedAt)

			editAsBrowserPeer(t, pair.taskB, artifactID, 3, model.Actor{Kind: "user", ID: "bob-on-task-b"},
				appendBlocks(t, "B's second paragraph.\n"))
			waitForLandedAppends(t, pair.taskB, artifactID)
			if head := storedHead(t, pair.database, artifactID); head != failedAt {
				t.Fatalf("the document's head is %d, want %d: task B did not take the number the failed commit left", head, failedAt)
			}

			live := service.srv.GetDoc(artifactID)
			outcome, err := service.catchUpRoom(context.Background(), pair.database.Pool, artifactID, live)
			if err != nil || outcome != catchUpApplied {
				t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
			}
			markdown := failedRoomMarkdown(t, live)
			for _, want := range []string{"B's first paragraph.", "B's second paragraph."} {
				if !strings.Contains(markdown, want) {
					t.Errorf("task A's room renders %q after its catch-up, want %q: the failed version hid task B's row", markdown, want)
				}
			}
			releaseEviction()
		})
	})
}
