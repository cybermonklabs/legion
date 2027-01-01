package graphcensus

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// CopiesOwed is what a database still owes of a build that wrote no delivery intents.
// FallbackCopies is how many copies of a mention that build held back and never settled, which
// nothing sends. CommentEvents is how many new comments' unpublished events have a mention attempt
// with no delivery intent, which the outbox publishes as any other event. A later event of such a
// comment, its edit say, is owed to nobody: that build held back a copy of the new comment alone.
type CopiesOwed struct {
	FallbackCopies int64
	CommentEvents  int64
}

const copiesOwedBeforeIntentsQuery = `
	select (select count(*) from comment_fallback_copies where settled_at is null),
	       (select count(*) from event_delivery_outstanding q join event_delivery e on e.id = q.id
	        where e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
	          and e.type = 'comment.created'
	          and exists (
	              select 1 from comment_deliveries d
	              where d.comment_id = (e.payload ->> 'id')::uuid
	                and not exists (
	                    select 1 from delivery_intents i
	                    where i.post_kind = 'comment' and i.post_id = d.comment_id
	                      and i.target = d.target and i.attempt = d.attempt
	                )
	          ))
`

// CopiesOwedBeforeIntents counts what database still owes of a build that wrote no delivery
// intents. A fallback copy counts whatever its comment's attempts are: an attempt that got its
// intent later leaves the copy as it was.
func CopiesOwedBeforeIntents(ctx context.Context, database *store.Store) (CopiesOwed, error) {
	var owed CopiesOwed
	if err := database.Pool.QueryRow(ctx, copiesOwedBeforeIntentsQuery).Scan(&owed.FallbackCopies, &owed.CommentEvents); err != nil {
		return CopiesOwed{}, fmt.Errorf("count the copies a build before the delivery intents owes: %w", err)
	}
	return owed, nil
}
