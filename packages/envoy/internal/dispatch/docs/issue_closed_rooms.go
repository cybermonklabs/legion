package docs

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
)

type roomIssueState struct {
	room string
	open bool
}

const issueDocumentsStatement = `
	select a.id::text, i.closed_at is null
	from artifacts a join issues i on i.key = a.issue_key
	where a.issue_key = $1 and a.kind = 'doc'`

func (s *Service) readRoomIssueStates(ctx context.Context, sql string, arg any) ([]roomIssueState, error) {
	rows, err := s.store.Pool.Query(ctx, sql, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (roomIssueState, error) {
		var state roomIssueState
		err := row.Scan(&state.room, &state.open)
		return state, err
	})
}

func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	started := time.Now()
	states, err := s.readRoomIssueStates(ctx, issueDocumentsStatement, issueKey)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: read the open state of an issue's documents", "issue", issueKey, "error", err)
		}
		return
	}
	for _, state := range states {
		s.setRoomIssueOpen(ctx, state.room, issueRead{open: state.open, at: started}, true)
		s.hooks.countNotifiedIssueClose(state.room)
	}
}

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
	s.awaitSettlement(ctx, room)
	owns := func(*crdt.Doc) bool { return s.currentLoad(room) == load }
	if err := s.closePinnedRoom(ctx, room, owns, func() {}); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened",
			"room", room, "error", err)
	}
}
