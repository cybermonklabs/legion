package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const unlistedRecipientsBatch = 1000

// RecipientsKept is how long after its creation an event keeps every row of its recipients: DeleteUnlistedRecipients
// deletes none of a younger one.
//
// A write's recipients answer reads the rows only when an Idempotency-Key replays it. A key answers for
// contracts.IdempotencyKeyTTL from its row, which is made before its write, so this is past that window.
const RecipientsKept = contracts.IdempotencyKeyTTL + time.Hour

const roleCopyKept = contracts.DeliveryDuplicateWindow

// newestEventBeforeSQL is the newest event created before $1, through events_created_at, at which
// each statement of DeleteUnlistedRecipients stops, so a pass with nothing to delete reads no row
// of the events created since. An event created before $1 whose id came later, its transaction
// having started before another's and inserted after it, keeps its rows until the
// newest event created before a later pass's $1 has a higher id, which can wait for the next event
// appended after that insert, and on an idle database has no bound; since each statement also
// requires created_at before $1, the bound deletes nothing early.
const newestEventBeforeSQL = `select id from events where created_at < $1 order by created_at desc, id desc limit 1`

var (
	deleteUnlistedRowsSQL = unlistedRowsDeletion(`r.addressee_kind <> 'role' and ` + unlistedRowGoesSQL("e", "r.comment_id", "r.person_words", "$1"))
	deleteRoleRowsSQL     = unlistedRowsDeletion(`r.addressee_kind = 'role' and ` + roleRowGoesSQL("e", "r.comment_id", "$1"))
)

// DeleteUnlistedRecipients deletes, unlistedRecipientsBatch rows a statement, the event_recipients
// rows of an event about no comment that the answers view can never list, a role's and every row of
// an event that is no person's words (event_recipients_deletable), each of an event that is published
// and was created before before, and answers how many it deleted. Each row with a comment_id, one of
// an event about a comment, stays for good, whoever wrote the comment.
//
// A caller's before is RecipientsKept ago. The key of a checked admission answers longer, while its
// issue is in progress: from then on its answer says that the recipients are not known any more
// (RecipientsMayBeGoneSQL).
// An event still unpublished keeps its rows, which its publish reads. A role's row also
// waits until roleCopyKept and before have both passed since its event was published: it holds when the
// copy was first tried and whether it may have arrived, which the outbox reads at the first expiry notice
// of a copy that no session took. So each pass reads the role rows of that time again. Each
// statement reads events no newer than newestEventBeforeSQL's, and the pass goes on until a statement
// deletes fewer than its batch or stop answers true before the next one. The next pass goes on from
// there.
func DeleteUnlistedRecipients(ctx context.Context, pool *Pool, before time.Time, stop func() bool) (deleted int64, err error) {
	for _, step := range []struct {
		what      string
		before    time.Time
		statement string
	}{
		{"the rows no answers read lists", before, deleteUnlistedRowsSQL},
		{"the roles' rows", before.Add(-roleCopyKept), deleteRoleRowsSQL},
	} {
		for !stop() {
			tag, err := pool.Exec(ctx, step.statement, step.before, unlistedRecipientsBatch)
			if err != nil {
				return deleted, fmt.Errorf("delete %s of the events created before %s: %w", step.what, step.before.Format(time.RFC3339), err)
			}
			deleted += tag.RowsAffected()
			if tag.RowsAffected() < unlistedRecipientsBatch {
				break
			}
		}
	}
	return deleted, nil
}

func unlistedRowGoesSQL(event, commentID, personWords, before string) string {
	return commentID + ` is null and not (` + personWords + `) and ` + event + `.published_at is not null and ` + event + `.created_at < ` + before
}

func roleRowGoesSQL(event, commentID, before string) string {
	return commentID + ` is null and ` + event + `.published_at < ` + before + ` and ` + event + `.created_at < ` + before
}

// RecipientsMayBeGoneSQL is the condition that DeleteUnlistedRecipients may have deleted recipients of the event that
// alias names, a row of event_delivery. personWords is the condition that the event is a person's words
// (model.PersonWordsSQL).
//
// It leaves out the bound of newestEventBeforeSQL, which only puts a deletion off and can be lower in a later pass than in
// the one that deleted.
func RecipientsMayBeGoneSQL(alias, personWords string) string {
	commentID := `public.event_comment_id(` + alias + `.type, ` + alias + `.payload)`
	ago := func(kept time.Duration) string {
		return fmt.Sprintf(`clock_timestamp() - interval '%d seconds'`, int64(kept/time.Second))
	}
	return `(` + unlistedRowGoesSQL(alias, commentID, personWords, ago(RecipientsKept)) +
		` or ` + roleRowGoesSQL(alias, commentID, ago(RecipientsKept+roleCopyKept)) + `)`
}

func unlistedRowsDeletion(which string) string {
	return `
		with doomed as (
			select r.event_id, r.addressee_kind, r.addressee
			  from event_recipients r
			  join event_delivery e on e.id = r.event_id
			 where ` + which + `
			   and r.event_id <= (` + newestEventBeforeSQL + `)
			 limit $2
		)
		delete from event_recipients r using doomed d
		 where r.event_id = d.event_id and r.addressee_kind = d.addressee_kind and r.addressee = d.addressee`
}
