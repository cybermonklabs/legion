package deliverystore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var pullRequestEventsArrive = store.NewStatement("delivery.pullRequestEventsArrive", `
	select exists (
		select 1 from applied_deliveries
		where effect = $1 and applied_at > now() - $2::interval
	)
`, store.Read)
var claimEffect = store.NewStatement("delivery.claimEffect", `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
	on conflict (delivery_id, effect) do nothing`, store.Write)
var effectClaimed = store.NewStatement("delivery.effectClaimed", `select exists (select 1 from applied_deliveries where delivery_id = $1 and effect = $2)`, store.Read)
var pruneAppliedDeliveries = store.NewStatement("delivery.pruneAppliedDeliveries", `with removed as (
		delete from applied_deliveries a where a.applied_at < $1 and not exists (
			select 1 from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id
		) returning a.delivery_id, a.effect
	), preserve as (
		update ci_receipt_debts d set answered_through = d.raw_seq from removed a
		where d.received_at >= $2 and d.answered_through < d.raw_seq
			and d.delivery_guid = a.delivery_id and a.effect = 'ci_' || d.kind
			and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)
	), discard as (
		delete from ci_receipt_debts d where d.received_at < $2 and not exists (
			select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
				(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))
	)
	select count(*) from removed`, store.Write)

// PullRequestEventsArrive reports whether a pull request head delivery arrived within heldMost.
func PullRequestEventsArrive(ctx context.Context, db any, heldMost time.Duration) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var arrive bool
		if err := pullRequestEventsArrive.QueryRow(ctx, tx, "pull_request_head", heldMost).Scan(&arrive); err != nil {
			return false, fmt.Errorf("read whether GitHub's pull request deliveries arrive: %w", err)
		}
		return arrive, nil
	})
}

// ClaimEffect records a delivery effect and reports whether it was not claimed before.
func ClaimEffect(ctx context.Context, tx pgx.Tx, delivery, effect string) (bool, error) {
	tag, err := claimEffect.Exec(ctx, tx, delivery, effect)
	return tag.RowsAffected() == 1, err
}

// EffectClaimed reports whether a delivery effect has already been applied.
func EffectClaimed(ctx context.Context, db any, delivery, effect string) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var claimed bool
		err := effectClaimed.QueryRow(ctx, tx, delivery, effect).Scan(&claimed)
		return claimed, err
	})
}

// PruneAppliedDeliveries removes expired claims while preserving outstanding CI receipt work.
func PruneAppliedDeliveries(ctx context.Context, db any, before time.Time) (int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int64, error) {
		receiptBefore := before.Add(deliverydata.AppliedDeliveriesKept - contracts.GitHubCIReceiptTTL)
		var pruned int64
		err := pruneAppliedDeliveries.QueryRow(ctx, tx, before, receiptBefore).Scan(&pruned)
		return pruned, err
	})
}
