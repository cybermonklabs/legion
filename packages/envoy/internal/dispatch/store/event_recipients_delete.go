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

const deleteUnlistedRowsSQL = `
	with doomed as (
		select r.event_id, r.addressee_kind, r.addressee
		  from event_recipients r
		  join events e on e.id = r.event_id
		 where r.comment_id is null and (r.addressee_kind = 'role' or not r.person_words)
		   and r.event_id <= (` + newestEventBeforeSQL + `)
		   and e.published_at is not null and e.created_at < $1
		 limit $2
	)
	delete from event_recipients r using doomed d
	 where r.event_id = d.event_id and r.addressee_kind = d.addressee_kind and r.addressee = d.addressee`

// DeleteUnlistedRecipients deletes, unlistedRecipientsBatch rows a statement, the event_recipients
// rows of an event about no comment that the answers view can never list, a role's and every row of
// an event that is no person's words (event_recipients_deletable), and then the marks
// (event_recipients_written), each of an event that is published and was created before before, and
// answers how many it deleted. Each row with a comment_id, one of an event about a comment, stays for
// good, whoever wrote the comment. A write's recipients answer reads the mark and the rows only when
// an Idempotency-Key replays it, within contracts.IdempotencyKeyTTL of the key's row, which is made
// before its write, so a caller's before is past that window. An event still unpublished keeps its
// rows and its mark, which its publish reads. Each statement reads events no newer than
// newestEventBeforeSQL's, and the pass goes on until a statement deletes fewer than its batch or
// stop answers true before the next one. The next pass goes on from there.
func DeleteUnlistedRecipients(ctx context.Context, pool *Pool, before time.Time, stop func() bool) (deleted int64, err error) {
	for _, step := range []struct{ what, statement string }{
		{"the rows no answers read lists", deleteUnlistedRowsSQL},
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
