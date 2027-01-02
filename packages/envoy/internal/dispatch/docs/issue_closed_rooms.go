package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueRoomChange struct {
	open    bool
	changed bool
	revoked []connectionIssueAdmission
	owes    bool
}

func (s *Service) recordIssueChangeLocked(state *roomState, read issueRead) issueRoomChange {
	closed := state.closed
	state.recordIssueLocked(read)
	change := issueRoomChange{open: !state.closed, changed: closed != state.closed}
	for id, admission := range state.issueAdmissions {
		if admission.open != change.open {
			delete(state.issueAdmissions, id)
			change.revoked = append(change.revoked, admission)
		}
	}
	if change.changed && !change.open {
		state.roomGeneration = s.nextRoomGeneration()
		state.settleFailures = 0
		change.owes = s.takeOverSettlementLocked(state)
	}
	return change
}

func (change issueRoomChange) closesRoom() bool {
	return change.changed || len(change.revoked) > 0
}

var errIssueAdmissionRevoked = errors.New("the document's issue closed or reopened")

func (change issueRoomChange) cancel() {
	for _, admission := range change.revoked {
		if admission.cancel != nil {
			admission.cancel(storeHoldClose{cause: errIssueAdmissionRevoked})
		}
	}
}

func (s *Service) setRoomIssueOpen(ctx context.Context, room string, read issueRead, notified bool) {
	load := s.currentLoad(room)
	s.issueSeams.beforeWake(room)
	state := s.lockExistingState(room)
	if state == nil {
		s.issueSeams.afterMissingRecord(room)
		if notified {
			s.closeRoomForIssue(ctx, room, load)
		}
		return
	}
	change := s.recordIssueChangeLocked(state, read)
	s.unlockState(room, state)
	if !change.closesRoom() {
		return
	}
	s.closeRoomForIssue(ctx, room, load)
	change.cancel()
	if change.owes {
		s.scheduleSettle(room)
	}
	if !notified {
		s.hooks.countRecheckedIssueClose(room)
	}
}

func (s *Service) closeRoomForIssue(ctx context.Context, room string, load *roomLoad) {
	if load == nil {
		return
	}
	if err := s.awaitSettlement(ctx, room); err != nil {
		s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
	}
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	owns := func(*crdt.Doc) bool { return s.currentLoad(room) == load }
	if err := s.closePinnedRoom(ctx, room, owns, func() {}); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened",
			"room", room, "error", err)
	}
}
