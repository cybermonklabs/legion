package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type catchUpNotes struct {
	decided chan string
	reads   chan string
}

func watchCatchUps(t *testing.T, service *Service) catchUpNotes {
	t.Helper()
	notes := catchUpNotes{decided: make(chan string, 256), reads: make(chan string, 256)}
	note := func(into chan string, what string) func(string) {
		return func(room string) {
			select {
			case into <- room:
			default:
				t.Errorf("the test read no %s note for %s", what, room)
			}
		}
	}
	service.catchUps.decided = note(notes.decided, "decision")
	service.catchUps.afterRead = note(notes.reads, "read")
	return notes
}

func runCatchUps(t *testing.T, service *Service) catchUpNotes {
	t.Helper()
	notes := watchCatchUps(t, service)
	runRoomSync(t, newRoomSync(service))
	drain(notes.reads)
	return notes
}

func drain(notes chan string) {
	for {
		select {
		case <-notes:
		default:
			return
		}
	}
}

func waitNote(t *testing.T, notes chan string, artifactID, what string) {
	t.Helper()
	deadline := time.After(roomWait(t))
	for {
		select {
		case room := <-notes:
			if room == artifactID {
				return
			}
		case <-deadline:
			t.Fatalf("%s: nothing heard for %s within %v", what, artifactID, roomWait(t))
		}
	}
}

func countNotes(notes chan string, artifactID string) int {
	count := 0
	for {
		select {
		case room := <-notes:
			if room == artifactID {
				count++
			}
		default:
			return count
		}
	}
}

func awaitCatchUpLane(t *testing.T, service *Service) {
	t.Helper()
	service.catchUps.mu.Lock()
	lane := service.catchUps.lane
	service.catchUps.mu.Unlock()
	for _, what := range []string{
		"the catch-up lane to run a marker queued after the decisions",
		"the catch-up lane to run a marker queued after what the running catch-up queued",
	} {
		reached := make(chan struct{})
		lane.push(func(context.Context) { close(reached) })
		testwait.Receive(t, what, reached)
	}
}

func rebuiltSeed(t *testing.T, markdown string) []byte {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse the rebuilt document: %v", err)
	}
	seed, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the rebuilt document: %v", err)
	}
	return seed
}

func rebuildAsTheBuildBefore(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	seed := rebuiltSeed(t, markdown)
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the build before's rebuild: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document for the build before's rebuild: %v", err)
	}
	stored, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the head the build before's rebuild replaces: %v", err)
	}
	head := stored.head + 1
	for _, deletion := range []string{
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_guarded_ranges where artifact_id = $1`,
		`delete from doc_compaction_owed where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, deletion, artifactID); err != nil {
			t.Fatalf("%s for the build before's rebuild: %v", deletion, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1, $2, $3, true)
	`, artifactID, head, seed); err != nil {
		t.Fatalf("seed the build before's rebuild: %v", err)
	}
	if _, err := tx.Exec(ctx, announceAsTheBuildBefore, artifactID, head, "the-build-before"); err != nil {
		t.Fatalf("announce the build before's rebuild: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the build before's rebuild: %v", err)
	}
}

func replaceStoredHistory(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	seed := rebuiltSeed(t, markdown)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rebuild: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document: %v", err)
	}
	persist := NewPgVersioned(database)
	stored, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the head and the generation the rebuild replaces: %v", err)
	}
	if _, err := persist.RebuildTx(ctx, tx, artifactID, persistence.Version(stored.head), stored.generation, seed); err != nil {
		t.Fatalf("rebuild the stored history: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rebuild: %v", err)
	}
}

func TestAWriteOnTheOtherProcessReachesThisProcessesBrowserWithoutAClose(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runCatchUps(t, pair.taskA)
	browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
	if err := browser.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
		t.Fatal(err)
	}
	room := pair.taskA.srv.GetDoc(pair.artifactID)

	started := time.Now()
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2,
		model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes on the other process.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	if !strings.Contains(stored, "Bob writes on the other process.") {
		t.Fatalf("the stored document after the other process's write = %q, want its paragraph", stored)
	}
	if err := browser.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("the browser on task A never saw task B's write: %v", err)
	}
	t.Logf("task B's write reached the browser on task A %v after it began", time.Since(started).Round(time.Millisecond))
	select {
	case <-browser.Ended:
		t.Fatal("the browser's socket closed: the room was closed rather than caught up")
	default:
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced rather than caught up")
	}
	waitFor(t, roomWait(t), "task A's room to stand at the head", func() bool {
		return !roomBehind(t, pair.taskA, pair.artifactID)
	})
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 3)
}

func TestACatchUpCanceledDuringApplyStillReachesTheBrowser(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	service, room := pair.taskA, pair.artifactID
	browser := connectWriter(t, pair.serverA.URL, room, "alice")
	testwait.Receive(t, "the browser's initial document", browser.Answers)

	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("the browser has no resident room")
	}
	cursor := service.cursorOf(live)
	if cursor == nil {
		t.Fatal("the resident room has no catch-up cursor")
	}
	const paragraph = "Bob writes on the other process before catch-up."
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob"}, paragraph+"\n")
	head := storedHead(t, pair.database, room)
	want := storedMarkdown(t, pair.database, room)
	if !strings.Contains(want, paragraph) || strings.Contains(peerMarkdown(browser), paragraph) {
		t.Fatal("the other process's paragraph must be stored and absent from the browser before catch-up")
	}

	turn, cancel := context.WithCancel(t.Context())
	defer cancel()
	unsubscribe := live.OnUpdate(func(_ []byte, origin any) {
		if _, remote := origin.(*remoteUpdateOrigin); remote {
			cancel()
		}
	})
	defer unsubscribe()
	outcome, err := service.catchUpRoom(turn, pair.database.Pool, room, live)
	if !errors.Is(turn.Err(), context.Canceled) {
		t.Fatal("applying the stored update did not cancel the catch-up turn")
	}
	if through, above := cursor.held(); through != head || len(above) != 0 {
		t.Fatalf("the room cursor holds %d and %v after applying the stored update, want the stored head %d and nothing above", through, above, head)
	}
	tree, readErr := service.liveTree(live)
	if readErr != nil {
		t.Fatalf("read the live document after catch-up: %v", readErr)
	}
	if got, renderErr := renderTree(tree); renderErr != nil || got != want {
		t.Fatalf("the live document after catch-up renders %q (%v), want %q", got, renderErr, want)
	}
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch-up canceled during apply = %v, %v; want catchUpApplied and no error", outcome, err)
	}
	if err := service.roomFailure(room); err != nil {
		t.Fatalf("the room failed after applying the stored update: %v", err)
	}
	if service.srv.GetDoc(room) != live {
		t.Fatal("the room was replaced rather than caught up")
	}
	testwait.Until(t, "the browser to receive the catch-up broadcast", func() (string, bool) {
		select {
		case <-browser.Ended:
			t.Fatal("the browser's socket closed during catch-up")
		default:
		}
		got := peerMarkdown(browser)
		return got, got == want
	})
}

func TestAHeadAnnouncementFromThisProcessReadsNothing(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, pair.taskA, pair.artifactID, 1, alice, appendBlocks(t, "Alice types once.\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	notes := runCatchUps(t, pair.taskA)
	drain(notes.decided)

	for keystroke := range 3 {
		editAsConnectedPeer(t, pair.taskA, pair.artifactID, 1, alice, appendBlocks(t, "Alice types again.\n"))
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		waitNote(t, notes.decided, pair.artifactID, fmt.Sprintf("keystroke %d's head announcement", keystroke))
		waitNote(t, notes.decided, pair.artifactID, fmt.Sprintf("keystroke %d's bare announcement", keystroke))
	}
	awaitCatchUpLane(t, pair.taskA)
	if reads := countNotes(notes.reads, pair.artifactID); reads != 0 {
		t.Fatalf("task A's own appends cost %d catch-up reads, want none", reads)
	}

	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	waitNote(t, notes.reads, pair.artifactID, "the other process's append")
}

func TestOwnAppendsMadeWhileBehindFoldIntoTheCursor(t *testing.T) {
	t.Parallel()
	cursor := &roomCursor{through: 4}
	advanceRoomCursor(cursor, 6)
	advanceRoomCursor(cursor, 7)
	if through, above := cursor.held(); through != 4 || !slices.Equal(above, []int64{6, 7}) {
		t.Fatalf("the cursor holds %d and %v after appends past the gap, want 4 and [6 7]", through, above)
	}
	advanceRoomCursor(cursor, 3)
	advanceRoomCursor(cursor, 7)
	if through, above := cursor.held(); through != 4 || !slices.Equal(above, []int64{6, 7}) {
		t.Fatalf("the cursor holds %d and %v after versions it already held, want 4 and [6 7]", through, above)
	}
	advanceRoomCursor(cursor, 5)
	if through, above := cursor.held(); through != 7 || len(above) != 0 {
		t.Fatalf("the cursor holds %d and %v once the gap filled, want 7 and nothing above", through, above)
	}
}

func TestABrowserAppendFromARoomBehindTheHeadIsStoredAndTheRoomNeverFails(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	cursor := pair.taskA.cursorOf(room)
	behindAt := cursor.heldThrough()

	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 2)
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 3)
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("task A's room failed on its browser's append from behind the head: %v", err)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced")
	}
	head := storedHead(t, pair.database, pair.artifactID)
	through, above := cursor.held()
	if through != behindAt || !slices.Equal(above, []int64{head - 1, head}) {
		t.Fatalf("task A's cursor holds %d and %v, want %d (behind task B's row) and its own two appends [%d %d]",
			through, above, behindAt, head-1, head)
	}

	outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room)
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	if through, above := cursor.held(); through != head || len(above) != 0 {
		t.Fatalf("task A's cursor holds %d and %v after its catch-up, want the head %d and nothing above", through, above, head)
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") {
		t.Fatalf("task A's room renders %q after its catch-up, want Bob's paragraph", markdown)
	}
	commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
	if markdown, at := latestVersionOf(t, pair.database, pair.artifactID); at != head || markdown != storedMarkdown(t, pair.database, pair.artifactID) {
		t.Fatalf("task A's named version = %q at %d, want the stored document at the head %d", markdown, at, head)
	}
}

func liveMarkdownOf(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	markdown, err := renderTree(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render the room: %v", err)
	}
	return markdown
}

// If this test fails because it is brittle, delete it.
func TestACatchUpSkipsTheRowsItsInstanceHolds(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's first paragraph.\n")
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, bob, appendBlocks(t, "Bob's second paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	cursor := pair.taskA.cursorOf(room)
	head := storedHead(t, pair.database, pair.artifactID)
	if head-cursor.heldThrough() < 2 {
		t.Fatalf("task A's room is %d rows behind the head, want at least two, so nothing here is tested", head-cursor.heldThrough())
	}
	advanceRoomCursor(cursor, persistence.Version(head))

	outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room)
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID)
	if !strings.Contains(markdown, "Bob's first paragraph.") {
		t.Fatalf("task A's room renders %q, want the row it lacked", markdown)
	}
	if strings.Contains(markdown, "Bob's second paragraph.") {
		t.Fatalf("task A's room renders %q: the catch-up applied a row its cursor holds", markdown)
	}
	if through := cursor.heldThrough(); through != head {
		t.Fatalf("task A's cursor holds %d after its catch-up, want the head %d", through, head)
	}
}

// If this test fails because it is brittle, delete it.
func TestARemoteUpdateCreditsNoLocalPeerAndAttributesNoAskBlock(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 1, bob,
		":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n")
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	pair.taskA.addConnection(pair.artifactID, 7, alice)
	testcleanup.Add(t, func() { pair.taskA.removeConnection(pair.artifactID, 7) })
	state := pair.taskA.room(pair.artifactID)
	state.mu.Lock()
	before := state.creditSeq.Load()
	state.mu.Unlock()

	outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room)
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	state.mu.Lock()
	credited := state.creditSeq.Load() - before
	inflight := len(state.inflight)
	lastActor := state.lastActor
	_, observed := state.askBlocks["bob-ask"]
	author, attributed := state.askAuthors["bob-ask"]
	state.mu.Unlock()
	if credited != 0 || inflight != 0 {
		t.Fatalf("the catch-up credited %d edit(s) to task A's peers (%d in flight), want none", credited, inflight)
	}
	if lastActor != nil && actorKey(*lastActor) == actorKey(alice) {
		t.Fatalf("task A's latest edit source is %+v, the connected peer who wrote nothing", *lastActor)
	}
	if !observed {
		t.Fatal("task A's room did not observe the ask block the catch-up brought in, so nothing here is tested")
	}
	if attributed {
		t.Fatalf("task A attributes bob's ask block to %+v, want no local author", author)
	}
	if owed := pendingAuthorRows(t, pair.database, pair.artifactID); slices.Contains(owed, alice) {
		t.Fatalf("pending authors = %+v, want no %s", owed, alice.ID)
	}
}

// TestARebuildOnTheOtherProcessClosesAResidentRoom: a rebuild by either build closes the room this
// process holds. The build before raises no generation and its head goes up, so there the lowest
// stored version is the only sign that the history the room holds is gone.
func TestARebuildOnTheOtherProcessClosesAResidentRoom(t *testing.T) {
	t.Parallel()
	for _, build := range []struct {
		name       string
		rebuild    func(t *testing.T, database *store.Store, artifactID, markdown string)
		generation int64
	}{
		{"this build's rebuild", replaceStoredHistory, 1},
		{"the build before's rebuild", rebuildAsTheBuildBefore, 0},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			runCatchUps(t, pair.taskA)
			browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
			if err := browser.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
				t.Fatal(err)
			}
			cursor := pair.taskA.cursorOf(pair.taskA.srv.GetDoc(pair.artifactID))
			if cursor == nil {
				t.Fatal("this process holds no room of the document its browser reads")
			}
			through := cursor.heldThrough()

			build.rebuild(t, pair.database, pair.artifactID, "Rebuilt elsewhere.\n")
			if generation, _ := docRoomStateRow(t, pair.database, pair.artifactID); generation != build.generation {
				t.Fatalf("the rebuild left generation %d, want %d", generation, build.generation)
			}
			if low, head := lowestStoredVersion(t, pair.database, pair.artifactID), storedHead(t, pair.database, pair.artifactID); low != through+1 || head != through+1 {
				t.Fatalf("the rebuilt history runs from version %d to %d, want the one version %d, just past the room's %d", low, head, through+1, through)
			}
			requireSocketEndedAndReloadsNewHistory(t, pair, browser, build.name, "Rebuilt elsewhere.\n", "First.")
		})
	}
}

func TestAReplacedHistoryCatchUpReleasesItsTransactionAndLaneAtTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pair := newResidentProcessPair(t)
	service, room := pair.taskA, pair.artifactID
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("load the room whose history will be replaced: %v", err)
	}
	waitForLandedAppends(t, service, room)
	replaceStoredHistory(t, pair.database, room, "Rebuilt elsewhere.\n")

	// The session lock outlives the transaction being timed. Read from this
	// connection too, so the probe cannot borrow the waiter from the pool.
	holder, err := pair.database.Pool.Dedicated(ctx, "test catch-up lock holder")
	if err != nil {
		t.Fatalf("open the room lock holder: %v", err)
	}
	defer holder.Close(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, room); err != nil {
		t.Fatalf("hold the room lock: %v", err)
	}

	catchUps := service.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now } // Keep the first retry armed while we observe it.
	listening, _ := startRoomSync(t, newListenerHub(service), newRoomSync(service))
	type confirmationWait struct {
		pid                            int32
		started, databaseNow, localNow time.Time
	}
	waiter := testwait.UntilBeforeAnswer(t, "the confirmation transaction to wait for the held room lock", "the connected sweep", listening, func() (confirmationWait, bool) {
		var w confirmationWait
		err := holder.QueryRow(ctx, `
			select waiting.pid, a.xact_start, clock_timestamp()
			from pg_locks waiting
			join pg_locks held using (locktype, database, classid, objid, objsubid)
			join pg_stat_activity a on a.pid = waiting.pid and a.datid = waiting.database
			where waiting.locktype = 'advisory' and waiting.objsubid = 1
			  and not waiting.granted and held.granted and held.pid = pg_backend_pid()
			  and a.xact_start is not null
		`).Scan(&w.pid, &w.started, &w.databaseNow)
		if errors.Is(err, pgx.ErrNoRows) {
			return w, false
		}
		if err != nil {
			t.Fatalf("read the backend waiting for the room lock: %v", err)
		}
		w.localNow = time.Now()
		return w, true
	})

	const bound, slack = 5 * time.Second, 1500 * time.Millisecond
	started := waiter.localNow.Add(waiter.started.Sub(waiter.databaseNow))
	type laneProgress struct {
		at    time.Time
		retry time.Duration
	}
	marker := make(chan laneProgress, 1)
	catchUps.lane.push(func(context.Context) {
		catchUps.mu.Lock()
		retry := catchUps.deferred[room].Sub(catchUps.now())
		catchUps.mu.Unlock()
		marker <- laneProgress{at: time.Now(), retry: retry}
	})

	// Keep the holder locked until the assertion, even if the lane advances
	// early. This timer never cancels the lane or the waiting transaction.
	deadline := time.NewTimer(time.Until(started.Add(bound + slack)))
	defer deadline.Stop()
	<-deadline.C
	var state string
	var openSince *time.Time
	var waiterLocked, holderLocked bool
	if err := holder.QueryRow(ctx, `
		select coalesce(a.state, 'absent'), a.xact_start,
		       exists (select from pg_locks where pid = $1 and locktype = 'advisory'),
		       exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted)
		from (select 1) probe left join pg_stat_activity a on a.pid = $1
	`, waiter.pid).Scan(&state, &openSince, &waiterLocked, &holderLocked); err != nil {
		t.Fatalf("read the confirmation backend %d after the bound: %v", waiter.pid, err)
	}
	if !holderLocked {
		t.Fatal("the holder released the room lock before the bound was checked")
	}
	if (state != "idle" && state != "absent") || openSince != nil || waiterLocked {
		t.Errorf("confirmation backend %d did not release its transaction and advisory lock within %s: state=%s, transaction open=%t, advisory lock present=%t",
			waiter.pid, bound+slack, state, openSince != nil, waiterLocked)
	}
	select {
	case got := <-marker:
		if elapsed := got.at.Sub(started); elapsed < bound-slack || elapsed > bound+slack {
			t.Errorf("the queued callback ran after %s, want within %s of the %s transaction bound", elapsed, slack, bound)
		}
		if got.retry <= 0 {
			t.Errorf("the blocked room's retry delay at the queued callback was %s, want a positive delay", got.retry)
		}
	default:
		t.Errorf("the queued callback could not run within %s while the room lock was still held", bound+slack)
	}
}

func TestACompactionLeavesACurrentRoomOpen(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	for keystroke := range 3 {
		requireRoomStillWrites(t, pair.taskA, pair.artifactID, uint64(keystroke+1))
	}
	if deleted, err := pair.taskB.persistence.Compact(context.Background(), pair.artifactID, 1); err != nil || deleted == 0 {
		t.Fatalf("compact the document on task B = %d rows, %v, want some folded", deleted, err)
	}

	outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room)
	if err != nil || outcome != catchUpCurrent {
		t.Fatalf("catch task A's room up after the compaction = %v, %v, want catchUpCurrent", outcome, err)
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 9, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes after the compaction.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	outcome, err = pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room)
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up after the other process's write = %v, %v, want catchUpApplied", outcome, err)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was closed")
	}
	if markdown := liveMarkdownOf(t, pair.taskA, pair.artifactID); !strings.Contains(markdown, "Bob writes after the compaction.") {
		t.Fatalf("task A's room renders %q, want the write made after the compaction", markdown)
	}
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 4)
}

// If this test fails because it is brittle, delete it.
func TestACatchUpInsideThisProcessesOwnCommitWindowClosesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	room := service.srv.GetDoc(artifactID)
	cursor := service.cursorOf(room)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	version, err := NewPgVersioned(database).AppendUpdateTx(ctx, tx, artifactID, paragraphUpdate(), true)
	if err != nil {
		t.Fatalf("append the write's update: %v", err)
	}
	advanceRoomCursor(cursor, version)

	caught := make(chan struct{})
	go func() {
		defer close(caught)
		service.catchUps.catchUp(ctx, artifactID)
	}()
	waitFor(t, roomWait(t), "the catch-up to confirm its verdict under the document's lock", func() bool {
		return waitingAdvisoryLocks(t, database) > 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	testwait.Receive(t, "the catch-up to finish", caught)
	if service.srv.GetDoc(artifactID) != room {
		t.Fatal("the catch-up closed the room this process was writing")
	}
}

func TestACatchUpInsideARepairingSettlementsCommitWindowClosesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	serveTwoBuilds(t, database)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	editAsConnectedPeer(t, service, artifactID, 1, alice,
		appendBlocks(t, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	answerBlockAsk(t, service, artifactID)
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head before its settlement, so nothing here is tested")
	}
	before := latestVersionNumber(t, service, artifactID)
	room := service.srv.GetDoc(artifactID)

	caught := make(chan struct{})
	var endedInWindow, closedInWindow, lockWaited bool
	service.beforeSettleCommit = func(settling string) {
		if settling != artifactID {
			return
		}
		service.beforeSettleCommit = nil
		go func() {
			defer close(caught)
			service.catchUps.catchUp(context.Background(), artifactID)
		}()
		waitFor(t, roomWait(t), "the catch-up to end or to wait on the document's lock", func() bool {
			select {
			case <-caught:
				endedInWindow = true
				return true
			default:
			}
			lockWaited = waitingAdvisoryLocks(t, database) > 0
			return lockWaited
		})
		closedInWindow = endedInWindow && service.srv.GetDoc(artifactID) != room
	}
	settleCurrentGeneration(t, service, artifactID)
	testwait.Receive(t, "the catch-up to finish once the settlement committed", caught)
	if lockWaited {
		t.Fatal("the catch-up inside the settlement's commit window waited on the document's lock: it counted the repair's in-flight versions as held")
	}
	if !endedInWindow {
		t.Fatal("the catch-up did not end inside the settlement's commit window")
	}
	if closedInWindow {
		t.Fatal("the catch-up inside the settlement's commit window closed the room")
	}
	if service.srv.GetDoc(artifactID) != room {
		t.Fatal("the room was closed under this process's own repairing settlement")
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own settlement's repair")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want %d, the repair's", latest, before+1)
	}
	requireRoomStillWrites(t, service, artifactID, 2)
}

func waitingAdvisoryLocks(t *testing.T, database *store.Store) int {
	t.Helper()
	var waiting int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks
		where locktype = 'advisory' and not granted
		  and database = (select oid from pg_database where datname = current_database())
	`).Scan(&waiting); err != nil {
		t.Fatalf("read the advisory locks waited for: %v", err)
	}
	return waiting
}

func TestAFailedCatchUpReadIsTriedAgainWithBackoff(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	catchUps := pair.taskA.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now }
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob"}, "Bob's paragraph.\n")

	blind, release := poolguard.HoldsConnection(context.Background())
	defer release()
	catchUps.catchUp(blind, pair.artifactID)
	want := []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
	}
	waits := []time.Duration{catchUps.wakeIn()}
	for len(waits) < len(want) {
		now = now.Add(waits[len(waits)-1])
		catchUps.woke(blind)
		waits = append(waits, catchUps.wakeIn())
	}
	if !slices.Equal(waits, want) {
		t.Fatalf("a read that keeps failing is tried again after %v, want %v", waits, want)
	}
	if !roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room stands at the head, so the retries had nothing to do")
	}

	now = now.Add(waits[len(waits)-1])
	catchUps.woke(context.Background())
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the retry with the reads answering again did not catch task A's room up")
	}
	if wake := catchUps.wakeIn(); wake != 0 {
		t.Fatalf("a retry that caught the room up left one armed (wakeIn = %s)", wake)
	}
}

func TestACatchUpForADocumentWithNoRoomHereDoesNothing(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	elsewhere := createDocument(t, pair.database, "# Elsewhere")
	seedServiceText(t, pair.taskB, elsewhere, "Only the other process holds this.\n")
	waitForLandedAppends(t, pair.taskB, elsewhere)
	notes := watchCatchUps(t, pair.taskA)

	pair.taskA.catchUps.catchUp(context.Background(), elsewhere)
	if pair.taskA.srv.GetDoc(elsewhere) != nil {
		t.Fatal("the catch-up loaded a room for a document nobody here had open")
	}
	if reads := countNotes(notes.reads, elsewhere); reads != 0 {
		t.Fatalf("the catch-up read %d time(s) for a document with no room here", reads)
	}
}

func TestARoomLeftBehindWhileTheListenerWasDownIsCaughtUpOnTheReconnect(t *testing.T) {
	t.Parallel()
	pair := newResidentProcessPair(t)
	hub := newListenerHub(pair.taskA)
	up := make(chan struct{})
	var dials atomic.Int32
	dial := hub.Dial
	hub.Dial = func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-up:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	}
	connected, _ := startRoomSync(t, hub, newRoomSync(pair.taskA))
	room := func() *crdt.Doc {
		if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
			t.Fatalf("load task A's room: %v", err)
		}
		return pair.taskA.srv.GetDoc(pair.artifactID)
	}()
	waitForCatchUpsIdle(t, pair.taskA, pair.artifactID)

	pair.leaveTaskABehind(t, 2, model.Actor{Kind: "user", ID: "bob"}, "Bob writes while the listener is redialing.\n")
	close(up)
	testwait.Receive(t, "the room sync to reconnect", connected)
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room is still behind the head after the reconnect's sweep")
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced rather than caught up")
	}
}

func TestADueCatchUpYieldsToAQueuedNoticeBeforeTheNextRoom(t *testing.T) {
	t.Parallel()
	for _, trigger := range []string{"due wake", "reconnect sweep"} {
		t.Run(trigger, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			database := storetest.Open(t)
			service, _ := newTestServiceInstance(t, database)
			holdRoomsResident(t, service)
			rooms := []string{createDocument(t, database, "First."), createDocument(t, database, "Second.")}
			for _, room := range rooms {
				if err := service.warmLiveDocument(ctx, room); err != nil {
					t.Fatalf("load room %s: %v", room, err)
				}
				waitForLandedAppends(t, service, room)
			}

			notes := watchCatchUps(t, service)
			catchUps := service.catchUps
			noticeRoom := rooms[0]
			atNotice := make(chan int, 1)
			catchUps.decided = func(room string) {
				if room == noticeRoom {
					atNotice <- len(notes.reads)
				}
			}
			atListening := make(chan int, 1)
			rs := newRoomSync(service)
			rs.listening = func() { atListening <- len(notes.reads) }
			// Queue work before starting the lanes; no listener can add work
			// between these two entries or before the first wake.
			run := rs.register(newListenerHub(service))
			lane := catchUps.lane
			if trigger == "due wake" {
				now := catchUps.now()
				catchUps.now = func() time.Time { return now }
				catchUps.deferred[rooms[0]] = now.Add(-time.Second)
				catchUps.deferred[rooms[1]] = now.Add(time.Hour)
			} else {
				lane.push(rs.connected)
			}
			payload := fmt.Sprintf(`{"r":%q,"p":%q}`, noticeRoom, service.processID)
			lane.push(func(ctx context.Context) {
				catchUps.headNotified(ctx, payload)
				if trigger == "due wake" {
					catchUps.mu.Lock()
					catchUps.deferred[rooms[1]] = catchUps.now()
					catchUps.mu.Unlock()
				}
			})
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				run(ctx)
			}()
			testcleanup.Add(t, func() { testwait.Receive(t, "the room sync to stop", stopped) })

			if got := testwait.Receive(t, "the queued head notice to run", atNotice); got != 1 {
				t.Fatalf("%d catch-up reads had run at the queued notice, want one", got)
			}
			if trigger == "reconnect sweep" {
				if got := testwait.Receive(t, "the reconnect to finish its sweep", atListening); got != len(rooms) {
					t.Fatalf("the listening callback ran after %d reads, want %d", got, len(rooms))
				}
			}
			got := []string{
				testwait.Receive(t, "the first catch-up read", notes.reads),
				testwait.Receive(t, "the second catch-up read", notes.reads),
			}
			slices.Sort(got)
			slices.Sort(rooms)
			if !slices.Equal(got, rooms) {
				t.Fatalf("catch-up read rooms %v, want one read of each of %v", got, rooms)
			}
		})
	}
}

func waitForCatchUpsIdle(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	catchUps := service.catchUps
	waitFor(t, roomWait(t), "the room's scheduled catch-up to run", func() bool {
		catchUps.mu.Lock()
		defer catchUps.mu.Unlock()
		_, loading := catchUps.loading[artifactID]
		_, deferred := catchUps.deferred[artifactID]
		return !catchUps.pending[artifactID] && !loading && !deferred
	})
}

func TestABurstOfBareAnnouncementsCostsOneCatchUp(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	notes := runCatchUps(t, pair.taskA)
	catchUps := pair.taskA.catchUps
	catchUps.mu.Lock()
	lane := catchUps.lane
	catchUps.mu.Unlock()
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	holding := make(chan struct{})
	lane.push(func(context.Context) {
		close(holding)
		<-held
	})
	testwait.Receive(t, "the lane to run the task that holds it", holding)

	const burst = 5
	update := paragraphUpdate()
	for range burst {
		if _, err := pair.database.Pool.Exec(context.Background(), `
			with appended as (
				insert into doc_updates (artifact_id, version, update, content_changed)
				select $1, coalesce(max(version), 0) + 1, $2, true from doc_updates where artifact_id = $1
			)
			select pg_notify('`+documentChangedChannel+`', $3)
		`, pair.artifactID, update, pair.artifactID); err != nil {
			t.Fatalf("append as an old build: %v", err)
		}
	}
	waitFor(t, roomWait(t), "the burst's announcements to queue on the lane", func() bool {
		lane.mu.Lock()
		defer lane.mu.Unlock()
		return len(lane.queue) >= burst
	})
	release()
	for range burst {
		waitNote(t, notes.decided, pair.artifactID, "the burst's announcements")
	}
	waitNote(t, notes.reads, pair.artifactID, "the burst's catch-up")
	awaitCatchUpLane(t, pair.taskA)
	if reads := countNotes(notes.reads, pair.artifactID); reads != 0 {
		t.Fatalf("a burst of %d bare announcements cost %d catch-up reads, want one", burst, reads+1)
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room is behind the head after the burst's catch-up")
	}
}

type documentHeadNotification struct {
	channel string
	payload string
}

func listenForDocumentChanges(t *testing.T, database *store.Store) <-chan documentHeadNotification {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	heard := make(chan documentHeadNotification, 16)
	listening := make(chan struct{})
	done := make(chan struct{})
	var connects atomic.Int32
	listener := &pglisten.Listener{
		Dial:     database.Pool.Listener,
		Channels: []string{documentHeadChannel, documentChangedChannel, documentTestMarkerChannel},
		OnConnected: func() {
			if connects.Add(1) == 1 {
				close(listening)
				return
			}
			select {
			case heard <- documentHeadNotification{channel: listenerRedialed}:
			case <-ctx.Done():
			}
		},
		OnNotify: func(channel, payload string) {
			select {
			case heard <- documentHeadNotification{channel: channel, payload: payload}:
			case <-ctx.Done():
			}
		},
	}
	go func() {
		defer close(done)
		listener.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
	testwait.Receive(t, "the test's own listener to listen", listening)
	return heard
}

const listenerRedialed = "(the test's listener redialed)"

func requireAnnouncement(t *testing.T, heard <-chan documentHeadNotification, artifactID string, head, generation int64, sender, what string) {
	t.Helper()
	for _, want := range []string{documentHeadChannel, documentChangedChannel} {
		got := testwait.Receive(t, what+": the "+want+" announcement", heard)
		if got.channel != want {
			t.Fatalf("%s: heard %s first, want %s then %s", what, got.channel, documentHeadChannel, documentChangedChannel)
		}
		if want == documentChangedChannel {
			if got.payload != artifactID {
				t.Fatalf("%s: the bare announcement names %s, want %s", what, got.payload, artifactID)
			}
			continue
		}
		var announced documentHead
		if err := json.Unmarshal([]byte(got.payload), &announced); err != nil {
			t.Fatalf("%s: decode the head announcement %q: %v", what, got.payload, err)
		}
		if announced.G == nil {
			t.Fatalf("%s: the head announcement %+v carries no generation, want %d", what, announced, generation)
		}
		if announced.R != artifactID || announced.V != head || announced.P != sender || *announced.G != generation {
			t.Fatalf("%s: the head announcement is {R:%s V:%d P:%s G:%d}, want {R:%s V:%d P:%s G:%d}",
				what, announced.R, announced.V, announced.P, *announced.G, artifactID, head, sender, generation)
		}
	}
}

const documentTestMarkerChannel = "test_document_announcement_marker"

func requireNoAnnouncement(t *testing.T, database *store.Store, heard <-chan documentHeadNotification, what string) {
	t.Helper()
	marker := uuid.NewString()
	if _, err := database.Pool.Exec(testwait.Context(t), `select pg_notify($1, $2)`, documentTestMarkerChannel, marker); err != nil {
		t.Fatalf("%s: send the listener's progress marker: %v", what, err)
	}
	got := testwait.Receive(t, what+": the listener's progress marker", heard)
	if got.channel != documentTestMarkerChannel || got.payload != marker {
		t.Fatalf("%s: heard %s %q", what, got.channel, got.payload)
	}
}

type announcementFence struct {
	persist    *PgVersioned
	artifactID string
}

const fenceSender = "the-fence"

func newAnnouncementFence(t *testing.T, database *store.Store) *announcementFence {
	t.Helper()
	persist := NewPgVersioned(database)
	persist.processID = fenceSender
	return &announcementFence{persist: persist, artifactID: createIssueDocument(t, database, 900, "# Fence")}
}

func TestADurableAppendIsAnnouncedOnlyWhenItsTransactionCommits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	heard := listenForDocumentChanges(t, database)
	persist := NewPgVersioned(database)
	persist.processID = "process-under-test"
	ctx := context.Background()

	for _, commit := range []bool{false, true} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		version, err := persist.AppendUpdateTx(ctx, tx, artifactID, paragraphUpdate(), true)
		if err != nil {
			t.Fatalf("append an update: %v", err)
		}
		requireNoAnnouncement(t, database, heard, "before the append's transaction ended")
		if !commit {
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll the append back: %v", err)
			}
			requireNoAnnouncement(t, database, heard, "a rolled-back append")
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the append: %v", err)
		}
		requireAnnouncement(t, heard, artifactID, int64(version), 0, "process-under-test", "a committed append")
		requireNoAnnouncement(t, database, heard, "after the committed append's one announcement")
	}
}

// If this test fails because it is brittle, delete it.
func TestAJoinedTransactionAnnouncesEachDocumentOnceWithItsLastVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	heard := listenForDocumentChanges(t, service.store)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, paragraph := range []string{"Agent's first.", "Agent's second."} {
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Second."}}, agent, nil); err != nil {
			t.Fatalf("apply %q: %v", paragraph, err)
		}
	}
	write := joinedLiveWrite(joined, artifactID)
	if write == nil || len(write.versions) != 2 {
		t.Fatal("the transaction did not append twice, so nothing here is tested")
	}
	last := int64(write.versions[1])
	requireNoAnnouncement(t, service.store, heard, "before the commit")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAnnouncement(t, heard, artifactID, last, 0, service.ProcessID(), "the joined transaction's commit")
	requireNoAnnouncement(t, service.store, heard, "after the commit's one announcement")
}

// One transaction a caller joined can append to several documents - an accept writes a document
// and the issue's own - and owes each of them one room state row write and one announcement at
// its commit, whatever it appended: the row holds the last version it appended to that document,
// at the generation the row held, since an append replaces no history (Ledger.announceAppends).
func TestOneJoinedTransactionAnnouncesEachDocumentOnce(t *testing.T) {
	t.Parallel()
	service, firstID := newTestService(t)
	service.settle = time.Hour
	secondID := createIssueDocument(t, service.store, 2, "# Second")
	for _, artifactID := range []string{firstID, secondID} {
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	}
	heard := listenForDocumentChanges(t, service.store)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	last := map[string]int64{}
	for _, artifactID := range []string{firstID, secondID} {
		for _, paragraph := range []string{"Agent's first.", "Agent's second."} {
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Second."}}, agent, nil); err != nil {
				t.Fatalf("apply %q to %s: %v", paragraph, artifactID, err)
			}
		}
		write := joinedLiveWrite(joined, artifactID)
		if write == nil || len(write.versions) != 2 {
			t.Fatalf("the transaction did not append twice to %s, so nothing here is tested", artifactID)
		}
		last[artifactID] = int64(write.versions[1])
	}
	requireNoAnnouncement(t, service.store, heard, "before the commit")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAnnouncement(t, heard, firstID, last[firstID], 0, service.ProcessID(), "the first document's announcement")
	requireAnnouncement(t, heard, secondID, last[secondID], 0, service.ProcessID(), "the second document's announcement")
	requireNoAnnouncement(t, service.store, heard, "after the commit's one announcement per document")
	for _, artifactID := range []string{firstID, secondID} {
		if generation, head := docRoomStateRow(t, service.store, artifactID); generation != 0 || head != last[artifactID] {
			t.Fatalf("the room state row of %s is (%d, %d), want (0, %d)", artifactID, generation, head, last[artifactID])
		}
	}
}

func TestARebuildAnnouncesTheDocumentsChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	heard := listenForDocumentChanges(t, database)

	replacement := "Rebuilt.\n"
	report, _, err := rebuildDocument(t, service, artifactID, &replacement)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireAnnouncement(t, heard, artifactID, report.Head, 1, "", "the rebuild")
}

func paragraphUpdate() []byte {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}
