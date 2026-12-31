package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/roleholder"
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
	// KeepFor is how long the listener kept the copy, as its expiry notice names it
	// (bus.KeptCopyExpiry.KeepFor, a Go duration). RecordKeptDeliveryExpiry records "" as
	// KeptDeliveryKeepFor does, so every row it writes holds a keep time. ReadKeptDeliveryExpiry
	// reads "" for a row recorded before Dispatch recorded keep times, whose keep time is unknown.
	KeepFor string
}

// KeptDeliveryKeepFor is how long the listener kept a copy whose expiry notice names keepFor: that
// keep time, or the listener's default window, roleholder.KeptRoleWindow, for a notice that names
// none.
func KeptDeliveryKeepFor(keepFor string) string {
	if keepFor == "" {
		return roleholder.KeptRoleWindow.String()
	}
	return keepFor
}

func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy, end KeptDeliveryEnd) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, delivery_mode, keep_for)
		values ($1, $2, $3, $4, $5, nullif($6, ''), nullif($7, ''), $8)
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed,
			cause = coalesce(kept_delivery_expiries.cause, excluded.cause),
			delivery_mode = coalesce(kept_delivery_expiries.delivery_mode, excluded.delivery_mode),
			keep_for = coalesce(kept_delivery_expiries.keep_for, excluded.keep_for)
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, end.ForwardUnconfirmed, end.Cause, end.Mode,
		KeptDeliveryKeepFor(end.KeepFor))
	return err
}

func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy) (end KeptDeliveryEnd, found bool, err error) {
	var cause, mode, keepFor *string
	err = tx.QueryRow(ctx, `
		select forward_unconfirmed, cause, delivery_mode, keep_for from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID).Scan(&end.ForwardUnconfirmed, &cause, &mode, &keepFor)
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
	if keepFor != nil {
		end.KeepFor = *keepFor
	}
	return end, true, nil
}
