package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const KeptDeliveryExpiryRetention = time.Hour + contracts.DeliveryDuplicateWindow

type KeptDeliveryCopy struct {
	EnvelopeID string
	Role       string
	PostKind   string
	PostID     string
}

// KeptDeliveryEnd is the end of a copy the listener kept of a delivery for a role, as a
// kept_delivery_expiries row holds it. Its writer, the outbox, puts each text field in one form
// before the write (keptDeliveryEndOf in internal/dispatch/outbox), so every value is text
// PostgreSQL stores, and the outbox and the API word one copy's end the same.
type KeptDeliveryEnd struct {
	ForwardUnconfirmed bool
	// Cause is the cause the expiry notice named (bus.KeptCopyExpiry.Cause): one of listenerwire's
	// KeptExpiryCause values, "" where the notice named none, or KeptDeliveryUnknown where it named
	// one this release does not know. RecordKeptDeliveryExpiry records "" as expired, the end of the
	// copy's keep time, which such a notice means. ReadKeptDeliveryExpiry reads "" only for a row
	// that an earlier release recorded, which holds no cause.
	Cause string
	// Mode is the delivery mode a delivery_mode notice named, or "" where it named none, or a mode
	// PostgreSQL does not store.
	Mode string
	// KeepFor is how long the listener kept the copy, as time.Duration.String gives it: the keep
	// time the notice named (bus.KeptCopyExpiry.KeepFor), or 1h0m0s, the listener's default window,
	// where it named none. It is KeptDeliveryUnknown where the notice named a keep time that
	// bus.ParseKeepFor does not read. ReadKeptDeliveryExpiry reads "" for a row recorded before
	// Dispatch recorded keep times, whose keep time is unknown too, and RecordKeptDeliveryExpiry
	// records "" as no keep time.
	KeepFor string
}

// KeptDeliveryUnknown is what a kept_delivery_expiries row records for a keep time or a cause that
// the notice named and this release cannot read: a keep time bus.ParseKeepFor refuses, or a cause
// that is none of listenerwire's KeptExpiryCause values. It is text PostgreSQL stores, unlike a
// notice's text that holds a NUL, so no such notice stops the outbox's expiry cursor. Dispatch
// words it as a keep time it does not know, and as the end of the copy's keep time.
const KeptDeliveryUnknown = "unknown"

// RecordKeptDeliveryExpiry records end as the end of the copy expiry names, and answers the end
// that the row holds after the write. It records a cause of "" as expired
// (listenerwire.KeptExpiryCauseExpired), so every row that this release records holds a cause.
// One copy's end is recorded once. A repeated notice of the copy keeps the cause, the mode and the
// keep time that the row holds, also a mode of none, and adds only a forward that may have reached
// the holder. A row that an earlier release recorded holds no cause, so it takes the cause and the
// mode of the repeat, and a row that holds no keep time takes the keep time of the repeat. The
// outbox words its settle of the copy's attempts by the end this answers, as the API's settle of an
// attempt whose send reports later words it by the end it reads (ReadKeptDeliveryExpiry), so both
// word one copy the same.
func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy, end KeptDeliveryEnd) (KeptDeliveryEnd, error) {
	if end.Cause == "" {
		end.Cause = listenerwire.KeptExpiryCauseExpired
	}
	return scanKeptDeliveryEnd(tx.QueryRow(ctx, `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, delivery_mode, keep_for)
		values ($1, $2, $3, $4, $5, $6, nullif($7, ''), nullif($8, ''))
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed,
			cause = coalesce(kept_delivery_expiries.cause, excluded.cause),
			delivery_mode = case when kept_delivery_expiries.cause is null
				then excluded.delivery_mode else kept_delivery_expiries.delivery_mode end,
			keep_for = coalesce(kept_delivery_expiries.keep_for, excluded.keep_for)
		returning forward_unconfirmed, cause, delivery_mode, keep_for
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, end.ForwardUnconfirmed, end.Cause, end.Mode, end.KeepFor))
}

func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy) (end KeptDeliveryEnd, found bool, err error) {
	end, err = scanKeptDeliveryEnd(tx.QueryRow(ctx, `
		select forward_unconfirmed, cause, delivery_mode, keep_for from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID))
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptDeliveryEnd{}, false, nil
	}
	if err != nil {
		return KeptDeliveryEnd{}, false, err
	}
	return end, true, nil
}

// scanKeptDeliveryEnd reads a row's forward_unconfirmed, cause, delivery_mode and keep_for, each
// null as "".
func scanKeptDeliveryEnd(row pgx.Row) (KeptDeliveryEnd, error) {
	var end KeptDeliveryEnd
	var cause, mode, keepFor *string
	if err := row.Scan(&end.ForwardUnconfirmed, &cause, &mode, &keepFor); err != nil {
		return KeptDeliveryEnd{}, err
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
	return end, nil
}
