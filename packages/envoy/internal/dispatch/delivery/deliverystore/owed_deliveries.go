package deliverystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var saveOwedEnvelope = store.NewStatement("delivery.saveOwedEnvelope", `
	insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, last_error, received_at)
	values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now())) on conflict (delivery_guid) do nothing`, store.Write)
var expireOwedDeliveries = store.NewStatement("delivery.expireOwedDeliveries", `
	delete from delivery_owed_envelopes where delivery_guid in (
		select delivery_guid from delivery_owed_envelopes where owed_since < $1
		order by owed_since, delivery_guid limit $2
	) returning delivery_guid, subject, owed_since, coalesce(last_error, '')`, store.Write)
var owedDeliveries = store.NewStatement("delivery.owedDeliveries", `
	select delivery_guid, payload, attempts, received_at from delivery_owed_envelopes
	where (owed_since >= $1 and next_attempt_at <= $2 and ($4 or kind = 'pr')) or delivery_guid = any($5)
	order by next_attempt_at, owed_since, delivery_guid limit $3`, store.Read)
var clearOwedDelivery = store.NewStatement("delivery.clearOwedDelivery", `delete from delivery_owed_envelopes where delivery_guid = $1`, store.Write)
var oweDeliveryAgain = store.NewStatement("delivery.oweDeliveryAgain", `
	update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3, attempts = $4 where delivery_guid = $1`, store.Write)

// SaveOwedEnvelope retains an envelope once and reports whether it was newly saved.
func SaveOwedEnvelope(ctx context.Context, db any, guid, subject, payload, kind, action, lastError string, received time.Time) (bool, error) {
	var receivedAt *time.Time
	if !received.IsZero() {
		receivedAt = &received
	}
	tag, err := store.RunOn(db).ExecStatement(ctx, saveOwedEnvelope, guid, subject, payload, kind, action, lastError, receivedAt)
	return tag.RowsAffected() != 0, err
}

// ExpireOwedDeliveries removes a bounded batch of expired envelopes and hands expired each one as it is
// read, so a read that then fails still reports the envelopes it removed.
func ExpireOwedDeliveries(ctx context.Context, db any, cutoff time.Time, limit int, expired func(deliverydata.ExpiredOwedDelivery)) error {
	rows, err := store.RunOn(db).QueryStatement(ctx, expireOwedDeliveries, cutoff, limit)
	if err != nil {
		return err
	}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		delivery, err := pgx.RowToStructByPos[deliverydata.ExpiredOwedDelivery](row)
		if err == nil {
			expired(delivery)
		}
		return struct{}{}, err
	})
	return err
}

// OwedDeliveries returns envelopes ready to replay and explicitly retained failures.
func OwedDeliveries(ctx context.Context, db any, cutoff, now time.Time, limit int, timeline bool, keptGUIDs []string) ([]deliverydata.OwedDelivery, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, owedDeliveries, cutoff, now, limit, timeline, keptGUIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[deliverydata.OwedDelivery])
}

// ClearOwedDelivery removes a completed or terminally refused envelope.
func ClearOwedDelivery(ctx context.Context, db any, guid string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, clearOwedDelivery, guid)
	return err
}

// OweDeliveryAgain records the next attempt and the error that left it owed.
func OweDeliveryAgain(ctx context.Context, db any, guid, lastError string, next time.Time, attempts int64) error {
	_, err := store.RunOn(db).ExecStatement(ctx, oweDeliveryAgain, guid, lastError, next, attempts)
	return err
}
