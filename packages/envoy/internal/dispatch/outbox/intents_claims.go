package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// renewPendingIntentClaims renews claimed_at on every pending delivery_intent whose claim is due
// for renewal (older than intentClaimRenewEvery) and on its matching comment_deliveries or
// message_deliveries row, to the exact same now() value, in one statement fenced by the
// publisher hold (Decision 1, plan v9 W4). An intent a later release relays
// (model.LaterReleaseIntentSQL) keeps the claim it has, and so does its attempt. Its caller marks
// it for the relay's own pool (keepIntentClaimsRenewed, store.OnRelayPool), where the relay
// writes, so it takes no connection of the outbox's two and waits behind no request.
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	var mine bool
	err := o.deps.intentStore().Pool.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		stamp as (select now() as at),
		due as (
			select id, post_kind, post_id, target, attempt, claimed_at
			from delivery_intents renewing, hold
			where hold.mine
			  and state = 'pending'
			  and claimed_at is not null
			  and claimed_at < now() - make_interval(secs => $3)
			  and not `+model.LaterReleaseIntentSQL("renewing")+`
		),
		upd_comments as (
			update comment_deliveries d
			set claimed_at = (select at from stamp)
			from due
			where due.post_kind = 'comment'
			  and d.comment_id = due.post_id
			  and d.target = due.target
			  and d.attempt = due.attempt
			  and d.state = 'pending'
			  and d.claimed_at = due.claimed_at
			returning due.id
		),
		upd_messages as (
			update message_deliveries d
			set claimed_at = (select at from stamp)
			from due
			where due.post_kind in ('message', 'broadcast')
			  and d.message_id = due.post_id
			  and d.attempt = due.attempt
			  and d.state = 'pending'
			  and d.claimed_at = due.claimed_at
			returning due.id
		),
		upd_intents as (
			update delivery_intents i
			set claimed_at = (select at from stamp)
			where i.id in (select id from upd_comments union all select id from upd_messages)
			  and i.state = 'pending'
		)
		select mine from hold
	`, publisherHold, holder, intentClaimRenewEvery.Seconds()).Scan(&mine)
	if err != nil {
		return fmt.Errorf("renew pending delivery intent claims: %w", err)
	}
	return nil
}

// keepIntentClaimsRenewed renews pending intent claims every intentClaimRenewEvery
// (model.DeliveryClaimLapse / 6) while this process holds the publisher hold, so a claim is
// never older than two of those ticks - a third of the lapse, as Decision 1 asks - whatever a
// slow send or a long batch is doing meanwhile. It renews on a ticker of its own, and the intent
// pass renews none: a pass waiting on a listener's window would let them lapse. Its statements
// run on the relay's own pool (store.OnRelayPool), where the relay writes, so a renewal waits
// for no request's connection.
func (o *Outbox) keepIntentClaimsRenewed(ctx context.Context, hold *duty.Hold) {
	if o.deps.Intents == nil {
		return
	}
	workerCtx := store.OnRelayPool(poolguard.ForConcurrentWorker(ctx))
	ticker := time.NewTicker(intentClaimRenewEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hold.Lost():
			return
		case <-ticker.C:
			if o.pastDeadline(hold) {
				return
			}
			if err := o.renewPendingIntentClaims(workerCtx, o.instance); err != nil && ctx.Err() == nil {
				slog.Error("dispatch outbox: background renew delivery intent claims", "instance", o.instance, "error", err)
			}
		}
	}
}
