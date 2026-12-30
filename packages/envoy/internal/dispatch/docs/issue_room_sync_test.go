package docs

import (
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

func TestAQueuedIssueCloseDoesNotUndoANewerAdmission(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	seedServiceText(t, service, room, "Before the issue closes.")
	liveTree(t, service, room)
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("the document room did not load")
	}
	ctx := poolguard.WithTransactionTracking(t.Context())

	writeIssueClosed(t, service.store, "DOC-1", true)
	closed, err := service.readRoomIssueStates(ctx, issueDocumentsStatement, "DOC-1")
	if err != nil || len(closed) != 1 || closed[0].room != room || closed[0].read.open {
		t.Fatalf("the close notification read %v, %v; want the closed issue's one document %s", closed, err, room)
	}
	writeIssueClosed(t, service.store, "DOC-1", false)
	state := service.holdForAdmission(room)
	defer service.releaseAdmission(room, state)
	read, err := service.readIssue(ctx, service.store.Pool, room)
	if err != nil || !read.open {
		t.Fatalf("admission must see the reopened issue, got %v, %v", read, err)
	}
	state.mu.Lock()
	state.recordIssueLocked(read)
	service.unlockState(room, state)
	service.setRoomIssueOpen(ctx, room, closed[0].read, true)
	if service.roomClosed(room) || service.srv.GetDoc(room) != live {
		t.Error("the queued close overrode a newer admission")
	}
}
