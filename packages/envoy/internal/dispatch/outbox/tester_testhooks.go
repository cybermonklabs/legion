//go:build testhooks

package outbox

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func (o *Outbox) TesterHold(ctx context.Context) error {
	_, err := o.deps.Store.Pool.Exec(ctx, `
		insert into duty_holds (name, holder, expires_at, token_write) values ($1, $2, now() + interval '1 hour', $3)
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at, token_write = excluded.token_write`,
		publisherHold, o.instance, uuid.Nil)
	return err
}

func (o *Outbox) TesterFence() model.Fence {
	return model.Fence{Hold: func(ctx context.Context, tx pgx.Tx) error {
		mine, err := lockPublisherHold(ctx, tx, o.instance)
		if err == nil && !mine {
			return errNotTheHolder
		}
		return err
	}}
}

func (o *Outbox) TesterRenew(ctx context.Context) error {
	return o.renewPendingIntentClaims(ctx, o.instance)
}

func (o *Outbox) TesterRecorded(ctx context.Context, end store.KeptDeliveryExpiry) error {
	return settleRecordedKeptEnd(ctx, o.deps, o.instance, end)
}

func (o *Outbox) TesterNotice(ctx context.Context, post listenerwire.DispatchPost, envelope, role string) error {
	return inHolderTransaction(ctx, o.deps, o.instance, "the notice of a kept copy",
		func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
			written, _, err := settleKeptDelivery(ctx, o.deps, tx, post, bus.KeptCopyExpiry{EventID: envelope, Role: role})
			return written, err
		})
}
