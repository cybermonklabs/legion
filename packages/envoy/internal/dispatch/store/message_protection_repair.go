package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RepairMessageProtectionUnderOwners adds copied-source protection that a stored message should have had from the start:
// to the message, to each reply that quotes it or quotes such a reply, and to the message events of each.
// An edit must not call it, since a reply holds the words it quoted before the edit and keeps their protection.
// The caller took owners before any item row, and an item of any other owner returns an error for caller rollback.
func RepairMessageProtectionUnderOwners(ctx context.Context, tx pgx.Tx, owners []Owner, message string) error {
	rows, err := tx.Query(ctx, `with recursive chain as (
		select id, created_at as ordered_at, 0 as depth from public.messages where id = $1::uuid
		union all
		select reply.id, greatest(reply.created_at, chain.ordered_at), chain.depth + 1
		from chain join public.messages reply on reply.in_reply_to = chain.id
		where reply.replies_to_quote is not null or reply.replies_to_block is not null
	) select chain.id::text from chain order by chain.ordered_at, chain.depth, chain.id`, message)
	if err != nil {
		return fmt.Errorf("read the replies that quote message %s: %w", message, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the replies that quote message %s: %w", message, err)
	}
	for _, id := range ids {
		if err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", id); err != nil {
			return fmt.Errorf("refresh message %s's copied protection: %w", id, err)
		}
		if err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "events",
			"t.type like 'message.%' and coalesce(t.payload ->> 'message_id', t.payload ->> 'id') = $1", id); err != nil {
			return fmt.Errorf("refresh message %s's copied events: %w", id, err)
		}
	}
	return nil
}
