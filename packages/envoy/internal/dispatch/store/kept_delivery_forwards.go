package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// RecordKeptDeliveryForward records in tx that the copy kept names reached session, the role's
// holder a listener forwarded it to or that had taken it already (kept_delivery_forwards). It is
// the outbox's (internal/dispatch/outbox, settleKeptForward), made under the lock on the post's
// owner that ReadKeptDeliveryForward's caller holds too, so the two never interleave on one post,
// save on a post a later release wrote, where the outbox records the forward under no such lock
// and settles nothing, and the release that wrote the post settles its own attempts from this
// record. A copy recorded already keeps the session its first record names: a listener stores one
// notice for each copy, and a repeat of that notice names the same holder. The row records the
// role by its key (KeptDeliveryRoleKey), so the key fits a btree entry for every role the wire
// allows. The release before this one neither reads nor writes the table, so only the key is read.
func RecordKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy, session string) error {
	_, err := tx.Exec(ctx, `
		insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do nothing
	`, kept.EnvelopeID, KeptDeliveryRoleKey(kept.Role), kept.PostKind, kept.PostID, session)
	return err
}

// ReadKeptDeliveryForward reads in tx the session the copy kept was recorded as reaching
// (RecordKeptDeliveryForward), and whether it was. It is the API's, in the transaction that would
// record an attempt of the copy's post queued under the copy's envelope (internal/dispatch/api,
// settleRelayIntent), made under the lock on the post's owner, which the outbox's record is
// made under as well: a record made before the attempt settled is found here, and one made after
// it finds the attempt queued and settles it.
func ReadKeptDeliveryForward(ctx context.Context, tx pgx.Tx, kept KeptDeliveryCopy) (session string, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select session_id from kept_delivery_forwards
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, kept.EnvelopeID, KeptDeliveryRoleKey(kept.Role), kept.PostKind, kept.PostID).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return session, true, nil
}
