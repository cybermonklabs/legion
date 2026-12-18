//go:build !race

// This file holds the rebuild of an edit past the decode cap, which the race build does not
// compile. The rebuild runs only past maxUpdateItems, a constant 1 << 20 items, so the history
// these tests build cannot be smaller. The edit rebuild's refusals in the edit's own words stay
// under the detector in edit_rebuild_refusal_test.go, and the shared rebuild's concurrent paths in
// the parallel tests of upload_rebuild_test.go. envoy-go-race-impossible's step "Test what the race
// build cannot run at all or at full size" runs them at full size.

package docs

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	editHistoryClient = 7
	editKept          = "Kept paragraph."
	editBefore        = "Editable paragraph."
	editAfter         = "Revised paragraph."
)

// An edit past the decode cap rebuilds only after every process can say no room is held. The
// rebuild keeps the edit, the retained paragraph's identity, and the open comment's anchor and
// margin record. The replaced history's client is retired.
func TestAnEditPastTheDecodeCapRebuildsTheDocument(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	appendEditHistory(t, service, artifactID)

	ctx := context.Background()
	const commentID = "00000000-0000-4000-8000-000000000031"
	const comment = "Anchored comment"
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, editKept, nil); err != nil {
		t.Fatalf("mark the comment's anchor: %v", err)
	}
	anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: commentID, Version: 1, Quote: editKept})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', $2, $3)
	`, commentID, comment, anchor); err != nil {
		t.Fatalf("create the anchored comment: %v", err)
	}
	if err := joinedProjectMark(service, artifactID, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: comment}, alice); err != nil {
		t.Fatalf("write the comment's margin record: %v", err)
	}
	before, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	keptID := before.Children[0].Attrs.BlockID
	if _, held := keptID.Get(); !held {
		t.Fatal("the kept paragraph has no block id before the edit")
	}
	before = nil
	precondition := liveDocumentToken(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)

	leave := silentMember(t, service)
	_, err = applyEditPastDecodeCap(service, artifactID, precondition)
	leave()
	rebuildRefused(t, service, artifactID, "the edit beside a process that does not answer", err, roomUnanswered, editAfterAnswer, history)

	edit, err := applyEditPastDecodeCap(service, artifactID, precondition)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit past the decode cap: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history)

	loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
	after, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the rebuilt tree: %v", err)
	}
	text, err := pmdoc.Render(after)
	if err != nil || !strings.Contains(text, editAfter) || strings.Contains(text, editBefore) {
		t.Fatalf("the rebuilt document does not hold the replacement of %q with %q: %v", editBefore, editAfter, err)
	}
	if id := after.Children[0].Attrs.BlockID; id != keptID {
		t.Fatalf("the kept paragraph's block id is %v after the rebuild, want %v", id, keptID)
	}
	if !holdsMark(after.Children[0], MarkComment, commentID) {
		t.Fatal("the kept paragraph holds no anchor mark of the open comment")
	}
	record, ok := loaded.Doc.GetMap(marksMapName).Get(commentID)
	if fields, isMap := record.(map[string]any); !ok || !isMap || fields["text"] != comment {
		t.Fatalf("the rebuilt margin holds %#v for the comment, want its record", record)
	}
	if stored := loadCommentAnchor(t, service, commentID); stored.Orphaned || stored.MarkID != commentID || stored.Quote != editKept {
		t.Fatalf("the comment's anchor is %+v after the rebuild, want its mark over %q", stored, editKept)
	}
}

// A rebuild is refused wherever a room may be open and while another rebuild holds the document.
// Each refusal leaves the history unchanged. Once the last room is evicted, the same edit rebuilds.
func TestAnEditsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	appendEditHistory(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)
	refused := func(name, cause, next string) {
		t.Helper()
		_, err := applyEditPastDecodeCap(service, artifactID, nil)
		rebuildRefused(t, service, artifactID, name, err, cause, next, history)
	}

	gone := registerProcess(t, service.store, service.buildCommit)
	refused("a live process that is no member", roomUnanswered, editAfterAnswer)
	gone()
	gone = registerProcess(t, service.store, service.buildCommit+"-next")
	refused("a live process of another build", roomOtherBuild, editAfterDeploy)
	gone()
	leave := silentMember(t, service)
	refused("a member this process cannot hear", roomUnanswered, editAfterAnswer)
	leave()

	// A rebuild that starts before the fork read refuses the read itself. Start it after the
	// read to reach the edit rebuild's refusal instead.
	service.afterForkRead = onFirst(artifactID, func() { service.rebuilding.Store(artifactID, struct{}{}) })
	refused("another rebuild of the document", roomRebuilding, readThenEdit)
	service.rebuilding.Delete(artifactID)

	// A room can start loading here after the cold read. It holds the room even before it can
	// hand out the document.
	var let func()
	var loaded <-chan error
	service.afterForkRead = onFirst(artifactID, func() { let, loaded = holdRoomLoad(t, service, artifactID) })
	refused("a room loading here after the cold read", roomOpenHere, closeThenEdit)
	service.afterForkRead = nil
	let()
	if err := testwait.Receive(t, "the room's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if err := service.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}

	edit, err := applyEditPastDecodeCap(service, artifactID, nil)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit with no room held: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history)
}

// The other process answers that a room still loading counts as held.
func TestAnEditsRebuildIsRefusedByARoomLoadingInAnotherProcess(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	pair := newSeededProcessPair(t, "Seed paragraph.\n")
	appendEditHistory(t, pair.taskA, pair.artifactID)
	pair.runRoomSync(t)
	history := historyCountOf(t, pair.taskA, pair.artifactID)

	let, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	_, err := applyEditPastDecodeCap(pair.taskA, pair.artifactID, nil)
	rebuildRefused(t, pair.taskA, pair.artifactID, "a room loading in another process", err, roomOpenElsewhere, closeThenEdit, history)
	let()
	if err := testwait.Receive(t, "task B's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
}

// A process that hears other members waits for every answer. Silence past the wait refuses the
// edit because another process may hold its room.
func TestAnEditsRebuildIsRefusedByAMemberSilentPastTheWait(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.roomQueries.wait = roomQueryWait
	appendEditHistory(t, service, artifactID)
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	silentMember(t, service)

	started := time.Now()
	_, err := applyEditPastDecodeCap(service, artifactID, nil)
	waited := time.Since(started)
	rebuildRefused(t, service, artifactID, "a member silent past the wait", err, roomUnanswered, editAfterAnswer, history)
	if waited < roomQueryWait {
		t.Fatalf("the rebuild answered after %v, want it to wait %v for the silent member's answer", waited, roomQueryWait)
	}
}

// applyEditPastDecodeCap applies, in one joined write, the edit every case here makes: it replaces
// the editable paragraph with more paragraphs than one earlier version of the history wrote, so
// the document's live state passes the decode cap whatever part of its margin the history left.
func applyEditPastDecodeCap(service *Service, artifactID string, precondition *model.EditPrecondition) (EditOutcome, error) {
	ops := []model.EditOp{{Op: "replace", Find: editBefore, With: editAfter + "\n\n" + strings.Repeat("z\n\n", 8192)}}
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	})
	return outcome, err
}

func requireRebuiltEditHistory(t *testing.T, service *Service, artifactID string, history historyCount) {
	t.Helper()
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("the edit left the stored history %+v, want one update at head %d", after, history.head+1)
	}
	retired, err := readRetiredClients(t.Context(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if _, listed := retired[editHistoryClient]; !listed {
		t.Fatalf("the document's retired clients are %v, want the replaced history's client %d among them", retired, editHistoryClient)
	}
}

// Cache only the encoded update so the four serial tests do not build the million-item history
// four times or keep the writer's decoded document alive between tests.
var editHistory struct {
	once   sync.Once
	stored []byte
}

func appendEditHistory(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editHistory.once.Do(func() { editHistory.stored = buildEditHistory(t) })
	if editHistory.stored == nil {
		t.Fatal("building the shared edit history failed")
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, editHistory.stored)
}

// As in the upload fixture, the first two versions establish how many items each replacement
// adds. Leave room for the comment and its margin record, but less than one more version.
func buildEditHistory(t *testing.T) []byte {
	t.Helper()
	const margin = 64
	writer := crdt.New(crdt.WithClientID(editHistoryClient))
	fragment := writer.GetXmlFragment(fragmentName)
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		markdown := editKept + "\n\n" + editBefore + "\n\n" + strings.Repeat(string('a'+rune(index%26))+"\n\n", 4096)
		next, err := pmdoc.ParseForWrite(markdown, tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	items := func(update []byte) uint64 {
		t.Helper()
		count, ok := updateItems(update)
		if !ok {
			t.Fatal("the history does not encode a single client's items")
		}
		return count
	}
	write(0)
	first := items(crdt.EncodeStateAsUpdateV1(writer, nil))
	write(1)
	added := items(crdt.EncodeStateAsUpdateV1(writer, nil)) - first
	versions := 1 + int((maxUpdateItems-margin-first)/added)
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count := items(stored); count > maxUpdateItems-margin || count+added <= maxUpdateItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within one version of %d items", versions, count, added, maxUpdateItems-margin)
	}
	return stored
}
