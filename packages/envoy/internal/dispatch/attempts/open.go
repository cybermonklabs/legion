package attempts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// First is the first attempt to deliver a post to one addressee.
type First struct {
	PostID   string
	Target   string
	Delivery string
	Urgency  *string
	// ConnectedOnly has the attempt reach only a session that runs at the time.
	ConnectedOnly bool
	RequestedBy   *model.Actor
	// QueuesUnknownSession has the attempt wait for a session that the listener does not know.
	QueuesUnknownSession bool
	// CreatedAt is the time of the post, and nil for the time of the transaction.
	CreatedAt *time.Time
}

// QueueFirst opens first, which its writer holds from then on, and reads the attempt into opened when b is sent.
func QueueFirst(b *store.WriteBatch, first First, opened *model.CommentDelivery) error {
	var requester []byte
	if first.RequestedBy != nil {
		encoded, err := json.Marshal(first.RequestedBy)
		if err != nil {
			return err
		}
		requester = encoded
	}
	b.Queue("", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, claimed_at,
		                                urgency, connected_only, requested_by, queues_unknown_session, created_at)
		values ($1, $2, 1, $3, null, null, 'pending', now(), $4, $5, $6, $7, coalesce($8::timestamptz, now()))
		returning `+Columns,
		first.PostID, first.Target, first.Delivery, first.Urgency, model.ConnectedOnlyColumn(first.ConnectedOnly), requester,
		first.QueuesUnknownSession, first.CreatedAt,
	).QueryRow(func(row pgx.Row) error {
		read, err := Scan(row)
		*opened = read
		return err
	})
	return nil
}

// Next is one more attempt to deliver a post to an addressee that it went to before.
type Next struct {
	PostID      string
	Target      string
	Delivery    string
	RequestedBy model.Actor
	// QueuesUnknownSession has the attempt wait for a session that the listener does not know, as it also does where an
	// earlier attempt did.
	QueuesUnknownSession bool
}

// OpenNext opens next, which its writer holds from claimedAt on. The caller has locked what keeps a second writer from
// opening the same number.
func OpenNext(ctx context.Context, tx pgx.Tx, next Next) (number int, claimedAt time.Time, err error) {
	requester, err := json.Marshal(next.RequestedBy)
	if err != nil {
		return 0, time.Time{}, err
	}
	err = tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by,
		                                queues_unknown_session, connected_only)
		select $1::uuid, $2::text, coalesce(max(attempt), 0) + 1, $3::text, 'pending', now(), $4::jsonb,
		       coalesce(bool_or(queues_unknown_session), false) or $5::boolean,
		       (select earliest.connected_only from comment_deliveries earliest
		        where earliest.comment_id = $1::uuid and earliest.target = $2::text order by earliest.attempt limit 1)
		from comment_deliveries where comment_id = $1::uuid and target = $2::text
		returning attempt, claimed_at
	`, next.PostID, next.Target, next.Delivery, requester, next.QueuesUnknownSession).Scan(&number, &claimedAt)
	return number, claimedAt, err
}

// Send is the place of an attempt in the queue.
type Send struct {
	Key
	// EventOwner is the owner of the post's event, whose events the sender keeps in order, and empty for none.
	EventOwner string
	// DedupeID is the key under which each try sends the post, so that the listener drops a second copy.
	DedupeID string
}

// QueueSend puts an attempt that the transaction opened into the queue, under the event that it stored last, and adds
// the attempt's wait to waits when b is sent.
func QueueSend(b *store.WriteBatch, send Send, waits *[]string) {
	b.Queue("put the attempt into the queue", `
		update comment_deliveries d
		set send_key = $4, send_event_owner = $5, send_event_id = e.id, send_event_seq = e.seq, send_queued_at = now(), send_tries = 0
		from events e
		where e.id = `+store.LatestEventID+` and d.comment_id = $1 and d.target = $2 and d.attempt = $3 and d.send_key is null`,
		send.PostID, send.Target, send.Number, send.DedupeID, send.EventOwner,
	).Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() != 1 {
			return errNotOpened(send.Key)
		}
		*waits = append(*waits, send.Wait())
		return nil
	})
}

// OpenSend is QueueSend under an event that the transaction did not store: the event eventID, which nobody finds where
// it is nil, at its place eventSeq among its owner's.
func OpenSend(ctx context.Context, tx pgx.Tx, send Send, eventID *int64, eventSeq int64) error {
	tag, err := tx.Exec(ctx, `
		update comment_deliveries
		set send_key = $4, send_event_owner = $5, send_event_id = $6, send_event_seq = $7, send_queued_at = now(), send_tries = 0
		where comment_id = $1 and target = $2 and attempt = $3 and send_key is null`,
		send.PostID, send.Target, send.Number, send.DedupeID, send.EventOwner, eventID, eventSeq)
	if err == nil && tag.RowsAffected() != 1 {
		return errNotOpened(send.Key)
	}
	return err
}

func errNotOpened(attempt Key) error {
	return fmt.Errorf("attempt %d of post %s to %s is not open, or is in the queue already", attempt.Number, attempt.PostID, attempt.Target)
}
