//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

func relayIntentDestination(
	ctx context.Context,
	deps Deps,
	hold fence,
	holder uuid.UUID,
	intent model.DeliveryIntent,
	turn *model.SendTurn,
) <-chan bus.Answer {
	if deps.Intents == nil {
		turn.Release(false)
		return failedAnswer(intentRetryError{text: "delivery intent relay is not configured"})
	}
	if hold != nil && !time.Now().Before(hold.Deadline()) {
		turn.Release(false)
		return failedAnswer(errIntentFenced)
	}
	answer := make(chan bus.Answer, 1)
	go func() {
		if hold != nil && !time.Now().Before(hold.Deadline()) {
			turn.Release(false)
			answer <- bus.Answer{Err: errIntentFenced}
			return
		}
		outcome, err := relayWithTurn(ctx, deps, holder, intent, turn)
		if err != nil {
			switch {
			case errors.Is(err, model.ErrSendTurnStopped):
				answer <- bus.Answer{Err: intentRetryError{text: err.Error()}}
			default:
				answer <- bus.Answer{Err: err}
			}
			return
		}
		if outcome.Settled {
			answer <- bus.Answer{}
			return
		}
		if outcome.Retry {
			answer <- bus.Answer{Err: intentRetryError{text: outcome.Error}}
			return
		}
		answer <- bus.Answer{Err: intentRetryError{text: "delivery intent attempt is held by another sender"}}
	}()
	return answer
}

func relayWithTurn(
	ctx context.Context, deps Deps, holder uuid.UUID, intent model.DeliveryIntent, turn *model.SendTurn,
) (model.IntentOutcome, error) {
	if !deps.relaying.take(intent.ID) {
		turn.Release(false)
		return model.IntentOutcome{}, nil
	}
	defer deps.relaying.release(intent.ID)
	outcome, err := deps.Intents(poolguard.ForConcurrentWorker(ctx), intent, turn, intentFence(deps, holder, intent))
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
	var fence model.Fence
	if deps.SendTimes != nil && intent.EventID != nil {
		fence.OnDelivered = func(destination string, at time.Time) {
			switch destination {
			case sendSession, sendRoleForward, sendRoleKept:
				deps.observeSend(destination, *intent.EventID, at)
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
