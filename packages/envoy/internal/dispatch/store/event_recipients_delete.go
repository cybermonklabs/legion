package store

import (
	"context"
	"fmt"
	"time"
)

const unlistedRecipientsBatch = 1000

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
// each of an event that is published and was created before before, and answers how many it
// deleted. The marks go first because a write's recipients answer reads a marked event's rows as
// all it has, and a pass can stop between two statements: without its mark an event is read as one
// written before there were marks. An Idempotency-Key replays that answer for
// contracts.IdempotencyKeyTTL, which a caller's before is past, and a checked admission's key for
// as long as its issue stays in progress, which no before is past. An event still unpublished keeps
// its rows and its mark, which its publish reads. Each statement reads events no newer than
// newestEventBeforeSQL's, and the pass goes on until a statement deletes fewer than its batch or
// stop answers true before the next one. The next pass goes on from there.
func DeleteUnlistedRecipients(ctx context.Context, pool *Pool, before time.Time, stop func() bool) (deleted int64, err error) {
	for _, step := range []struct{ what, statement string }{
		{"the marks", `
			with doomed as (
				select w.event_id
				  from event_recipients_written w
				  join events e on e.id = w.event_id
				 where w.event_id <= (` + newestEventBeforeSQL + `)
				   and e.published_at is not null and e.created_at < $1
				 limit $2
			)
			delete from event_recipients_written w using doomed d where w.event_id = d.event_id`},
		{"the rows no answers read lists", `
			with doomed as (
				select r.event_id, r.addressee_kind, r.addressee
				  from event_recipients r
				  join events e on e.id = r.event_id
				 where (r.addressee_kind = 'role' or not r.person_words)
				   and r.event_id <= (` + newestEventBeforeSQL + `)
				   and e.published_at is not null and e.created_at < $1
				 limit $2
			)
			delete from event_recipients r using doomed d
			 where r.event_id = d.event_id and r.addressee_kind = d.addressee_kind and r.addressee = d.addressee`},
	} {
		for !stop() {
			tag, err := pool.Exec(ctx, step.statement, before, unlistedRecipientsBatch)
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
