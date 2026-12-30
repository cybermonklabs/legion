//go:build !race

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	editKept   = "Kept paragraph."
	editBefore = "Editable paragraph."
	editAfter  = "Revised paragraph."
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditPastTheDecodeCapRebuildsTheDocument(t *testing.T) {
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
	saved := savedVersionsOf(t, service, artifactID)

	leave := silentMember(t, service)
	_, err = applyEditPastDecodeCap(service, artifactID, precondition)
	leave()
	rebuildRefused(t, service, artifactID, "the edit beside a process that does not answer", err, roomUnanswered, editAfterAnswer, history)

	edit, err := applyEditPastDecodeCap(service, artifactID, precondition)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit past the decode cap: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, []crdt.ClientID{docstest.CapHistoryClient}, saved)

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

//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	appendEditHistory(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)
	saved := savedVersionsOf(t, service, artifactID)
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

	service.afterForkRead = onFirst(artifactID, func() { service.rebuilding.Store(artifactID, struct{}{}) })
	refused("another rebuild of the document", roomRebuilding, readThenEdit)
	service.rebuilding.Delete(artifactID)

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
	requireRebuiltEditHistory(t, service, artifactID, history, []crdt.ClientID{docstest.CapHistoryClient}, saved)
}

//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildIsRefusedByARoomLoadingInAnotherProcess(t *testing.T) {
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildIsRefusedByAMemberSilentPastTheWait(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	appendEditHistory(t, service, artifactID)
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	precondition := liveDocumentToken(t, service, artifactID)

	member := uuid.NewString()
	listenerConnection(t, service, member)
	answersFlush := func() {
		service.roomQueries.mu.Lock()
		queries := slices.Collect(maps.Keys(service.roomQueries.pending))
		service.roomQueries.mu.Unlock()
		for _, query := range queries {
			answer, err := json.Marshal(roomAnswerPart{ID: query, Process: member, Last: true})
			if err != nil {
				t.Error(err)
			}
			service.roomQueries.answer(context.Background(), string(answer))
		}
	}
	var mu sync.Mutex
	var asked []time.Time
	var answered int
	service.roomQueries.waitEach = func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		if asked = append(asked, time.Now()); len(asked) <= answered {
			answersFlush()
		}
		return roomQueryWait
	}
	refused := func(name string, answers int) {
		t.Helper()
		asked, answered = nil, answers
		_, err := applyEditPastDecodeCap(service, artifactID, precondition)
		ended := time.Now()
		rebuildRefused(t, service, artifactID, name, err, roomUnanswered, editAfterAnswer, history)
		mu.Lock()
		defer mu.Unlock()
		if len(asked) != answers+1 {
			t.Fatalf("%s: the edit asked %d questions under its lock, want %d and none after the one without an answer", name, len(asked), answers+1)
		}
		if waited := ended.Sub(asked[answers]); waited < roomQueryWait {
			t.Fatalf("%s: the edit answered %v after its last question, want it to wait %v for the silent member's answer", name, waited, roomQueryWait)
		}
	}
	refused("a member silent before the edit's copy", 0)
	refused("a member silent after the edit's copy", 1)
}

//nolint:paralleltest // its oversizedHistory fixture peaks at 543 MB of HeapInuse without the race detector (TestAnUndecodableHistoryLoadsAsDocumentUnloadable); keeping its million structs beside other tests would exceed this target's memory.
func TestAColdEditOfAHistoryAlreadyPastTheDecodeCapIsRefused(t *testing.T) {
	ops := []model.EditOp{{Op: "replace", Find: editBefore, With: editAfter}}
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	stored := func(more ...[]byte) (*Service, string) {
		t.Helper()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		appendUpdates(t, NewPgVersioned(service.store), artifactID, append([][]byte{typedParagraph(t, editBefore)}, more...)...)
		return service, artifactID
	}
	service, artifactID := stored()
	if edit, err := joinedApplyOps(service, artifactID, ops, agent, nil); err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("the edit of the paragraph alone: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}

	service, artifactID = stored(oversizedHistory(t)...)
	history := historyCountOf(t, service, artifactID)
	edit, err := joinedApplyOps(service, artifactID, ops, agent, nil)
	if !errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("a cold edit of a history already past the decode cap: changed %t, error %v; want ErrDocumentUnloadable and not ErrServiceUnavailable", edit.Changed, err)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused edit left the stored history %+v, want it as it was, %+v", now, history)
	}
}

func applyEditPastDecodeCap(service *Service, artifactID string, precondition *model.EditPrecondition) (EditOutcome, error) {
	ops := []model.EditOp{{Op: "replace", Find: editBefore, With: editAfter + "\n\n" + strings.Repeat("z\\\n", 8192) + "z"}}
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(WithReportedLoss(ctx), artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	})
	return outcome, err
}

func requireRebuiltEditHistory(t *testing.T, service *Service, artifactID string, history historyCount, replaced []crdt.ClientID, saved map[int]string) {
	t.Helper()
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("the edit left the stored history %+v, want one update at head %d", after, history.head+1)
	}
	retired, err := readRetiredClients(t.Context(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	for _, client := range replaced {
		if _, listed := retired[client]; !listed {
			t.Fatalf("the document's retired clients are %v, want every client of the replaced history %v", retired, replaced)
		}
	}
	if now := savedVersionsOf(t, service, artifactID); !maps.Equal(now, saved) {
		t.Fatalf("the rebuild left the saved versions %v, want them as they were, %v", now, saved)
	}
}

var editHistory struct {
	once   sync.Once
	stored []byte
}

func appendEditHistory(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editHistory.once.Do(func() {
		editHistory.stored = docstest.HistoryBelowDecodeCap(t, editKept+"\n\n"+editBefore, maxUpdateItems)
	})
	if editHistory.stored == nil {
		t.Fatal("building the shared edit history failed")
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, editHistory.stored)
}
