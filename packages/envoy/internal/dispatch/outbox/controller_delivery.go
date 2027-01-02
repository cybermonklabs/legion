package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func routineOutboxKey(key string) string {
	return model.OwedRoutineTargetPrefix + key
}

// deliberateOutboxKey is the key of the deliberate sends to whom the routine key names
// (routineOutboxKey), ok false where key is no routine key. A routine send waits for the owner's
// earlier deliberate send to that key, and no deliberate send waits for a routine one (planChains).
func deliberateOutboxKey(key string) (string, bool) {
	return strings.CutPrefix(key, model.OwedRoutineTargetPrefix)
}

func outboxSubjectKey(key string) string {
	_, subject := model.OwedDestinationParts(key)
	return subject
}

func guardedDestination(event *batchEvent, dest destination) bool {
	item := event.item
	if dest.envelope != nil {
		item = *dest.envelope
	}
	if dest.role != "" {
		return item.Source == "dispatch" && event.event.Type != model.ControllerFeedEventType &&
			classifyOutboxRoleCopy(item, event.event, dest.role).DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate
	}
	if !bus.RequiresControllerDeliveryClass(dest.subject, item) {
		return false
	}
	class := item.DispatchDeliveryClass()
	if class == "" {
		class = dest.controllerDelivery
	}
	return class != contracts.ControllerDeliveryDeliberate
}

func deliberateDestination(event *batchEvent, dest destination) bool {
	switch {
	case dest.intent != nil:
		return dest.intent.ControllerDelivery == contracts.ControllerDeliveryDeliberate
	case dest.mentionCopyDeliberate != nil && *dest.mentionCopyDeliberate:
		return true
	case dest.role != "":
		return classifyOutboxRoleCopy(event.item, event.event, dest.role).DispatchDeliveryClass() == contracts.ControllerDeliveryDeliberate
	default:
		return !event.asksUnfollow && dest.controllerDelivery == contracts.ControllerDeliveryDeliberate
	}
}

func deliberateMentionCopy(event model.Event, key string) bool {
	return key != "" && (event.Actor.Kind == "user" || event.Actor.Kind == "session")
}

func classifyOutboxRoleCopy(item contracts.Envelope, event model.Event, role string) contracts.Envelope {
	if item.Source != "dispatch" || item.ControllerDelivery != "" || role == "" {
		return item
	}
	switch {
	case event.Type == model.ControllerFeedEventType:
	case newAskAnswer(event) && slices.Contains(namedTargets(event), "role:"+role):
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	case event.Notify && ((event.Type != "message.created" && event.Type != "message.answered") || model.StoredPayloadString(event.Payload, "target") == ""):
		item.ControllerDelivery = contracts.ControllerDeliveryRoutine
	}
	return item
}

func validOutboxDeliveryClass(class string) bool {
	return contracts.IsDispatchDeliveryClass(class) || class == contracts.ControllerDeliveryArchitect
}

func ordinaryOutboxDelivery(item contracts.Envelope) bool {
	if item.Source != "dispatch" {
		return false
	}
	switch item.ControllerDelivery {
	case contracts.ControllerDeliveryRoutine, contracts.ControllerDeliverySearch, contracts.ControllerDeliveryArchitect:
		return true
	default:
		return false
	}
}

func validateOutboxRoleDelivery(item contracts.Envelope) error {
	if item.Source == "dispatch" && !validOutboxDeliveryClass(item.ControllerDelivery) {
		if _, feed := bus.ControllerFeedOf(item); !feed {
			return bus.ControllerDeliveryClassError(item.Topic, item)
		}
	}
	return nil
}

func controllerDeliveryGateUnavailable(item contracts.Envelope, subject string) error {
	return fmt.Errorf("cannot publish %s Dispatch event %q to %q while %s is off",
		item.ControllerDelivery, item.EventID, subject, bus.ControllerDeliveryGateEnvVar)
}

func (d destination) chainKey(event *batchEvent) string {
	key := d.orderKey(event)
	if d.intent != nil {
		return key
	}
	subject := outboxSubjectKey(key)
	for _, other := range event.destinationsOf {
		if other.intent == nil || event.delivered.has(other.subject) {
			continue
		}
		if otherKey := other.orderKey(event); otherKey != key && outboxSubjectKey(otherKey) == subject {
			return otherKey
		}
	}
	return key
}

func classifyPlannedSessionCopy(send *chainSend, item contracts.Envelope) contracts.Envelope {
	if send.dest.forward != nil || item.ControllerDelivery != "" || !bus.RequiresControllerDeliveryClass(send.dest.subject, item) {
		return item
	}
	switch {
	case deliberateMentionCopy(send.event.event, send.intentKey):
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	case send.dest.architectNotice && send.dest.routineSession != "":
		item.ControllerDelivery = contracts.ControllerDeliveryArchitect
	default:
		item.ControllerDelivery = send.dest.controllerDelivery
	}
	return item
}

type subjectTurns struct {
	mu   sync.Mutex
	last map[string]chan struct{}
}

func (t *subjectTurns) take(subject string) (<-chan struct{}, func()) {
	if t == nil {
		return nil, func() {}
	}
	mine := make(chan struct{})
	t.mu.Lock()
	previous := t.last[subject]
	if t.last == nil {
		t.last = map[string]chan struct{}{}
	}
	t.last[subject] = mine
	t.mu.Unlock()
	return previous, func() {
		t.mu.Lock()
		if t.last[subject] == mine {
			delete(t.last, subject)
		}
		t.mu.Unlock()
		close(mine)
	}
}

func awaitTurn(ctx context.Context, previous <-chan struct{}) error {
	if previous == nil {
		return nil
	}
	select {
	case <-previous:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", bus.ErrUnsent, context.Cause(ctx))
	}
}

func publishAutomaticCopy(ctx context.Context, deps Deps, holder, subject string, item contracts.Envelope, messageID string, ready func() error) <-chan error {
	if !deps.ControllerDeliveryGate {
		return failedAnswer(controllerDeliveryGateUnavailable(item, subject))
	}
	publisher, ok := deps.Publisher.(interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
	})
	if !ok {
		return failedAnswer(fmt.Errorf("the outbox publisher cannot reserve delivery for %s", holder))
	}
	previous, done := deps.automaticOrder.take(subject)
	answer := make(chan error, 1)
	go func() {
		defer done()
		if err := awaitTurn(ctx, previous); err != nil {
			answer <- err
			return
		}
		if ready != nil {
			if err := ready(); err != nil {
				answer <- err
				return
			}
		}
		locked := bus.WithLockHeld(ctx)
		if fenced, ok := publisher.(interface {
			PublishAutomaticEnvelopeUntil(context.Context, string, string, contracts.Envelope, string, bus.Keep, func() time.Time) (bus.StoredAck, error)
		}); ok {
			_, err := fenced.PublishAutomaticEnvelopeUntil(locked, holder, subject, item, messageID, bus.Keep{}, deps.holdDeadline)
			answer <- lostAsUnavailable(err)
			return
		}
		_, err := publisher.PublishAutomaticEnvelope(locked, holder, subject, item, messageID, bus.Keep{})
		answer <- lostAsUnavailable(err)
	}()
	return answer
}

// lostAsUnavailable gives an automatic copy's answer the window's form of a lost connection. The
// copy is a stored write under a delivery permit (bus.Client.PublishAutomaticEnvelopeUntil): a
// connection lost under it answers with the loss of its request (bus.ErrRequestLostWithConnection),
// where the window's send of a copy answers bus.ErrUnavailable. It is the same fault, whichever path
// the copy took, and the batch answers both alike: it releases the event for the resend on the next
// connection, with no attempt counted (sendChains, settleEvent).
func lostAsUnavailable(err error) error {
	if !errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, bus.ErrUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", bus.ErrUnavailable, err)
}
