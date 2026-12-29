package outbox

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// errIntentLeftToLaterRelease answers a relay whose attempt changed hands after the batch read
// it (model.IntentOutcome's LeftToLaterRelease). The batch waits as for a mention still being
// sent (sendState waiting): nothing failed, and the next read decides who sends the attempt.
var errIntentLeftToLaterRelease = errors.New("delivery intent relay: a later release sends this attempt")

func relayIntentDestination(
	ctx context.Context,
	deps Deps,
	hold fence,
	holder uuid.UUID,
	intent model.DeliveryIntent,
	turn *model.SendTurn,
) <-chan error {
	if deps.Intents == nil {
		turn.Release(false)
		return failedAnswer(intentRetryError{text: "delivery intent relay is not configured"})
	}
	if hold != nil {
		if !time.Now().Before(hold.Deadline()) {
			turn.Release(false)
			return failedAnswer(errIntentFenced)
		}
		deps.holdDeadline = hold.Deadline
	}
	answer := make(chan error, 1)
	go func() {
		if hold != nil && !time.Now().Before(hold.Deadline()) {
			turn.Release(false)
			answer <- errIntentFenced
			return
		}
		outcome, err := relayWithTurn(ctx, deps, holder, intent, turn)
		if err != nil {
			switch {
			case errors.Is(err, model.ErrSendTurnStopped):
				answer <- intentRetryError{text: err.Error()}
			default:
				answer <- err
			}
			return
		}
		if outcome.Settled {
			answer <- nil
			return
		}
		if outcome.LeftToLaterRelease {
			answer <- errIntentLeftToLaterRelease
			return
		}
		if outcome.AwaitsRoleService {
			answer <- roleServiceWait{text: outcome.Error}
			return
		}
		if outcome.Retry {
			answer <- intentRetryError{text: outcome.Error}
			return
		}
		answer <- intentRetryError{text: "delivery intent attempt is held by another sender"}
	}()
	return answer
}

// relayWithTurn runs deps.Intents for intent with turn - the intent's turn on its chain or lane
// (model.SendTurn) - and the fence of holder's hold (intentFence), on a context with a
// transaction-tracking mark of its own (poolguard.ForConcurrentWorker), so relays settling side
// by side, on two chains or on one, never trip ErrNestedAcquire. Once the relay returns it
// releases turn: as sent where the relay settled the intent, as not sent otherwise, which stops
// every turn behind it. A relay that sent hands its turn on itself before its settle (api's
// relayIntent), and this release then does nothing; every other turn is released here, a relay's
// that returned without reaching the API's relay among them - cmd/dispatch's, before the API
// server registered - whose turn would otherwise hold every relay behind it until its context
// ends. It then fires afterIntentSettle, when set, for a settled intent, before its caller answers.
//
// An intent another relay of this outbox runs for now (Deps.relaying) is not relayed a second
// time: this one makes no send, releases turn as not sent and answers the intent unsettled, as a
// relay that finds the attempt's claim another sender's does, so the batch backs its event off
// and the pass stops the lane until that relay has settled the intent.
func relayWithTurn(
	ctx context.Context, deps Deps, holder uuid.UUID, intent model.DeliveryIntent, turn *model.SendTurn,
) (model.IntentOutcome, error) {
	if !deps.relaying.take(intent.ID) {
		turn.Release(false)
		return model.IntentOutcome{}, nil
	}
	defer deps.relaying.release(intent.ID)
	outcome, err := deps.Intents(poolguard.ForConcurrentWorker(ctx), intent, turn, intentFence(deps, holder, intent))
	if errors.Is(err, model.ErrFencePassed) {
		err = errIntentFenced
	}
	settled := err == nil && outcome.Settled
	turn.Release(settled)
	if settled && deps.afterIntentSettle != nil {
		deps.afterIntentSettle(intent)
	}
	return outcome, err
}

type relayingIntents struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

func (r *relayingIntents) take(id string) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.ids[id]; held {
		return false
	}
	if r.ids == nil {
		r.ids = map[string]struct{}{}
	}
	r.ids[id] = struct{}{}
	return true
}

func (r *relayingIntents) release(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.ids, id)
}

func intentFence(deps Deps, holder uuid.UUID, intent model.DeliveryIntent) model.Fence {
	fence := model.Fence{Deadline: deps.holdDeadline}
	if intent.EventCreatedAt != nil {
		fence.OnDelivered = func(destination string) {
			switch destination {
			case sendSession, sendRoleForward, sendRoleKept:
				deps.observeSend(destination, *intent.EventCreatedAt, deps.now())
			}
		}
	}
	if deps.afterIntentSend != nil {
		fence.OnAnswered = func() { deps.afterIntentSend(intent) }
	}
	if holder != uuid.Nil {
		fence.Hold = func(ctx context.Context, tx pgx.Tx) error {
			mine, err := lockPublisherHold(ctx, tx, holder)
			if err != nil {
				return err
			}
			if !mine {
				return errIntentFenced
			}
			return nil
		}
	}
	return fence
}
