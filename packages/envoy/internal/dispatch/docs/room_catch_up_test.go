package docs

import (
	"context"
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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the build before's rebuild: %v", err)
	}
	signalFromAnotherProcess(t, database, headSignal(artifactID, stored.generation, head))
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
	persist := newTakingProcess(database)
	stored, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the head and the generation the rebuild replaces: %v", err)
	}
	report, err := persist.RebuildTx(ctx, tx, artifactID, persistence.Version(stored.head), stored.generation, seed, judged(t, persist, tx, artifactID))
	if err != nil {
		t.Fatalf("rebuild the stored history: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rebuild: %v", err)
	}
	signalFromAnotherProcess(t, database, headSignal(artifactID, stored.generation+1, report.Head))
	if err := persist.owners.ReleaseAll(ctx, database.Pool); err != nil {
		t.Fatalf("give up the rebuilt document: %v", err)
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

func TestAHeadAnnouncementFromThisProcessReadsNothing(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	announced := make(chan string, 16)
	pair.taskA.persistence.pgVersioned().afterAppendRelease = func(room string) { announced <- room }
	alice := model.Actor{Kind: "user", ID: "alice"}
	types := func(markdown string) {
		t.Helper()
		editAsConnectedPeer(t, pair.taskA, pair.artifactID, 1, alice, appendBlocks(t, markdown))
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		waitNote(t, announced, pair.artifactID, "the append to announce its head")
	}
	types("Alice types once.\n")
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, pair.taskA)

	for range 3 {
		types("Alice types again.\n")
	}
	signalWireOf(pair.database).Fence(t, pair.taskA.roomBus)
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
	_, observed := state.askBlocks["bob-ask"]
	author, attributed := state.askAuthors["bob-ask"]
	state.mu.Unlock()
	if credited != 0 || inflight != 0 {
		t.Fatalf("the catch-up credited %d edit(s) to task A's peers (%d in flight), want none", credited, inflight)
	}
	if source := pendingSettlementActor(t, pair.taskA, pair.artifactID); source != nil && actorKey(*source) == actorKey(alice) {
		t.Fatalf("the document's latest edit source is %+v, the connected peer who wrote nothing", *source)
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
	if deleted, err := takeFromAnyOwner(pair.taskB.persistence.pgVersioned()).Compact(context.Background(), pair.artifactID, 1); err != nil || deleted == 0 {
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

type catchUpAcquireRoomKey struct{}

type catchUpAcquireBarrier struct {
	entered chan string
	release chan struct{}
}

func (*catchUpAcquireBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*catchUpAcquireBarrier) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *catchUpAcquireBarrier) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if room, marked := ctx.Value(catchUpAcquireRoomKey{}).(string); marked {
		select {
		case <-b.release:
			return ctx
		default:
		}
		select {
		case b.entered <- room:
		case <-ctx.Done():
			return ctx
		}
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*catchUpAcquireBarrier) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func TestTwoRoomsCatchUpWhileSettlementsHoldBothSharedConnections(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	rooms := []string{
		createIssueDocument(t, database, 1, "First.\n"),
		createIssueDocument(t, database, 2, "First.\n"),
	}
	barrier := &catchUpAcquireBarrier{entered: make(chan string, len(rooms)), release: make(chan struct{})}
	small, shared := storetest.ReopenedWithPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
		config.ConnConfig.Tracer = barrier
	})
	service, server := newTestServiceInstance(t, small)
	holdRoomsResident(t, service)
	other, _ := newTestServiceInstance(t, database)
	readers := make([]func() error, 0, len(rooms))
	heads := make(map[string]int64, len(rooms))
	for _, room := range rooms {
		seedServiceText(t, service, room, "First.\n")
		reader := connectWithScope(t, server.URL, room, "alice", "read-write", "First.\n")
		editAsBrowserPeer(t, other, room, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
		waitForLandedAppends(t, other, room)
		if !roomBehind(t, service, room) {
			t.Fatalf("room %s already holds the other process's write", room)
		}
		heads[room] = storedHead(t, database, room)
		readers = append(readers, func() error {
			return reader.AwaitText(t, peerMarkdown, "First.\n\nBob's paragraph.\n")
		})
	}

	locked, proceed := make(chan string, len(rooms)), make(chan struct{})
	service.afterSettleLock = func(room string) {
		locked <- room
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}
	releaseCatchUps := sync.OnceFunc(func() { close(barrier.release) })
	releaseSettlements := sync.OnceFunc(func() { close(proceed) })
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		releaseCatchUps()
		releaseSettlements()
		workers.Wait()
		service.afterSettleLock = nil
	})
	type settledRoom struct {
		room    string
		outcome settleOutcome
	}
	settled := make(chan settledRoom, len(rooms))
	for _, room := range rooms {
		state := service.lockState(room)
		generation := state.roomGeneration
		service.unlockState(room, state)
		workers.Go(func() {
			settled <- settledRoom{room: room, outcome: service.settleRoomWithin(ctx, room, generation, false)}
		})
	}
	for range rooms {
		testwait.Receive(t, "both settlements to hold their connection and document lock", locked)
	}
	if held := shared.Stat().AcquiredConns(); held != 2 {
		t.Fatalf("settlements hold %d shared connections, want both", held)
	}
	caught := make(chan string, len(rooms))
	for _, room := range rooms {
		workers.Go(func() {
			readCtx := context.WithValue(poolguard.ForConcurrentWorker(ctx), catchUpAcquireRoomKey{}, room)
			service.roomReread.perform(readCtx, roomWorkKey{room: room}, roomWork{behind: true, head: heads[room]})
			caught <- room
		})
	}
	for range rooms {
		testwait.Receive(t, "both catch-ups to ask for a read connection", barrier.entered)
	}
	releaseCatchUps()
	for range rooms {
		testwait.Receive(t, "a catch-up to finish while the settlements hold the shared connections", caught)
	}
	for _, room := range rooms {
		live := service.srv.GetDoc(room)
		if live == nil {
			t.Fatalf("room %s closed while its settlement holds a shared connection", room)
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatalf("room %s has no cursor after its catch-up", room)
		}
		if through, head := cursor.heldThrough(), storedHead(t, database, room); through != head {
			t.Fatalf("room %s holds version %d while its settlement holds a shared connection, want the stored head %d", room, through, head)
		}
	}
	if held := shared.Stat().AcquiredConns(); held != 2 {
		t.Fatalf("settlements hold %d shared connections after both catch-ups, want both", held)
	}
	releaseSettlements()
	for range rooms {
		result := testwait.Receive(t, "a settlement to finish after the catch-up", settled)
		if result.outcome.err != nil {
			t.Fatalf("settle room %s: %v", result.room, result.outcome.err)
		}
	}
	for i, read := range readers {
		if err := read(); err != nil {
			t.Fatalf("room %s's reader never received the other process's write: %v", rooms[i], err)
		}
		if roomBehind(t, service, rooms[i]) {
			t.Errorf("room %s remains behind its stored head", rooms[i])
		}
	}
}

type failingReads func(statement string) bool

func (f failingReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f(data.SQL) {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (failingReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestACompletedCatchUpKeepsANewerBusyRetry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pair := newResidentProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's first paragraph.\n")
	firstHead := storedHead(t, pair.database, pair.artifactID)
	live := pair.taskA.srv.GetDoc(pair.artifactID)
	cursor := pair.taskA.cursorOf(live)
	catchUps := pair.taskA.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now }
	gate := holdCatchUps(pair.taskA, pair.artifactID)
	gate.hold()
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		gate.open()
		workers.Wait()
	})
	caught := make(chan struct{})
	workers.Go(func() {
		defer close(caught)
		catchUps.catchUpFor(ctx, pair.artifactID, catchUpNotified)
	})
	gate.awaitHeld(t, "the first stored head")

	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, bob, appendBlocks(t, "Bob's newer paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	latestHead := storedHead(t, pair.database, pair.artifactID)
	if latestHead <= firstHead {
		t.Fatalf("the newer write left head %d, want it past the first catch-up's %d", latestHead, firstHead)
	}
	pair.taskA.roomReread.perform(ctx, roomWorkKey{room: pair.artifactID}, roomWork{behind: true, head: latestHead})
	if wake := catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the catch-up that found the room busy armed no retry (wakeIn = %s)", wake)
	}

	gate.open()
	testwait.Receive(t, "the first catch-up to finish after the newer retry was armed", caught)
	if through := cursor.heldThrough(); through != firstHead {
		t.Fatalf("the first catch-up reached version %d, want only the head it read, %d", through, firstHead)
	}
	counters, err := pair.taskA.RoomCounters(pair.artifactID)
	if err != nil {
		t.Fatalf("read the room counters after the first catch-up: %v", err)
	}
	if counters.NotifiedHead != firstHead || counters.SweptHead >= latestHead {
		t.Fatalf("the first catch-up recorded notified head %d and swept head %d, want notified head %d and swept head below %d",
			counters.NotifiedHead, counters.SweptHead, firstHead, latestHead)
	}
	wake := catchUps.wakeIn()
	if wake <= 0 {
		t.Fatalf("the completed catch-up erased the newer busy retry (wakeIn = %s)", wake)
	}
	now = now.Add(wake)
	catchUps.woke(ctx)
	if pair.taskA.srv.GetDoc(pair.artifactID) != live {
		t.Fatal("the retry replaced the room")
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the retry left the room behind its latest stored head")
	}
	if text, stored := liveMarkdownOf(t, pair.taskA, pair.artifactID), storedMarkdown(t, pair.database, pair.artifactID); text != stored || !strings.Contains(text, "Bob's newer paragraph.") {
		t.Fatalf("the retried room renders %q, want the latest stored text %q with the newer paragraph", text, stored)
	}
	counters, err = pair.taskA.RoomCounters(pair.artifactID)
	if err != nil {
		t.Fatalf("read the room counters after the retry: %v", err)
	}
	if counters.SweptHead != latestHead {
		t.Fatalf("the retry recorded swept head %d, want the latest stored head %d", counters.SweptHead, latestHead)
	}
	if wake := catchUps.wakeIn(); wake != 0 {
		t.Fatalf("the successful retry left another armed (wakeIn = %s)", wake)
	}
}

func TestAFailedCatchUpReadIsTriedAgainWithBackoff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "First.\n")
	var armed atomic.Bool
	failing := failingReads(func(statement string) bool {
		return armed.Load() && (statement == catchUpStatement || statement == guardedCatchUpStatement)
	})
	service, _ := newTestServiceInstance(t, storetest.TracedStore(t, database, failing))
	holdRoomsResident(t, service)
	other, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	editAsBrowserPeer(t, other, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, other, artifactID)
	catchUps := service.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now }
	armed.Store(true)
	testcleanup.Add(t, func() { armed.Store(false) })
	catchUps.catchUp(context.Background(), artifactID)
	want := []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
	}
	waits := []time.Duration{catchUps.wakeIn()}
	for len(waits) < len(want) {
		now = now.Add(waits[len(waits)-1])
		catchUps.woke(context.Background())
		waits = append(waits, catchUps.wakeIn())
	}
	if !slices.Equal(waits, want) {
		t.Fatalf("a read that keeps failing is tried again after %v, want %v", waits, want)
	}
	if !roomBehind(t, service, artifactID) {
		t.Fatal("task A's room stands at the head, so the retries had nothing to do")
	}

	armed.Store(false)
	now = now.Add(waits[len(waits)-1])
	catchUps.woke(context.Background())
	if roomBehind(t, service, artifactID) {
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
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindSignal}})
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
	testwait.Until(t, "task A's room to reach the stored head after the reconnect", func() (string, bool) {
		behind := roomBehind(t, pair.taskA, pair.artifactID)
		return fmt.Sprintf("task A's room behind the stored head: %t", behind), !behind
	})
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced rather than caught up")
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

func TestABurstOfHeadSignalsCostsOneCatchUp(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, pair.taskA)
	release := holdCatchUpLane(t, pair.taskA)

	const burst = 5
	update := paragraphUpdate()
	for range burst {
		var head int64
		if err := pair.database.Pool.QueryRow(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select $1, coalesce(max(version), 0) + 1, $2, true from doc_updates where artifact_id = $1
			returning version
		`, pair.artifactID, update).Scan(&head); err != nil {
			t.Fatalf("append as an old build: %v", err)
		}
		signalFromAnotherProcess(t, pair.database, headSignal(pair.artifactID, 0, head))
		waitNote(t, notes.decided, pair.artifactID, "the burst's signal")
	}
	release()
	waitNote(t, notes.reads, pair.artifactID, "the burst's catch-up")
	awaitCatchUpLane(t, pair.taskA)
	if reads := countNotes(notes.reads, pair.artifactID); reads != 0 {
		t.Fatalf("a burst of %d head signals cost %d catch-up reads, want one", burst, reads+1)
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room is behind the head after the burst's catch-up")
	}
}

func newRecordedService(t *testing.T, database *store.Store) (service *Service, sent func() []roombus.Signal) {
	t.Helper()
	rooms := docstest.NewSignalRecorder()
	deps := testServiceDeps(database)
	deps.Settle, deps.Rooms = time.Hour, rooms
	service = newSeamService(t, deps)
	return service, func() []roombus.Signal {
		t.Helper()
		fence := roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead}
		service.roomBus.PublishSignal(fence)
		return rooms.TakeBefore(t, fence)
	}
}

func sentHead(service *Service, artifactID string, generation, head int64) roombus.Signal {
	signal := headSignal(artifactID, generation, head)
	signal.Sender = service.processID
	return signal
}

// If this test fails because it is brittle, delete it.
func TestAJoinedTransactionAnnouncesEachDocumentOnceWithItsLastVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, sent := newRecordedService(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	sent()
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
	if early := sent(); len(early) != 0 {
		t.Fatalf("the transaction sent %+v before its commit, want nothing", early)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if got, want := sent(), []roombus.Signal{sentHead(service, artifactID, 0, last)}; !slices.Equal(got, want) {
		t.Fatalf("the joined transaction's commit sent %+v, want %+v", got, want)
	}
}

func TestOneJoinedTransactionAnnouncesEachDocumentOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	firstID := createDocument(t, database, "# First")
	secondID := createIssueDocument(t, database, 2, "# Second")
	service, sent := newRecordedService(t, database)
	for _, artifactID := range []string{firstID, secondID} {
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	}
	sent()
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
	if early := sent(); len(early) != 0 {
		t.Fatalf("the transaction sent %+v before its commit, want nothing", early)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	want := []roombus.Signal{sentHead(service, firstID, 0, last[firstID]), sentHead(service, secondID, 0, last[secondID])}
	if got := sent(); !slices.Equal(got, want) {
		t.Fatalf("the commit sent %+v, want one signal for each document, %+v", got, want)
	}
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
	rooms := docstest.NewSignalRecorder()
	service := newSeamService(t, Deps{
		Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, Rooms: rooms,
	})

	replacement := "Rebuilt.\n"
	report, _, err := rebuildDocument(t, service, artifactID, &replacement)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	fence := roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead}
	service.roomBus.PublishSignal(fence)
	if got, want := rooms.TakeBefore(t, fence), []roombus.Signal{sentHead(service, artifactID, 1, report.Head)}; !slices.Equal(got, want) {
		t.Fatalf("the rebuild sent %+v, want %+v", got, want)
	}
}

func paragraphUpdate() []byte {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}
