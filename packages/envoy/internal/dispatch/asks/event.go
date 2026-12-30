package asks

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	errEventNotAppended   = errors.New("asks: an ask changed and its event was not appended")
	errEventAppendedTwice = errors.New("asks: the event of a changed ask was appended twice")
)

const anchorRefreshed = "ask.anchor_refreshed"

// Event is the event of one write to an ask. The write queues its rows, and its caller appends
// the event at the place that the event has among the caller's own. A transaction that leaves
// one out does not commit.
type Event struct {
	Event model.Event
	// Next is an event of the same write that the caller appends after this one, or nil.
	Next     *Event
	unsent   *Unsent
	askID    string
	logins   *events.Logins
	stamps   bool
	facts    []*graphstore.Uncaused
	appended bool
}

// Causes adds facts that are true because of the event, beside those of the write itself.
func (e *Event) Causes(facts *graphstore.Uncaused) {
	e.facts = append(e.facts, facts)
}

// Append adds the event to b, with the marks that name it as the cause of what the write
// changed. The event carries the anchor that the transaction leaves its ask with, because a
// document written after the ask can have moved the quote. The event of a refresh keeps the anchor
// that the refresh left. written receives the stored event. The event counts as appended from then
// on, also where nobody sends b.
func (e *Event) Append(b *store.WriteBatch, broker *events.Broker, written func(model.Event)) error {
	if e.appended {
		return fmt.Errorf("%w: %s of ask %s", errEventAppendedTwice, e.Event.Type, e.askID)
	}
	e.takeLastAnchor()
	if err := broker.QueueAppendWithLogins(b, e.Event, e.logins, written); err != nil {
		return err
	}
	e.appended = true
	if e.stamps {
		refs.QueueStamp(b, "ask", e.askID)
	}
	for _, facts := range e.facts {
		graphstore.QueueCaused(b, *facts, graphstore.LatestEvent)
	}
	return nil
}

func (e *Event) takeLastAnchor() {
	kept, found := e.unsent.known[e.askID]
	if !found || e.Event.Type == anchorRefreshed {
		return
	}
	anchor := kept.ask.Anchor
	switch payload := e.Event.Payload.(type) {
	case model.AskEventPayload:
		payload.Anchor = anchor
		e.Event.Payload = payload
	case model.AskAnsweredEventPayload:
		payload.Anchor = anchor
		e.Event.Payload = payload
	case model.AskEditEventPayload:
		payload.Anchor = anchor
		e.Event.Payload = payload
	}
}

func (u *Unsent) handOut(ask Ask, eventType string, who model.Actor, payload any, event Event) *Event {
	event.unsent, event.askID = u, ask.ID
	event.Event = model.Event{IssueKey: ask.IssueKey, Type: eventType, Actor: who, Payload: payload}
	if ask.IssueKey == nil {
		event.Event.ArtifactID = ask.ArtifactID
	}
	u.events = append(u.events, &event)
	return &event
}

func (u *Unsent) eventsAppended() error {
	for _, event := range u.events {
		if !event.appended {
			return fmt.Errorf("%w: %s of ask %s", errEventNotAppended, event.Event.Type, event.askID)
		}
	}
	return nil
}
