package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const KeptDeliveryExpiryRetention = time.Hour + contracts.DeliveryDuplicateWindow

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

// RecordFinalDeliveryEnd records that Envoy's role service ended a message for good, with its word for how.
func RecordFinalDeliveryEnd(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry, reason string) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, final_reason)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do update
		set final_reason = coalesce(kept_delivery_expiries.final_reason, excluded.final_reason)
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, reason)
	return err
}

// KeptDeliveryEnd is how a kept copy ended. FinalReason is Envoy's word for a message that its role
// service ended for good, and empty for every other end.
type KeptDeliveryEnd struct {
	ForwardUnconfirmed bool
	FinalReason        string
}

// ReadKeptDeliveryExpiry is the recorded end of a kept copy, and whether one is recorded.
func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry) (end KeptDeliveryEnd, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select forward_unconfirmed, coalesce(final_reason, '') from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID).Scan(&end.ForwardUnconfirmed, &end.FinalReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptDeliveryEnd{}, false, nil
	}
	return end, err == nil, err
}
