package asks

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	errEventNotAppended   = errors.New("asks: an ask changed and its event was not appended")
	errEventAppendedTwice = errors.New("asks: the event of a changed ask was appended twice")
)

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
	links    []func(*store.WriteBatch)
	index    writequeue.Step
	appended bool
	// namesOpening is whether the event names the ask.opened event of an ask that the same
	// transaction opens. That event has its id only once it is stored.
	namesOpening bool
}

// Causes adds facts that are true because of the event, beside those of the write itself.
func (e *Event) Causes(facts *graphstore.Uncaused) {
	e.facts = append(e.facts, facts)
}

// Stamps adds a step that gives links their event, which is the event that the batch appended last.
func (e *Event) Stamps(links func(*store.WriteBatch)) {
	e.links = append(e.links, links)
}

// Append adds the event to b, then the facts that it caused, then the index of the ask's blocks
// and links, and last the event's number on those links. The index comes after the facts because
// a trigger on a fact can mark the ask for a new index, and only an index takes that mark away.
// The event carries the anchor that the transaction leaves its ask with, because a document
// written after the ask can have moved the quote. The event of a refresh keeps the anchor that the
// refresh left. written receives the stored event. The event counts as appended from then on, also
// where nobody sends b.
func (e *Event) Append(b *store.WriteBatch, broker *events.Broker, written func(model.Event)) error {
	if e.appended {
		return fmt.Errorf("%w: %s of ask %s", errEventAppendedTwice, e.Event.Type, e.askID)
	}
	e.takeLastAnchor()
	queue := broker.QueueAppendWithLogins
	if e.namesOpening {
		queue = broker.QueueAppendNamingOpening
	}
	if err := queue(b, e.Event, e.logins, written); err != nil {
		return err
	}
	e.appended = true
	for _, facts := range e.facts {
		graphstore.QueueCaused(b, *facts, graphstore.LatestEvent)
	}
	for _, links := range e.links {
		links(b)
	}
	if e.index != nil {
		if err := e.index(b); err != nil {
			return err
		}
	}
	if e.stamps {
		refs.QueueStamp(b, "ask", e.askID)
	}
	return nil
}

func (e *Event) takeLastAnchor() {
	kept, found := e.unsent.known[e.askID]
	if !found || e.Event.Type == model.AskAnchorRefreshed.Type() {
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

func handOut[T any](u *Unsent, ask Ask, kind model.EventPayload[T], who model.Actor, payload T, event Event) *Event {
	event.unsent, event.askID = u, ask.ID
	owner := model.Event{IssueKey: ask.IssueKey}
	if ask.IssueKey == nil {
		owner.ArtifactID = ask.ArtifactID
	}
	event.Event = kind.New(owner, who, payload)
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
