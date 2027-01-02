package displaymodel

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// MentionItem is a session or a role that a comment names.
type MentionItem struct {
	Target   string  `json:"target"`
	Delivery string  `json:"delivery"`
	Agent    *string `json:"agent" description:"The agent that the target reached when the comment was written."`
}

// DeliveryItem is one comment to one receiver.
type DeliveryItem struct {
	ID       string        `json:"id" description:"The id of the comment, a colon and the target: it stays the same when a role moves to another agent."`
	Target   string        `json:"target"`
	Attempts []AttemptItem `json:"attempts" nullable:"false" description:"Each try to deliver the comment to the target, in the order of attempt."`
}

// AttemptItem is one try of a delivery.
type AttemptItem struct {
	Attempt      int          `json:"attempt"`
	Delivery     string       `json:"delivery"`
	Agent        *string      `json:"agent" description:"The agent that the try went to. Null where the target reached none."`
	EnvelopeID   *string      `json:"envelope_id"`
	Duplicate    bool         `json:"duplicate"`
	State        string       `json:"state"`
	Error        *string      `json:"error"`
	ResolveError *string      `json:"resolve_error"`
	ReplyID      *string      `json:"reply_id"`
	CreatedAt    time.Time    `json:"created_at"`
	RequestedBy  *model.Actor `json:"requested_by,omitempty"`
	AcceptedAt   *time.Time   `json:"accepted_at,omitempty"`
	AcceptedAs   *string      `json:"accepted_as,omitempty"`
	WithdrawnAt  *time.Time   `json:"withdrawn_at,omitempty"`
	FirstTriedAt *time.Time   `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt    *time.Time   `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
}

// DeliveryID is the id of the one delivery of comment to target.
func DeliveryID(comment, target string) string {
	return comment + ":" + target
}

// DeliveriesOf are the attempts to deliver comment, grouped by their target and never nil.
func DeliveriesOf(comment string, attempts []model.CommentDelivery) []DeliveryItem {
	deliveries := []DeliveryItem{}
	for _, attempt := range attempts {
		at := slices.IndexFunc(deliveries, func(delivery DeliveryItem) bool { return delivery.Target == attempt.Target })
		if at < 0 {
			at = len(deliveries)
			deliveries = append(deliveries, DeliveryItem{ID: DeliveryID(comment, attempt.Target), Target: attempt.Target})
		}
		deliveries[at].Attempts = append(deliveries[at].Attempts, AttemptItem{
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, Agent: attempt.SessionID, EnvelopeID: attempt.EnvelopeID,
			Duplicate: attempt.Duplicate, State: attempt.State, Error: attempt.Error, ResolveError: attempt.ResolveError,
			ReplyID: attempt.ReplyID, CreatedAt: attempt.CreatedAt, RequestedBy: attempt.RequestedBy, AcceptedAt: attempt.AcceptedAt,
			AcceptedAs: attempt.AcceptedAs, WithdrawnAt: attempt.WithdrawnAt, FirstTriedAt: attempt.FirstTriedAt, StoppedAt: attempt.StoppedAt,
		})
	}
	return deliveries
}
