package model

import "fmt"

// EventPost is what an event's payload says of the post that it writes: the post and its thread, who
// answered it, and the one delivery attempt that the event records. The sessions and the people that a
// write reaches are read from it.
type EventPost struct {
	ID, AskID, ReplyTo, AnsweredBy string
	DeliveredID, Target            string
	Attempt                        int
}

// EventPostOf reads an event's post from its declared payload, where a type without an arm names no post.
// It refuses every other form: a reader that took one for an event without a post would leave out the
// people it names.
func EventPostOf(event Event) (EventPost, error) {
	payload := DecodedEventPayload(event)
	named := func(id *string) string {
		if id == nil {
			return ""
		}
		return *id
	}
	if ask, held := AskOf(event); held {
		post := EventPost{ID: ask.ID}
		if ask.Answer != nil && event.Type == AskAnswered.Type() {
			post.AnsweredBy = ask.Answer.User
		}
		return post, nil
	}
	switch payload := payload.(type) {
	case AskFollowerEventPayload:
		return EventPost{AskID: payload.AskID}, nil
	case AskRewriteEventPayload:
		return EventPost{ID: payload.ID}, nil
	case CommentEventPayload:
		return EventPost{ID: payload.ID, AskID: named(payload.AskID), ReplyTo: named(payload.ReplyTo)}, nil
	case CommentDeliveryEventPayload:
		return EventPost{AskID: named(payload.AskID), DeliveredID: payload.CommentID, Target: payload.Target, Attempt: payload.Attempt}, nil
	case MessageEventPayload:
		return EventPost{ID: payload.ID}, nil
	case MessageDeliveryEventPayload:
		return EventPost{DeliveredID: payload.MessageID, Target: payload.Target, Attempt: payload.Attempt}, nil
	case WorkflowWaitDeclaredEventPayload:
		return EventPost{AskID: payload.AskID}, nil
	case ArtifactReviewEventPayload:
		return EventPost{AskID: named(payload.AskID)}, nil
	}
	if declaration, declared := payloadDeclarations[event.Type]; !declared || !declaration.accepts(payload) {
		return EventPost{}, fmt.Errorf("the post of event %d (%s) cannot be read from a payload of type %T", event.ID, event.Type, payload)
	}
	return EventPost{}, nil
}
