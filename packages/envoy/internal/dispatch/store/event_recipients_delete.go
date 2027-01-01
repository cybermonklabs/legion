package store

import (
	"context"
	"fmt"
	"time"
)

const unlistedRecipientsBatch = 1000

// RoleRecipientRetention is how long a role's row stays after its event's publication, and after the last
// time that the event was kept again for the role. The row holds when the copy was first tried, and the
// newest publication id that a copy took. Envoy's last word on a copy can come 72 hours after it was sent.
const RoleRecipientRetention = 96 * time.Hour

// newestEventBeforeSQL is the newest event created before $1, through events_created_at, at which
// each statement of DeleteUnlistedRecipients stops, so a pass with nothing to delete reads no row
// of the events created since. An event created before $1 whose id came later, its transaction
// having started before another's and inserted after it, keeps its rows and its mark until the
// newest event created before a later pass's $1 has a higher id, which can wait for the next event
// appended after that insert, and on an idle database has no bound; since each statement also
// requires created_at before $1, the bound deletes nothing early.
const newestEventBeforeSQL = `select id from events where created_at < $1 order by created_at desc, id desc limit 1`

// DeleteUnlistedRecipients deletes, unlistedRecipientsBatch rows a statement, the marks
// (event_recipients_written) and then the event_recipients rows that the answers view can never
// list, a role's and every row of an event that is no person's words (event_recipients_unlisted),
// each of an event that is published and was created before before, and answers how many it deleted.
// The marks go first, and the rows of an event that still has its mark stay, so that no mark is ever
// left without its rows, whether the pass stops or an event is published while it runs: such an
// event would read as one that goes to nobody.
//
// A write's recipients answer reads the mark and the rows only when an Idempotency-Key replays it.
// A key answers for contracts.IdempotencyKeyTTL from its row, which is made before its write, so a
// caller's before is past that window. The key of a checked admission answers longer, while its
// issue is in progress: after the pass its answer looks the recipients up, as for an event with no
// mark.
// An event still unpublished keeps its rows and its mark, which its publish reads. A role's row also
// waits until its event was published, and last kept again for the role, before rolesBefore
// (RoleRecipientRetention): the outbox reads it when no session took the copy, hours or days after the
// publish. So each pass reads the role rows of the last days' events again until that time is over. Each
// statement reads events no newer than newestEventBeforeSQL's, and the pass goes on until a statement
// deletes fewer than its batch or stop answers true before the next one. The next pass goes on from
// there.
func DeleteUnlistedRecipients(ctx context.Context, pool *Pool, before, rolesBefore time.Time, stop func() bool) (deleted int64, err error) {
	for _, step := range []struct {
		what, statement string
		args            []any
	}{
		{"the marks", `
			with doomed as (
				select w.event_id
				  from event_recipients_written w
				  join event_delivery e on e.id = w.event_id
				 where w.event_id <= (` + newestEventBeforeSQL + `)
				   and e.published_at is not null and e.created_at < $1
				 limit $2
			)
			delete from event_recipients_written w using doomed d where w.event_id = d.event_id`,
			[]any{before, unlistedRecipientsBatch}},
		{"the rows no answers read lists", `
			with doomed as (
				select r.event_id, r.addressee_kind, r.addressee
				  from event_recipients r
				  join event_delivery e on e.id = r.event_id
				 where (r.addressee_kind = 'role' or not r.person_words)
				   and r.event_id <= (` + newestEventBeforeSQL + `)
				   and e.created_at < $1
				   and case when r.addressee_kind = 'role' then e.published_at < $3 and not exists (
				         select from outbox_role_copy_expiries x
				         where x.event_id = r.event_id and x.role = r.addressee and (x.settled_at is null or x.settled_at >= $3)
				       ) else e.published_at is not null end
				   and not exists (select from event_recipients_written w where w.event_id = r.event_id)
				 limit $2
			)
			delete from event_recipients r using doomed d
			 where r.event_id = d.event_id and r.addressee_kind = d.addressee_kind and r.addressee = d.addressee`,
			[]any{before, unlistedRecipientsBatch, rolesBefore}},
	} {
		for !stop() {
			tag, err := pool.Exec(ctx, step.statement, step.args...)
			if err != nil {
				return deleted, fmt.Errorf("delete %s of the events created before %s: %w", step.what, before.Format(time.RFC3339), err)
			}
			deleted += tag.RowsAffected()
			if tag.RowsAffected() < unlistedRecipientsBatch {
				break
			}
		}
	}
	return deleted, nil
}
