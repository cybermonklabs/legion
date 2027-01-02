package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const KeptDeliveryExpiryRetention = time.Hour + contracts.DeliveryDuplicateWindow

const KeptAttemptQueuedSQL = `d.comment_id = k.post_id and d.envelope_id = k.envelope_id
	and (d.target = 'role:' || k.role or k.role like '` + keptDeliveryRoleDigestPrefix + `%' and left(d.target, 5) = 'role:'
		and k.role = '` + keptDeliveryRoleDigestPrefix + `' || encode(sha256(convert_to(substr(d.target, 6), 'UTF8')), 'hex'))
	and d.state = 'queued' and d.session_id is null and d.reply_id is null`

type KeptDeliveryCopy struct {
	EnvelopeID string
	Role       string
	PostKind   string
	PostID     string
}

const keptDeliveryRoleDigestPrefix = "role-digest."

func keptDeliveryRoleDigest(role string) string {
	sum := sha256.Sum256([]byte(role))
	return keptDeliveryRoleDigestPrefix + hex.EncodeToString(sum[:])
}

// LockRoleAttempts locks each attempt to deliver the post to the role, in the order of their numbers (LockRows).
func LockRoleAttempts(ctx context.Context, tx pgx.Tx, postID, role string) error {
	_, err := LockRows(ctx, tx, `
		select 1 from comment_deliveries where comment_id = $1 and target = 'role:' || $2
		order by attempt for update`, postID, role)
	return err
}

func recordUnderKeptDeliveryRole[T any](ctx context.Context, tx pgx.Tx, role string, write func(role string) (T, error)) (T, error) {
	var none T
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return none, err
	}
	written, err := write(role)
	if err == nil {
		if err := savepoint.Commit(ctx); err != nil {
			return none, err
		}
		return written, nil
	}
	if state := ReadSQLState(err); !state.Is(pgerrcode.ProgramLimitExceeded) || !strings.HasPrefix(state.PgError().Message, "index row ") {
		return none, err
	}
	if err := RollbackAndRelease(ctx, savepoint); err != nil {
		return none, err
	}
	return write(keptDeliveryRoleDigest(role))
}

func keptDeliveryRoleColumns(role string) []string {
	return []string{role, keptDeliveryRoleDigest(role)}
}

// KeptDeliveryEnd is the end of a copy that the listener or Envoy's role service kept of a
// delivery for a role, as a kept_delivery_expiries row holds it. Its writer, the outbox, puts each
// text field in one form before the write (keptDeliveryEndOf in internal/dispatch/outbox), so every
// value is text PostgreSQL stores, and the outbox and the API word one copy's end the same.
type KeptDeliveryEnd struct {
	ForwardUnconfirmed bool
	Cause              string
	Mode               string
	KeepFor            string
}

// KeptDeliveryUnknown is what a kept_delivery_expiries row records for a keep time or a cause that
// the notice named and this release cannot read: a keep time bus.ParseKeepFor refuses, or a cause
// that is none of listenerwire's KeptExpiryCause values. It is text PostgreSQL stores, unlike a
// notice's text that holds a NUL, so no such notice stops the outbox's expiry cursor. Dispatch
// words it as a keep time it does not know, and as the end of the copy's keep time.
const KeptDeliveryUnknown = "unknown"

// RecordKeptDeliveryExpiry records end as the end of the copy expiry names, and answers the end
// that the row holds after the write. It writes behind the locks of the attempts that it can end
// (LockRoleAttempts), so that a relay that settles one of them has either read the end or is read
// by the writer's next statement. It records a cause of "" as expired
// (listenerwire.KeptExpiryCauseExpired), so every row that this release records holds a cause.
// One copy's end is recorded once. A repeated notice of the copy keeps the cause, the mode and the
// keep time that the row holds, also a mode of none, and adds only a forward that may have reached
// the holder. A row that an earlier release recorded holds no cause, so it takes the cause and the
// mode of the repeat, and a row that holds no keep time takes the keep time of the repeat. The row
// stands under the whole role, as the release before records it, or under its digest where
// PostgreSQL refuses that key (recordUnderKeptDeliveryRole), so a repeat finds the row that the
// first record wrote in either release. The outbox words its settle of the copy's attempts by the
// end this answers, as the API's settle of an attempt whose send reports later words it by the end
// it reads (ReadKeptDeliveryExpiry), so both word one copy the same.
func RecordKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy, end KeptDeliveryEnd) (KeptDeliveryEnd, error) {
	if end.Cause == "" {
		end.Cause = listenerwire.KeptExpiryCauseExpired
	}
	if err := LockRoleAttempts(ctx, tx, expiry.PostID, expiry.Role); err != nil {
		return KeptDeliveryEnd{}, err
	}
	return recordUnderKeptDeliveryRole(ctx, tx, expiry.Role, func(role string) (KeptDeliveryEnd, error) {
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
		`, expiry.EnvelopeID, role, expiry.PostKind, expiry.PostID, end.ForwardUnconfirmed, end.Cause, end.Mode, end.KeepFor))
	})
}

// ReadKeptDeliveryExpiry reads in tx the end recorded for the copy expiry names
// (RecordKeptDeliveryExpiry), and whether one was: the row under the whole role where one stands,
// and the row under the role's digest otherwise.
// ReadKeptDeliveryExpiry reads the end whichever kind it was recorded under. The release before
// records a message's, and this one may settle the same send as its comment's.
func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy) (end KeptDeliveryEnd, found bool, err error) {
	end, err = scanKeptDeliveryEnd(tx.QueryRow(ctx, `
		select bool_or(forward_unconfirmed) over (partition by role), cause, delivery_mode, keep_for from kept_delivery_expiries
		where envelope_id = $1 and role = any($2::text[]) and post_id = $3
		order by role = $4 desc, post_kind = $5 desc
		limit 1
	`, expiry.EnvelopeID, keptDeliveryRoleColumns(expiry.Role), expiry.PostID, expiry.Role, expiry.PostKind))
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptDeliveryEnd{}, false, nil
	}
	if err != nil {
		return KeptDeliveryEnd{}, false, err
	}
	return end, true, nil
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
