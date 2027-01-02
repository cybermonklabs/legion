package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const KeptDeliveryExpiryRetention = time.Hour + contracts.DeliveryDuplicateWindow

const KeptAttemptQueuedSQL = `d.comment_id = k.post_id and d.target = 'role:' || k.role and d.envelope_id = k.envelope_id
	and d.state = 'queued' and d.session_id is null and d.reply_id is null`

type KeptDeliveryExpiry struct {
	EnvelopeID string
	Role       string
	PostKind   string
	PostID     string
}

// LockRoleAttempts locks each attempt to deliver the post to the role, in the order of their numbers (LockRows).
func LockRoleAttempts(ctx context.Context, tx pgx.Tx, postID, role string) error {
	_, err := LockRows(ctx, tx, `
		select 1 from comment_deliveries where comment_id = $1 and target = 'role:' || $2
		order by attempt for update`, postID, role)
	return err
}

// RecordKeptDeliveryExpiry writes the end of a kept copy behind the locks of the attempts that it can end, so that a
// relay that settles one of them has either read the end or is read by the writer's next statement.
func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry, forwardUnconfirmed bool) error {
	if err := LockRoleAttempts(ctx, tx, expiry.PostID, expiry.Role); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, forwardUnconfirmed)
	return err
}

// ReadKeptDeliveryExpiry reads the end whichever kind it was recorded under. The release before
// records a message's, and this one may settle the same send as its comment's.
func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry) (forwardUnconfirmed, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select coalesce(bool_or(forward_unconfirmed), false), count(*) > 0 from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_id = $3
	`, expiry.EnvelopeID, expiry.Role, expiry.PostID).Scan(&forwardUnconfirmed, &found)
	return forwardUnconfirmed, found, err
}

func PruneKeptDeliveryExpiries(ctx context.Context, pool *Pool, hold string, holder uuid.UUID) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from kept_delivery_expiries k
		where k.recorded_at < now() - make_interval(secs => $1)
		  and not exists (select 1 from comment_deliveries d where `+KeptAttemptQueuedSQL+`)
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
	`, KeptDeliveryExpiryRetention.Seconds(), hold, holder)
	return tag.RowsAffected(), err
}
