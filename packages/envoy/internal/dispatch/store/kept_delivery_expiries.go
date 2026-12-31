package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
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

// keptDeliveryRoleDigestPrefix begins the role column of a kept_delivery_expiries or
// kept_delivery_forwards row whose key PostgreSQL refuses to hold with the whole role
// (keptDeliveryRoleDigest). It holds a '.', which no role that the two tables record holds: the
// outbox records a notice's role only where roles.Valid takes it (letters, digits, '_' and '-'),
// and the API reads the role of a role route (model.RoleRoutePattern: letters, digits and '-'). So
// no row's digest is another row's role.
const keptDeliveryRoleDigestPrefix = "role-digest."

// keptDeliveryRoleDigest is keptDeliveryRoleDigestPrefix and the hexadecimal SHA-256 of role, 76
// bytes.
func keptDeliveryRoleDigest(role string) string {
	sum := sha256.Sum256([]byte(role))
	return keptDeliveryRoleDigestPrefix + hex.EncodeToString(sum[:])
}

// keptDeliveryRoleSavepoint names the savepoint that a record of a kept delivery's copy under the
// whole role is written in (recordUnderKeptDeliveryRole).
const keptDeliveryRoleSavepoint = "kept_delivery_role"

// recordUnderKeptDeliveryRole runs write, a write on tx of the kept_delivery_expiries or
// kept_delivery_forwards row of a copy kept for role, with the row's role column, and answers what
// write answers. It first writes the whole role, in a savepoint, as the release before this one
// writes every role. The key of either table holds the role beside the copy's envelope id, its post
// kind and its post id, in one btree entry. A role holds up to native.RoleMaxBytes, 3,997 bytes,
// and PostgreSQL refuses an entry longer than 2704 bytes (SQLSTATE 54000), as it refuses the key of
// a role of more than about 2,630 bytes of random text, which its compression does not shrink. Only
// on that refusal is the savepoint rolled back and write run again with the role's digest
// (keptDeliveryRoleDigest). The outbox passes over a notice whose envelope id is longer than 32
// bytes before its transaction (keptEnvelopeIDMaxBytes in internal/dispatch/outbox), a post kind is
// comment or message, and a post id is a uuid of 16 bytes, so a key that holds the digest is at
// most about 150 bytes. So a copy kept for a role whose key PostgreSQL holds has one row, under the
// whole role, which both releases write and read during a roll, and the first end that either
// records holds. A copy kept for a longer role, which the release before cannot record at all, has
// one row, under the digest, since PostgreSQL refuses each write of the whole role's key alike.
func recordUnderKeptDeliveryRole[T any](ctx context.Context, tx pgx.Tx, role string, write func(role string) (T, error)) (T, error) {
	var none T
	if _, err := tx.Exec(ctx, "savepoint "+keptDeliveryRoleSavepoint); err != nil {
		return none, err
	}
	written, err := write(role)
	if err == nil {
		if _, err := tx.Exec(ctx, "release savepoint "+keptDeliveryRoleSavepoint); err != nil {
			return none, err
		}
		return written, nil
	}
	if state := ReadSQLState(err); !state.Is(pgerrcode.ProgramLimitExceeded) || !strings.HasPrefix(state.PgError().Message, "index row ") {
		return none, err
	}
	if _, err := tx.Exec(ctx, "rollback to savepoint "+keptDeliveryRoleSavepoint); err != nil {
		return none, err
	}
	if _, err := tx.Exec(ctx, "release savepoint "+keptDeliveryRoleSavepoint); err != nil {
		return none, err
	}
	return write(keptDeliveryRoleDigest(role))
}

// keptDeliveryRoleColumns is each role column under which a kept_delivery_expiries or
// kept_delivery_forwards row of a copy kept for role can stand: the whole role, and its digest
// (recordUnderKeptDeliveryRole). A read takes the row under the whole role where one stands, and
// the row under the digest otherwise.
func keptDeliveryRoleColumns(role string) []string {
	return []string{role, keptDeliveryRoleDigest(role)}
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
func ReadKeptDeliveryExpiry(ctx context.Context, tx pgx.Tx, expiry KeptDeliveryCopy) (end KeptDeliveryEnd, found bool, err error) {
	end, err = scanKeptDeliveryEnd(tx.QueryRow(ctx, `
		select forward_unconfirmed, cause, delivery_mode, keep_for from kept_delivery_expiries
		where envelope_id = $1 and role = any($2::text[]) and post_kind = $3 and post_id = $4
		order by role = $5 desc
		limit 1
	`, expiry.EnvelopeID, keptDeliveryRoleColumns(expiry.Role), expiry.PostKind, expiry.PostID, expiry.Role))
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
