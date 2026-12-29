package docs

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func setRoomFaults(t *testing.T, service *Service, settings roombus.FaultSettings) {
	t.Helper()
	if service.roomFaults == nil {
		faults, err := roombus.NewFaults(roombus.FaultSettings{})
		if err != nil {
			t.Fatalf("give the process room faults: %v", err)
		}
		service.roomFaults = faults
	}
	if err := service.SetRoomFaults(settings); err != nil {
		t.Fatalf("set the room faults %+v: %v", settings, err)
	}
}

func (rig *lostSignalRig) switchRereadOn(t *testing.T) {
	t.Helper()
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{DropLegacy: legacySignalChannels})
}

func newLostSignalRig(t *testing.T, prepare ...func(rig *lostSignalRig)) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{clock: clocktest.New(time.Now()), fence: uuid.NewString(), fenced: make(chan struct{}, 1)}
	rig.processPair = seededProcessPair(t, "First.\n\nSecond.\n", nil, rig.clock, true)
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{RereadOff: true, DropLegacy: legacySignalChannels})
	settleCurrentGeneration(t, rig.taskA, rig.artifactID)
	rig.notes = watchCatchUps(t, rig.taskA)
	for _, change := range prepare {
		change(rig)
	}
	rig.runTaskARoomSync(t)
	return rig
}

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

func newLiveSignalRig(t *testing.T) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{processPair: newBusProcessPair(t)}
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{
		RereadOff: true, DropLegacy: legacySignalChannels, DropReceived: []roombus.Kind{roombus.KindRelay},
	})
	return rig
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
	commit     func(t *testing.T, rig *lostSignalRig)
	closesRoom bool
	grants     string
	unsignaled bool
}

var lostChanges = []lostChange{
	{name: "browser append", commit: func(t *testing.T, rig *lostSignalRig) {
		bob := rig.openReader(t, rig.serverB, "bob")
		editAsBrowser(t, rig.taskB, rig.artifactID, bob, "First.\n\nSecond.\n\nBob types on the other process.\n")
		waitForLandedAppends(t, rig.taskB, rig.artifactID)
	}},
	{name: "HTTP write", commit: func(t *testing.T, rig *lostSignalRig) { agentWritesParagraph(t, rig, rig.taskB) }},
	{name: "settlement append", commit: func(t *testing.T, rig *lostSignalRig) {
		rig.openReader(t, rig.serverB, "bob")
		editLiveTree(t, rig.taskB, rig.artifactID, appendUnidentifiedBlocks(t, "A paragraph with no block id."))
		waitForLandedAppends(t, rig.taskB, rig.artifactID)
		rig.taskA.catchUps.catchUp(context.Background(), rig.artifactID)
		if roomBehind(t, rig.taskA, rig.artifactID) {
			t.Fatal("task A's room is behind before the settlement, so the settlement's append is not what it misses")
		}
		settleCurrentGeneration(t, rig.taskB, rig.artifactID)
	}},
	{name: "prune", closesRoom: true, grants: "read-write",
		before: func(t *testing.T, rig *lostSignalRig) { agentWritesParagraph(t, rig, rig.taskA) },
		commit: func(t *testing.T, rig *lostSignalRig) {
			takeQueryOwner(t, rig.taskB, rig.artifactID)
			target := persistence.Version(storedHead(t, rig.database, rig.artifactID) - 1)
			if err := rig.taskB.persistence.PruneAfter(testwait.Context(t), rig.artifactID, target, nil); err != nil {
				t.Fatalf("prune the document to version %d: %v", target, err)
			}
		}},
	{name: "rebuild", closesRoom: true, grants: "read-write", commit: func(t *testing.T, rig *lostSignalRig) {
		takeQueryOwner(t, rig.taskB, rig.artifactID)
		seed := rebuiltSeed(t, "Rebuilt on the other process.\n")
		rig.commitOnTaskB(t, func(ctx context.Context, tx pgx.Tx) error {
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
	{name: "removal", closesRoom: true, commit: func(t *testing.T, rig *lostSignalRig) {
		rig.commitOnTaskB(t, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, rig.artifactID); err != nil {
				return err
			}
			_, err := AnnounceDocumentRemoved(ctx, tx, rig.artifactID)
			return err
		})
	}},
	{name: "deletion", closesRoom: true, unsignaled: true, commit: func(t *testing.T, rig *lostSignalRig) {
		markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
	}},
	{name: "retirement", closesRoom: true, commit: func(t *testing.T, rig *lostSignalRig) {
		rig.commitOnTaskB(t, func(ctx context.Context, tx pgx.Tx) error {
			_, err := RetireDocument(ctx, tx, rig.artifactID, model.Actor{Kind: "user", ID: "bob"}, "The test retires it.")
			return err
		})
	}},
	{name: "close", closesRoom: true, grants: "readonly", commit: func(t *testing.T, rig *lostSignalRig) {
		rig.setIssueClosedOnTaskB(t, true)
	}},
	{name: "reopen", closesRoom: true, grants: "read-write",
		before: func(t *testing.T, rig *lostSignalRig) { writeIssueClosed(t, rig.database, "DOC-1", true) },
		commit: func(t *testing.T, rig *lostSignalRig) { rig.setIssueClosedOnTaskB(t, false) }},
}

func agentWritesParagraph(t *testing.T, rig *lostSignalRig, service *Service) {
	t.Helper()
	if _, err := joinedApplyOps(service, rig.artifactID, []model.EditOp{
		{Op: "insert", Markdown: "An agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's write: %v", err)
	}
}

func (rig *lostSignalRig) commitOnTaskB(t *testing.T, change func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := joinedWrite(rig.taskB, func(ctx context.Context) error { return change(ctx, ledgerFrom(ctx).tx) }); err != nil {
		t.Fatalf("commit the change on task B: %v", err)
	}
}

func (rig *lostSignalRig) setIssueClosedOnTaskB(t *testing.T, closed bool) {
	t.Helper()
	rig.commitOnTaskB(t, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set closed_at = case when $2 then now() end where key = $1`, "DOC-1", closed)
		ledgerFrom(ctx).IssueOpenChanged("DOC-1")
		return err
	})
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
	change.commit(t, rig)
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

func TestALostSignalIsReread(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newLostSignalRig(t)
			watched, committed := rig.lose(t, change)
			rig.switchRereadOn(t)
			head := storedHead(t, rig.database, rig.artifactID)
			passBoundUntil(t, rig.clock, committed, "task A to reach the stored state", watched.reached)
			rig.requireOneDial(t)
			rig.requireStoredState(t, change, watched)
			if after := storedHead(t, rig.database, rig.artifactID); after != head {
				t.Fatalf("the stored head moved from %d to %d: another write, not the reread, may have reached the room", head, after)
			}
		})
		t.Run(change.name+" with the reread off", func(t *testing.T) {
			t.Parallel()
			rig := newLostSignalRig(t)
			watched, committed := rig.lose(t, change)
			next := committed.Add(2 * roomRereadInterval)
			passBoundUntil(t, rig.clock, committed, "task A to end one interval of its reread", func() (string, bool) {
				armed := rig.clock.Armed()
				return fmt.Sprintf("task A's timers are due at %v", armed), slices.ContainsFunc(armed, next.Equal)
			})
			rig.clock.Set(committed.Add(lostSignalBound))
			awaitCatchUpLane(t, rig.taskA)
			if reading, reached := watched.reached(); reached {
				t.Fatalf("%s after the commit with the reread off, %s: something else reached the stored state", lostSignalBound, reading)
			}
			rig.requireOneDial(t)
		})
		if change.unsignaled {
			continue
		}
		t.Run(change.name+" live", func(t *testing.T) {
			t.Parallel()
			rig := newLiveSignalRig(t)
			watched := rig.watchRoom(t, change)
			change.commit(t, rig)
			testwait.Until(t, "the signal alone to bring task A to the stored state", watched.reached)
			rig.requireStoredState(t, change, watched)
		})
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

func TestTheRereadOwnsTheDocumentsOfOpenRooms(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	agentWritesParagraph(t, rig, rig.taskA)
	rig.taskA.compactions.pause(testwait.Context(t))()
	if reading, free := ownerReading(t, rig, "")(); !free {
		t.Fatalf("before any reread %s", reading)
	}

	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to own the document whose room it holds", ownerReading(t, rig, rig.taskA.processID))
	testwait.Eventually(t, "task A to queue a compaction of the document it took", func() bool {
		queue := rig.taskA.compactions
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return queue.rooms[rig.artifactID] != nil
	})

	takeFromOwner(t, rig.taskA, rig.artifactID)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to take the document again", ownerReading(t, rig, rig.taskA.processID))

	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to give up the document with no room", ownerReading(t, rig, ""))
}

func TestARoomsLoadTakesItsDocumentAlone(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	other := createIssueDocument(t, rig.database, 2, "# Second")
	seedServiceText(t, rig.taskA, other, "Another document.\n")
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	for _, room := range []string{rig.artifactID, other} {
		if err := rig.taskA.warmLiveDocument(testwait.Context(t), room); err != nil {
			t.Fatalf("load task A's room of %s: %v", room, err)
		}
		testwait.Eventually(t, "task A to take the document whose room it loaded, with the reread off", func() bool {
			return rig.taskA.roomOwners.Owns(room)
		})
	}
	if reading, kept := ownerReading(t, rig, rig.taskA.processID)(); !kept {
		t.Fatalf("after another room's load %s", reading)
	}
}

func closeIssueDuringTheNextLoad(t *testing.T, service *Service, artifactID string) (closed *atomic.Bool) {
	t.Helper()
	if err := service.Evict(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("close the room: %v", err)
	}
	closed = &atomic.Bool{}
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && !closed.Swap(true) {
			writeIssueClosed(t, service.store, "DOC-1", true)
		}
	}
	return closed
}

func TestARoomsLoadRecordsAnIssueThatClosedDuringIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstanceOnClock(t, database, nil, clocktest.New(time.Now()))
	seedServiceText(t, service, artifactID, "before\n")
	closed := closeIssueDuringTheNextLoad(t, service, artifactID)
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

func TestASocketAdmittedBeforeItsRoomsLoadSawTheCloseEnds(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	closed := closeIssueDuringTheNextLoad(t, rig.taskA, rig.artifactID)
	dialed := testwait.Receive(t, "alice's dial to return", connectBrowserAsync(rig.serverA.URL, rig.artifactID, "alice"))
	if dialed.err == nil {
		testcleanup.Add(t, dialed.peer.Close)
		requireEnds(t, &docstest.Peer{Peer: dialed.peer}, "the issue closed as her room loaded, with the signal lost and the reread off")
	}
	if !closed.Load() {
		t.Fatal("the load never passed its own read of the issue, so nothing here is tested")
	}
	connectWithScope(t, rig.serverA.URL, rig.artifactID, "alice", "readonly", storedMarkdown(t, rig.database, rig.artifactID))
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

func TestASilentOwnerHoldsUpNoReread(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{}, 1)
	rig := newLostSignalRig(t, func(rig *lostSignalRig) {
		rig.taskA.roomOwners = roomowner.New(rig.taskA.processID, func(ctx context.Context, _ string) error {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		})
	})
	if _, err := rig.database.Pool.Exec(testwait.Context(t), `
		update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1
	`, rig.artifactID, uuid.NewString()); err != nil {
		t.Fatalf("give the document to another process: %v", err)
	}
	alice := rig.openReader(t, rig.serverA, "alice")
	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to ask the silent owner", func() (string, bool) {
		return fmt.Sprintf("task A asked: %t", len(asked) > 0), len(asked) > 0
	})

	committed := rig.clock.Now()
	writeIssueClosed(t, rig.database, "DOC-1", true)
	passBoundUntil(t, rig.clock, committed, "alice's writing socket to end while the owner stays silent", socketReading(alice))
}

func TestARereadOfUnchangedRoomsQueuesNothing(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	rig.openReader(t, rig.serverA, "alice")
	requireDue := func(want bool, when string) {
		t.Helper()
		started := time.Now()
		rooms, err := rig.taskA.readCurrentRooms(testwait.Context(t), rig.database.Pool, rig.taskA.currentRoomNames())
		if err != nil || len(rooms) != 1 {
			t.Fatalf("%s: read %d rooms: %v, want task A's one room", when, len(rooms), err)
		}
		if work, due := rig.taskA.roomWorkOf(rooms[0], started); due != want {
			t.Fatalf("%s: the reread queues %+v: %t, want %t", when, work, due, want)
		}
	}
	requireDue(false, "with the room at the stored head and its issue open")
	agentWritesParagraph(t, rig, rig.taskB)
	requireDue(true, "after another process's write")
	rig.taskA.catchUps.catchUp(context.Background(), rig.artifactID)
	requireDue(false, "after the catch-up")
	writeIssueClosed(t, rig.database, "DOC-1", true)
	requireDue(true, "after the issue closed")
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

func TestAWakeWhoseReadFailedIsReread(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	failing := &failFirstRead{statement: issueDocumentsStatement, failed: make(chan struct{})}
	service, server := newTestServiceInstanceOnClock(t, storetest.TracedStore(t, database, failing), nil, fake)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	seedServiceText(t, service, artifactID, "before\n")
	runRoomSync(t, newRoomSync(service))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	awaitRereadIdle(t, service)

	committed := fake.Now()
	writeIssueClosed(t, database, "DOC-1", true)
	testwait.Receive(t, "the wake's read of the closed issue to fail", failing.failed)
	setRoomFaults(t, service, roombus.FaultSettings{})
	passBoundUntil(t, fake, committed, "alice's writing socket to end", socketReading(alice))
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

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
