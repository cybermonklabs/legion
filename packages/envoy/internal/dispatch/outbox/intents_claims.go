package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	if err := writeAttempts(ctx, o.deps.intentStore(), func(tx pgx.Tx, w model.AttemptWitness) error {
		_, err := tx.Exec(ctx, `
			with stamp as (select now() as at),
			due as (
				select id, post_kind, post_id, target, attempt, claimed_at
				from delivery_intents renewing
				where exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
				  and state = 'pending'
				  and claimed_at is not null
				  and claimed_at < now() - make_interval(secs => $3)
				  and not `+model.IntentPassedOverSQL(w, "renewing")+`
			),
			upd_comments as (
				update comment_deliveries d
				set claimed_at = (select at from stamp)
				from due
				where due.post_kind = 'comment'
				  and `+model.IntentNamesCommentAttemptSQL(w, "due", "d")+`
				  and d.state = 'pending'
				  and d.claimed_at = due.claimed_at
				returning due.id
			),
			upd_messages as (
				update message_deliveries d
				set claimed_at = (select at from stamp)
				from due
				where due.post_kind in ('message', 'broadcast')
				  and `+model.IntentNamesMessageAttemptSQL(w, "due", "d")+`
				  and d.state = 'pending'
				  and d.claimed_at = due.claimed_at
				returning due.id
			),
			upd_intents as (
				update delivery_intents i
				set claimed_at = (select at from stamp)
				where i.id in (select id from upd_comments union all select id from upd_messages)
				  and i.state = 'pending'
				returning 1
			)
			select count(*) from upd_intents
		`, publisherHold, holder, intentClaimRenewEvery.Seconds())
		return err
	}); err != nil {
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
