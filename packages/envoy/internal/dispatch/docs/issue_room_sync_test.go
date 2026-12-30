package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	issues := issueRoomSync{service: s}
	handler := issues.handler()
	lane := newRoomSyncLane(handler)
	handler.attach(lane)
	lane.push(func(ctx context.Context) { handler.channels[0].notified(ctx, issueKey) })
	for ctx.Err() == nil {
		work := lane.pop()
		if work == nil {
			return
		}
		work(ctx)
	}
}

func (s *Service) recheckResidentIssues(ctx context.Context) {
	issues := issueRoomSync{service: s}
	handler := issues.handler()
	lane := newRoomSyncLane(handler)
	handler.attach(lane)
	lane.pushConnected()
	for ctx.Err() == nil {
		work := lane.pop()
		if work == nil {
			return
		}
		work(ctx)
	}
}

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
	issues := issueRoomSync{service: service}
	handler := issues.handler()
	lane := newRoomSyncLane(handler)
	handler.attach(lane)

	writeIssueClosed(t, service.store, "DOC-1", true)
	issues.notified(ctx, "DOC-1")
	visit := lane.pop()
	if visit == nil {
		t.Fatal("the close notification did not queue the document")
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
	visit(ctx)
	if service.roomClosed(room) || service.srv.GetDoc(room) != live {
		t.Error("the queued close overrode a newer admission")
	}
}
