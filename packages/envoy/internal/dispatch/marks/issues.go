package marks

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// WriteIssueState stores what the person marked on the issue. state.Dismissed holds the pinned items.
func WriteIssueState(ctx context.Context, tx pgx.Tx, login, issueKey string, state model.UserIssueState) error {
	pins, err := json.Marshal(state.Dismissed)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned, last_read_seq, pinned_items, seq)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (login, issue_key) do update set
			pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,
			pinned_items = excluded.pinned_items, seq = excluded.seq
	`, login, issueKey, state.Pinned, state.LastReadSeq, pins, state.Seq)
	return err
}
