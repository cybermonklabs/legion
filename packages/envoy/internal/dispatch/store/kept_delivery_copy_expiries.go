package store

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
)

// RecordKeptDeliveryCopyExpiry records that the kept copy at copySequence ended with no session
// taking it. The sequence tells apart two keeps of one event, which share the rest of the key. Once
// a notice of the copy says that its forward is unconfirmed, no later notice of it takes that back.
func RecordKeptDeliveryCopyExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry, copySequence uint64, forwardUnconfirmed bool) error {
	sequence, err := keptCopySequence(copySequence)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into public.kept_delivery_copy_expiries as kept
			(envelope_id, role, post_kind, post_id, copy_sequence, forward_unconfirmed)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (envelope_id, role, post_kind, post_id, copy_sequence) do update
		set forward_unconfirmed = kept.forward_unconfirmed or excluded.forward_unconfirmed
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, sequence, forwardUnconfirmed)
	return err
}

// ReadKeptDeliveryCopyExpiry reads the recorded end of the kept copy at copySequence. It does not
// answer from an end that RecordKeptDeliveryExpiry recorded, since that names no sequence and can be
// another copy's.
func ReadKeptDeliveryCopyExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryExpiry, copySequence uint64) (forwardUnconfirmed, found bool, err error) {
	sequence, err := keptCopySequence(copySequence)
	if err != nil {
		return false, false, err
	}
	err = tx.QueryRow(ctx, `
		select forward_unconfirmed from public.kept_delivery_copy_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4 and copy_sequence = $5
	`, expiry.EnvelopeID, expiry.Role, expiry.PostKind, expiry.PostID, sequence).Scan(&forwardUnconfirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return forwardUnconfirmed, true, nil
}

func keptCopySequence(copySequence uint64) (int64, error) {
	if copySequence == 0 || copySequence > math.MaxInt64 {
		return 0, fmt.Errorf("kept copy sequence %d is not between 1 and %d", copySequence, math.MaxInt64)
	}
	return int64(copySequence), nil
}
