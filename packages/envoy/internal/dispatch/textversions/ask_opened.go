package textversions

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockFillTableQuery takes the fill's cursor table in exclusive mode. Every batch of the fill and of
// the pass locks the cursor row for update first, or creates it where none is (lockCursor), and
// either waits behind this lock; a plain read of the row does not.
const lockFillTableQuery = `lock table public.search_text_versions_fill in exclusive mode`

// rewriteAskOpenedVersionQuery rewrites the version of ask $1's ask.opened event from the event's
// payload, with the body and the vector the fill makes of it (askBodySQL, itemVectorSQL).
const rewriteAskOpenedVersionQuery = `
	update public.search_text_versions v
	   set body = r.body, search = ` + itemVectorSQL + `
	  from (select e.id, ` + askBodySQL + ` as body
	          from public.events e
	         where e.type = 'ask.opened' and e.payload->>'id' = $1::text) r
	 where v.kind = 'ask' and v.id = $1::text and v.event_id = r.id`

// RewriteAskOpenedVersion keeps the keyword version of ask askID's ask.opened event to the event's
// payload as tx has just changed it. It takes the fill's cursor table first (lockFillTableQuery),
// whether or not the fill has made its cursor row: a batch that read the event before the change
// has then committed its version, which the rewrite finds, and a batch that has not read it waits
// for tx and reads the changed payload. The lock goes through store.ExecLockWait, so a wait behind
// a fill batch outlasts the role's default statement_timeout. tx must be read committed, as the
// fill's batches are: under repeatable read the rewrite would read the snapshot taken before the
// lock, without the version a batch committed while tx waited. It writes no cursor row, so the
// fill's holder and rules are the fill's alone.
func RewriteAskOpenedVersion(ctx context.Context, tx pgx.Tx, askID string) error {
	if err := store.ExecLockWait(ctx, tx, lockFillTableQuery); err != nil {
		return fmt.Errorf("lock the keyword fill's cursor: %w", err)
	}
	if _, err := tx.Exec(ctx, rewriteAskOpenedVersionQuery, askID); err != nil {
		return fmt.Errorf("rewrite the keyword version of ask %s's opening: %w", askID, err)
	}
	return nil
}
