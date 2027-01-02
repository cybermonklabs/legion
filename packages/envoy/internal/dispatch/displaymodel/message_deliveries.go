package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

// MessageDeliveriesOf are the attempts to deliver message, which has the one receiver target, and never nil.
func MessageDeliveriesOf(message, target string, attempts []model.MessageDelivery) []DeliveryItem {
	if target == "" || len(attempts) == 0 {
		return []DeliveryItem{}
	}
	delivery := DeliveryItem{ID: DeliveryID(message, target), Target: target, Attempts: make([]AttemptItem, len(attempts))}
	for index, attempt := range attempts {
		delivery.Attempts[index] = AttemptItem{
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, EnvelopeID: attempt.EnvelopeID, Duplicate: attempt.Duplicate,
			State: attempt.State, Error: attempt.Error, ReplyID: attempt.ReplyID, CreatedAt: attempt.CreatedAt,
			RequestedBy: attempt.RequestedBy, AcceptedAt: attempt.AcceptedAt, AcceptedAs: attempt.AcceptedAs, WithdrawnAt: attempt.WithdrawnAt,
			FirstTriedAt: attempt.FirstTriedAt, StoppedAt: attempt.StoppedAt,
		}
		if attempt.SessionID != "" {
			delivery.Attempts[index].Agent = &attempt.SessionID
		}
	}
	return []DeliveryItem{delivery}
}
