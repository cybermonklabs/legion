package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type roomIssueState struct {
	room string
	read issueRead
}

const issueDocumentsStatement = `
	select a.id::text, i.closed_at is null
	from artifacts a join issues i on i.key = a.issue_key
	where a.issue_key = $1 and a.kind = 'doc'`

const residentIssuesStatement = `
	select a.id::text, coalesce(i.closed_at is null, true)
	from artifacts a left join issues i on i.key = a.issue_key
	where a.id = any($1::uuid[]) and a.kind = 'doc'`

func (s *Service) readRoomIssueStates(ctx context.Context, sql string, arg any) ([]roomIssueState, error) {
	var states []roomIssueState
	err := s.inBackgroundTx(ctx, "the document issue states read", func(ctx context.Context, tx pgx.Tx) error {
		at := time.Now()
		rows, err := tx.Query(ctx, sql, arg)
		if err != nil {
			return err
		}
		states, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (roomIssueState, error) {
			state := roomIssueState{read: issueRead{at: at}}
			err := row.Scan(&state.room, &state.read.open)
			return state, err
		})
		return err
	})
	return states, err
}

type issueRoomUpdate struct {
	read     issueRead
	notified bool
}

type issueRoomSync struct {
	service *Service
	lane    *roomSyncLane
	rooms   []string
	pending map[string]issueRoomUpdate
	turn    func(context.Context)
}

func (i *issueRoomSync) handler() roomSyncHandler {
	return roomSyncHandler{
		channels:  []roomSyncChannel{{name: issueOpenChangedChannel, notified: i.notified}},
		connected: i.recheck,
		attach: func(lane *roomSyncLane) {
			i.lane = lane
			i.turn = i.visit
		},
	}
}

func (i *issueRoomSync) notified(ctx context.Context, issueKey string) {
	states, err := i.service.readRoomIssueStates(ctx, issueDocumentsStatement, issueKey)
	if err != nil {
		if ctx.Err() == nil {
			i.service.log().Error("dispatch: read the open state of an issue's documents", "issue", issueKey, "error", err)
		}
		return
	}
	i.enqueue(states, true)
}

func (i *issueRoomSync) recheck(ctx context.Context) {
	rooms := i.service.residentLoadedRooms()
	seen := make(map[string]struct{}, len(rooms))
	for _, room := range rooms {
		seen[room] = struct{}{}
	}
	i.service.rooms.Range(func(key, _ any) bool {
		room := key.(string)
		if _, held := seen[room]; !held {
			seen[room] = struct{}{}
			rooms = append(rooms, room)
		}
		return true
	})
	if len(rooms) == 0 {
		return
	}
	states, err := i.service.readRoomIssueStates(ctx, residentIssuesStatement, rooms)
	if err != nil {
		if ctx.Err() == nil {
			i.service.log().Error("dispatch: read the open state of the resident documents' issues", "rooms", len(rooms), "error", err)
		}
		return
	}
	i.enqueue(states, false)
}

func (i *issueRoomSync) enqueue(states []roomIssueState, notified bool) {
	if len(states) == 0 {
		return
	}
	start := len(i.rooms) == 0
	if start {
		i.pending = make(map[string]issueRoomUpdate, len(states))
		i.rooms = make([]string, 0, len(states))
	}
	for _, state := range states {
		prior, queued := i.pending[state.room]
		if !queued {
			i.rooms = append(i.rooms, state.room)
		}
		i.pending[state.room] = issueRoomUpdate{read: state.read, notified: notified || prior.notified}
	}
	if start {
		i.lane.push(i.turn)
	}
}

func (i *issueRoomSync) visit(ctx context.Context) {
	room := i.rooms[0]
	i.rooms[0] = ""
	i.rooms = i.rooms[1:]
	update := i.pending[room]
	delete(i.pending, room)
	i.service.setRoomIssueOpen(ctx, room, update.read, update.notified)
	if update.notified {
		i.service.hooks.countNotifiedIssueClose(room)
	}
	if ctx.Err() == nil && len(i.rooms) != 0 {
		i.lane.push(i.turn)
	} else {
		i.rooms, i.pending = nil, nil
	}
}
