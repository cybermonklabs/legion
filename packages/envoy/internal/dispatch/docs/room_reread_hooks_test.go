//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type lostSignalRig struct {
	processPair
	clock *clocktest.Fake
	notes catchUpNotes
	dials atomic.Int32
}

func (rig *lostSignalRig) runTaskARoomSync(t *testing.T) {
	t.Helper()
	hub := newListenerHub(rig.taskA)
	dial := hub.Dial
	hub.Dial = func(ctx context.Context) (*pgx.Conn, error) {
		rig.dials.Add(1)
		return dial(ctx)
	}
	listening, _ := startRoomSync(t, hub, newRoomSync(rig.taskA))
	testwait.Receive(t, "task A's room sync to listen", listening)
	awaitSignals(t, rig.taskA)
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
		_, err := RetireDocument(ctx, tx, rig.artifactID, model.Actor{Kind: "user", ID: "bob"}, "The test retires it.")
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
	signalWireOf(rig.database).Fence(t, rig.taskB.roomBus)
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

func lostChangeNamed(t *testing.T, name string) lostChange {
	t.Helper()
	at := slices.IndexFunc(lostChanges, func(change lostChange) bool { return change.name == name })
	if at < 0 {
		t.Fatalf("no change of a document's stored state is named %q", name)
	}
	return lostChanges[at]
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
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindSignal}})
}

func newLostSignalRig(t *testing.T, prepare ...func(rig *lostSignalRig)) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{clock: clocktest.New(time.Now())}
	rig.processPair = seededProcessPair(t, "First.\n\nSecond.\n", nil, rig.clock, true)
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindSignal}})
	settleCurrentGeneration(t, rig.taskA, rig.artifactID)
	rig.notes = watchCatchUps(t, rig.taskA)
	for _, change := range prepare {
		change(rig)
	}
	rig.runTaskARoomSync(t)
	return rig
}

func newLiveSignalRig(t *testing.T) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{processPair: newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindRelay}})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})}
	return rig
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
			t.Logf("lost %s reached the stored state %s after commit", change.name, rig.clock.Now().Sub(committed))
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
			observedAt := lostSignalBound + time.Second
			rig.clock.Set(committed.Add(observedAt))
			awaitCatchUpLane(t, rig.taskA)
			if reading, reached := watched.reached(); reached {
				t.Fatalf("%s after the commit with the reread off, %s: something else reached the stored state", observedAt, reading)
			}
			rig.requireOneDial(t)
			t.Logf("lost %s stayed stale with reread off for %s after commit", change.name, observedAt)
		})
		t.Run(change.name+" live", func(t *testing.T) {
			t.Parallel()
			rig := newLiveSignalRig(t)
			watched := rig.watchRoom(t, change)
			committed := time.Now()
			rig.apply(t, change)
			testwait.Until(t, "the signal alone to bring task A to the stored state", watched.reached)
			rig.requireStoredState(t, change, watched)
			t.Logf("live %s reached the stored state %s after the change", change.name, time.Since(committed))
		})
	}
	t.Run("close with the bus cut", func(t *testing.T) {
		t.Parallel()
		change := lostChangeNamed(t, "close")
		busServer, url := testnats.Start(t)
		rooms := newBusRooms(t, url, "process-a")
		rig := newLostSignalRig(t, func(rig *lostSignalRig) {
			rig.taskA.roomBus = roombus.New(roombus.Over(rooms), rig.taskA.processID, roombus.Options{Faults: rig.taskA.roomFaults})
		})
		other := roombus.New(roombus.Over(rooms), "another process", roombus.Options{})
		testwait.Eventually(t, "task A to receive on its room bus", func() bool {
			return other.Probe(testwait.Context(t), rig.taskA.processID) == nil
		})
		busServer.Stop(t)
		testwait.Eventually(t, "task A to lose its room bus", func() bool { return !rooms.Connected() })

		watched, _ := rig.lose(t, change)
		rig.switchRereadOn(t)
		busServer.Start(t)
		testwait.Until(t, "task A to reach the stored state once its bus is back, with no interval passed", watched.reached)
		rig.requireOneDial(t)
		rig.requireStoredState(t, change, watched)
	})
}

func TestAChangeThatRollsBackReachesNoRoom(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newLiveSignalRig(t)
			published := rig.tapTaskB(t)
			watched := rig.watchRoom(t, change)
			published()
			head := storedHead(t, rig.database, rig.artifactID)
			refused, allow := refuseCommits(t, rig.database)
			defer allow()

			err := change.commit(t, rig)
			testwait.Until(t, "the database to refuse the change's commit", refused)
			if change.lands {
				_ = rig.taskB.waitForDurableAppends(testwait.Context(t), rig.artifactID)
			}
			if signals := published(); len(signals) != 0 {
				t.Fatalf("the change that rolled back (%v) published %+v, want nothing", err, signals)
			}
			if after := storedHead(t, rig.database, rig.artifactID); after != head {
				t.Fatalf("the stored head moved from %d to %d, so the change did not roll back", head, after)
			}
			if rig.taskA.srv.GetDoc(rig.artifactID) != watched.room {
				t.Fatal("task A closed its room for a change that rolled back")
			}
			if reading, ended := socketReading(watched.alice)(); ended {
				t.Fatalf("after a change that rolled back %s", reading)
			}
			if err := watched.alice.AwaitText(t, peerMarkdown, storedMarkdown(t, rig.database, rig.artifactID)); err != nil {
				t.Fatalf("alice's browser no longer shows the stored text: %v", err)
			}
		})
	}
}

func TestARestoredDocumentWhoseRowStillSaysRemovedIsReread(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	marked, err := rig.database.Pool.Exec(testwait.Context(t), `
		update doc_room_state set removed = true, removed_at = now() where artifact_id = $1
	`, rig.artifactID)
	if err != nil || marked.RowsAffected() != 1 {
		t.Fatalf("mark the standing document's row removed: %v (%d rows)", err, marked.RowsAffected())
	}
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	change := lostChangeNamed(t, "close")
	watched, committed := rig.lose(t, change)
	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, committed, "task A to reach the stored state of a document that stands", watched.reached)
	rig.requireStoredState(t, change, watched)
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

func TestASocketAdmittedBeforeItsRoomsLoadSawTheCloseEnds(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	closed := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() { writeIssueClosed(t, rig.database, "DOC-1", true) })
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

func TestASocketWhoseDocumentGoesDuringItsRoomsLoadIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"removal", "deletion", "retirement"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			change := lostChangeNamed(t, name)
			rig := newLostSignalRig(t)
			gone := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() {
				if err := change.commit(t, rig); err != nil {
					t.Errorf("commit the %s on task B: %v", name, err)
				}
			})
			dialed := testwait.Receive(t, "alice's dial to return", connectBrowserAsync(rig.serverA.URL, rig.artifactID, "alice"))
			if !gone.Load() {
				t.Fatal("the load never passed its own checks of the document, so nothing here is tested")
			}
			if dialed.err == nil {
				testcleanup.Add(t, dialed.peer.Close)
				t.Fatalf("task A admitted alice's browser to a document whose %s its room's load could read", name)
			}
			if rig.taskA.srv.GetDoc(rig.artifactID) != nil {
				t.Fatal("task A holds a room of the document once it refused the browser")
			}
		})
	}
}

func newRereadWorkRig(t *testing.T) (rig *lostSignalRig, awaitWork func(work string)) {
	t.Helper()
	const caughtUp = math.MaxInt64
	worked := make(chan struct{}, 1)
	rig = newLostSignalRig(t, func(rig *lostSignalRig) {
		reread := rig.taskA.roomReread
		reread.work = roomwork.New(roomWorkLimit, mergeRoomWork, func(ctx context.Context, key roomWorkKey, work roomWork) {
			reread.perform(ctx, key, work)
			if work.head == caughtUp {
				worked <- struct{}{}
			}
		})
	})
	return rig, func(work string) {
		t.Helper()
		rig.taskA.roomReread.put(roomWorkKey{room: rig.artifactID}, roomWork{head: caughtUp})
		testwait.Receive(t, "the reread to end "+work, worked)
	}
}

func (rig *lostSignalRig) oweSettlement(t *testing.T) {
	t.Helper()
	if err := rig.commitOnTaskB(func(ctx context.Context, tx pgx.Tx) error {
		return markSettlementPending(ctx, tx, []string{rig.artifactID}, nil, false, true, nil, false)
	}); err != nil {
		t.Fatalf("mark the document as one that owes its settlement: %v", err)
	}
}

func (rig *lostSignalRig) settleOnTaskA(t *testing.T) settleOutcome {
	t.Helper()
	state := rig.taskA.lockState(rig.artifactID)
	generation := state.roomGeneration
	rig.taskA.unlockState(rig.artifactID, state)
	return rig.taskA.settleRoomWithin(testwait.Context(t), rig.artifactID, generation, true)
}

func TestARetiredDocumentSettlesInTheRoomItsSettlementLoads(t *testing.T) {
	t.Parallel()
	rig, awaitRereadWork := newRereadWorkRig(t)
	if err := rig.retireOnTaskB(); err != nil {
		t.Fatalf("retire the document on task B: %v", err)
	}
	rig.oweSettlement(t)
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close the room: %v", err)
	}
	rig.taskA.afterSettleWarm = func(string) { awaitRereadWork("the work that the load gave it") }
	if err := rig.taskA.settleOwedNow(testwait.Context(t), rig.artifactID, &settlementWait{left: issueSettleBudget}); err != nil {
		t.Fatalf("settle the retired document: %v", err)
	}
	requireNoPendingSettlement(t, rig.taskA, rig.artifactID, "after the settlement of the retired document")
}

func TestAPageCannotStayInTheRoomThatAGoneDocumentsSettlementLoads(t *testing.T) {
	t.Parallel()
	for _, page := range []struct {
		name, change   string
		goneOnceLoaded bool
		joinsLate      bool
	}{
		{name: "retired", change: "retirement"},
		{name: "deleted as it settles", change: "deletion", goneOnceLoaded: true},
		{name: "removed as it settles", change: "removal", goneOnceLoaded: true},
		{name: "retired, and the page joins once it settled", change: "retirement", joinsLate: true},
	} {
		t.Run(page.name, func(t *testing.T) {
			t.Parallel()
			change := lostChangeNamed(t, page.change)
			admitted, join := make(chan struct{}), make(chan struct{})
			admit, letJoin := sync.OnceFunc(func() { close(admitted) }), sync.OnceFunc(func() { close(join) })
			rig := newLostSignalRig(t, func(rig *lostSignalRig) {
				authorize := rig.taskA.srv.Authorize
				rig.taskA.srv.Authorize = func(r *http.Request) (websocket.ConnectionConfig, bool) {
					config, ok := authorize(r)
					admit()
					<-join
					return config, ok
				}
			})
			testcleanup.Add(t, letJoin)
			if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
				t.Fatalf("close the room: %v", err)
			}
			rig.oweSettlement(t)
			dialing := connectBrowserAsync(rig.serverA.URL, rig.artifactID, "alice")
			testwait.Receive(t, "alice's page to pass its last check of the document", admitted)
			goes := func() {
				if err := change.commit(t, rig); err != nil {
					t.Errorf("commit the %s on task B: %v", page.change, err)
				}
			}
			if !page.goneOnceLoaded {
				goes()
			}
			var alice dialedBrowser
			rig.taskA.afterSettleWarm = func(string) {
				if page.goneOnceLoaded {
					goes()
				}
				if !page.joinsLate {
					letJoin()
					alice = testwait.Receive(t, "alice's page to join the room that the settlement loaded", dialing)
				}
			}

			if outcome := rig.settleOnTaskA(t); outcome.next != settleEnded || outcome.err != nil {
				t.Fatalf("the settlement ended with next %v and error %v, want it to end well", outcome.next, outcome.err)
			}

			if page.joinsLate {
				letJoin()
				alice = testwait.Receive(t, "alice's page to be answered", dialing)
			} else if alice.peer == nil {
				t.Fatalf("alice's page never joined the room, so nothing here is tested: %v", alice.err)
			}
			if alice.peer != nil {
				testcleanup.Add(t, alice.peer.Close)
				requireEnds(t, &docstest.Peer{Peer: alice.peer}, page.change+", with the signal lost and the reread off")
			}
			testwait.Eventually(t, "task A to close the room, with the signal lost and the reread off", func() bool {
				return rig.taskA.srv.GetDoc(rig.artifactID) == nil
			})
		})
	}
}

func TestASettlementOfARetiredDocumentThatFailsKeepsItsRoomForItsRetry(t *testing.T) {
	t.Parallel()
	rig, awaitRereadWork := newRereadWorkRig(t)
	rig.oweSettlement(t)
	if err := rig.retireOnTaskB(); err != nil {
		t.Fatalf("retire the document on task B: %v", err)
	}
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close the room: %v", err)
	}
	rig.taskA.beforeSettleCommit = func(string) {
		var ended int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where pg_terminate_backend(pid)) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and state = 'idle in transaction'
		`).Scan(&ended); err != nil || ended != 1 {
			t.Errorf("end the settlement's connection before its commit: %d ended, %v", ended, err)
		}
	}

	outcome := rig.settleOnTaskA(t)
	rig.taskA.followUpSettlement(rig.artifactID, outcome)

	if outcome.next != settleRetry {
		t.Fatalf("the settlement ended with next %v and error %v, want one that tries again", outcome.next, outcome.err)
	}
	awaitRereadWork("the work that the settlement gave it")
	if rig.taskA.srv.GetDoc(rig.artifactID) == nil {
		t.Fatal("task A closed the room of a settlement that tries again")
	}
	state := rig.taskA.lockState(rig.artifactID)
	armed := rig.taskA.isSettleTimerArmed(state.settle)
	rig.taskA.unlockState(rig.artifactID, state)
	if !armed {
		t.Fatal("the settlement that tries again has no timer")
	}
}

func TestARoomThatNoSocketLoadsAsItsDocumentRetiresCloses(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	retired := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() {
		if err := rig.retireOnTaskB(); err != nil {
			t.Errorf("retire the document on task B: %v", err)
		}
	})
	if err := rig.taskA.warmLiveDocument(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("load the room of a document that retires during it: %v", err)
	}
	if !retired.Load() {
		t.Fatal("the load never passed its own checks of the document, so nothing here is tested")
	}
	testwait.Eventually(t, "task A to close the room it loaded, with the signal lost and the reread off", func() bool {
		return rig.taskA.srv.GetDoc(rig.artifactID) == nil
	})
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

func limitRooms(service *Service, limit int64) {
	service.roomSlots.limit = limit
	service.roomReread = newRoomReread(service)
}

type longSettlements struct {
	work    roomWork
	waiting func() (string, bool)
	end     func()
}

func TestOneRereadServesEveryRoomWhileEightLongSettlementsRun(t *testing.T) {
	t.Parallel()
	const settlements = 8
	for _, test := range []struct {
		name   string
		behind int
		hold   func(t *testing.T, service *Service, holder pgx.Tx, rooms []string) longSettlements
	}{
		{name: "eight read-only changes wait and more rooms are behind than the queue holds", behind: roomWorkLimit + 128,
			hold: func(t *testing.T, service *Service, holder pgx.Tx, rooms []string) longSettlements {
				t.Helper()
				storeIssueClosed(t, service.store, "DOC-2", true)
				var mu sync.Mutex
				waits := map[string]bool{}
				service.awaitingSettlement = func(room string) {
					mu.Lock()
					defer mu.Unlock()
					waits[room] = true
				}
				ends := make([]func(), len(rooms))
				for index, room := range rooms {
					settles := &settlement{over: make(chan struct{})}
					state := service.lockState(room)
					state.settling++
					state.settlementRunning = settles
					service.unlockState(room, state)
					ends[index] = sync.OnceFunc(func() {
						state.mu.Lock()
						state.settling--
						state.settlementRunning = nil
						service.unlockState(room, state)
						close(settles.over)
					})
					testcleanup.Add(t, ends[index])
					if err := lockDocumentRoom(context.Background(), holder, room); err != nil {
						t.Fatalf("hold document %s as its settlement does: %v", room, err)
					}
				}
				return longSettlements{
					work: roomWork{read: issueRead{at: time.Now()}},
					waiting: func() (string, bool) {
						mu.Lock()
						defer mu.Unlock()
						return fmt.Sprintf("%d rooms wait for their settlement", len(waits)), len(waits) == len(rooms)
					},
					end: func() {
						for _, end := range ends {
							end()
						}
					},
				}
			}},
		{name: "eight removals wait", behind: 1,
			hold: func(t *testing.T, service *Service, holder pgx.Tx, rooms []string) longSettlements {
				t.Helper()
				for _, room := range rooms {
					markDocumentDeleted(t, service.store, "DOC-2", room)
				}
				if err := store.LockOwner(context.Background(), holder, store.IssueOwner("DOC-2")); err != nil {
					t.Fatalf("hold the documents' issue as a settlement does: %v", err)
				}
				return longSettlements{
					work: roomWork{removed: true},
					waiting: func() (string, bool) {
						inLine, inMemory := service.store.Pool.WritersWaitingForTest()
						return fmt.Sprintf("%d removals are in Postgres's line and %d wait in memory", inLine, inMemory),
							inLine == 1 && inMemory == len(rooms)-1
					},
					end: func() {},
				}
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := clocktest.New(time.Now())
			database := storetest.Open(t)
			ids := createDocuments(t, database, settlements+2+test.behind)
			held, closed, removed, behind := ids[:settlements], ids[settlements], ids[settlements+1], ids[settlements+2:]
			createIssueDocument(t, database, 2, "")
			createIssueDocument(t, database, 3, "")
			if _, err := database.Pool.Exec(ctx, `
				update artifacts set issue_key = case when id = $2::uuid then 'DOC-3' else 'DOC-2' end
				where id = any($1::uuid[]) or id = $2::uuid
			`, held, closed); err != nil {
				t.Fatalf("move the held and the closing documents to issues of their own: %v", err)
			}
			statements := &storetest.StatementRecorder{}
			deps := testServiceDeps(storetest.TracedStore(t, database, statements))
			deps.TestHooks, deps.Settle, deps.Clock = true, time.Hour, fake
			service := newSeamService(t, deps)
			server := newTestServer(t, service)
			service.roomSlots.limit = 2 * roomWorkLimit * roomCharge(1<<10)
			service.roomReread.work = roomwork.New(roomWorkLimit, mergeRoomWork, service.roomReread.perform)
			holdRoomsResident(t, service)
			setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
			alice := connectWithScope(t, server.URL, closed, "alice", "read-write", "Room cap probe.\n")
			var loading sync.WaitGroup
			for rooms := range slices.Chunk(ids, len(ids)/16+1) {
				loading.Go(func() {
					for _, room := range rooms {
						if err := service.warmLiveDocument(ctx, room); err != nil {
							t.Errorf("load the room of document %s: %v", room, err)
						}
					}
				})
			}
			testwait.Returns(t, "the rooms to load", loading.Wait)
			if t.Failed() {
				t.FailNow()
			}
			runRoomSync(t, newRoomSync(service))
			awaitRereadIdle(t, service)

			settlement, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the settlements' transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = settlement.Rollback(ctx) })
			if err := storetest.LetSitIdle(ctx, settlement); err != nil {
				t.Fatal(err)
			}
			long := test.hold(t, service, settlement, held)
			for _, room := range held {
				service.roomReread.put(roomWorkKey{room: room}, long.work)
			}
			testwait.Until(t, "the work of each held room to wait for its settlement", long.waiting)

			committed, before := fake.Now(), len(statements.Statements())
			if _, err := database.Pool.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed)
				select id, 2, $2, true from unnest($1::uuid[]) id
			`, behind, paragraphUpdate()); err != nil {
				t.Fatalf("store an update past each room behind: %v", err)
			}
			storeIssueClosed(t, database, "DOC-3", true)
			markDocumentDeleted(t, database, "DOC-1", removed)
			setRoomFaults(t, service, roombus.FaultSettings{})
			aliceEnded := socketReading(alice)
			passBoundUntil(t, fake, committed, "every room no settlement holds to reach its stored state", func() (string, bool) {
				left := 0
				for _, room := range behind {
					if live := service.srv.GetDoc(room); live == nil || service.cursorOf(live).heldThrough() != 2 {
						left++
					}
				}
				socket, ended := aliceEnded()
				resident := service.srv.GetDoc(removed) != nil
				return fmt.Sprintf("%d rooms behind, %s, the removed document's room is resident: %t", left, socket, resident),
					left == 0 && ended && !resident
			})

			reads := 0
			for _, statement := range statements.Statements()[before:] {
				if statement == currentRoomsStatement {
					reads++
				}
			}
			if reads != 1 {
				t.Errorf("the process read its rooms' stored state %d times to serve them, want once", reads)
			}
			for _, room := range held {
				if service.srv.GetDoc(room) == nil {
					t.Errorf("the room of document %s closed under its settlement", room)
				}
			}
			if err := settlement.Rollback(ctx); err != nil {
				t.Fatalf("end the settlements: %v", err)
			}
			long.end()
			testwait.Eventually(t, "the held rooms to close once their settlements ended", func() bool {
				return !slices.ContainsFunc(held, func(room string) bool { return service.srv.GetDoc(room) != nil })
			})
		})
	}
}

func TestAWakeWhoseReadFailedIsReread(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	failed := make(chan struct{})
	var done atomic.Bool
	failing := failingReads(func(statement string) bool {
		if statement != issueDocumentsStatement || done.Swap(true) {
			return false
		}
		close(failed)
		return true
	})
	deps := testServiceDeps(storetest.TracedStore(t, database, failing))
	deps.TestHooks, deps.Settle, deps.Clock = true, time.Hour, fake
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	seedServiceText(t, service, artifactID, "before\n")
	runRoomSync(t, newRoomSync(service))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	awaitRereadIdle(t, service)

	committed := fake.Now()
	writeIssueClosed(t, database, "DOC-1", true)
	testwait.Receive(t, "the wake's read of the closed issue to fail", failed)
	setRoomFaults(t, service, roombus.FaultSettings{})
	passBoundUntil(t, fake, committed, "alice's writing socket to end", socketReading(alice))
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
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

func TestAnIssueCloseIsRereadWhileMoreRemovalsThanTheLeastQueueWaitForOneLock(t *testing.T) {
	t.Parallel()
	const removals = roomWorkLimit + 8
	ctx := context.Background()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	ids := createDocuments(t, database, removals+1)
	removed, closing := ids[:removals], ids[removals]
	createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = 'DOC-2' where id = $1`, closing); err != nil {
		t.Fatalf("move the closing document to an issue of its own: %v", err)
	}
	deps := testServiceDeps(database)
	deps.TestHooks, deps.Settle, deps.Clock = true, time.Hour, fake
	service := newSeamService(t, deps)
	limitRooms(service, int64(len(ids))*roomCharge(1<<10))
	server := newTestServer(t, service)
	holdRoomsResident(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	var loading sync.WaitGroup
	for rooms := range slices.Chunk(removed, len(removed)/16+1) {
		loading.Go(func() {
			for _, room := range rooms {
				if err := service.warmLiveDocument(ctx, room); err != nil {
					t.Errorf("load the room of document %s: %v", room, err)
				}
			}
		})
	}
	testwait.Returns(t, "the rooms to load", loading.Wait)
	if t.Failed() {
		t.FailNow()
	}
	runRoomSync(t, newRoomSync(service))
	awaitRereadIdle(t, service)

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from unnest($1::uuid[]) id
	`, removed); err != nil {
		t.Fatalf("mark the documents deleted: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the deleted documents' issue: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the deleted documents' issue: %v", err)
	}
	setRoomFaults(t, service, roombus.FaultSettings{})
	service.Reread()
	storetest.WaitForLockWaiters(t, holder, 1)
	testwait.Until(t, "every removal to wait for the issue", func() (int, bool) {
		inLine, inMemory := database.Pool.WritersWaitingForTest()
		return inLine + inMemory, inLine+inMemory == removals
	})

	committed := fake.Now()
	storeIssueClosed(t, database, "DOC-2", true)
	passBoundUntil(t, fake, committed, "alice's writing socket to end while every removal waits", socketReading(alice))
	resident := func() (rooms int) {
		for _, room := range removed {
			if service.srv.GetDoc(room) != nil {
				rooms++
			}
		}
		return rooms
	}
	if rooms := resident(); rooms != removals {
		t.Fatalf("%d of %d deleted documents' rooms are resident while their issue is held, so not every removal waited", rooms, removals)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the deleted documents' issue: %v", err)
	}
	testwait.Until(t, "every deleted document's room to close once their issue is free", func() (int, bool) {
		rooms := resident()
		return rooms, rooms == 0
	})
}

func TestAnUnlockedRoomClosesBesideThirtyRoomsThatWaitForTheirLocks(t *testing.T) {
	t.Parallel()
	const closes, reads, places = 15, 15, 8
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	ids := createDocuments(t, database, closes+reads+1)
	removed, reread, closing := ids[:closes], ids[closes:closes+reads], ids[closes+reads]
	issueOf := func(number int) string { return fmt.Sprintf("DOC-%d", number+2) }
	for number, room := range append(slices.Clone(removed), closing) {
		createIssueDocument(t, database, number+2, "")
		if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = $1 where id = $2`, issueOf(number), room); err != nil {
			t.Fatalf("give document %s an issue of its own: %v", room, err)
		}
	}
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	for _, room := range ids[:closes+reads] {
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load the room of document %s: %v", room, err)
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the locks: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatal(err)
	}
	for number, room := range removed {
		markDocumentDeleted(t, database, issueOf(number), room)
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issueOf(number))); err != nil {
			t.Fatalf("hold the issue of document %s: %v", room, err)
		}
	}
	for _, room := range reread {
		if err := lockDocumentRoom(ctx, holder, room); err != nil {
			t.Fatalf("hold the room lock of document %s: %v", room, err)
		}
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
	for _, room := range removed {
		service.roomReread.put(roomWorkKey{room: room}, roomWork{removed: true})
	}
	readEnded := make(chan error, reads)
	for _, room := range reread {
		go func() {
			_, err := service.historyReplacedUnderLock(poolguard.WithTransactionTracking(ctx), room, service.srv.GetDoc(room))
			readEnded <- err
		}()
	}
	testwait.Until(t, "eight rooms to wait in Postgres's line and each other one in memory", func() (string, bool) {
		connections, err := storetest.CountLockWaits(ctx, database, "%")
		if err != nil || connections > places {
			t.Fatalf("%d connections wait for a lock (%v), want at most %d", connections, err, places)
		}
		inLine, inMemory := database.Pool.WritersWaitingForTest()
		return fmt.Sprintf("%d connections wait for a lock, %d rooms are in line and %d in memory", connections, inLine, inMemory),
			connections == places && inLine == places && inMemory == closes+reads-places
	})

	markDocumentDeleted(t, database, issueOf(closes), closing)
	service.roomReread.put(roomWorkKey{room: closing}, roomWork{removed: true})
	testwait.Receive(t, "the browser socket of the room whose issue is free to end", alice.Ended)
	for _, room := range removed {
		if service.srv.GetDoc(room) == nil {
			t.Errorf("the room of %s closed before the lock of its issue was free", room)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the locks: %v", err)
	}
	testwait.Eventually(t, "every removed document's room to close once its issue is free", func() bool {
		return !slices.ContainsFunc(removed, func(room string) bool { return service.srv.GetDoc(room) != nil })
	})
	for range reread {
		if err := testwait.Receive(t, "each read under a room's lock to end once the lock is free", readEnded); err != nil {
			t.Errorf("read a room's history under its lock: %v", err)
		}
	}
}
