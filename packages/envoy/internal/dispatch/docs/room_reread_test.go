package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const lostSignalBound = 15 * time.Second

type lostSignalRig struct {
	processPair
	clock  *clocktest.Fake
	notes  catchUpNotes
	dials  atomic.Int32
	fence  string
	fenced chan struct{}
}

var legacySignalChannels = []string{documentHeadChannel, documentChangedChannel, issueOpenChangedChannel, documentRemovedChannel}

func (rig *lostSignalRig) runTaskARoomSync(t *testing.T) {
	t.Helper()
	hub := newListenerHub(rig.taskA)
	dial := hub.Dial
	hub.Dial = func(ctx context.Context) (*pgx.Conn, error) {
		rig.dials.Add(1)
		return dial(ctx)
	}
	rs := newRoomSync(rig.taskA)
	relay := rs.awareness
	rs.awareness = func(ctx context.Context, payload string) {
		if payload == rig.fence {
			rig.fenced <- struct{}{}
			return
		}
		relay(ctx, payload)
	}
	listening, _ := startRoomSync(t, hub, rs)
	testwait.Receive(t, "task A's room sync to listen", listening)
}

func awaitRereadIdle(t *testing.T, service *Service) {
	t.Helper()
	for _, what := range []string{
		"the process to take a reread asked for after its listener connected",
		"the process to end that reread and take the next",
	} {
		service.Reread()
		testwait.Eventually(t, what, func() bool { return len(service.roomReread.asked) == 0 })
	}
}

func passBoundUntil(t *testing.T, fake *clocktest.Fake, committed time.Time, what string, reached func() (string, bool)) {
	t.Helper()
	bound := committed.Add(lostSignalBound)
	testwait.Until(t, fmt.Sprintf("%s within %s of the commit", what, lostSignalBound), func() (string, bool) {
		fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].After(bound) {
				return now, false
			}
			return armed[0], true
		})
		reading, holds := reached()
		return fmt.Sprintf("%s after the commit, %s", fake.Now().Sub(committed), reading), holds
	})
}

type lostChange struct {
	name       string
	before     func(t *testing.T, rig *lostSignalRig)
	ready      func(t *testing.T, rig *lostSignalRig)
	commit     func(t *testing.T, rig *lostSignalRig) error
	lands      bool
	closesRoom bool
	grants     string
}

var lostChanges = []lostChange{
	{name: "browser append", lands: true, commit: func(t *testing.T, rig *lostSignalRig) error {
		bob := rig.openReader(t, rig.serverB, "bob")
		editAsBrowser(t, rig.taskB, rig.artifactID, bob, "First.\n\nSecond.\n\nBob types on the other process.\n")
		return nil
	}},
	{name: "HTTP write", commit: func(_ *testing.T, rig *lostSignalRig) error { return writeAgentParagraph(rig.taskB, rig.artifactID) }},
	{name: "settlement append",
		ready: func(t *testing.T, rig *lostSignalRig) {
			rig.openReader(t, rig.serverB, "bob")
			editLiveTree(t, rig.taskB, rig.artifactID, appendUnidentifiedBlocks(t, "A paragraph with no block id."))
			waitForLandedAppends(t, rig.taskB, rig.artifactID)
			rig.taskA.catchUps.catchUp(context.Background(), rig.artifactID)
			if roomBehind(t, rig.taskA, rig.artifactID) {
				t.Fatal("task A's room is behind before the settlement, so the settlement's append is not what it misses")
			}
		},
		commit: func(t *testing.T, rig *lostSignalRig) error {
			settleCurrentGeneration(t, rig.taskB, rig.artifactID)
			return nil
		}},
	{name: "prune", closesRoom: true, grants: "read-write",
		before: func(t *testing.T, rig *lostSignalRig) { agentWritesParagraph(t, rig, rig.taskA) },
		commit: func(t *testing.T, rig *lostSignalRig) error {
			takeQueryOwner(t, rig.taskB, rig.artifactID)
			target := persistence.Version(storedHead(t, rig.database, rig.artifactID) - 1)
			return rig.taskB.persistence.PruneAfter(testwait.Context(t), rig.artifactID, target, nil)
		}},
	{name: "rebuild", closesRoom: true, grants: "read-write", commit: func(t *testing.T, rig *lostSignalRig) error {
		takeQueryOwner(t, rig.taskB, rig.artifactID)
		seed := rebuiltSeed(t, "Rebuilt on the other process.\n")
		return rig.commitOnTaskB(func(ctx context.Context, tx pgx.Tx) error {
			if err := lockDocumentRoom(ctx, tx, rig.artifactID); err != nil {
				return err
			}
			claim, err := rig.taskB.roomOwners.Judge(ctx, tx, rig.artifactID)
			if err != nil {
				return err
			}
			stored, err := readHistoryHead(ctx, tx, rig.artifactID)
			if err != nil {
				return err
			}
			_, err = rig.taskB.persistence.RebuildTx(ctx, tx, rig.artifactID, persistence.Version(stored.head), stored.generation, seed, claim)
			return err
		})
	}},
	{name: "removal", closesRoom: true, commit: func(_ *testing.T, rig *lostSignalRig) error {
		return rig.removeOnTaskB(
			`delete from artifact_versions where artifact_id = $1`,
			`delete from doc_updates where artifact_id = $1`,
			`delete from doc_snapshots where artifact_id = $1`,
			`delete from doc_checkpoints where artifact_id = $1`,
			`delete from artifacts where id = $1`,
		)
	}},
	{name: "deletion", closesRoom: true, commit: func(_ *testing.T, rig *lostSignalRig) error {
		return rig.removeOnTaskB(`
			insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1, now(), '{"kind":"user","id":"alice"}', 1)`)
	}},
	{name: "retirement", closesRoom: true, commit: func(_ *testing.T, rig *lostSignalRig) error { return rig.retireOnTaskB() }},
	{name: "close", closesRoom: true, grants: "readonly", commit: func(_ *testing.T, rig *lostSignalRig) error {
		return rig.setIssueClosedOnTaskB(true)
	}},
	{name: "reopen", closesRoom: true, grants: "read-write",
		before: func(t *testing.T, rig *lostSignalRig) { writeIssueClosed(t, rig.database, "DOC-1", true) },
		commit: func(_ *testing.T, rig *lostSignalRig) error { return rig.setIssueClosedOnTaskB(false) }},
}

func lostChangeNamed(t *testing.T, name string) lostChange {
	t.Helper()
	at := slices.IndexFunc(lostChanges, func(change lostChange) bool { return change.name == name })
	if at < 0 {
		t.Fatalf("no change of a document's stored state is named %q", name)
	}
	return lostChanges[at]
}

func writeAgentParagraph(service *Service, artifactID string) error {
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "An agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
	return err
}

func agentWritesParagraph(t *testing.T, rig *lostSignalRig, service *Service) {
	t.Helper()
	if err := writeAgentParagraph(service, rig.artifactID); err != nil {
		t.Fatalf("an agent's write: %v", err)
	}
}

func (rig *lostSignalRig) commitOnTaskB(change func(ctx context.Context, tx pgx.Tx) error) error {
	return joinedWrite(rig.taskB, func(ctx context.Context) error { return change(ctx, ledgerFrom(ctx).tx) })
}

func (rig *lostSignalRig) removeOnTaskB(statements ...string) error {
	ctx := context.Background()
	tx, err := rig.taskB.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
		return err
	}
	if err := LockDocumentRoom(ctx, tx, rig.artifactID); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, rig.artifactID); err != nil {
			return err
		}
	}
	signals, err := AnnounceDocumentRemoved(ctx, tx, rig.artifactID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rig.taskB.PublishRoomSignals(signals)
	return nil
}

func (rig *lostSignalRig) retireOnTaskB() error {
	return rig.commitOnTaskB(func(ctx context.Context, tx pgx.Tx) error {
		_, err := RetireDocument(ctx, tx, events.NewBroker(), rig.artifactID, model.Actor{Kind: "user", ID: "bob"}, "The test retires it.")
		return err
	})
}

func (rig *lostSignalRig) setIssueClosedOnTaskB(closed bool) error {
	return rig.commitOnTaskB(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set closed_at = case when $2 then now() end where key = $1`, "DOC-1", closed)
		ledgerFrom(ctx).IssueOpenChanged("DOC-1")
		return err
	})
}

func (rig *lostSignalRig) apply(t *testing.T, change lostChange) {
	t.Helper()
	if err := change.commit(t, rig); err != nil {
		t.Fatalf("commit the %s on task B: %v", change.name, err)
	}
	if change.lands {
		waitForLandedAppends(t, rig.taskB, rig.artifactID)
	}
}

type watchedRoom struct {
	alice   *docstest.Peer
	room    *crdt.Doc
	reached func() (string, bool)
}

func (rig *lostSignalRig) watchRoom(t *testing.T, change lostChange) watchedRoom {
	t.Helper()
	if change.before != nil {
		change.before(t, rig)
	}
	watched := watchedRoom{alice: rig.openReader(t, rig.serverA, "alice")}
	waitForCatchUpsIdle(t, rig.taskA, rig.artifactID)
	awaitCatchUpLane(t, rig.taskA)
	awaitRereadIdle(t, rig.taskA)
	if change.ready != nil {
		change.ready(t, rig)
	}
	watched.room = rig.taskA.srv.GetDoc(rig.artifactID)
	watched.reached = func() (string, bool) {
		if change.closesRoom {
			held := rig.taskA.srv.GetDoc(rig.artifactID) == watched.room
			return fmt.Sprintf("task A holds the room it had before the change: %t", held), !held
		}
		behind := roomBehind(t, rig.taskA, rig.artifactID)
		return fmt.Sprintf("task A's room behind the stored head: %t", behind), !behind
	}
	return watched
}

func (rig *lostSignalRig) requireStoredState(t *testing.T, change lostChange, watched watchedRoom) {
	t.Helper()
	if change.closesRoom {
		requireEnds(t, watched.alice, change.name)
		if change.grants != "" {
			connectWithScope(t, rig.serverA.URL, rig.artifactID, "alice", change.grants, storedMarkdown(t, rig.database, rig.artifactID))
		}
		return
	}
	if err := watched.alice.AwaitText(t, peerMarkdown, storedMarkdown(t, rig.database, rig.artifactID)); err != nil {
		t.Fatalf("alice's browser on task A never showed the stored text: %v", err)
	}
	if rig.taskA.srv.GetDoc(rig.artifactID) != watched.room {
		t.Fatal("task A's room was replaced rather than caught up")
	}
}

func (rig *lostSignalRig) lose(t *testing.T, change lostChange) (watched watchedRoom, committed time.Time) {
	t.Helper()
	watched, committed = rig.watchRoom(t, change), rig.clock.Now()
	rig.apply(t, change)
	if err := rig.taskB.roomSyncSender.Notify(testwait.Context(t), documentAwarenessChannel, rig.fence); err != nil {
		t.Fatalf("notify task A after the change: %v", err)
	}
	testwait.Receive(t, "task A's listener to hear what was sent after the change's signal", rig.fenced)
	awaitCatchUpLane(t, rig.taskA)
	if heard := countNotes(rig.notes.decided, rig.artifactID); heard != 0 {
		t.Fatalf("task A heard %d head signals, want them lost", heard)
	}
	if reading, reached := watched.reached(); reached {
		t.Fatalf("with the signal lost and no time passed, %s: nothing here is tested", reading)
	}
	return watched, committed
}

func (rig *lostSignalRig) requireOneDial(t *testing.T) {
	t.Helper()
	if dials := rig.dials.Load(); dials != 1 {
		t.Fatalf("task A's listener dialed %d times, want once: a reconnect rereads on its own", dials)
	}
}

func (rig *lostSignalRig) tapTaskB(t *testing.T) (published func() []roombus.Signal) {
	t.Helper()
	pattern, err := envoybus.RoomPattern("*", string(roombus.KindSignal))
	if err != nil {
		t.Fatalf("name the signals of every document: %v", err)
	}
	heard := docstest.NewSignalRecorder()
	rooms := newBusRooms(t, rig.busServer.URL(), "tap")
	if _, err := rooms.Subscribe(pattern, envoybus.QueueBound{Messages: roomWorkLimit, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		if err := heard.Publish(message.Subject, message.Data); err != nil {
			t.Error(err)
		}
	}, nil); err != nil {
		t.Fatalf("tap the room bus: %v", err)
	}
	fence := func() roombus.Signal {
		signal := roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead}
		rig.taskB.roomBus.PublishSignal(signal)
		return signal
	}
	testwait.Eventually(t, "the tap to hear task B's signals", func() bool {
		fence()
		return len(heard.Signals()) > 0
	})
	return func() []roombus.Signal {
		t.Helper()
		return slices.DeleteFunc(heard.TakeBefore(t, fence()), func(signal roombus.Signal) bool {
			return signal.Sender != rig.taskB.processID
		})
	}
}

func refuseCommits(t *testing.T, database *store.Store) (refused func() (int64, bool), allow func()) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create sequence refused_commits;
		create function refuse_commit() returns trigger language plpgsql as $$
		begin
			perform nextval('refused_commits');
			raise exception 'the test refuses this commit';
		end $$;
		create constraint trigger refuse_commit after insert or update of generation, head, removed on doc_room_state
			deferrable initially deferred for each row execute function refuse_commit();
		create constraint trigger refuse_commit after insert on artifact_retirements
			deferrable initially deferred for each row execute function refuse_commit();
		create constraint trigger refuse_commit after update of closed_at on issues
			deferrable initially deferred for each row execute function refuse_commit()
	`); err != nil {
		t.Fatalf("refuse every commit of a room's stored state: %v", err)
	}
	refused = func() (count int64, some bool) {
		if err := database.Pool.QueryRow(testwait.Context(t),
			`select case when is_called then last_value else 0 end from refused_commits`).Scan(&count); err != nil {
			t.Fatalf("count the refused commits: %v", err)
		}
		return count, count > 0
	}
	return refused, func() {
		if _, err := database.Pool.Exec(context.Background(), `drop function refuse_commit() cascade`); err != nil {
			t.Errorf("accept commits again: %v", err)
		}
	}
}

func ownerReading(t *testing.T, rig *lostSignalRig, want string) func() (string, bool) {
	return func() (string, bool) {
		standing, err := roomowner.Read(testwait.Context(t), rig.database.Pool, rig.artifactID)
		if err != nil {
			t.Fatalf("read the document's owner: %v", err)
		}
		return fmt.Sprintf("the document's owner is %q, want %q", standing.Owner, want), standing.Owner == want
	}
}

func takeFromOwner(t *testing.T, owner *Service, artifactID string) {
	t.Helper()
	testwait.Eventually(t, "the process to own the document whose room it holds", func() bool {
		return owner.roomOwners.Owns(artifactID)
	})
	if _, err := owner.store.Pool.Exec(testwait.Context(t), `
		update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1
	`, artifactID); err != nil {
		t.Fatalf("take the document from its owner: %v", err)
	}
}

func duringTheNextLoad(t *testing.T, service *Service, artifactID string, change func()) (changed *atomic.Bool) {
	t.Helper()
	if err := service.Evict(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("close the room: %v", err)
	}
	changed = &atomic.Bool{}
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && !changed.Swap(true) {
			change()
		}
	}
	return changed
}

func TestARoomsLoadRecordsAnIssueThatClosedDuringIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstanceOnClock(t, database, nil, clocktest.New(time.Now()))
	seedServiceText(t, service, artifactID, "before\n")
	closed := duringTheNextLoad(t, service, artifactID, func() { writeIssueClosed(t, database, "DOC-1", true) })
	state := service.lockState(artifactID)
	state.recordIssueLocked(issueRead{open: true, at: time.Now()})
	service.unlockState(artifactID, state)
	service.roomReread.start()

	if err := service.warmLiveDocument(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if !closed.Load() {
		t.Fatal("the load never passed its own read of the issue, so nothing here is tested")
	}
	requireRecordClosed(t, service, artifactID)
}

func socketReading(peer *docstest.Peer) func() (string, bool) {
	return func() (string, bool) {
		select {
		case <-peer.Ended:
			return "the browser's socket ended", true
		default:
			return "the browser's socket is open", false
		}
	}
}

type roomLockRetries struct {
	mu          sync.Mutex
	beforeBound map[*pgx.Conn]bool
	rooms       map[string]bool
}

func (r *roomLockRetries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if data.SQL == `select set_config('lock_timeout', $1, true)` {
		r.beforeBound[conn] = data.Args[0] == "1280ms"
	} else if r.beforeBound[conn] && len(data.Args) == 1 {
		if room, ok := data.Args[0].(string); ok {
			if _, held := r.rooms[room]; held {
				r.rooms[room] = true
			}
		}
	}
	return ctx
}

func (r *roomLockRetries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roomLockRetries) nearBound() (rooms int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, retried := range r.rooms {
		if retried {
			rooms++
		}
	}
	return rooms
}

func TestAnUnlockedRoomClosesWhileMoreThanEightRoomsRetryLocksAtTheirBound(t *testing.T) {
	t.Parallel()
	const heldRooms = 80
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	ids := createDocuments(t, database, heldRooms+1)
	held, closing := ids[:heldRooms], ids[heldRooms]
	createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = 'DOC-2' where id = $1`, closing); err != nil {
		t.Fatalf("move the closing document to an issue of its own: %v", err)
	}
	retries := &roomLockRetries{beforeBound: map[*pgx.Conn]bool{}, rooms: map[string]bool{}}
	for _, room := range held {
		retries.rooms[room] = false
	}
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, retries))
	holdRoomsResident(t, service)
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	for _, room := range held {
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load the room of document %s: %v", room, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from unnest($1::uuid[]) id
	`, held); err != nil {
		t.Fatalf("mark the held documents deleted: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the deleted documents' issue: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the deleted documents' issue: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.roomReread.work.Run(poolguard.WithTransactionTracking(ctx))
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the room work to stop after cancellation", done)
	})
	for _, room := range held {
		service.roomReread.put(roomWorkKey{room: room}, roomWork{removed: true})
	}
	testwait.Until(t, "every held room to start its last turn before the two-second ones", func() (int, bool) {
		rooms := retries.nearBound()
		return rooms, rooms == heldRooms
	})

	markDocumentDeleted(t, database, "DOC-2", closing)
	committed := time.Now()
	deadline := time.NewTimer(lostSignalBound)
	defer deadline.Stop()
	service.roomReread.put(roomWorkKey{room: closing}, roomWork{removed: true})
	select {
	case <-alice.Ended:
		t.Logf("the unlocked room's browser socket ended %s after its deletion committed", time.Since(committed))
	case <-deadline.C:
		t.Fatalf("the unlocked room's browser socket stayed open for %s behind %d retrying rooms", lostSignalBound, heldRooms)
	case <-ctx.Done():
		t.Fatalf("the unlocked room's close ended with the test context: %v", ctx.Err())
	}
	for _, room := range held {
		if service.srv.GetDoc(room) == nil {
			t.Fatalf("the held room of %s closed before its issue lock was released", room)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the deleted documents' issue: %v", err)
	}
	testwait.Eventually(t, "every held room to close after its issue lock is released", func() bool {
		return !slices.ContainsFunc(held, func(room string) bool { return service.srv.GetDoc(room) != nil })
	})
}

func TestARoomLockWaitGrowsAfterTimeoutsAndKeepsABound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	room := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the room: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := lockDocumentRoom(ctx, holder, room); err != nil {
		t.Fatalf("hold the room's lock: %v", err)
	}
	waits, finished := make(chan time.Duration, 1), make(chan error, 1)
	done := make(chan struct{})
	held := false
	go func() {
		defer close(done)
		finished <- service.roomReread.underLock(ctx, func(tx pgx.Tx) error {
			var milliseconds int64
			if err := tx.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&milliseconds); err != nil {
				return err
			}
			select {
			case waits <- time.Duration(milliseconds) * time.Millisecond:
			case <-ctx.Done():
				return ctx.Err()
			}
			return lockDocumentRoom(ctx, tx, room)
		}, func(pgx.Tx) error {
			held = true
			return nil
		})
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
	var previous time.Duration
	for attempt := 0; ; attempt++ {
		wait := testwait.Receive(t, "the next lock attempt after the previous one timed out", waits)
		if wait <= 0 || wait > 3*time.Second {
			t.Fatalf("lock attempt %d waits %s, want a positive wait bounded by a few seconds", attempt+1, wait)
		}
		if previous == wait {
			if wait < time.Second {
				t.Fatalf("lock attempts still give up after %s; repeated timeouts must allow a longer turn", wait)
			}
			break
		}
		if wait < previous {
			t.Fatalf("a lock timeout shortened the next turn from %s to %s", previous, wait)
		}
		previous = wait
		if attempt == 9 {
			t.Fatal("the lock wait kept growing rather than reaching a bound")
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the transaction holding the room: %v", err)
	}
	if err := testwait.Receive(t, "the room work to acquire its lock after the holder ends", finished); err != nil {
		t.Fatalf("wait for the room lock: %v", err)
	}
	if !held {
		t.Fatal("the room work returned without running while it held the lock")
	}
}

type failFirstRead struct {
	statement string
	failed    chan struct{}
	done      atomic.Bool
}

func (f *failFirstRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != f.statement || f.done.Swap(true) {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	close(f.failed)
	return ended
}

func (f *failFirstRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func rereadRooms(t *testing.T, service *Service) {
	t.Helper()
	ctx, started := poolguard.WithTransactionTracking(context.Background()), time.Now()
	rooms, err := service.readCurrentRooms(ctx, service.store.Pool, service.currentRoomNames())
	if err != nil {
		t.Errorf("reread the process's rooms: %v", err)
	}
	for _, room := range rooms {
		if work, due := service.roomWorkOf(room, started); due {
			service.roomReread.perform(ctx, roomWorkKey{room: room.Room}, work)
		}
	}
}
