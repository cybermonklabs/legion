package textversions

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// itemVectorSQL is the keyword vector of a comment's, a message's or an ask's body, as the item's
// own search column makes it (search_vector over search_text, 0087): what insertVersionsQuery
// writes, and what RewriteAskOpenedVersion writes again.
func itemVectorSQL(body string) string {
	return `search_vector('', search_text(` + body + `))`
}

// lockFillTableQuery takes the fill's cursor table in exclusive mode. Every batch of the fill and of
// the pass locks the cursor row for update first, or creates it where none is (lockCursor), and
// either waits behind this lock; a plain read of the row does not.
const lockFillTableQuery = `lock table public.search_text_versions_fill in exclusive mode`

// rewriteAskOpenedVersionQuery rewrites the version of ask $1's ask.opened event from the event's
// payload, with the body and the vector the fill makes of it (askBodySQL, itemVectorSQL).
var rewriteAskOpenedVersionQuery = `
	update public.search_text_versions v
	   set body = opened.body, search = ` + itemVectorSQL("opened.body") + `
	  from (select e.id, ` + askBodySQL + ` as body
	          from public.events e
	         where e.type = 'ask.opened' and e.payload->>'id' = $1::text) opened
	 where v.kind = 'ask' and v.id = $1::text and v.event_id = opened.id`

// RewriteAskOpenedVersion keeps the keyword version of ask askID's ask.opened event to the event's
// payload as tx has just changed it. It takes the fill's cursor table first (lockFillTableQuery),
// whether or not the fill has made its cursor row: a batch that read the event before the change
// has then committed its version, which the rewrite finds, and a batch that has not read it waits
// for tx and reads the changed payload. It writes no cursor row, so the fill's holder and rules are
// the fill's alone.
func RewriteAskOpenedVersion(ctx context.Context, tx pgx.Tx, askID string) error {
	if _, err := tx.Exec(ctx, lockFillTableQuery); err != nil {
		return fmt.Errorf("lock the keyword fill's cursor: %w", err)
	}
	if _, err := tx.Exec(ctx, rewriteAskOpenedVersionQuery, askID); err != nil {
		return fmt.Errorf("rewrite the keyword version of ask %s's opening: %w", askID, err)
	}
	return nil
}
