package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// LoadOrStoreRoleCommentSends answers the comment sends that event eventID's copy to role names. The
// first list committed for the event and role is the copy's list for good, an empty one included, so
// every try of the copy names the same sends whatever sends its caller proposes.
//
// tx must run at READ COMMITTED: the insert waits for another transaction's uncommitted list, and
// only a later statement with a snapshot of its own sees that list once it commits.
func LoadOrStoreRoleCommentSends(ctx context.Context, tx pgx.Tx, eventID int64, role string, sends []contracts.DispatchCommentSend) ([]contracts.DispatchCommentSend, error) {
	if sends == nil {
		sends = []contracts.DispatchCommentSend{}
	}
	proposed, err := json.Marshal(sends)
	if err != nil {
		return nil, fmt.Errorf("encode the comment sends of event %d to role %s: %w", eventID, role, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into public.outbox_role_comment_sends (event_id, role, comment_sends)
		values ($1, $2, $3)
		on conflict (event_id, role) do nothing
	`, eventID, role, proposed); err != nil {
		return nil, fmt.Errorf("store the comment sends of event %d to role %s: %w", eventID, role, err)
	}
	var stored []byte
	if err := tx.QueryRow(ctx, `
		select comment_sends from public.outbox_role_comment_sends
		where event_id = $1 and role = $2
	`, eventID, role).Scan(&stored); err != nil {
		return nil, fmt.Errorf("read the comment sends of event %d to role %s: %w", eventID, role, err)
	}
	var frozen []contracts.DispatchCommentSend
	if err := json.Unmarshal(stored, &frozen); err != nil {
		return nil, fmt.Errorf("decode the comment sends of event %d to role %s: %w", eventID, role, err)
	}
	return frozen, nil
}
