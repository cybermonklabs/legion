package outbox

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A relay's settle locks the publisher hold's row last, without waiting (intentFence,
// lockPublisherHold). Here a transaction holds that row as a renewal of the hold does, past
// storetest.HeldWaitSpan, while a relay sends a direct message and settles it: the settle's lock
// is refused, its transaction rolls back, and the relay waits for the row on the hold's row wait
// with no transaction of its own older than storetest.HeldWaitTransactionBound; once the row is
// let go it settles the attempt sent, in another virtualtransaction than its waits.
//
//nolint:paralleltest // it holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestARelaysFencedSettleWaitsForThePublisherHoldsRowOutsideIt(t *testing.T) {
	const session = "s-fenced"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	message := rig.directMessage(t, session, "A direct message whose settle meets a renewal of the hold.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	deps := rig.deps(t)
	outbox := holding(t, deps)
	var key string
	if err := rig.database.Pool.QueryRow(context.Background(), `select 'relation/' || 'message_deliveries'::regclass::oid`).Scan(&key); err != nil {
		t.Fatalf("read message_deliveries' relation key: %v", err)
	}
	lock := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update duty_holds set expires_at = expires_at where name = $1`, publisherHold)
			return err
		},
		Statement: publisherHoldRowWait,
	}.Under(key).Writing("message_deliveries")
	type relayed struct {
		outcome model.IntentOutcome
		err     error
	}
	done, samples := storetest.HoldPastTries(t, rig.database, 0, lock, func() relayed {
		outcome, err := rig.relay(context.Background(), intent, nil, intentFence(deps, outbox.instance, intent))
		return relayed{outcome, err}
	})
	samples.RequireOutside(t, publisherHoldRowWait)
	if done.err != nil || !done.outcome.Settled || done.outcome.State != model.IntentSent {
		t.Fatalf("the relay once the hold's row was let go: %+v, %v; want the intent settled sent", done.outcome, done.err)
	}
	if attempt := messageAttempt(t, rig.database, message, intent.Attempt); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the attempt is %s once the relay settled it, want %s", attempt.state, model.DeliveryStateSent)
	}
}
