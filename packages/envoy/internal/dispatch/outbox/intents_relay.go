package outbox

import (
	"context"
	"errors"
	"maps"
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

var errIntentSettledUnsent = errors.New("delivery intent relay: settled without a send")

// relayIntentDestination relays one intent destination inside an event batch (sendChains): it
// checks the hold's deadline first, then relays the intent with turn - its turn on its chain
// (model.SendTurn), nil where no turn applies - in a goroutine (relayWithTurn) answering on a
// buffered channel (as roleForward.forward does). Every path that runs no Relay releases turn as
// not sent, so the intents behind it on its chain send nothing.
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
		return failedAnswer(model.RelayUnsent(intentRetryError{text: "delivery intent relay is not configured"}))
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
			answer <- err
			return
		}
		if outcome.Settled {
			if outcome.Unsent {
				answer <- errIntentSettledUnsent
				return
			}
			answer <- nil
			return
		}
		var failure error = intentRetryError{text: outcome.Error}
		switch {
		case outcome.LeftToLaterRelease:
			failure = errIntentLeftToLaterRelease
		case outcome.AwaitsRoleService:
			failure = roleServiceWait{text: outcome.Error}
		case !outcome.Retry:
			failure = intentRetryError{text: "delivery intent attempt is held by another sender"}
		}
		if outcome.Unsent {
			failure = model.RelayUnsent(failure)
		}
		answer <- failure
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
// ends.
//
// An intent another relay of this outbox runs for now (Deps.relaying) is not relayed a second
// time: this one makes no send, releases turn as not sent and answers the intent unsettled and
// unsent (model.IntentOutcome's Unsent), as a relay that finds the attempt's claim another
// sender's before its send does, so the batch backs its event off and the pass stops the lane
// until that relay has settled the intent.
func relayWithTurn(
	ctx context.Context, deps Deps, holder uuid.UUID, intent model.DeliveryIntent, turn *model.SendTurn,
) (model.IntentOutcome, error) {
	if !deps.relaying.take(intent) {
		turn.Release(false)
		return model.IntentOutcome{Unsent: true}, nil
	}
	defer deps.relaying.release(intent.ID)
	outcome, err := deps.Intents(poolguard.ForConcurrentWorker(ctx), intent, turn, intentFence(deps, holder, intent))
	if errors.Is(err, model.ErrFencePassed) {
		err = errIntentFenced
	}
	settled := err == nil && outcome.Settled
	turn.Release(settled)
	deps.runAfterIntentSettle(settled, intent)
	return outcome, err
}

// relayingIntents is Deps.relaying: the delivery intents a relay of this outbox runs for now
// (relayWithTurn), by their ids, each as it was read before that relay. An event's batch and the intent pass each relay intents, and both can
// reach one intent at once: the pass reads an intent past its bound whatever its event's state
// (loadDuePassIntents), while that event's batch relays the same intent. Two relays of one intent
// each re-take its claim (intentClaimHeldHere in internal/dispatch/api), so both send it, and the
// first settle wins: for a message queued for a session the listener has no record of, that can
// be the second publish, which the stream reports as a duplicate with no envelope. The publisher
// hold keeps every other process's outbox from relaying (intentFence), so this set is the one
// place two relays of one intent meet.
type relayingIntents struct {
	mu  sync.Mutex
	ids map[string]model.DeliveryIntent
	// watches are what the watches that are open have seen (watch).
	watches map[*map[string]model.DeliveryIntent]struct{}
}

// take marks intent relaying and reports whether no other relay of this outbox held it. A nil set -
// a batch run with no outbox, as this package's tests run one - takes every intent.
func (r *relayingIntents) take(intent model.DeliveryIntent) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.ids[intent.ID]; held {
		return false
	}
	if r.ids == nil {
		r.ids = map[string]model.DeliveryIntent{}
	}
	r.ids[intent.ID] = intent
	for seen := range r.watches {
		if _, before := (*seen)[intent.ID]; !before {
			(*seen)[intent.ID] = intent
		}
	}
	return true
}

// watch answers, at stop, every intent that a relay ran at any moment since the watch began, each as it was
// read before the first of those relays.
func (r *relayingIntents) watch() (stop func() map[string]model.DeliveryIntent) {
	if r == nil {
		return func() map[string]model.DeliveryIntent { return nil }
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := maps.Clone(r.ids)
	if seen == nil {
		seen = map[string]model.DeliveryIntent{}
	}
	if r.watches == nil {
		r.watches = map[*map[string]model.DeliveryIntent]struct{}{}
	}
	r.watches[&seen] = struct{}{}
	return func() map[string]model.DeliveryIntent {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.watches, &seen)
		return seen
	}
}

// release ends the relay of id that take admitted.
func (r *relayingIntents) release(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.ids, id)
}

// intentFence is the fence of holder's hold passed to deps.Intents (model.Fence): its Hold locks
// the publisher hold for share (lockPublisherHold) and refuses once this process lost it
// (errIntentFenced). A nil holder - a batch a test runs with no outbox - holds nothing.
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
	deps.armAfterIntentSend(&fence, intent)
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
