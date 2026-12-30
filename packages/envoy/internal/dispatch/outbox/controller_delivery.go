package outbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func routineOutboxKey(key string) string {
	return model.OwedRoutineTargetPrefix + key
}

func outboxSubjectKey(key string) string {
	_, subject := model.OwedDestinationParts(key)
	return subject
}

// guardedDestination keeps a copy that needs admission off the deliberate destination's
// chain. A fallback that later borrows a mention's dedupe key carries that evidence only
// after the mention settles. Its pending copy still belongs with the guarded deliveries.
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
		// The publisher checks the canonical feed identity before exempting it.
	case newAskAnswer(event) && slices.Contains(payloadStrings(event.Payload, "named_targets"), "role:"+role):
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	case event.Notify && ((event.Type != "message.created" && event.Type != "message.answered") || payloadString(event.Payload, "target") == ""):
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

type automaticBatchPublisher interface {
	PublishAutomaticBatchUntil(context.Context, []bus.AutomaticDeliveryBatchItem, func() time.Time) bus.BatchSends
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

func publishAutomaticCopy(ctx context.Context, deps Deps, holder, subject string, item contracts.Envelope, messageID string) <-chan error {
	if !deps.ControllerDeliveryGate {
		return failedAnswer(controllerDeliveryGateUnavailable(item, subject))
	}
	publisher, ok := deps.Publisher.(interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
	})
	if !ok {
		return failedAnswer(fmt.Errorf("the outbox publisher cannot reserve delivery for %s", holder))
	}
	answer := make(chan error, 1)
	go func() {
		if fenced, ok := publisher.(interface {
			PublishAutomaticEnvelopeUntil(context.Context, string, string, contracts.Envelope, string, bus.Keep, func() time.Time) (bus.StoredAck, error)
		}); ok {
			_, err := fenced.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, messageID, bus.Keep{}, deps.holdDeadline)
			answer <- err
			return
		}
		_, err := publisher.PublishAutomaticEnvelope(ctx, holder, subject, item, messageID, bus.Keep{})
		answer <- err
	}()
	return answer
}
