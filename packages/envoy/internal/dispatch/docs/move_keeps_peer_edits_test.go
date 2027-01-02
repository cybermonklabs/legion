//go:build testhooks

package docs

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	lateMoveEdit    = "the stale process saves the late edit"
	failedMoveEdit  = "a failed commit keeps the archive and the edit retries"
	queuedMoveEdit  = "the archive starts before the queued edit commits"
	retiredTextEdit = "the archive retires the owner of queued ordinary text"
)

func TestAPIMoveKeepsLatePeerEditsAfterMissedRelay(t *testing.T) {
	t.Parallel()
	t.Run("an unrelated edit reaches the room while an archived append waits", testAnUnrelatedEditReachesTheArchivedRoom)
	for _, mode := range []string{lateMoveEdit, failedMoveEdit, queuedMoveEdit, retiredTextEdit} {
		t.Run(mode, func(t *testing.T) {
			testAPIMoveKeepsLatePeerEdits(t, mode)
		})
	}
}

func testAnUnrelatedEditReachesTheArchivedRoom(t *testing.T) {
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "copper bells.\n\nvelvet curtains.\n\nwild violets.\n")
	settleCurrentGeneration(t, service, room)
	server := newTestServer(t, service)
	typist := dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	before := movePeerPageParagraphs(t, typist)
	if len(before) != 3 {
		t.Fatalf("the room starts with %+v, want three paragraphs", before)
	}
	var editErr error
	original := typist.doc.GetXmlFragment(fragmentName)
	late := docspeer.Transact(typist.doc, func(txn *crdt.Transaction) {
		editErr = typeInto("Weathered ", before[0].id)(txn, original)
	})
	if editErr != nil || len(late) == 0 {
		t.Fatalf("capture text in the owner that will be retired: %d bytes, %v", len(late), editErr)
	}
	takeQueryOwner(t, service, room)
	if _, err := joinedApplyOps(service, room, []model.EditOp{
		{Op: "move", Block: before[0].id, After: "block:" + before[1].id},
	}, editingSession, liveDocumentToken(t, service, room)); err != nil {
		t.Fatalf("move the first paragraph: %v", err)
	}
	history, err := readMoveMappings(t.Context(), service.store.Pool, room)
	if err != nil || !history.Present {
		t.Fatalf("the API move did not activate the archive: %+v, %v", history, err)
	}
	typist = dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	want := []movePeerParagraph{before[1], before[0], before[2]}
	if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, want) {
		t.Fatalf("after the move the paragraphs are %+v, want %+v", got, want)
	}

	fragment := typist.doc.GetXmlFragment(fragmentName)
	update := docspeer.Transact(typist.doc, func(txn *crdt.Transaction) {
		editErr = typeInto("Bright ", before[2].id)(txn, fragment)
	})
	if editErr != nil || len(update) == 0 {
		t.Fatalf("type in the unmoved paragraph: %d bytes, %v", len(update), editErr)
	}
	landed := make(chan struct{}, 1)
	live := service.srv.GetDoc(room)
	unsubscribe := live.OnUpdate(func(raw []byte, _ any) {
		if slices.Equal(raw, update) {
			landed <- struct{}{}
		}
	})
	defer unsubscribe()
	answers := watchAnswers(typist.connection)
	head := storedHead(t, service.store, room)
	unlock := holdDocumentLock(t, service.store, room)
	defer unlock()
	typist.sendSync(ygsync.EncodeUpdate(update))
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-landed:
	case <-timer.C:
		t.Fatal("ordinary typing in an unmoved paragraph did not reach the live archived room while PostgreSQL held its append lock")
	}
	answers.pingAnsweredFirst(t, typist.connection, room, "the page to keep answering while the append is held",
		"the edit received a positive receipt while its append lock was held")
	if got := storedHead(t, service.store, room); got != head {
		t.Fatalf("typing advanced the durable head from %d to %d while its append lock was held", head, got)
	}
	unlock()
	if got := answers.awaitStatus(t, 1, "the ordinary edit's durable receipt"); got != 1 {
		t.Fatalf("the ordinary edit received SyncStatus %d, want 1", got)
	}
	tree, err := service.storedTree(t.Context(), room)
	if err != nil {
		t.Fatalf("read the durable document: %v", err)
	}
	want[2].text = "Bright wild violets."
	if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
		t.Fatalf("after the receipt the durable paragraphs are %+v, want %+v", got, want)
	}

	checkpoint := []byte{0xff}
	if _, err := service.store.Pool.Exec(t.Context(), `
		update doc_room_state set move_checkpoint = $2 where artifact_id = $1
	`, room, checkpoint); err != nil {
		t.Fatalf("make the stored move checkpoint unreadable: %v", err)
	}
	typist = dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	newFragment := typist.doc.GetXmlFragment(fragmentName)
	later := docspeer.Transact(typist.doc, func(txn *crdt.Transaction) {
		editErr = typeInto("Two ", before[2].id)(txn, newFragment)
	})
	if editErr != nil || len(later) == 0 {
		t.Fatalf("type in the unmoved paragraph with an unreadable checkpoint: %d bytes, %v", len(later), editErr)
	}
	sendMovePeerFrame(t, typist, ygsync.EncodeUpdate(later), "new ordinary typing with an unreadable checkpoint")
	tree, err = service.storedTree(t.Context(), room)
	if err != nil {
		t.Fatalf("read the durable document with an unreadable checkpoint: %v", err)
	}
	want[2].text = "Two Bright wild violets."
	if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
		t.Fatalf("after the second receipt the durable paragraphs are %+v, want %+v", got, want)
	}
	archive, err := readMoveArchive(t.Context(), service.store.Pool, room)
	if err != nil || !slices.Equal(archive.checkpoint, checkpoint) {
		t.Fatalf("ordinary typing changed the unreadable checkpoint to %x (read error %v)", archive.checkpoint, err)
	}
	if kept, err := readMoveMappings(t.Context(), service.store.Pool, room); err != nil || !reflect.DeepEqual(kept, history) {
		t.Fatalf("ordinary typing changed the move correspondence from %+v to %+v (read error %v)", history, kept, err)
	}
	head = storedHead(t, service.store, room)
	previous := len(typist.statuses)
	typist.sendSync(ygsync.EncodeUpdate(late))
	typist.readUntil("the archive's answer to text at a retired owner", func() bool { return len(typist.statuses) > previous })
	if got := typist.statuses[previous:]; !slices.Equal(got, []uint64{0}) {
		t.Fatalf("text in a retired owner received SyncStatus %v with an unreadable checkpoint, want 0", got)
	}
	if got := storedHead(t, service.store, room); got != head {
		t.Fatalf("text in a retired owner advanced the durable head from %d to %d with an unreadable checkpoint", head, got)
	}
}

func TestArchivedRoomShowsAuthoredTypingWhileAppendWaits(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "copper bells.\n\nvelvet curtains.\n\nwild violets.\n")
	settleCurrentGeneration(t, service, room)
	server := newTestServer(t, service)
	typist := dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	before := movePeerPageParagraphs(t, typist)
	if len(before) != 3 {
		t.Fatalf("the room starts with %+v, want three paragraphs", before)
	}
	takeQueryOwner(t, service, room)
	if _, err := joinedApplyOps(service, room, []model.EditOp{
		{Op: "move", Block: before[0].id, After: "block:" + before[1].id},
	}, editingSession, liveDocumentToken(t, service, room)); err != nil {
		t.Fatalf("move the first paragraph: %v", err)
	}
	if history, err := readMoveMappings(t.Context(), service.store.Pool, room); err != nil || !history.Present {
		t.Fatalf("the move did not activate the archive: %+v, %v", history, err)
	}
	typist = dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	target, err := textOfBlock(typist.doc.GetXmlFragment(fragmentName), before[2].id)
	if err != nil {
		t.Fatal(err)
	}
	update := docspeer.Transact(typist.doc, func(txn *crdt.Transaction) {
		target.Insert(txn, target.Len(), "x", crdt.Attributes{
			"proofAuthored": map[string]any{"by": "human:alice", "id": nil},
		})
	})
	clocks, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	ranges := clocks.Inserts.Ranges(typist.doc.ClientID())
	if len(clocks.Inserts.Clients()) != 1 || len(ranges) != 1 || ranges[0].Len != 3 || !clocks.Deletes.IsEmpty() {
		t.Fatalf("the attributed keystroke needs three new clocks and no deletions, got %+v", clocks)
	}

	landed := make(chan struct{}, 1)
	unsubscribe := service.srv.GetDoc(room).OnUpdate(func(raw []byte, _ any) {
		if slices.Equal(raw, update) {
			landed <- struct{}{}
		}
	})
	defer unsubscribe()
	answers := watchAnswers(typist.connection)
	head := storedHead(t, service.store, room)
	unlock := holdDocumentLock(t, service.store, room)
	defer unlock()
	typist.sendSync(ygsync.EncodeUpdate(update))
	select {
	case <-landed:
	case <-time.After(5 * time.Second):
		t.Fatal("the attributed keystroke did not reach the live archived room while PostgreSQL held its append lock")
	}
	answers.pingAnsweredFirst(t, typist.connection, room, "the page to keep answering while the append is held",
		"the attributed keystroke received a positive receipt while its append lock was held")
	if got := storedHead(t, service.store, room); got != head {
		t.Fatalf("the attributed keystroke advanced the durable head from %d to %d under the lock", head, got)
	}
	unlock()
	if got := answers.awaitStatus(t, 1, "the attributed keystroke's durable receipt"); got != 1 {
		t.Fatalf("the attributed keystroke received SyncStatus %d, want 1", got)
	}
	tree, err := service.storedTree(t.Context(), room)
	if err != nil {
		t.Fatal(err)
	}
	want := []movePeerParagraph{before[1], before[0], before[2]}
	want[2].text += "x"
	if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
		t.Fatalf("the durable paragraphs are %+v, want %+v", got, want)
	}
}

func testAPIMoveKeepsLatePeerEdits(t *testing.T, mode string) {
	t.Helper()
	const seed = "copper bells.\n\nvelvet curtains.\n"
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindRelay}})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	room := createDocument(t, pair.database, "Late typing during an API move")
	pair.artifactID = room
	seedServiceText(t, pair.taskA, room, seed)
	settleCurrentGeneration(t, pair.taskA, room)
	pair.openReader(t, pair.serverA, "mover")
	takeQueryOwner(t, pair.taskA, room)
	oldView := liveDocumentToken(t, pair.taskA, room)
	if oldView == nil || oldView.Document == "" {
		t.Fatal("the API mover has no token for the seeded document")
	}

	readStored := func() []movePeerParagraph {
		t.Helper()
		tree, err := pair.taskA.storedTree(t.Context(), room)
		if err != nil {
			t.Fatalf("read the durable document: %v", err)
		}
		return movePeerParagraphs(tree)
	}
	before := readStored()
	if len(before) != 2 || before[0].kind != "paragraph" || before[1].kind != "paragraph" ||
		before[0].text != "copper bells." || before[1].text != "velvet curtains." ||
		before[0].id == "" || before[1].id == "" || before[0].id == before[1].id {
		t.Fatalf("the seed has %+v, want two paragraphs with the seeded text and distinct block IDs", before)
	}
	moved, crossed := before[0].id, before[1].id
	wantMoved := []movePeerParagraph{
		{kind: "paragraph", id: crossed, text: "velvet curtains."},
		{kind: "paragraph", id: moved, text: "copper bells."},
	}
	wantEdited := []movePeerParagraph{
		{kind: "paragraph", id: crossed, text: "Crimson velvet curtains."},
		{kind: "paragraph", id: moved, text: "Weathered copper bells."},
	}
	if mode == retiredTextEdit {
		wantEdited[0].text = before[1].text
	}
	requireStored := func(after string, want []movePeerParagraph) {
		t.Helper()
		if got := readStored(); !slices.Equal(got, want) {
			t.Fatalf("after %s the durable paragraphs are %+v, want %+v in order with each paragraph's exact text once", after, got, want)
		}
	}

	typist := dialWritableStatusFramePage(t, pair.serverB.URL, room)
	typist.handshake()
	awaitRelayRoom(t, pair.taskB, room)
	waitForLandedAppends(t, pair.taskB, room)
	if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, before) {
		t.Fatalf("the typist starts with %+v, want the API mover's view %+v", got, before)
	}
	if roomBehind(t, pair.taskB, room) {
		t.Fatal("process B is already behind before the move")
	}
	var editErr error
	fragment := typist.doc.GetXmlFragment(fragmentName)
	update := docspeer.Transact(typist.doc, func(txn *crdt.Transaction) {
		if editErr = typeInto("Weathered ", moved)(txn, fragment); editErr == nil && mode != retiredTextEdit {
			editErr = typeInto("Crimson ", crossed)(txn, fragment)
		}
	})
	if editErr != nil || len(update) == 0 {
		t.Fatalf("capture the typist's old-view edit: %d bytes, %v", len(update), editErr)
	}
	if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, []movePeerParagraph{wantEdited[1], wantEdited[0]}) {
		t.Fatalf("the typist's local edit produced %+v, want both edits in the original order %+v", got, []movePeerParagraph{wantEdited[1], wantEdited[0]})
	}
	previous := len(typist.statuses)
	if mode == queuedMoveEdit || mode == retiredTextEdit {
		pair.gateB.hold()
		defer pair.gateB.release()
		typist.sendSync(ygsync.EncodeUpdate(update))
		waitFor(t, roomWait(t), "the ordinary edit to reach the queued writer before a move", func() bool {
			return pair.gateB.waiting.Load() == 1
		})
		requireStored("the ordinary edit waiting to append", before)
	}

	if _, err := joinedApplyOps(pair.taskA, room, []model.EditOp{{Op: "move", Block: moved, After: "block:" + crossed}}, editingSession, oldView); err != nil {
		t.Fatalf("move block %q after %q through the API: %v", moved, crossed, err)
	}
	afterRelaySends(t, pair)
	requireStored("the API move", wantMoved)
	moveHead := storedHead(t, pair.database, room)
	if !roomBehind(t, pair.taskB, room) {
		t.Fatal("process B already caught up to the durable move before receiving the late edit")
	}

	if mode != lateMoveEdit {
		historyBefore, err := readMoveMappings(t.Context(), pair.database.Pool, room)
		if err != nil || !historyBefore.Present {
			t.Fatalf("read the durable API move archive before the late update: %+v, %v", historyBefore, err)
		}
		var failure *commitFailure
		if mode == failedMoveEdit {
			failure = armCommitFailure(t, pair.database, room)
			typist.sendSync(ygsync.EncodeUpdate(update))
			failure.failTheWaitingCommit(t)
		} else {
			pair.gateB.release()
		}
		for len(typist.statuses) == previous && typist.ended == nil {
			typist.readOne("the refusal of the original Update")
		}
		for _, status := range typist.statuses[previous:] {
			if status != 0 {
				t.Fatalf("the original Update received SyncStatus %d before its successful replay", status)
			}
		}
		if head := storedHead(t, pair.database, room); head != moveHead {
			t.Fatalf("the refused Update advanced the durable head from %d to %d", moveHead, head)
		}
		requireStored("the refused Update", wantMoved)
		historyAfter, err := readMoveMappings(t.Context(), pair.database.Pool, room)
		if err != nil || !reflect.DeepEqual(historyBefore, historyAfter) {
			t.Fatalf("the refused Update changed the move archive from %+v to %+v (read error %v)", historyBefore, historyAfter, err)
		}
		if failure != nil {
			failure.disarm(t)
		}

		if err := pair.taskB.Evict(t.Context(), room); err != nil {
			t.Fatalf("evict the room after the append failed: %v", err)
		}
		typist = dialWritableStatusFramePage(t, pair.serverB.URL, room)
		typist.handshake()
		if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, wantMoved) {
			t.Fatalf("the reopened room has %+v after the refused Update, want %+v", got, wantMoved)
		}
	}

	sendMovePeerFrame(t, typist, ygsync.EncodeUpdate(update), "the late browser Update")
	waitForLandedAppends(t, pair.taskB, room)
	if head := storedHead(t, pair.database, room); head <= moveHead {
		t.Fatalf("the browser Update was acknowledged but the durable head is %d, want a write after the move at %d", head, moveHead)
	}
	requireStored("the late browser Update", wantEdited)

	if result := compactAged(t, pair.taskA.persistence.pgVersioned(), pair.database, room); result.outcome != compactCompacted || result.deleted == 0 {
		t.Fatalf("compact the move and the peer's edit in Postgres: %+v", result)
	}
	folded := storedRows(t, pair.database, room)
	if len(folded) != 1 {
		t.Fatalf("the compaction left durable update rows %v, want one folded row", rowVersions(folded))
	}
	requireStored("compaction", wantEdited)

	if err := pair.taskB.Evict(t.Context(), room); err != nil {
		t.Fatalf("evict process B's room before the retry: %v", err)
	}
	retry := dialWritableStatusFramePage(t, pair.serverB.URL, room)
	retry.handshake()
	if got := movePeerPageParagraphs(t, retry); !slices.Equal(got, wantEdited) {
		t.Fatalf("the reconnected browser reads %+v, want %+v", got, wantEdited)
	}
	sendMovePeerFrame(t, retry, ygsync.EncodeUpdate(update), "the identical raw Update retry")
	waitForLandedAppends(t, pair.taskB, room)
	requireStored("the identical raw Update retry", wantEdited)
	sendMovePeerFrame(t, retry, encodeSyncStep2Update(update), "the identical bytes in SyncStep2")
	waitForLandedAppends(t, pair.taskB, room)
	requireStored("the identical bytes in SyncStep2", wantEdited)
	requireRowsAsStored(t, pair.database, room, folded)
}

type movePeerParagraph struct {
	kind string
	id   string
	text string
}

func movePeerParagraphs(tree *pmdoc.Node) []movePeerParagraph {
	paragraphs := make([]movePeerParagraph, 0, len(tree.Children))
	for _, block := range tree.Children {
		paragraphs = append(paragraphs, movePeerParagraph{kind: block.Type, id: block.ID(), text: blockTextOf(block)})
	}
	return paragraphs
}

func movePeerPageParagraphs(t *testing.T, page *statusFramePage) []movePeerParagraph {
	t.Helper()
	tree, err := treeOf(page.doc)
	if err != nil {
		t.Fatalf("read the browser's document: %v", err)
	}
	return movePeerParagraphs(tree)
}

func sendMovePeerFrame(t *testing.T, page *statusFramePage, frame []byte, what string) {
	t.Helper()
	previous := len(page.statuses)
	page.sendSync(frame)
	page.readTheAnswers("the room's SyncStatus for " + what)
	if got := page.statuses[previous:]; !slices.Equal(got, []uint64{1}) {
		t.Fatalf("the room answered %s with SyncStatus %v, want one success", what, got)
	}
}
