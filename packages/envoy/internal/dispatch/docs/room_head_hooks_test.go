//go:build testhooks

package docs

import (
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheResidentRoomHeadIsNeverAheadOfTheRow: the value a
// resident room keeps, read with no statement, is the stored row or a pair that row held before
// now, and never one it has not held. Process A holds the room; the writers are A's own browser
// batch and process B's API writes and prune.
//
// Each state of the contract is a step of one of the subtests below: the load; A's batch held
// between its writes and its commit, where neither the kept value nor the row has moved; that
// batch committed and its own notification heard; B's write with A's notification not yet
// decided, where the kept value stands behind the row; that notification decided; B's prune,
// which leaves a lower head at a higher generation; A's notifications dropped across B's write,
// the one state where the kept value stays behind for good; A's room evicted, where there is no
// value at all; and the room loaded again.
func TestTheResidentRoomHeadIsNeverAheadOfTheRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}

	resident := func(t *testing.T) (processPair, *heldDecisions) {
		t.Helper()
		pair := newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		decisions := watchDecisions(t, pair.taskA)
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		runRoomSync(t, newRoomSync(pair.taskA))
		pair.openReader(t, pair.serverA, "alice")
		awaitCatchUpLane(t, pair.taskA)
		return pair, decisions
	}
	writeOnB := func(t *testing.T, pair processPair, paragraph string) {
		t.Helper()
		if _, err := joinedApplyOps(pair.taskB, pair.artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Base line."}}, bob, nil); err != nil {
			t.Fatalf("API write %q on process B: %v", paragraph, err)
		}
	}

	t.Run("a load, a held batch, the other process's write and its prune", func(t *testing.T) {
		pair, decisions := resident(t)
		loaded := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the load")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head, "after the load")

		held := armCommitFailure(t, pair.database, pair.artifactID)
		pair.taskA.addConnection(pair.artifactID, 11, alice)
		editAsPeer(t, pair.taskA, pair.artifactID, appendBlocks(t, "Alice types.\n"))
		held.awaitWaitingCommit(t)
		requireRoomHead(t, roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "while the room's batch waits in its commit"),
			loaded, "while the room's batch waits in its commit")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head,
			"while the room's batch waits in its commit")

		reached, resume := decisions.hold(t, pair.artifactID)
		held.freeLock(t)
		testwait.Receive(t, "this process's own head notification to be decided on its lane", reached)
		appended := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the room's own batch committed")
		if !appended.Recorded || appended.Removed || appended.Head <= loaded.Head {
			t.Fatalf("the room's own batch left the room head at %+v, want a recorded, present row with a head past %d", appended, loaded.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, appended.Generation, appended.Head,
			"after the room's own batch committed")
		resume()
		waitNote(t, decisions.decided, pair.artifactID, "this process's own head notification to go on once let go")
		waitNote(t, decisions.decided, pair.artifactID, "the bare twin of this process's own head notification to be decided")
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		pair.taskA.removeConnection(pair.artifactID, 11)

		awaitCatchUpLane(t, pair.taskA)
		reached, resume = decisions.hold(t, pair.artifactID)
		release := holdCatchUpLane(t, pair.taskA)
		writeOnB(t, pair, "Bob writes through the API.")
		written := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "the other process's write")
		if !written.Recorded || written.Removed || written.Head <= appended.Head {
			t.Fatalf("process B's write left the room head at %+v, want a recorded, present row with a head past %d", written, appended.Head)
		}
		kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID)
		if !ok {
			t.Fatal("process A holds no room of the document while the other process's notification waits")
		}
		requireRoomHead(t, kept, RoomHead{Generation: appended.Generation, Head: appended.Head},
			"while the other process's notification waits on the lane")
		requireKeptNotAheadOfRow(t, kept, written, "while the other process's notification waits on the lane")

		release()
		testwait.Receive(t, "the other process's head notification to be decided", reached)
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, written.Generation, written.Head,
			"once the other process's notification was decided")
		resume()
		waitNote(t, decisions.decided, pair.artifactID, "the other process's head notification to go on once let go")
		waitNote(t, decisions.decided, pair.artifactID, "the bare twin of the other process's head notification to be decided")

		awaitCatchUpLane(t, pair.taskA)
		reached, resume = decisions.hold(t, pair.artifactID)
		if err := takeFromAnyOwner(pair.taskB.persistence.pgVersioned()).PruneAfter(ctx, pair.artifactID, persistence.Version(written.Head-1), nil); err != nil {
			t.Fatalf("prune the document's history as process B: %v", err)
		}
		testwait.Receive(t, "the prune's head notification to be decided on process A's lane", reached)
		pruned := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the other process's prune")
		if !pruned.Recorded || pruned.Removed || pruned.Generation <= written.Generation || pruned.Head >= written.Head {
			t.Fatalf("the prune left the room head at %+v, want a recorded, present row with a generation past %d at a head below %d",
				pruned, written.Generation, written.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, pruned.Generation, pruned.Head,
			"after the other process's prune was heard")
		resume()
	})

	t.Run("the other process's write with this process's notifications dropped", func(t *testing.T) {
		pair := newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		stop := runRoomSync(t, newRoomSync(pair.taskA))
		pair.openReader(t, pair.serverA, "alice")
		awaitCatchUpLane(t, pair.taskA)
		loaded := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the load")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head, "after the load")

		stop()
		writeOnB(t, pair, "Bob writes through the API.")
		row := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "the other process's write")
		if !row.Recorded || row.Removed || row.Head <= loaded.Head {
			t.Fatalf("process B's write left the room head at %+v, want a recorded, present row with a head past %d", row, loaded.Head)
		}
		kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID)
		if !ok {
			t.Fatal("process A holds no room of the document after its notifications were dropped")
		}
		requireRoomHead(t, kept, RoomHead{Generation: loaded.Generation, Head: loaded.Head},
			"while this process's notifications are dropped")
		requireKeptNotAheadOfRow(t, kept, row, "while this process's notifications are dropped")
	})

	t.Run("an evicted room and the room that loads again", func(t *testing.T) {
		pair, _ := resident(t)
		loaded := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the load")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head, "after the load")

		var evicted error
		testwait.Returns(t, "the room's eviction to return", func() { evicted = pair.taskA.Evict(ctx, pair.artifactID) })
		if evicted != nil {
			t.Fatalf("evict the document's room: %v", evicted)
		}
		if kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID); ok {
			t.Fatalf("an evicted room answers %+v, want no kept value at all", kept)
		}

		if err := pair.taskA.warmLiveDocument(ctx, pair.artifactID); err != nil {
			t.Fatalf("load the document's room again: %v", err)
		}
		again := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the room loaded again")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, again.Generation, again.Head, "after the room loaded again")
	})

	t.Run("the kept value costs no statement", func(t *testing.T) {
		statements := &readerStatements{}
		database := storetest.TracedStore(t, storetest.Open(t), statements)
		artifactID := createDocument(t, database, "# Kept value")
		absent := createDocument(t, database, "# No room of its own")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		var row RoomHead
		if sent := statements.during(func() { row = roomHeadThrough(t, ctx, database.Pool, artifactID, "the loaded room's row") }); sent != 1 {
			t.Fatalf("reading the stored room head made %d statements, want 1", sent)
		}
		if !row.Recorded || row.Removed {
			t.Fatalf("the seeded document's room head = %+v, want a recorded, present row", row)
		}

		var kept, unloaded RoomHead
		var ok, loaded bool
		made := statements.during(func() {
			kept, ok = service.ResidentRoomHead(artifactID)
			unloaded, loaded = service.ResidentRoomHead(absent)
		})
		if made != 0 {
			t.Fatalf("reading the kept value made %d statements, want none", made)
		}
		t.Log("reading the stored room head made 1 statement, and reading the kept one made none")
		if !ok {
			t.Fatal("the resident room answered no kept value")
		}
		requireRoomHead(t, kept, RoomHead{Generation: row.Generation, Head: row.Head}, "the kept value of the loaded room")
		if loaded {
			t.Fatalf("a document with no resident room answered %+v, want none", unloaded)
		}
		if live := service.srv.GetDoc(absent); live != nil {
			t.Fatal("reading the kept value of a document with no resident room loaded one")
		}
	})
}

type heldDecisions struct {
	mu      sync.Mutex
	armed   string
	reached chan struct{}
	release chan struct{}
	decided chan string
}

func watchDecisions(t *testing.T, service *Service) *heldDecisions {
	t.Helper()
	decisions := &heldDecisions{decided: make(chan string, 256)}
	service.catchUps.decided = func(room string) {
		decisions.mu.Lock()
		held := decisions.armed == room
		reached, release := decisions.reached, decisions.release
		if held {
			decisions.armed = ""
		}
		decisions.mu.Unlock()
		if held {
			close(reached)
			<-release
		}
		select {
		case decisions.decided <- room:
		default:
			t.Errorf("the test read no decision note for %s", room)
		}
	}
	return decisions
}

func (d *heldDecisions) hold(t *testing.T, room string) (reached <-chan struct{}, release func()) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.armed, d.reached, d.release = room, make(chan struct{}), make(chan struct{})
	held, once := d.release, sync.Once{}
	release = func() { once.Do(func() { close(held) }) }
	testcleanup.Add(t, release)
	return d.reached, release
}
