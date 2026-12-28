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

type KeptDeliveryCopy struct {
	EnvelopeID string
	Role       string
	PostKind   string
	PostID     string
}

type KeptDeliveryEnd struct {
	ForwardUnconfirmed bool
	Cause              string
	Mode               string
}

func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy, end KeptDeliveryEnd) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, delivery_mode)
		values ($1, $2, $3, $4, $5, nullif($6, ''), nullif($7, ''))
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed,
			cause = coalesce(kept_delivery_expiries.cause, excluded.cause),
			delivery_mode = coalesce(kept_delivery_expiries.delivery_mode, excluded.delivery_mode)
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, end.ForwardUnconfirmed, end.Cause, end.Mode)
	return err
}

func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy) (end KeptDeliveryEnd, found bool, err error) {
	var cause, mode *string
	err = tx.QueryRow(ctx, `
		select forward_unconfirmed, cause, delivery_mode from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID).Scan(&end.ForwardUnconfirmed, &cause, &mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptDeliveryEnd{}, false, nil
	}
	if err != nil {
		return KeptDeliveryEnd{}, false, err
	}
	if cause != nil {
		end.Cause = *cause
	}
	if mode != nil {
		end.Mode = *mode
	}
	return end, true, nil
}

func PruneKeptDeliveryExpiries(ctx context.Context, pool *Pool, hold string, holder uuid.UUID) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from kept_delivery_expiries
		where recorded_at < now() - make_interval(secs => $1)
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
	`, KeptDeliveryExpiryRetention.Seconds(), hold, holder)
	return tag.RowsAffected(), err
}
