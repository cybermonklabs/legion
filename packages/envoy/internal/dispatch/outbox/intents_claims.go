package outbox

import (
	"context"
	"errors"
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

// renewPendingIntentClaims renews claimed_at on every pending delivery_intent whose claim is due
// for renewal (older than intentClaimRenewEvery) and on its matching comment_deliveries row, to
// the exact same now() value, in one statement for each attempt, fenced by the publisher hold. One
// statement for all of them would hold the attempts of several issues at once, and could then wait in
// a circle with a Stop that holds some of them in another order.
// Every intent's attempt is a comment's: a message's or a broadcast copy's intent of the
// release before names the comment with its id, whose attempt the relay settles (commentRelay).
// Its caller marks it for the relay's own pool (keepIntentClaimsRenewed, store.OnRelayPool), where
// the relay writes, so it takes no connection of the outbox's two and waits behind no request.
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	pool := o.deps.intentStore().Pool
	rows, err := pool.Query(ctx, `
		select distinct post_id::text, target, attempt, claimed_at
		from delivery_intents
		where state = 'pending' and post_kind = any($4)
		  and claimed_at < now() - make_interval(secs => $3)
		  and exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		order by claimed_at, post_id::text, target, attempt
	`, publisherHold, holder, intentClaimRenewEvery.Seconds(), model.IntentPostKinds)
	if err != nil {
		return fmt.Errorf("read the delivery intent claims to renew: %w", err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dueClaim])
	if err != nil {
		return fmt.Errorf("read the delivery intent claims to renew: %w", err)
	}
	var failed error
	for _, claim := range due {
		if _, err := pool.Exec(ctx, renewClaimSQL, publisherHold, holder,
			claim.PostID, claim.Target, claim.Attempt, claim.ClaimedAt); err != nil {
			failed = errors.Join(failed, fmt.Errorf("renew the claim of attempt %d of post %s to %s: %w",
				claim.Attempt, claim.PostID, claim.Target, err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	return failed
}

type dueClaim struct {
	PostID    string
	Target    string
	Attempt   int
	ClaimedAt time.Time
}

var renewClaimSQL = `
	with stamp as (select now() as at),
	renewed as (
		update comment_deliveries d
		set claimed_at = (select at from stamp)
		where d.comment_id = $3 and d.target = $4 and d.attempt = $5
		  and d.state = 'pending' and d.claimed_at = $6
		  and exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		returning d.comment_id, d.target, d.attempt
	)
	update delivery_intents i
	set claimed_at = (select at from stamp)
	from renewed
	where ` + model.IntentAttemptSQL("i", "renewed") + `
	  and i.claimed_at = $6 and i.state = 'pending'`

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
