package model

import "encoding/json"

// SubscriptionRemovedEventPayload is the payload of subscription.remove_requested and of
// subscription.removed: the session whose subscription to the event's owner ends, who asked for it,
// and the topics that the session leaves. A session's report that it left them is a
// subscription.removed that is Reported and names the request it answers (RequestEventID). Pending
// marks a request that was left half done, which goes to nobody; no writer sets it.
type SubscriptionRemovedEventPayload struct {
	SessionID      string   `json:"session_id"`
	By             Actor    `json:"by"`
	Topics         []string `json:"topics"`
	RequestEventID int64    `json:"request_event_id,omitempty"`
	Reported       bool     `json:"reported,omitempty"`
	Pending        bool     `json:"pending,omitempty"`
}

// These declarations bind the ask.* writers and readers to their payload types.
var (
	AskAnchorRefreshed = declareEventPayloadRead("ask.anchor_refreshed", readAskEventPayload)
	AskAnswered        = declareEventPayloadRead("ask.answered", readAskAnsweredEventPayload)
	AskAskedOf         = declareEventPayloadRead("ask.asked_of", readAskEventPayload)
	AskEdited          = declareEventPayloadRead("ask.edited", readAskEditEventPayload)
	AskFollowerAdded   = declareEventPayload[AskFollowerEventPayload]("ask.follower_added")
	AskFollowerRemoved = declareEventPayload[AskFollowerEventPayload]("ask.follower_removed")
	AskHandedBack      = declareEventPayloadRead("ask.handed_back", readAskEventPayload)
	AskOpened          = declareEventPayloadRead("ask.opened", readAskOpenedEventPayload)
	AskResolved        = declareEventPayloadRead("ask.resolved", readAskEventPayload)
	AskRewriteFailed   = declareEventPayload[AskRewriteEventPayload]("ask.rewrite_failed")
	AskRewriting       = declareEventPayload[AskRewriteEventPayload]("ask.rewriting")
)

// These declarations bind the subscription.* writers and readers to their payload type.
var (
	SubscriptionRemoved         = declareEventPayload[SubscriptionRemovedEventPayload]("subscription.removed")
	SubscriptionRemoveRequested = declareEventPayload[SubscriptionRemovedEventPayload]("subscription.remove_requested")
)

// AskOf is the ask that an ask event's payload carries, for a reader that serves several ask event
// types. It is false for a follower's event and for a rewording's, which carry no ask, and for a
// payload that did not decode.
func AskOf(event Event) (Ask, bool) {
	switch payload := DecodedEventPayload(event).(type) {
	case AskEventPayload:
		return payload.Ask, true
	case AskOpenedEventPayload:
		return payload.Ask, true
	case AskAnsweredEventPayload:
		return payload.Ask, true
	case AskEditEventPayload:
		return payload.Ask, true
	default:
		return Ask{}, false
	}
}

// WithdrawnAnswerOf gives the answer that an ask.opened event takes back.
func WithdrawnAnswerOf(event Event) *AskAnswer {
	if event.Type != AskOpened.Type() {
		return nil
	}
	payload, err := AskOpened.Payload(event)
	if err != nil {
		return nil
	}
	return payload.WithdrawnAnswer
}

func readAskEventPayload(raw []byte) (payload AskEventPayload, err error) {
	stored := struct {
		*AskEventPayload
		Question *string `json:"question"`
	}{AskEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Question, payload.NoQuestion = storedText(stored.Question)
	return payload, err
}

func readAskOpenedEventPayload(raw []byte) (payload AskOpenedEventPayload, err error) {
	stored := struct {
		*AskOpenedEventPayload
		Question *string `json:"question"`
	}{AskOpenedEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Question, payload.NoQuestion = storedText(stored.Question)
	return payload, err
}

func readAskAnsweredEventPayload(raw []byte) (payload AskAnsweredEventPayload, err error) {
	stored := struct {
		*AskAnsweredEventPayload
		Question *string `json:"question"`
	}{AskAnsweredEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Question, payload.NoQuestion = storedText(stored.Question)
	return payload, err
}

func readAskEditEventPayload(raw []byte) (payload AskEditEventPayload, err error) {
	stored := struct {
		*AskEditEventPayload
		Question *string `json:"question"`
	}{AskEditEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Question, payload.NoQuestion = storedText(stored.Question)
	return payload, err
}
