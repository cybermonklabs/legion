package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RecordKeptDeliveryForward records in tx that the copy kept names reached session, the role's
// holder a listener forwarded it to or that had taken it already (kept_delivery_forwards). It is
// the outbox's (internal/dispatch/outbox, settleKeptForward), made under the lock on the post's
// owner that ReadKeptDeliveryForward's caller holds too, so the two never interleave on one post.
// A copy recorded already keeps the session its first record names: a listener stores one notice
// for each copy, and a repeat of that notice names the same holder.
func RecordKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy, session string) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do nothing
	`, kept.EnvelopeID, kept.Role, kept.PostKind, kept.PostID, session)
	return err
}

// ReadKeptDeliveryForward reads in tx the session the copy kept was recorded as reaching
// (RecordKeptDeliveryForward), and whether it was. It is the API's, in the transaction that would
// record an attempt of the copy's post queued under the copy's envelope (internal/dispatch/api,
// settleDeliveryAttempt), made under the lock on the post's owner, which the outbox's record is
// made under as well: a record made before the attempt settled is found here, and one made after
// it finds the attempt queued and settles it.
func ReadKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy) (session string, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select session_id from kept_delivery_forwards
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, kept.EnvelopeID, kept.Role, kept.PostKind, kept.PostID).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return session, true, nil
}

// PruneKeptDeliveryForwards deletes every kept_delivery_forwards row the outbox recorded more than
// KeptDeliveryExpiryRetention ago on the database's clock, and answers how many it deleted: a
// forward's record has the one reader an expiry's has, Dispatch's write of queued after the
// listener's 202 kept answer, and is kept as long for the same reason. It is the outbox's, beside
// PruneKeptDeliveryExpiries and fenced the same way, in its own SQL, on the duty hold the outbox
// runs under.
func PruneKeptDeliveryForwards(ctx context.Context, pool *Pool, hold string, holder uuid.UUID) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from kept_delivery_forwards
		where recorded_at < now() - make_interval(secs => $1)
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
	`, KeptDeliveryExpiryRetention.Seconds(), hold, holder)
	return tag.RowsAffected(), err
}
