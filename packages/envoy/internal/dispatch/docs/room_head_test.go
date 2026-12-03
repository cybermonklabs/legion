package docs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The room head contract (dispatch://INFRA-7423, D7, R3): the two reads of where a document's
// stored history stands. ReadRoomHead answers from one statement, over every state the row and
// the history can be in, including the two a build before this one leaves behind
// (TestReadRoomHeadAnswersEveryRowState); Service.ResidentRoomHead answers the value a resident
// room keeps, with no statement, and that value is never ahead of the row
// (TestTheResidentRoomHeadIsNeverAheadOfTheRow).

// roomHeadThrough is ReadRoomHead through q, failing the test on an error.
func roomHeadThrough(t *testing.T, ctx context.Context, q Queryer, artifactID, what string) RoomHead {
	t.Helper()
	head, err := ReadRoomHead(ctx, q, artifactID)
	if err != nil {
		t.Fatalf("%s: read the document's room head: %v", what, err)
	}
	return head
}

// requireRoomHead fails unless got is want.
func requireRoomHead(t *testing.T, got, want RoomHead, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: the room head reads %+v, want %+v", what, got, want)
	}
}

// requireKeptRoomHead fails unless the room service holds for artifactID keeps (generation,
// head). A kept value states nothing about the row's own record of the history or about a
// removal, so Recorded and Removed must be false in it.
func requireKeptRoomHead(t *testing.T, service *Service, artifactID string, generation, head int64, what string) {
	t.Helper()
	kept, ok := service.ResidentRoomHead(artifactID)
	if !ok {
		t.Fatalf("%s: the process holds no room of the document, want the one it loaded", what)
	}
	requireRoomHead(t, kept, RoomHead{Generation: generation, Head: head}, what)
}

// requireKeptNotAheadOfRow fails unless the kept value stands at or behind row, in the order the
// pair is compared in (the generation first, then the head): R3's rule, which holds in every
// state of this build.
func requireKeptNotAheadOfRow(t *testing.T, kept, row RoomHead, what string) {
	t.Helper()
	if kept.Generation > row.Generation || (kept.Generation == row.Generation && kept.Head > row.Head) {
		t.Fatalf("%s: the kept room head (%d, %d) stands ahead of the row (%d, %d)",
			what, kept.Generation, kept.Head, row.Generation, row.Head)
	}
}

// appendAsTheBuildBefore stores one update of the document as a build before this one does: a
// doc_updates row at the next version with no doc_room_state write at all, which is what leaves
// the row's head behind the head the history stands at. It answers the version it wrote.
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

// TestReadRoomHeadAnswersEveryRowState is TD5 (dispatch://INFRA-7423, D7, R3): the contract's one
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

	// seeded is a document whose stored history this build's own appends wrote, one row per
	// markdown, each leaving the room state row at the head it left.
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
	// prunedHere prunes the document's history to target with this build's prune, which raises
	// the row's generation and writes the head it leaves: the state every row below starts from,
	// so a generation read off the row cannot be the 0 a missing row would answer.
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
		defer tx.Rollback(ctx)
		if err := AnnounceDocumentRemoved(ctx, tx, artifactID); err != nil {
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
		// D7's last row: this state cannot be told from a row that records the history, and the
		// read says so by answering exactly that. What sees it is the bounds rule that stands
		// beside the generation under the document's lock (historyReplaced), until a transaction
		// of this build writes the row again.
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
		defer tx.Rollback(ctx)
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

// heldCommits holds the commit of every transaction that stores an update of one document, after
// its writes and before anything of them is committed: a deferred constraint trigger on
// doc_updates, which fires at the commit, takes an advisory lock the test holds, so such a
// commit waits inside the trigger with its rows written and its transaction open. release lets
// every held commit go.
type heldCommits struct {
	database   *store.Store
	artifactID string
	holder     *pgxpool.Conn
	holderPID  uint32
	freed      sync.Once
}

// holdCommitsOf installs the trigger for artifactID and takes the lock it waits on.
func holdCommitsOf(t *testing.T, database *store.Store, artifactID string) *heldCommits {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create or replace function hold_the_commit() returns trigger language plpgsql as $$
			begin
				perform pg_advisory_xact_lock(hashtext('held-commit:' || new.artifact_id::text));
				return new;
			end $$`,
		fmt.Sprintf(`create constraint trigger hold_the_commit after insert on doc_updates
			deferrable initially deferred for each row when (new.artifact_id = '%s')
			execute function hold_the_commit()`, artifactID),
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the held commit's trigger: %v", err)
		}
	}
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection that holds the commits: %v", err)
	}
	held := &heldCommits{database: database, artifactID: artifactID, holder: holder}
	testcleanup.Add(t, func() {
		held.release(t)
		holder.Release()
	})
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&held.holderPID); err != nil {
		t.Fatalf("read the backend that holds the commits: %v", err)
	}
	if _, err := holder.Exec(ctx,
		`select pg_advisory_lock(hashtext('held-commit:' || $1::text))`, artifactID); err != nil {
		t.Fatalf("hold the commits of the document: %v", err)
	}
	return held
}

// awaitHeldCommit returns once a commit of the document waits in the trigger behind the test's
// lock, which is the backend the test's own blocks (lockwaittest.Waiting, pg_blocking_pids).
func (h *heldCommits) awaitHeldCommit(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "a commit of the document to wait in the test's trigger", func() (uint32, bool) {
		var waiting uint32
		if err := h.database.Pool.QueryRow(ctx, `
			select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, h.holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the commits waiting in the test's trigger: %v", err)
		}
		return waiting, waiting != 0
	})
}

func (h *heldCommits) release(t *testing.T) {
	h.freed.Do(func() {
		if _, err := h.holder.Exec(context.Background(),
			`select pg_advisory_unlock(hashtext('held-commit:' || $1::text))`, h.artifactID); err != nil {
			t.Errorf("let the held commits of the document go: %v", err)
		}
	})
}

// heldDecisions watches a process's notification decisions and lets a test hold its lane inside
// one. Each decision notes its room, as watchCatchUps's does, and a decision the test armed stops
// the lane once that notification has been decided and before the catch-up it asked for runs
// (roomCatchUps.headNotified, which notes the decision last), so the test can read a room the
// catch-up is about to close.
type heldDecisions struct {
	notes chan string

	mu      sync.Mutex
	armed   string
	reached chan struct{}
	release chan struct{}
}

// watchDecisions hooks service's decisions. It must run before its room sync starts, which reads
// the hook from its own goroutine.
func watchDecisions(t *testing.T, service *Service) *heldDecisions {
	t.Helper()
	decisions := &heldDecisions{notes: make(chan string, 64)}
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
		case decisions.notes <- room:
		default:
			t.Errorf("the test read no decision note for %s", room)
		}
	}
	return decisions
}

// hold arms the next decision for room: the lane stops inside it until the func this answers is
// called, and reached is closed when it has stopped there.
func (d *heldDecisions) hold(room string) (reached <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.armed, d.reached, d.release = room, make(chan struct{}), make(chan struct{})
	held, once := d.release, sync.Once{}
	return d.reached, func() { once.Do(func() { close(held) }) }
}

// holdCatchUpLane stops service's catch-up lane until the func this answers is called: work
// queued on it meanwhile, a notification's decision included, waits its turn (roomSyncLane).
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

// TestTheResidentRoomHeadIsNeverAheadOfTheRow is TD4 (dispatch://INFRA-7423, D7, R3): the value a
// resident room keeps, read with no statement, is the stored row or a pair that row held before
// now, and never one it has not held. Process A holds the room; the writers are A's own browser
// batch and process B's appends and prune.
//
// Each state of D7's table is a step of one of the subtests below: the load; A's batch held
// between its writes and its commit, where neither the kept value nor the row has moved; that
// batch committed and its own notification heard; B's write with A's notification not yet
// decided, where the kept value stands behind the row; that notification decided; B's prune,
// which leaves a lower head at a higher generation; A's notifications dropped across B's append,
// the one state where the kept value stays behind for good; A's room evicted, where there is no
// value at all; and the room loaded again.
func TestTheResidentRoomHeadIsNeverAheadOfTheRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	alice := model.Actor{Kind: "user", ID: "alice"}

	// resident is process A holding a room of the seeded document, with its room sync running and
	// its decisions watched, and process B writing from the other side.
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
	// writeOnB appends one update to the stored history as process B, which announces it with the
	// generation its row write left, and answers the row it leaves.
	writeOnB := func(t *testing.T, pair processPair, client crdt.ClientID, markdown string) {
		t.Helper()
		writer := newProofHistory(t, client, storedUpdatesInOrder(t, pair.database, pair.artifactID)...)
		if _, err := pair.taskB.persistence.AppendUpdate(ctx, pair.artifactID, writer.write(markdown)); err != nil {
			t.Fatalf("append %q as process B: %v", markdown, err)
		}
	}

	t.Run("a load, a held batch, the other process's write and its prune", func(t *testing.T) {
		pair, decisions := resident(t)
		loaded := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the load")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head, "after the load")

		// The room's own batch, held between its writes and its commit: nothing is committed, so
		// neither the row nor the kept value moves.
		held := holdCommitsOf(t, pair.database, pair.artifactID)
		pair.taskA.addConnection(pair.artifactID, 11, alice)
		editAsPeer(t, pair.taskA, pair.artifactID, appendBlocks(t, "Alice types.\n"))
		held.awaitHeldCommit(t)
		requireRoomHead(t, roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "while the room's batch waits in its commit"),
			loaded, "while the room's batch waits in its commit")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head,
			"while the room's batch waits in its commit")

		// That batch committed, and its own notification heard: this process's own payload raises
		// the kept value as another process's does. The lane stops inside that decision, so what
		// is read here is what the payload itself left.
		reached, resume := decisions.hold(pair.artifactID)
		held.release(t)
		testwait.Receive(t, "this process's own head notification to be decided on its lane", reached)
		appended := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the room's own batch committed")
		if appended.Head <= loaded.Head {
			t.Fatalf("the room's own batch left the row at %+v, want a head past %d", appended, loaded.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, appended.Generation, appended.Head,
			"after the room's own batch committed")
		resume()
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		pair.taskA.removeConnection(pair.artifactID, 11)

		// The other process's write, with this process's notification not yet decided: the lane
		// holds the payload, so the kept value stands behind the row.
		awaitCatchUpLane(t, pair.taskA)
		reached, resume = decisions.hold(pair.artifactID)
		release := holdCatchUpLane(t, pair.taskA)
		writeOnB(t, pair, 986, "Base line.\n\nAlice types.\n\nBob appends.\n")
		written := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "the other process's write")
		if written.Head <= appended.Head {
			t.Fatalf("process B's write left the row at %+v, want a head past %d", written, appended.Head)
		}
		kept, ok := pair.taskA.ResidentRoomHead(pair.artifactID)
		if !ok {
			t.Fatal("process A holds no room of the document while the other process's notification waits")
		}
		requireRoomHead(t, kept, RoomHead{Generation: appended.Generation, Head: appended.Head},
			"while the other process's notification waits on the lane")
		requireKeptNotAheadOfRow(t, kept, written, "while the other process's notification waits on the lane")

		// That notification decided: the kept value is the row again, raised by the payload and
		// not by the catch-up it asked for, which has not run.
		release()
		testwait.Receive(t, "the other process's head notification to be decided", reached)
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, written.Generation, written.Head,
			"once the other process's notification was decided")
		resume()

		// The other process's prune: a lower head at a higher generation, which the kept value
		// takes because the generation is compared first. The lane is left with nothing of the
		// write before queued on it, and stops inside the prune's own decision, before the
		// catch-up it asks for closes the replaced room.
		awaitCatchUpLane(t, pair.taskA)
		reached, resume = decisions.hold(pair.artifactID)
		if err := pair.taskB.persistence.PruneAfter(ctx, pair.artifactID, persistence.Version(written.Head-1), nil); err != nil {
			t.Fatalf("prune the document's history as process B: %v", err)
		}
		testwait.Receive(t, "the prune's head notification to be decided on process A's lane", reached)
		pruned := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the other process's prune")
		if pruned.Generation <= written.Generation || pruned.Head >= written.Head {
			t.Fatalf("the prune left the row at %+v, want a generation past %d at a head below %d",
				pruned, written.Generation, written.Head)
		}
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, pruned.Generation, pruned.Head,
			"after the other process's prune was heard")
		resume()
	})

	t.Run("the other process's append with this process's notifications dropped", func(t *testing.T) {
		pair := newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		watchDecisions(t, pair.taskA)
		stop := runRoomSync(t, newRoomSync(pair.taskA))
		pair.openReader(t, pair.serverA, "alice")
		awaitCatchUpLane(t, pair.taskA)
		loaded := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "after the load")
		requireKeptRoomHead(t, pair.taskA, pair.artifactID, loaded.Generation, loaded.Head, "after the load")

		// From here process A hears nothing: no notification is delivered and no sweep runs, so
		// nothing raises the kept value while the other process writes.
		stop()
		writeOnB(t, pair, 987, "Base line.\n\nBob appends.\n")
		row := roomHeadThrough(t, ctx, pair.database.Pool, pair.artifactID, "the other process's write")
		if row.Head <= loaded.Head {
			t.Fatalf("process B's write left the row at %+v, want a head past %d", row, loaded.Head)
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
		counter := &storetest.StatementCounter{}
		database := storetest.TracedStore(t, storetest.Open(t), counter)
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

		storetest.AwaitQuietBecause(t, counter, 250*time.Millisecond,
			"the service's own loops read this pool on their own clocks, and only a pool at rest shows that a read of the kept value makes no statement")
		before := counter.Count()
		kept, ok := service.ResidentRoomHead(artifactID)
		unloaded, loaded := service.ResidentRoomHead(absent)
		made := counter.Count() - before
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
