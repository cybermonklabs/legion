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

const eventAwaitsSendWindow = "dispatch outbox: event waits for its post's send window"

type sendWindowWait struct{ text string }

func (e sendWindowWait) Error() string { return e.text }

// relayIntentDestination relays one intent destination inside an event batch (sendChains): it
// checks the hold's deadline first, then relays the intent with turn - its turn on its chain
// (model.SendTurn), nil where no turn applies - in a goroutine (relayWithTurn) answering on a
// buffered channel (as roleForward.forward does). afterIntentSend fires from the fence once the
// listener answered (model.Fence.Answered), before the settle writes, and afterIntentSettle once
// the relay returns a settled outcome, before the answer is sent and so before recordBatch runs. Every path
// that runs no Relay releases turn as not sent, so the intents behind it on its chain send
// nothing; a relay its turn stopped (model.ErrSendTurnStopped) made no send, and answers the
// retryable failure an intent that did not settle answers.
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
		if outcome.SendWindowPassed {
			answer <- sendWindowWait{text: outcome.Error}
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
		// Another sender holds the attempt's claim after a lapse; retry on back-off without
		// treating it as a NATS failure.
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

// relayingIntents is Deps.relaying: the ids of the delivery intents a relay of this outbox runs
// for now (relayWithTurn). An event's batch and the intent pass each relay intents, and both can
// reach one intent at once: the pass reads an intent past its bound whatever its event's state
// (loadDuePassIntents), while that event's batch relays the same intent. Two relays of one intent
// each re-take its claim (intentClaimHeldHere in internal/dispatch/api), so both send it, and the
// first settle wins: for a message queued for a session the listener has no record of, that can
// be the second publish, which the stream reports as a duplicate with no envelope. The publisher
// hold keeps every other process's outbox from relaying (intentFence), so this set is the one
// place two relays of one intent meet.
type relayingIntents struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// take marks id relaying and reports whether no other relay of this outbox held it. A nil set -
// a batch run with no outbox, as this package's tests run one - takes every id.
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
// (errIntentFenced), and its OnAnswered fires afterIntentSend, when set, once the relay's listener
// send is answered. A relay that settles with no send - a deleted post, a mention an edit
// removed, an attempt another sender finished - fires nothing. A nil holder - a batch a test runs
// with no outbox - holds nothing.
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
