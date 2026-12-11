package docs

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A write's loss verdict - whether a concurrent change removed the text the write inserted - is
// judged on what the write already holds and on what another process shares, and loads nothing of
// its own where the head it is judged against is the write's own (dispatch://INFRA-7453, plan
// section 9). Every row here asserts the answer alone: the error or its absence, the lost
// operations, the verdict, and whether a version was written. Each assertion these fixtures carry
// on the recorder - the loads a row makes, the whole copies it does not make - is a row of the
// head-only TestAgentEditsTouchOnlyTheirBlocks and no assertion of this test, so this one passes
// in both trees.
func TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a cold edit with no other append", aColdEditWithNoOtherAppend},
		{"another process's unstored edit of a disjoint paragraph", aSharedDisjointEdit},
		{"another process's unstored deletion of the write's text", aSharedDeletionOfTheWritesText},
		{"three shared updates of which the middle one does not apply", threeSharedUpdatesOneOfWhichDoesNotApply},
		{"another process's append after the write's commit", anAppendAfterTheCommit},
		{"a parked delete of the write's text committed after the read point", aParkedDeleteAfterTheReadPoint},
		{"the same delete parked at the read point with no commit since", aParkedDeleteAtTheReadPoint},
		{"a park-only commit held on the write's lock with the room evicted", aParkOnlyCommitWithTheRoomEvicted},
		{"a browser paragraph queued on the ledger with the room reloaded", aQueuedBrowserParagraphWithTheRoomReloaded},
		{"the room lost before the version's capture", aRoomLostBeforeTheCapture},
		{"the room lost between the commit and the publish", aRoomLostBetweenCommitAndPublish},
		{"a resident room left behind the head whose catch-up failed", aRoomLeftBehindTheHead},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// agentInsertion is the text the rows that park a deletion have the write insert, and
// agentInsertOp the operation that writes it.
const agentInsertion = "Inserted by the agent."

var agentInsertOp = model.EditOp{Op: "insert", After: "end", Markdown: agentInsertion}

// aColdEditWithNoOtherAppend: a write to a document no room holds, with nothing else appending,
// reaches its verdict on its own head: nothing was lost, the edit stands in the document, and
// the write loads no room, at its read or at its publish.
func aColdEditWithNoOtherAppend(t *testing.T) {
	service, artifactID := storedOrderService(t)
	closeDocumentRoom(t, service, artifactID)

	lost, verdict := committedEdit(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "First.", With: "First, agent.",
	})
	if !verdict || len(lost) != 0 {
		t.Fatalf("the cold write's lost operations = %v (verdict %t), want a verdict of its own with nothing lost", lost, verdict)
	}
	if service.roomHeld(artifactID) {
		t.Error("the cold write holds a room of the document: its verdict was judged on its own head")
	}
	stored := storedMarkdown(t, service.store, artifactID)
	if !strings.Contains(stored, "First, agent.") {
		t.Errorf("the stored document reads %q, want the cold write's edit in it", stored)
	}
}

// aSharedDisjointEdit: the other process holds an unstored edit of a paragraph the write does not
// touch, shared into the write's version capture (roomQueryShare). The write stands.
func aSharedDisjointEdit(t *testing.T) {
	pair := newQueryProcesses(t)
	// The write forks before the other process holds anything unstored: a fork made while task
	// B's append waits at the gate waits for that append instead (a write forks only once every
	// other process has stored its room), which is another row's shape.
	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, rewritingTopLevelBlock("Bravo paragraph.", "Bravo paragraph, bob."))
	if _, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent); err != nil {
		t.Fatalf("the agent's version beside the other process's disjoint edit = %v, want it written", err)
	}
	// The commit's flush waits for the other process to store what its room holds, so the gate
	// opens here: held past it, the flush gives up and the write reaches no verdict.
	pair.gateB.release()
	if err := edit.ledger.Commit(edit.ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	if lost, verdict := edit.ledger.LostOps(pair.artifactID); !verdict || len(lost) != 0 {
		t.Errorf("the write's lost operations = %v (verdict %t), want nothing lost", lost, verdict)
	}
}

// aSharedDeletionOfTheWritesText: the other process holds an unstored deletion of the paragraph
// the write edited, shared into its version capture. The write is refused as lost, names the
// operation, and writes no version.
func aSharedDeletionOfTheWritesText(t *testing.T) {
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	before := latestVersionNumber(t, pair.taskA, pair.artifactID)

	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	pair.heldEditOnB(t, 3, bob, withoutTopLevelBlock("Alpha paragraph."))

	_, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("the agent's version after the other process deleted its paragraph = %v, want the write refused as lost", err)
	}
	if !reflect.DeepEqual(lost.Ops, []int{0}) {
		t.Fatalf("lost operations = %v, want [0]", lost.Ops)
	}
	edit.ledger.Discard()
	if err := edit.tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll back the refused write: %v", err)
	}
	pair.gateB.release()
	if after := latestVersionNumber(t, pair.taskA, pair.artifactID); after != before {
		t.Errorf("the latest version is %d, want the refused write to have written none above %d", after, before)
	}
}

// anAppendAfterTheCommit: the write went through the process holding no room, and the other
// process deleted its paragraph between the commit and the publish, its append held. The second
// flush waits for that append, and the verdict names the operation the deletion removed - the
// verdict TestAPublishedWritesLossIsJudgedAtTheStoredHeadAfterTheOtherProcessFlushes asserts.
func anAppendAfterTheCommit(t *testing.T) {
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	var once sync.Once
	pair.taskA.afterLiveCommit = func(string) {
		once.Do(func() {
			pair.heldEditOnB(t, 1, bob, withoutFirstTopLevelBlock)
			time.AfterFunc(150*time.Millisecond, pair.gateB.release)
		})
	}
	defer func() { pair.taskA.afterLiveCommit = nil }()

	lost, verdict := committedEdit(t, pair.taskA, pair.artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended.",
	})
	if !verdict || !reflect.DeepEqual(lost, []int{0}) {
		t.Fatalf("the published write's lost operations = %v (verdict %t), want [0]", lost, verdict)
	}
	if pair.taskA.roomHeld(pair.artifactID) {
		t.Error("the cold write's publish loaded a room of the document")
	}
}

// aParkedDeleteAfterTheReadPoint: a browser commits, after the write's read point, a deletion of
// the paragraph the write inserted; the room parks it, since it waits on the write's own items.
// The version is refused as lost and none is written.
func aParkedDeleteAfterTheReadPoint(t *testing.T) {
	service, artifactID := lostEditService(t)
	browser := model.Actor{Kind: "user", ID: "alice"}
	service.addConnection(artifactID, service.nextConnection.Add(1), browser)
	before := latestVersionNumber(t, service, artifactID)

	edit := startEditInFlight(t, service, artifactID, agentInsertOp)
	write := joinedLiveWrite(edit.ctx, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write once its operation ran")
	}
	// The document holding the write's own items: at the base the write's fork, at the head a
	// document of its own built from the state its operations left (WriteStateForTest).
	held := writeStateDocumentInEitherTree(t, service, edit.ctx, artifactID, write)
	// The browser holds the write's own items, which the room does not, so its deletion of them
	// parks there: the commit that carries it lands after the write's read point.
	parkDeletionOfTheWritesText(t, service, artifactID, held, agentInsertion)

	_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("the version after the parked deletion of the write's text = %v, want the write refused as lost", err)
	}
	if !reflect.DeepEqual(lost.Ops, []int{0}) {
		t.Fatalf("lost operations = %v, want [0]", lost.Ops)
	}
	edit.ledger.Discard()
	if err := edit.tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll back the refused write: %v", err)
	}
	if after := latestVersionNumber(t, service, artifactID); after != before {
		t.Errorf("the latest version is %d, want the refused write to have written none above %d", after, before)
	}
}

// aParkedDeleteAtTheReadPoint: the same deletion parked in the room before the write's read
// point, with no commit since and nothing shared by another process. The version goes through,
// and the verdict after the commit reports the loss the publish's release made.
func aParkedDeleteAtTheReadPoint(t *testing.T) {
	service, artifactID := lostEditService(t)
	browser := model.Actor{Kind: "user", ID: "alice"}
	service.addConnection(artifactID, service.nextConnection.Add(1), browser)
	before := latestVersionNumber(t, service, artifactID)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := service.JoinWrite(joined, artifactID); err != nil {
		t.Fatalf("open the transaction's write: %v", err)
	}
	write := joinedLiveWrite(joined, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document once JoinWrite returned")
	}
	// Parked before the write's first operation, so it stands in the room at the read point. The
	// browser makes it on the room decoded as the write's own client, where the write's
	// insertion already stands, so its items are the write's (parkOnTheWritesItems).
	parkDeletionOfTheWritesItems(t, service, artifactID, write)
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{agentInsertOp}, lostEditAgent, nil); err != nil {
		t.Fatalf("the agent's insertion over the parked deletion: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, lostEditAgent); err != nil {
		t.Fatalf("the version over a delete parked at the read point = %v, want it written", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Errorf("the latest version is %d, want the write's version %d", after, before+1)
	}
	lost, verdict := ledger.LostOps(artifactID)
	if !verdict {
		t.Fatal("the published write reached no verdict")
	}
	if !reflect.DeepEqual(lost, []int{0}) {
		t.Errorf("the published write's lost operations = %v, want [0]: the publish released the parked deletion of its text", lost)
	}
	live, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	if strings.Contains(live, agentInsertion) {
		t.Errorf("the live document reads %q, want the released deletion to have taken the write's text", live)
	}
}

// aRoomLeftBehindTheHead: a resident room that stands behind the document's head whose catch-up
// fails - its read of the stored rows errors (readCatchUp, docs/room_catch_up.go:140-146), which
// leaves the room behind and healthy, failing nothing - and an edit of the paragraph a stored
// row the room lacks created. The write forks the store under the document's lock rather than
// the room behind it (readFork, roomBehindHead, coldFork), so the paragraph is there to edit and
// the write is not refused as lost before its version. Its verdict after the commit is judged on
// the room the publish reached, which does not hold that paragraph: it names the operation,
// which is this base's answer.
func aRoomLeftBehindTheHead(t *testing.T) {
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
	failTheCatchUp(t, pair)
	before := latestVersionNumber(t, pair.taskA, pair.artifactID)

	ctx := context.Background()
	tx, err := pair.taskA.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := pair.taskA.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := pair.taskA.ApplyOps(joined, pair.artifactID, []model.EditOp{{
		Op: "replace", Find: "Bob's paragraph.", With: "Bob's paragraph, edited by the agent.",
	}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the agent's edit of the paragraph the room lacks: %v", err)
	}
	if _, err := pair.taskA.SnapshotVersion(joined, pair.artifactID, lostEditAgent); err != nil {
		t.Fatalf("the version of a write on a room behind the head = %v, want it written: the write is not refused as lost before its version", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	if after := latestVersionNumber(t, pair.taskA, pair.artifactID); after != before+1 {
		t.Errorf("the latest version is %d, want the write's version %d", after, before+1)
	}
	lost, verdict := ledger.LostOps(pair.artifactID)
	if !verdict {
		t.Fatal("the published write reached no verdict")
	}
	if !reflect.DeepEqual(lost, []int{0}) {
		t.Errorf("the published write's lost operations = %v, want [0]: the room behind the head does not hold the paragraph the write edited", lost)
	}
}

// failTheCatchUp runs task A's catch-up of the room behind the head on a reader that answers
// every read with an error, which is what a catch-up whose read fails meets
// (catchUpRoom, docs/room_catch_up.go:140-146): it returns the error, applies nothing, and
// leaves the room where it stood, neither failed nor caught up.
func failTheCatchUp(t *testing.T, pair processPair) {
	t.Helper()
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	if room == nil {
		t.Fatal("task A holds no room of the document, so there is no catch-up to fail")
	}
	outcome, err := pair.taskA.catchUpRoom(boundedContext(t, 30*time.Second), refusingReader{}, pair.artifactID, room)
	if err == nil {
		t.Fatalf("the catch-up on a reader that refuses every read = %v, nil; want its read's error", outcome)
	}
	if !roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room stands at the head after the failed catch-up, so nothing here is tested")
	}
	if failure := pair.taskA.roomFailure(pair.artifactID); failure != nil {
		t.Fatalf("the failed catch-up failed the room: %v; it leaves the room as it stood", failure)
	}
}

// refusingReader answers every read with an error, the reader a catch-up whose read fails has.
type refusingReader struct{}

func (refusingReader) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errRefusedRead
}

func (refusingReader) QueryRow(context.Context, string, ...any) pgx.Row {
	return errorRow{}
}

// errorRow is a row that answers errRefusedRead to whatever reads it.
type errorRow struct{}

func (errorRow) Scan(...any) error { return errRefusedRead }

var errRefusedRead = errors.New("test: the catch-up's read of the stored rows fails")

// parkDeletionOfTheWritesText parks in the room a browser's deletion of the top-level block whose
// own text is text, made on a copy of the state the write holds: the deletion names the write's
// own items, which the room does not hold, so the room parks it whole.
func parkDeletionOfTheWritesText(t *testing.T, service *Service, artifactID string, held *crdt.Doc, text string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(held, nil), nil); err != nil {
		t.Fatalf("give the browser the state the write holds: %v", err)
	}
	state := browser.StateVector()
	editDocTree(t, browser, withoutTopLevelBlock(text))
	applyParked(t, room, crdt.EncodeStateAsUpdateV1(browser, state))
}

// parkDeletionOfTheWritesItems is parkDeletionOfTheWritesText for a write whose operation has not
// run yet: the browser makes on the room decoded as the write's own client (buildFork) what the
// write's operation is to make, whose items are the write's own, of the same ids, and then
// deletes it.
func parkDeletionOfTheWritesItems(t *testing.T, service *Service, artifactID string, write *liveWrite) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room, nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	editDocTree(t, scratch, appendBlocks(t, agentInsertion+"\n"))
	parkDeletionOfTheWritesText(t, service, artifactID, scratch, agentInsertion)
}

// threeSharedUpdatesOneOfWhichDoesNotApply: three other processes answer the write's share query
// and the middle one's bytes do not apply. The verdict is the one the two that apply give, and
// the one that did not is logged and left out (lostWithSharedUpdates, docs/lostedit.go:188-212).
func threeSharedUpdatesOneOfWhichDoesNotApply(t *testing.T) {
	service, artifactID := lostEditService(t)
	service.addConnection(artifactID, service.nextConnection.Add(1), model.Actor{Kind: "user", ID: "alice"})
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	write := joinedLiveWrite(edit.ctx, artifactID)
	if write == nil || write.loss == nil {
		t.Fatal("the transaction's write recorded no inserted text, so there is nothing to judge")
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	logs, logger := testLogger(slog.LevelWarn)
	answers := []roomAnswer{
		{process: "task-b", holds: true, updates: sharedUpdateFrom(t, room, rewritingTopLevelBlock("Bravo paragraph.", "Bravo paragraph, bob."))},
		{process: "task-c", holds: true, updates: []byte{0x01, 0x02, 0x03}},
		{process: "task-d", holds: true, updates: sharedUpdateFrom(t, room, withoutTopLevelBlock("Alpha paragraph."))},
	}

	judged := writeStateDocumentInEitherTree(t, service, edit.ctx, artifactID, write)
	lost, err := lostWithSharedUpdates(logger, artifactID, write.loss, judged, answers)
	if err != nil {
		t.Fatalf("judge the write against the three shared updates: %v", err)
	}
	if !reflect.DeepEqual(lost, []int{0}) {
		t.Errorf("the lost operations are %v, want [0]: the third process's deletion takes the write's text", lost)
	}
	if logged := logs.String(); !strings.Contains(logged, "task-c") || !strings.Contains(logged, "judging without them") {
		t.Errorf("the log reads %q, want the middle process's updates named as left out", logged)
	}
	// The control: with the deletion left out, the two that apply lose nothing.
	if lost, err := lostWithSharedUpdates(logger, artifactID, write.loss, judged, answers[:2]); err != nil || len(lost) != 0 {
		t.Errorf("the lost operations without the deletion are %v (%v), want none", lost, err)
	}
}

// writeStateDocumentInEitherTree is a document holding the state write's operations left: the
// write's own fork at the base (baseForkOf) and, at the head, where the write holds none, the
// document the service builds from the state its operations left (WriteStateForTest, reached by
// reflection so this file names no head-only symbol).
func writeStateDocumentInEitherTree(t *testing.T, service *Service, ctx context.Context, artifactID string, write *liveWrite) *crdt.Doc {
	t.Helper()
	if fork := baseForkOf(write); fork != nil {
		return fork
	}
	values, held := callServiceHookForTest(t, service, "WriteStateForTest", ctx, artifactID)
	if !held || len(values) != 1 {
		t.Fatal("neither tree gave a document holding the write's own items")
	}
	doc, _ := values[0].Interface().(*crdt.Doc)
	if doc == nil {
		t.Fatal("the write's state is no document")
	}
	return doc
}

// sharedUpdateFrom is the update one other process shares of its room: an edit made on a copy of
// base, carried as the bytes that copy added.
func sharedUpdateFrom(t *testing.T, base *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) []byte {
	t.Helper()
	held := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(held, crdt.EncodeStateAsUpdateV1(base, nil), nil); err != nil {
		t.Fatalf("copy the document the other process holds: %v", err)
	}
	state := held.StateVector()
	editDocTree(t, held, edit)
	return crdt.EncodeStateAsUpdateV1(held, state)
}

// aParkOnlyCommitWithTheRoomEvicted: a browser's deletion of what the write is to insert waits on
// the write's own items, so the room logs a commit that only parks and the bytes wait to be
// stored on the document's advisory lock the write holds. The room is evicted before the
// version's capture, and another process holds an unstored edit of a disjoint paragraph.
func aParkOnlyCommitWithTheRoomEvicted(t *testing.T) {
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	before := latestVersionNumber(t, pair.taskA, pair.artifactID)

	ctx := context.Background()
	tx, err := pair.taskA.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := pair.taskA.Join(ctx, tx)
	defer ledger.Discard()
	if err := pair.taskA.JoinWrite(joined, pair.artifactID); err != nil {
		t.Fatalf("open the transaction's write: %v", err)
	}
	write := joinedLiveWrite(joined, pair.artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document once JoinWrite returned")
	}
	parkDeletionOfTheWritesItems(t, pair.taskA, pair.artifactID, write)
	pair.heldEditOnB(t, 1, bob, rewritingTopLevelBlock("Bravo paragraph.", "Bravo paragraph, bob."))
	pair.taskA.afterCaptureAuthorsTake = onFirst(pair.artifactID, func() {
		evictTheRoom(t, pair.taskA, pair.artifactID)
	})
	defer func() { pair.taskA.afterCaptureAuthorsTake = nil }()

	if _, err := pair.taskA.ApplyOps(joined, pair.artifactID, []model.EditOp{agentInsertOp}, lostEditAgent, nil); err != nil {
		t.Fatalf("the agent's insertion over the parked deletion: %v", err)
	}
	_, versionErr := pair.taskA.SnapshotVersion(joined, pair.artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(versionErr, &lost) {
		t.Fatalf("the version with the room evicted under the parked deletion = %v, want the write refused as lost", versionErr)
	}
	if !reflect.DeepEqual(lost.Ops, []int{0}) {
		t.Errorf("lost operations = %v, want [0]", lost.Ops)
	}
	ledger.Discard()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the refused write: %v", err)
	}
	pair.gateB.release()
	if after := latestVersionNumber(t, pair.taskA, pair.artifactID); after != before {
		t.Errorf("the latest version is %d, want the refused write to have written none above %d", after, before)
	}
}

// aQueuedBrowserParagraphWithTheRoomReloaded: a browser's paragraph whose append the store holds,
// so the write's own flushThrough queued it on the ledger, edited by the agent, with the room
// reloaded before the version's capture. The version is written as at the base.
func aQueuedBrowserParagraphWithTheRoomReloaded(t *testing.T) {
	service, artifactID, entered, release := heldAppendService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	awaitHeldAppend(t, entered)
	before := latestVersionNumber(t, service, artifactID)

	service.afterCaptureAuthorsTake = onFirst(artifactID, func() {
		evictTheRoom(t, service, artifactID)
		if err := service.warmLiveDocument(boundedContext(t, 30*time.Second), artifactID); err != nil {
			t.Errorf("reload the document's room: %v", err)
		}
	})
	defer func() { service.afterCaptureAuthorsTake = nil }()

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
		Op: "replace", Find: "Bob's paragraph.", With: "Bob's paragraph, edited by the agent.",
	}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the agent's edit inside the browser's paragraph: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, lostEditAgent); err != nil {
		t.Fatalf("the version with the room reloaded under it = %v, want it written", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	release()
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Errorf("the latest version is %d, want the write's version %d", after, before+1)
	}
}

// aRoomLostBeforeTheCapture: a warm edit that inserts text loses its room before the version's
// capture (evicted at afterCaptureAuthorsTake, which runs before refuseLostWrite). It commits
// where another process shared an edit of a disjoint paragraph, is refused as lost where that
// process shared a deletion of its text, and with nothing shared it commits as well.
func aRoomLostBeforeTheCapture(t *testing.T) {
	for _, shared := range []struct {
		name    string
		edit    func(*pmdoc.Node) *pmdoc.Node
		refused bool
	}{
		{name: "a disjoint edit shared", edit: rewritingTopLevelBlock("Bravo paragraph.", "Bravo paragraph, bob.")},
		{name: "a deletion of the write's text shared", edit: withoutTopLevelBlock("Alpha paragraph."), refused: true},
		{name: "nothing shared"},
	} {
		t.Run(shared.name, func(t *testing.T) {
			pair := newQueryProcesses(t)
			if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
				t.Fatalf("load task A's room: %v", err)
			}
			before := latestVersionNumber(t, pair.taskA, pair.artifactID)
			edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{
				Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
			})
			if shared.edit != nil {
				pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, shared.edit)
			}
			pair.taskA.afterCaptureAuthorsTake = onFirst(pair.artifactID, func() {
				evictTheRoom(t, pair.taskA, pair.artifactID)
			})
			defer func() { pair.taskA.afterCaptureAuthorsTake = nil }()

			_, versionErr := pair.taskA.SnapshotVersion(edit.ctx, pair.artifactID, lostEditAgent)
			var lost *ErrEditLost
			if shared.refused {
				if !errors.As(versionErr, &lost) {
					t.Fatalf("the version with the room lost and a deletion shared = %v, want the write refused as lost", versionErr)
				}
				edit.ledger.Discard()
				if err := edit.tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll back the refused write: %v", err)
				}
				pair.gateB.release()
				if after := latestVersionNumber(t, pair.taskA, pair.artifactID); after != before {
					t.Errorf("the latest version is %d, want none above %d", after, before)
				}
				return
			}
			if versionErr != nil {
				t.Fatalf("the version with the room lost = %v, want it written", versionErr)
			}
			if shared.edit != nil {
				pair.gateB.release()
			}
			if err := edit.ledger.Commit(edit.ctx); err != nil {
				t.Fatalf("commit the agent's write: %v", err)
			}
			if after := latestVersionNumber(t, pair.taskA, pair.artifactID); after != before+1 {
				t.Errorf("the latest version is %d, want the write's version %d", after, before+1)
			}
			// What the row with nothing shared loads is a count on the recorder, which is a
			// row of the head-only TestAgentEditsTouchOnlyTheirBlocks and no assertion here.
		})
	}
}

// aRoomLostBetweenCommitAndPublish: a warm edit that inserts text loses its room between its
// commit and its publish (evicted at beforePublish). It reports no lost operation: the verdict
// is judged at the stored head, which holds the write.
func aRoomLostBetweenCommitAndPublish(t *testing.T) {
	service, artifactID := lostEditService(t)
	service.addConnection(artifactID, service.nextConnection.Add(1), model.Actor{Kind: "user", ID: "alice"})
	evicted := false
	service.beforePublish = func(write *liveWrite) {
		if write.artifactID != artifactID || evicted {
			return
		}
		evicted = true
		evictTheRoom(t, service, artifactID)
	}
	defer func() { service.beforePublish = nil }()

	lost, verdict := committedEdit(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	if !evicted {
		t.Fatal("the write's publish never ran, so its room was never lost")
	}
	if !verdict || len(lost) != 0 {
		t.Fatalf("the published write's lost operations = %v (verdict %t), want a verdict with nothing lost", lost, verdict)
	}
}

// evictTheRoom evicts the document's room, bounded, as a write that loses the room it read does.
// An eviction waits for no document advisory lock, so a write holding one may run it
// (TestARoomCloseCompactionLeavesABusyDocumentForALaterCompaction).
func evictTheRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.Evict(boundedContext(t, 30*time.Second), artifactID); err != nil {
		t.Errorf("evict the document's room: %v", err)
	}
}
