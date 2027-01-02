package store

import (
	"context"
	"errors"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// RecordKeptDeliveryForward records in tx that the copy kept names reached session, the role's
// holder a listener forwarded it to or that had taken it already (kept_delivery_forwards). It is
// the outbox's (internal/dispatch/outbox, settleKeptForward), made under the lock on the post's
// owner that ReadKeptDeliveryForward's caller holds too, so the two never interleave on one post,
// and behind the locks of the copy's attempts for the whole role (LockRoleAttempts), so that a
// relay that records one of them queued has either read the forward or is read by the settle that
// follows. A copy recorded already keeps the session its first record names: a listener stores one
// notice for each copy, and a repeat of that notice names the same holder. The row stands under the
// whole role, or under its digest where PostgreSQL refuses that key, by the rule of
// kept_delivery_expiries (recordUnderKeptDeliveryRole), so both tables record one copy alike.
func RecordKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy, session string) error {
	if err := LockRoleAttempts(ctx, tx, kept.PostID, kept.Role); err != nil {
		return err
	}
	_, err := recordUnderKeptDeliveryRole(ctx, tx, kept.Role, func(role string) (struct{}, error) {
		_, err := tx.Exec(ctx, `
			insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id)
			values ($1, $2, $3, $4, $5)
			on conflict (envelope_id, role, post_kind, post_id) do nothing
		`, kept.EnvelopeID, role, kept.PostKind, kept.PostID, session)
		return struct{}{}, err
	})
	return err
}

// ReadKeptDeliveryForward reads in tx the session the copy kept was recorded as reaching
// (RecordKeptDeliveryForward), and whether it was: the row under the whole role where one stands,
// and the row under the role's digest otherwise. It is the API's, in the transaction that would
// record an attempt of the copy's post queued under the copy's envelope (internal/dispatch/api,
// settleRelayIntent), made under the lock on the post's owner, which the outbox's record is
// made under as well: a record made before the attempt settled is found here, and one made after
// it finds the attempt queued and settles it.
func ReadKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy) (session string, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select session_id from kept_delivery_forwards
		where envelope_id = $1 and role = any($2::text[]) and post_id = $3
		order by role = $4 desc, post_kind = $5 desc
		limit 1
	`, kept.EnvelopeID, keptDeliveryRoleColumns(kept.Role), kept.PostID, kept.Role, kept.PostKind).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return session, true, nil
}

func TryLockKeptCopyAttempts(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy) (bool, error) {
	_, err := tx.Exec(ctx, `
		select 1 from comment_deliveries
		where comment_id = $1 and (target = 'role:' || $2 or left(target, 5) = 'role:'
			and $2 = '`+keptDeliveryRoleDigestPrefix+`' || encode(sha256(convert_to(substr(target, 6), 'UTF8')), 'hex'))
		order by attempt for update`+onlyTried, kept.PostID, kept.Role)
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false, nil
	}
	return err == nil, err
}
