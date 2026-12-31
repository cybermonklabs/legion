//go:build testhooks

package docs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireKeptRoomHead(t *testing.T, service *Service, artifactID string, generation, head int64, what string) {
	t.Helper()
	kept, ok := service.ResidentRoomHead(artifactID)
	if !ok {
		t.Fatalf("%s: the process holds no room of the document, want the one it loaded", what)
	}
	requireRoomHead(t, kept, RoomHead{Generation: generation, Head: head}, what)
}

func holdCatchUpLane(t *testing.T, service *Service) (release func()) {
	t.Helper()
	service.catchUps.mu.Lock()
	lane := service.catchUps.lane
	service.catchUps.mu.Unlock()
	if lane == nil {
		t.Fatal("the process runs no catch-up lane")
	}
	held, reached := make(chan struct{}), make(chan struct{})
	lane.push(func(context.Context) {
		close(reached)
		<-held
	})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	testcleanup.Add(t, release)
	testwait.Receive(t, "the catch-up lane to reach the work the test holds it with", reached)
	return release
}

func requireKeptNotAheadOfRow(t *testing.T, kept, row RoomHead, what string) {
	t.Helper()
	if kept.Generation > row.Generation || (kept.Generation == row.Generation && kept.Head > row.Head) {
		t.Fatalf("%s: the kept room head (%d, %d) stands ahead of the row (%d, %d)",
			what, kept.Generation, kept.Head, row.Generation, row.Head)
	}
}

type readerStatements struct {
	reader atomic.Uint64
	count  atomic.Int64
}

func (c *readerStatements) during(read func()) int64 {
	c.reader.Store(goroutinetest.ID())
	read()
	return c.count.Load()
}

func (c *readerStatements) started(statements int) {
	if reader := c.reader.Load(); reader != 0 && goroutinetest.ID() == reader {
		c.count.Add(int64(statements))
	}
}

func (c *readerStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.started(1)
	return ctx
}

func (c *readerStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *readerStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.started(data.Batch.Len())
	return ctx
}

func (c *readerStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *readerStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestTheResidentRoomHeadIsNeverAheadOfTheRow: the value a
// resident room keeps, read with no statement, is the stored row or a pair that row held before
// now, and never one it has not held. Process A holds the room; the writers are A's own browser
// batch and process B's API writes and prune.
//
// Each state of the contract is a step of one of the subtests below: the load; A's batch held
// between its writes and its commit, where neither the kept value nor the row has moved; that
// batch committed; B's write whose signal A has not heard, where the kept value stands behind the
// row; that signal heard; B's prune, which leaves a lower head at a higher generation; A's signals
// dropped across B's write, the one state where the kept value stays behind until a reread; A's
// room evicted, where there is no value at all; and the room loaded again.
func TestTheResidentRoomHeadIsNeverAheadOfTheRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}

	resident := func(t *testing.T) (pair processPair, decided chan string) {
		t.Helper()
		pair = newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		notes := watchCatchUps(t, pair.taskA)
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		runRoomSync(t, newRoomSync(pair.taskA))
		pair.openReader(t, pair.serverA, "alice")
		awaitCatchUpLane(t, pair.taskA)
		return pair, notes.decided
	}
	writeOnB := func(t *testing.T, pair processPair, paragraph string) {
		t.Helper()
		if _, err := joinedApplyOps(pair.taskB, pair.artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Base line."}}, bob, nil); err != nil {
			t.Fatalf("API write %q on process B: %v", paragraph, err)
		}
	}

	t.Run("a load, a held batch, the other process's write and its prune", func(t *testing.T) {
		pair, decided := resident(t)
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

		held.freeLock(t)
		testwait.Eventually(t, "the room to keep the head of its own committed batch", func() bool {
			kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID)
			return ok && kept.Head > loaded.Head
		})
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		appended := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the room's own batch committed")
		if !appended.Recorded || appended.Removed || appended.Head <= loaded.Head {
			t.Fatalf("the room's own batch left the room head at %+v, want a recorded, present row with a head past %d", appended, loaded.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, appended.Generation, appended.Head,
			"after the room's own batch committed")
		pair.taskA.removeConnection(pair.artifactID, 11)

		awaitCatchUpLane(t, pair.taskA)
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{Hold: []roombus.Kind{roombus.KindSignal}})
		writeOnB(t, pair, "Bob writes through the API.")
		written := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "the other process's write")
		if !written.Recorded || written.Removed || written.Head <= appended.Head {
			t.Fatalf("process B's write left the room head at %+v, want a recorded, present row with a head past %d", written, appended.Head)
		}
		kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID)
		if !ok {
			t.Fatal("process A holds no room of the document while the other process's signal waits")
		}
		requireRoomHead(t, kept, RoomHead{Generation: appended.Generation, Head: appended.Head},
			"while the other process's signal waits")
		requireKeptNotAheadOfRow(t, kept, written, "while the other process's signal waits")

		setRoomFaults(t, pair.taskB, roombus.FaultSettings{})
		waitNote(t, decided, pair.artifactID, "the other process's head signal to be decided")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, written.Generation, written.Head,
			"once the other process's signal was decided")

		awaitCatchUpLane(t, pair.taskA)
		release := holdCatchUpLane(t, pair.taskA)
		if err := takeFromAnyOwner(pair.taskB.persistence.pgVersioned()).PruneAfter(ctx, pair.artifactID, persistence.Version(written.Head-1), nil); err != nil {
			t.Fatalf("prune the document's history as process B: %v", err)
		}
		waitNote(t, decided, pair.artifactID, "the prune's head signal to be decided")
		pruned := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the other process's prune")
		if !pruned.Recorded || pruned.Removed || pruned.Generation <= written.Generation || pruned.Head >= written.Head {
			t.Fatalf("the prune left the room head at %+v, want a recorded, present row with a generation past %d at a head below %d",
				pruned, written.Generation, written.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, pruned.Generation, pruned.Head,
			"after the other process's prune was heard")
		release()
	})

	t.Run("the other process's write with this process's signals dropped", func(t *testing.T) {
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
			t.Fatal("process A holds no room of the document after its signals were dropped")
		}
		requireRoomHead(t, kept, RoomHead{Generation: loaded.Generation, Head: loaded.Head},
			"while this process's signals are dropped")
		requireKeptNotAheadOfRow(t, kept, row, "while this process's signals are dropped")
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
		row := roomHeadThrough(t, ctx, database.Pool, artifactID, "the loaded room's row")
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
