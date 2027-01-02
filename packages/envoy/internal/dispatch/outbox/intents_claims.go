package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// renewPendingIntentClaims renews the claim of every pending intent whose claim is due
// for renewal (older than intentClaimRenewEvery), in one statement for each (attempts.Renew). One
// statement for all of them would hold the attempts of several issues at once, and could then wait in
// a circle with a Stop that holds some of them in another order.
// Its caller marks it for the relay's own pool (keepIntentClaimsRenewed, store.OnRelayPool), where
// the relay writes, so it takes no connection of the outbox's two and waits behind no request.
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	pool, hold := o.deps.intentStore().Pool, attempts.Hold{Name: publisherHold, Holder: holder}
	rows, err := pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, d.claimed_at
		from comment_deliveries d
		where `+attempts.WaitsSQL("d")+` and d.state = 'pending'
		  and d.claimed_at < now() - make_interval(secs => $3)
		  and exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		order by d.claimed_at, d.comment_id, d.target, d.attempt
	`, hold.Name, hold.Holder, intentClaimRenewEvery.Seconds())
	if err != nil {
		return fmt.Errorf("read the delivery intent claims to renew: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (claim dueClaim, err error) {
		return claim, row.Scan(&claim.PostID, &claim.Target, &claim.Number, &claim.claimedAt)
	})
	if err != nil {
		return fmt.Errorf("read the delivery intent claims to renew: %w", err)
	}
	var failed error
	for _, claim := range due {
		if err := attempts.Renew(ctx, pool, hold, claim.Key, claim.claimedAt); err != nil {
			failed = errors.Join(failed, fmt.Errorf("renew the claim of attempt %d of post %s to %s: %w",
				claim.Number, claim.PostID, claim.Target, err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	return failed
}

type dueClaim struct {
	attempts.Key
	claimedAt time.Time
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
