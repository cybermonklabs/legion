package docs

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func roomHeadThrough(t *testing.T, ctx context.Context, q store.Queryer, artifactID, what string) RoomHead {
	t.Helper()
	head, err := ReadRoomHead(ctx, q, artifactID)
	if err != nil {
		t.Fatalf("%s: read the document's room head: %v", what, err)
	}
	t.Logf("%s: the stored room head reads %+v", what, head)
	return head
}

func requireRoomHead(t *testing.T, got, want RoomHead, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: the room head reads %+v, want %+v", what, got, want)
	}
}

func requireKeptRoomHead(t *testing.T, service *Service, artifactID string, generation, head int64, what string) {
	t.Helper()
	kept, ok := service.ResidentRoomHead(artifactID)
	if !ok {
		t.Fatalf("%s: the process holds no room of the document, want the one it loaded", what)
	}
	t.Logf("%s: the kept room head reads %+v", what, kept)
	requireRoomHead(t, kept, RoomHead{Generation: generation, Head: head}, what)
}

func requireKeptNotAheadOfRow(t *testing.T, kept, row RoomHead, what string) {
	t.Helper()
	t.Logf("%s: the kept room head reads %+v and the stored one %+v", what, kept, row)
	if kept.Generation > row.Generation || (kept.Generation == row.Generation && kept.Head > row.Head) {
		t.Fatalf("%s: the kept room head (%d, %d) stands ahead of the row (%d, %d)",
			what, kept.Generation, kept.Head, row.Generation, row.Head)
	}
}

func appendAsTheBuildBefore(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	version := storedHead(t, database, artifactID) + 1
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1, $2, $3, true)
	`, artifactID, version, crdt.EncodeStateAsUpdateV1(crdt.New(), nil)); err != nil {
		t.Fatalf("append as the build before: %v", err)
	}
	return version
}

func failPrunesHalfway(t *testing.T, database *store.Store, artifactID string) func() {
	t.Helper()
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("set up a prune that stops halfway: %v", err)
		}
	}
	exec(`create function fail_checkpoint_delete() returns trigger language plpgsql as $$
		begin
			raise exception 'the test stops this prune halfway';
		end
		$$`)
	exec(fmt.Sprintf(`create trigger fail_checkpoint_delete before delete on doc_checkpoints for each row
		when (old.artifact_id = '%s') execute function fail_checkpoint_delete()`, artifactID))
	return func() {
		t.Helper()
		exec(`drop trigger fail_checkpoint_delete on doc_checkpoints`)
	}
}

// TestReadRoomHeadAnswersEveryRowState: the contract's one
// read through the database, over every state of its table. The rows a build before this one
// leaves are written with that build's own statements - rows in doc_updates and no
// doc_room_state write (appendAsTheBuildBefore, pruneAsTheBuildBefore) - since what those rows
// are about is a build that never writes the row. The last two rows are the two ways the read is
// taken: through a transaction that appended, which sees its own write, and through the pool
// beside it, which does not.
func TestReadRoomHeadAnswersEveryRowState(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	persist := NewPgVersioned(database)

	seeded := func(t *testing.T, markdowns ...string) (artifactID string, head int64) {
		t.Helper()
		artifactID = createDocument(t, database, "# Room head")
		writer := newProofHistory(t, 960)
		updates := make([][]byte, 0, len(markdowns))
		for _, markdown := range markdowns {
			updates = append(updates, writer.write(markdown))
		}
		appendUpdates(t, persist, artifactID, updates...)
		return artifactID, storedHead(t, database, artifactID)
	}
	prunedHere := func(t *testing.T, artifactID string, target int64) {
		t.Helper()
		if err := persist.PruneAfter(ctx, artifactID, persistence.Version(target), nil); err != nil {
			t.Fatalf("prune the document's history to %d: %v", target, err)
		}
	}

	t.Run("a row that records the history", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n", "One.\n\nTwo.\n\nThree.\n")
		prunedHere(t, artifactID, head-1)
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a row that records the history"),
			RoomHead{Generation: 1, Head: head - 1, Recorded: true}, "a row that records the history")
	})

	t.Run("a prune to a version above the head keeps the stored head", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n")
		prunedHere(t, artifactID, head+3)
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a prune above the head"),
			RoomHead{Generation: 1, Head: head, Recorded: true}, "a prune above the head")
	})

	t.Run("a prune above the head stops halfway, and an append finishes it", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n")
		letPrunesFinish := failPrunesHalfway(t, database, artifactID)
		if err := persist.PruneAfter(ctx, artifactID, persistence.Version(head+3), nil); err == nil {
			t.Fatal("the prune finished, want it stopped between its two transactions: nothing here is tested")
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a half-done prune"),
			RoomHead{Generation: 1, Head: head, Recorded: true}, "a half-done prune")
		loaded, err := persist.LoadRoom(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the document while its prune is half done: %v", err)
		}
		bounds, _, err := readCatchUp(ctx, database.Pool, artifactID, 0)
		if err != nil {
			t.Fatalf("read a catch-up while the prune is half done: %v", err)
		}
		if int64(loaded.Version) != head || bounds.high != head {
			t.Fatalf("while the prune is half done a load stands at version %d and a catch-up at %d, want both at the row's head %d: a room keeps what they read",
				loaded.Version, bounds.high, head)
		}
		letPrunesFinish()
		appendUpdates(t, persist, artifactID, paragraphUpdate())
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "the append after a half-done prune"),
			RoomHead{Generation: 1, Head: head + 1, Recorded: true}, "the append after a half-done prune")
	})

	t.Run("a prune to a version below the first stored one leaves no history", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n", "One.\n\nTwo.\n\nThree.\n")
		if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version < $2`, artifactID, head); err != nil {
			t.Fatalf("drop the versions a compaction folds into the last one: %v", err)
		}
		prunedHere(t, artifactID, head-1)
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a prune below the first version"),
			RoomHead{Generation: 1, Recorded: true}, "a prune below the first version")
		appendUpdates(t, persist, artifactID, paragraphUpdate())
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "the append after a prune below the first version"),
			RoomHead{Generation: 1, Head: 1, Recorded: true}, "the append after a prune below the first version")
	})

	t.Run("a row behind the history: the build before appended", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n")
		prunedHere(t, artifactID, head-1)
		version := appendAsTheBuildBefore(t, database, artifactID)
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a row behind the history"),
			RoomHead{Generation: 1, Head: version}, "a row behind the history")
	})

	t.Run("a row ahead of the history: the build before pruned", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n", "One.\n\nTwo.\n\nThree.\n")
		prunedHere(t, artifactID, head-1)
		pruneAsTheBuildBefore(t, database, artifactID, head-2)
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a row ahead of the history"),
			RoomHead{Generation: 1, Head: head - 2}, "a row ahead of the history")
	})

	t.Run("no row, the artifact present", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n")
		if _, err := database.Pool.Exec(ctx, `delete from doc_room_state where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("take the document's room state row out: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "no row, the artifact present"),
			RoomHead{Head: head}, "no row, the artifact present")
	})

	t.Run("a row that records a removal", func(t *testing.T) {
		artifactID, _ := seeded(t, "One.\n")
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the removal: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := AnnounceDocumentRemoved(ctx, tx, artifactID); err != nil {
			t.Fatalf("announce the document's removal: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the removal: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "a row that records a removal"),
			RoomHead{Removed: true}, "a row that records a removal")
	})

	t.Run("no artifact row", func(t *testing.T) {
		var absent string
		if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&absent); err != nil {
			t.Fatalf("name a document no artifact row holds: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, absent, "no artifact row and no room state row"),
			RoomHead{Removed: true}, "no artifact row and no room state row")
		if _, err := database.Pool.Exec(ctx, `
			insert into doc_room_state (artifact_id, generation, head) values ($1, 3, 7)
		`, absent); err != nil {
			t.Fatalf("write a room state row for a document no artifact row holds: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, absent, "no artifact row, with a room state row"),
			RoomHead{Removed: true}, "no artifact row, with a room state row")
	})

	t.Run("the build before pruned and appended back to the row's head", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n", "One.\n\nTwo.\n\nThree.\n")
		pruneAsTheBuildBefore(t, database, artifactID, head-1)
		if version := appendAsTheBuildBefore(t, database, artifactID); version != head {
			t.Fatalf("the build before appended back to version %d, want the row's head %d", version, head)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "the build before's equal-head reuse"),
			RoomHead{Head: head, Recorded: true}, "the build before's equal-head reuse")
	})

	t.Run("through a transaction that appended, and through the pool", func(t *testing.T) {
		artifactID, head := seeded(t, "One.\n", "One.\n\nTwo.\n")
		committed := RoomHead{Head: head, Recorded: true}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "before the transaction"),
			committed, "before the transaction")

		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the appending transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		writer := newProofHistory(t, 961, storedUpdatesInOrder(t, database, artifactID)...)
		version, err := persist.AppendUpdateTx(ctx, tx, artifactID, writer.write("One.\n\nTwo.\n\nIn a transaction.\n"), true)
		if err != nil {
			t.Fatalf("append inside the transaction: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, tx, artifactID, "through a transaction that appended"),
			RoomHead{Head: int64(version), Recorded: true}, "through a transaction that appended")
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "through the pool beside it"),
			committed, "through the pool beside it")

		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll the appending transaction back: %v", err)
		}
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "through the pool after the rollback"),
			committed, "through the pool after the rollback")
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

type readerStatements struct {
	reader atomic.Uint64
	count  atomic.Int64
}

func (c *readerStatements) during(read func()) int64 {
	before := c.count.Load()
	c.reader.Store(goroutinetest.ID())
	defer c.reader.Store(0)
	read()
	return c.count.Load() - before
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
		if err := pair.taskB.persistence.PruneAfter(ctx, pair.artifactID, persistence.Version(written.Head-1), nil); err != nil {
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
