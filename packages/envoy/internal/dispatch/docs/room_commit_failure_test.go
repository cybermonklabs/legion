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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type commitFailure struct {
	database   *store.Store
	artifactID string
	holder     *pgxpool.Conn
	holderPID  uint32
	freed      sync.Once
}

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

func inFlightVersions(cursor *roomCursor) []int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return slices.Clone(cursor.inFlight)
}

func loadReservations(t *testing.T, service *Service, room string) (appended, reserved []int64) {
	t.Helper()
	value, ok := service.roomLoads.Load(room)
	if !ok {
		t.Fatal("the room has no load record")
	}
	load := value.(*roomLoad)
	load.mu.Lock()
	defer load.mu.Unlock()
	for _, reservation := range load.reservations {
		if !reservation.resolved {
			for _, version := range reservation.versions {
				reserved = append(reserved, int64(version))
			}
		} else if reservation.stored {
			for _, version := range reservation.versions {
				appended = append(appended, int64(version))
			}
		}
	}
	return appended, reserved
}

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

func holdFailedEviction(t *testing.T, service *Service, room string) (evicting <-chan struct{}, release func()) {
	t.Helper()
	service.beforeFailedEviction, evicting, release = holdFirst(t, room)
	return evicting, release
}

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

func holdAppendRelease(t *testing.T, service *Service, room string) (gaveBack <-chan struct{}, release func()) {
	t.Helper()
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no release of its own", service.persistence)
	}
	appends.afterAppendRelease, gaveBack, release = holdFirst(t, room)
	return gaveBack, release
}

func holdFailedSettlement(t *testing.T, service *Service, room string) (failing <-chan struct{}, release func()) {
	t.Helper()
	service.afterSettleCommitFailed, failing, release = holdFirst(t, room)
	return failing, release
}

func requireCommitFailed(t *testing.T, what string, failed <-chan error) {
	t.Helper()
	if cause := testwait.Receive(t, what, failed); cause == nil || !strings.Contains(cause.Error(), "the test fails this commit") {
		t.Fatalf("the append took its failure path for %v, not for the commit failure the test armed", cause)
	}
}

func requireInFlightOnFailurePath(t *testing.T, cursor *roomCursor, version int64) {
	t.Helper()
	if waiting := inFlightVersions(cursor); !slices.Equal(waiting, []int64{version}) {
		t.Errorf("the room's cursor holds %v in flight on the append's failure path, want the failed version %d", waiting, version)
	}
}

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
		window.releaseCommit()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the batch's commit to fail", failed)
		failure.disarm(t)

		waitForResolutionWaiters(t, service, artifactID, 1, written)
		requireInFlightOnFailurePath(t, cursor, head+1)
		releaseFailure()
		testwait.Receive(t, "the failed batch to give back what it held", gaveBack)
		if !roomFailed() {
			t.Error("the room is not failed once its failed batch dropped its version, so the joined write woke to a room standing where the store may not")
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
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
			service.handOffParked(artifactID)
			service.parkedAppends.Wait()
		}()
		failure.failTheWaitingCommit(t)
		requireCommitFailed(t, "the parked append's commit to fail", failed)
		failure.disarm(t)
		requireInFlightOnFailurePath(t, cursor, head+1)
		releaseFailure()
		testwait.Receive(t, "the store of the parked bytes to return", stored)
		requireNoFailedVersionHeld(t, cursor, head+1)
		if !roomFailed() {
			t.Error("the room whose parked append failed is not failed by the append's caller (storeParkedEntry)")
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

		if err == nil || outcome.next != settleRoomFailed {
			t.Errorf("the settlement whose own commit failed ended as %d (%v), want it ended on the room it failed", outcome.next, err)
		}
		requireNoFailedVersionHeld(t, cursor, head+1)
		if !roomFailed() {
			t.Error("the room whose settlement's commit failed is not failed")
		}
		requireRecovered(t, service, artifactID, peer, "A paragraph repeating the first block's id.")
	})

	for _, commit := range []struct {
		name   string
		unsent bool
	}{
		{name: "a version queued behind a settlement whose own commit fails"},
		{name: "a version queued behind a settlement whose before-commit step fails", unsent: true},
	} {
		t.Run(commit.name, func(t *testing.T) {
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
			head := storedHead(t, service.store, artifactID)
			var failure *commitFailure
			settleCtx := context.Background()
			stepFailure := errors.New("the settlement's before-commit step failed")
			if commit.unsent {
				settleCtx = store.WithBeforeCommit(settleCtx, func(context.Context, pgx.Tx) error { return stepFailure })
			} else {
				failure = armCommitFailure(t, service.store, artifactID)
			}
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
				outcome = service.settleRoomWithin(settleCtx, artifactID, generation, false)
				settled <- outcome.err
			}()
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
			if failure != nil {
				failure.failTheWaitingCommit(t)
			}
			testwait.Receive(t, "the failed settlement to drop the versions its commit had in flight", failing)
			if failure != nil {
				failure.disarm(t)
			}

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
			} else if commit.unsent && !errors.Is(err, stepFailure) {
				t.Errorf("the settlement answered %v, want its before-commit step's failure", err)
			}

			requireRecovered(t, service, artifactID, peer, "A paragraph repeating the first block's id.")
			resendUntilStored(t, service, artifactID, 2, carol, behind)
			if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Carol's keystroke after the stamp.") != 1 {
				t.Errorf("the stored document holds Carol's keystroke %d times, want once:\n%s",
					strings.Count(stored, "Carol's keystroke after the stamp."), stored)
			}
		})
	}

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
				go func() { committed <- ledger.writes.Commit(ctx) }()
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
			gaveBack, releaseBatch := holdAppendRelease(t, service, artifactID)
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
			testwait.Receive(t, "task A's failed batch to give back what it held", gaveBack)
			releaseBatch()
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

			editAsBrowserPeer(t, pair.taskB, artifactID, 3, model.Actor{Kind: "user", ID: "bob-on-task-b"},
				appendBlocks(t, "B's paragraph.\n"))
			waitForLandedAppends(t, pair.taskB, artifactID)
			if head := storedHead(t, pair.database, artifactID); head != failedAt {
				t.Fatalf("the document's head is %d, want %d: task B did not take the number the failed commit left", head, failedAt)
			}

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

const queuedMark = "bobs-mark"

func typeMarkedParagraph(t *testing.T, service *Service, artifactID string, blockID pmdoc.Attr[string]) {
	t.Helper()
	bob := model.Actor{Kind: "user", ID: "bob"}
	typed, err := pmdoc.Parse("Bob's paragraph.\n")
	if err != nil {
		t.Fatalf("parse the browser's paragraph: %v", err)
	}
	paragraph := typed.Children[0]
	paragraph.Attrs.BlockID = blockID
	paragraph.Children[0].Marks = []pmdoc.Mark{MarkSpec{Kind: MarkComment, ID: queuedMark, By: bob}.pmMark()}
	typeInRoom(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, paragraph)
		return tree
	})
}

func storedProofTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	tree, err := readPersistedProofTree(t, context.Background(), service.store, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	return tree
}

func beginRefusedStamp(t *testing.T, service *Service, artifactID string) (commit func() error) {
	t.Helper()
	typeMarkedParagraph(t, service, artifactID, pmdoc.Attr[string]{})
	waitForLandedAppends(t, service, artifactID)
	if pmdoc.BlockIDRepairCount(storedProofTree(t, service, artifactID)) == 0 {
		t.Fatal("the browser's paragraph has a block id, so the settlement gives none and nothing here is tested")
	}
	var atCommit <-chan struct{}
	var release func()
	service.beforeSettleCommit, atCommit, release = holdFirst(t, artifactID)
	refuse := func(context.Context, pgx.Tx) error { return errors.New("a step refused the transaction") }
	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	settled := make(chan error, 1)
	go func() {
		settled <- service.settleRoomWithin(store.WithFenceStep(context.Background(), refuse), artifactID, generation, false).err
	}()
	testwait.Receive(t, "the settlement to reach its commit", atCommit)
	return func() error {
		release()
		return <-settled
	}
}

func holdBrowserParagraph(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
	typeMarkedParagraph(t, service, artifactID, pmdoc.Some("bobs-paragraph"))
	testwait.Eventually(t, "the browser's edit to be handed to the room's persistence and held there", func() bool {
		return !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
}

func beginFailingFlush(t *testing.T, service *Service, artifactID string, write func(ctx context.Context) error) (commit func() error) {
	t.Helper()
	holdBrowserParagraph(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	joined, ledger := service.Join(ctx, refusedCommitTx{Tx: tx})
	testcleanup.Add(t, func() {
		ledger.Discard()
		_ = tx.Rollback(context.Background())
	})
	if err := write(joined); err != nil {
		t.Fatalf("make the write: %v", err)
	}
	if flush := ledger.flushFor(artifactID); flush == nil || len(flush.versions) == 0 {
		t.Fatal("the write stored no edit of the room with its own, so nothing here is tested")
	}
	return func() error { return ledger.Commit(ctx) }
}

func requireStoredAnchor(t *testing.T, service *Service, artifactID string, anchored Anchored) {
	t.Helper()
	stored := anchored.BlockID == ""
	pmdoc.Walk(storedProofTree(t, service, artifactID), func(node *pmdoc.Node) bool {
		stored = stored || node.ID() == anchored.BlockID
		return !stored
	})
	if !stored {
		t.Errorf("the request anchored to block %q, which the store does not hold", anchored.BlockID)
	}
}

// Postgres lets go of a document's lock as a transaction rolls back, before its commit has answered,
// so a request that waits for the lock goes on while the failed commit is still being handled. The
// room can hold what the commit did not store: the block ids a settlement gave, and the browser's
// edits that a version or an edit stored with its own. The commit fails the room before it lets go
// of the room's state, so the request is refused, and no comment, ask or version keeps a block id
// that the store does not hold. Each case holds the failed commit right after it let go
// (afterCommitFailed) until the request answered or waits for the versions the commit had in flight,
// and the failed room before its eviction (holdFailedEviction). Behind an edit a request waits for
// the edit to end (awaitLiveWriter), so there it goes on only once that hold ends.
func TestARequestQueuedBehindAFailedCommitFindsItsRoomFailed(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, place := range []struct {
		name  string
		edits bool
		begin func(t *testing.T, service *Service, artifactID string) (commit func() error)
	}{
		{name: "a settlement that gave a block id", begin: beginRefusedStamp},
		{name: "a version that stored a browser's edit", begin: func(t *testing.T, service *Service, artifactID string) func() error {
			return beginFailingFlush(t, service, artifactID, func(ctx context.Context) error {
				_, err := service.NamedVersion(ctx, artifactID, "the failing version", agent)
				return err
			})
		}},
		{name: "an edit", edits: true, begin: func(t *testing.T, service *Service, artifactID string) func() error {
			return beginFailingFlush(t, service, artifactID, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
					{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
				}, agent, nil)
				return err
			})
		}},
	} {
		for _, request := range []struct {
			name string
			make func(ctx context.Context, service *Service, artifactID string) (anchored Anchored, err error)
		}{
			{name: "a named version", make: func(ctx context.Context, service *Service, artifactID string) (Anchored, error) {
				_, err := service.NamedVersion(ctx, artifactID, "behind the failed commit", agent)
				return Anchored{}, err
			}},
			{name: "an anchor to a mark the document holds", make: func(ctx context.Context, service *Service, artifactID string) (Anchored, error) {
				anchored, err := service.VerifyMark(ctx, artifactID, MarkComment, queuedMark)
				if err != nil {
					return Anchored{}, err
				}
				if err := service.JoinWrite(ctx, artifactID); err != nil {
					return Anchored{}, err
				}
				_, err = service.SnapshotVersion(ctx, artifactID, agent)
				return anchored, err
			}},
		} {
			t.Run(place.name+"/"+request.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				service.hooks = newTestHooks()
				seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
				if err := service.warmLiveDocument(ctx, artifactID); err != nil {
					t.Fatalf("load the room: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
				commit := place.begin(t, service, artifactID)
				cursor := residentCursor(t, service, artifactID)
				saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)
				_, reload := holdFailedEviction(t, service, artifactID)
				var letGo <-chan struct{}
				var goOn func()
				service.afterCommitFailed, letGo, goOn = holdFirst(t, artifactID)

				var anchored Anchored
				answered := make(chan error, 1)
				go func() {
					answered <- joinedWrite(service, func(ctx context.Context) (err error) {
						anchored, err = request.make(ctx, service, artifactID)
						return err
					})
				}()
				waitForLockWait(t, ctx, service.store, "%owner_lock%", answered)
				ended := make(chan error, 1)
				go func() { ended <- commit() }()
				testwait.Receive(t, "the failed commit to let go of the room's state", letGo)
				if service.roomFailure(artifactID) == nil {
					t.Error("the room is not failed once its failed commit let go of its state")
				}
				if !place.edits {
					testwait.Eventually(t, "the queued request to answer or to wait for the failed commit's versions", func() bool {
						return len(answered) > 0 || cursor.resolutionWaiters() > 0
					})
				}
				goOn()

				err := testwait.Receive(t, "the queued request to answer", answered)
				if !errors.Is(err, ErrServiceUnavailable) {
					t.Errorf("the queued request answered %v, want the failed room's refusal", err)
				}
				if err == nil {
					requireStoredAnchor(t, service, artifactID, anchored)
				}
				if err := testwait.Receive(t, "the failed commit to answer", ended); err == nil {
					t.Error("the commit answered no error, so nothing here is tested")
				}
				if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
					t.Errorf("the document is at version %d and update %d, want %d and %d as before the failed commit", number, stored, saved, head)
				}
				reload()
			})
		}
	}
}

// The browser's own append takes only the document's lock, so it can fail the room while a request
// that holds the owner's lock is between its read of the document and its flush. The failed append
// leaves the queue with its edit unstored, so the flush finds nothing to store and only the room's
// failure tells the request that it read an edit the store does not hold.
func TestARequestThatReadItsRoomBeforeTheRoomFailedIsRefused(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, request := range []struct {
		name string
		make func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error)
	}{
		{name: "a named version", make: func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error) {
			lastRead()
			_, err := service.NamedVersion(ctx, artifactID, "read before the failure", agent)
			return Anchored{}, err
		}},
		{name: "an anchor to a mark the document holds", make: func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error) {
			anchored, err := service.VerifyMark(ctx, artifactID, MarkComment, queuedMark)
			if err != nil {
				return Anchored{}, err
			}
			if err := service.JoinWrite(ctx, artifactID); err != nil {
				return Anchored{}, err
			}
			lastRead()
			_, err = service.SnapshotVersion(ctx, artifactID, agent)
			return anchored, err
		}},
	} {
		t.Run(request.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			service.safeDeleteHooks = &safedeletehooks.Switches{}
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			holdBrowserParagraph(t, service, artifactID)
			saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)
			_, reload := holdFailedEviction(t, service, artifactID)
			hook, read, goOn := holdFirst(t, artifactID)

			var anchored Anchored
			answered := make(chan error, 1)
			go func() {
				answered <- joinedWrite(service, func(ctx context.Context) (err error) {
					anchored, err = request.make(ctx, service, artifactID, func() { service.commitHooks.beforeReadPointDrain.Store(&hook) })
					return err
				})
			}()
			testwait.Receive(t, "the request to read the document", read)
			service.safeDeleteHooks.Set(safedeletehooks.Settings{FailNextAppend: artifactID})
			service.hooks.releaseFlushHold(artifactID)
			testwait.Eventually(t, "the browser's append to fail and leave the queue", func() bool { return !service.hasDurableAppend(artifactID) })
			if service.roomFailure(artifactID) == nil {
				t.Fatal("the failed append left the room open, so nothing here is tested")
			}
			goOn()

			err := testwait.Receive(t, "the request to answer", answered)
			if !errors.Is(err, ErrServiceUnavailable) {
				t.Errorf("the request answered %v, want the failed room's refusal", err)
			}
			if err == nil {
				requireStoredAnchor(t, service, artifactID, anchored)
			}
			if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
				t.Errorf("the document is at version %d and update %d, want %d and %d as before the failed append", number, stored, saved, head)
			}
			reload()
		})
	}
}

// A close copies each document of its issue under that document's lock before it flushes the first
// one, so it can hold its copy of one document while it waits for the lock of the next. A browser's
// save that waits for the first document's lock can fail in that time. Its edit is then in the
// close's copy, in no stored history and in no queue.
func TestACloseThatCopiedADocumentBeforeItsSaveFailedStoresNoLostText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	documents := []string{artifactID, createIssueDocument(t, service.store, 1, "# Second")}
	slices.Sort(documents)
	copied, awaited := documents[0], documents[1]
	for _, document := range documents {
		seedServiceText(t, service, document, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(ctx, document); err != nil {
			t.Fatalf("load the room of document %s: %v", document, err)
		}
		waitForLandedAppends(t, service, document)
	}
	saved := savedVersion(t, service.store, copied)
	editAsBrowserPeer(t, service, copied, 1, model.Actor{Kind: "user", ID: "alice"}, replaceRun("First.", "First, stored in no version."))
	waitForLandedAppends(t, service, copied)
	if repairs := pmdoc.BlockIDRepairCount(storedProofTree(t, service, copied)); repairs != 0 {
		t.Fatalf("%d blocks of the document have no id, so the close changes the document and nothing here is tested", repairs)
	}
	if err := service.HoldRoomPersistenceUntilFlush(copied, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(copied) })
	const lost = "Second, lost with its save."
	typeInRoom(t, service, copied, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Second.", lost))
	testwait.Eventually(t, "the browser's edit to be handed to the room's persistence and held there", func() bool {
		return !service.hasPendingUpdates(copied) && service.hasDurableAppend(copied)
	})
	head := storedHead(t, service.store, copied)
	_, reload := holdFailedEviction(t, service, copied)
	defer reload()

	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the next document's lock: %v", err)
	}
	free := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	testcleanup.Add(t, free)
	if err := lockDocumentRoom(ctx, holder, awaited); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		closed <- joinedWrite(service, func(ctx context.Context) error { return service.PrepareIssueClose(ctx, "DOC-1", nil) })
	}()
	waitForLockWait(t, ctx, service.store, "%pg_advisory_xact_lock(hashtext%", closed)

	service.hooks.releaseFlushHold(copied)
	testwait.Until(t, "the save to wait for the document's lock and lose its connection there", func() (int, bool) {
		var ended int
		if err := service.store.Pool.QueryRow(ctx, `
			select count(*) filter (where pg_terminate_backend(pid)) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 1
				and database = (select oid from pg_database where datname = current_database())
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, copied).Scan(&ended); err != nil {
			t.Fatalf("end the save's connection: %v", err)
		}
		return ended, ended == 1
	})
	testwait.Eventually(t, "the save to fail its room and its edit to leave the queue", func() bool {
		return service.roomFailure(copied) != nil && !service.hasDurableAppend(copied)
	})
	free()

	if err := testwait.Receive(t, "the close to answer", closed); !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("the close answered %v, want the failed room's refusal", err)
	}
	for number, markdown := range savedVersionsOf(t, service, copied) {
		if strings.Contains(markdown, lost) {
			t.Errorf("version %d holds %q, which no stored history of the document holds", number, lost)
		}
	}
	if number, stored := savedVersion(t, service.store, copied), storedHead(t, service.store, copied); number != saved || stored != head {
		t.Errorf("the document is at version %d and update %d, want %d and %d as before the close", number, stored, saved, head)
	}
}
