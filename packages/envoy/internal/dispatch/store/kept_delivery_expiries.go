package store

import (
	"context"
	"errors"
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

func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry, forwardUnconfirmed bool) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, forwardUnconfirmed)
	return err
}

func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry) (forwardUnconfirmed, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select forward_unconfirmed from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID).Scan(&forwardUnconfirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return forwardUnconfirmed, true, nil
}

func PruneKeptDeliveryExpiries(ctx context.Context, pool *Pool, hold string, holder uuid.UUID) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from kept_delivery_expiries k
		where k.recorded_at < now() - make_interval(secs => $1)
		  and (k.post_kind <> 'comment' or not exists (select 1 from comment_deliveries d where `+KeptAttemptQueuedSQL+`))
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
	`, KeptDeliveryExpiryRetention.Seconds(), hold, holder)
	return tag.RowsAffected(), err
}
