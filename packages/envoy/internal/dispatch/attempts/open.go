package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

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

// QueueIntent puts the attempt that the transaction opened into the queue under the event that it stored last, and adds
// the row's id to ids when b is sent. intent gives the attempt, its addressee and its key; its event and its claim are
// the transaction's.
func QueueIntent(b *store.WriteBatch, intent model.DeliveryIntent, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		select
			$1, $2, $3, $4, e.id, $5, e.seq,
			$6, $7, $8, $9, $10, now()
		from events e
		where e.id = `+store.LatestEventID+`
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, intent.EventOwner,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID,
	).QueryRow(func(row pgx.Row) error {
		var id string
		if err := row.Scan(&id); err != nil {
			return err
		}
		*ids = append(*ids, id)
		return nil
	})
}

// InsertIntent puts the attempt that tx opened into the queue as intent, under its event and its claim. Where the queue
// holds the attempt already, that row takes the claim instead, and is due at once; id is empty where it is settled.
func InsertIntent(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent) (id string, inserted bool, err error) {
	err = tx.QueryRow(ctx, `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		on conflict (post_kind, post_id, target, attempt) do nothing
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, intent.EventID, intent.EventOwner, intent.EventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID, intent.ClaimedAt,
	).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	err = readLocked(ctx, tx, intent, func(row pgx.Row) error { return row.Scan(&id) }, `
		update delivery_intents
		set claimed_at = $5, next_attempt_at = null
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4 and state = 'pending'
		returning id::text
	`, intent.PostKind, intent.PostID, intent.Target, intent.Attempt, intent.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, false, err
}
