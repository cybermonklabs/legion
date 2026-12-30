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

func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	states, err := s.readRoomIssueStates(ctx, issueDocumentsStatement, issueKey)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: read the open state of an issue's documents", "issue", issueKey, "error", err)
		}
		return
	}
	for _, state := range states {
		s.setRoomIssueOpen(ctx, state.room, state.read, true)
		s.hooks.countNotifiedIssueClose(state.room)
	}
}
