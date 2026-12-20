// Package events stands in for the server's events broker, which hands each published event to
// its subscribers.
package events

import "errors"

// Event is one change the broker publishes.
type Event struct {
	Kind, Key string
}

// Broker hands each published event to the subscribers of its stream.
type Broker struct {
	published []Event
}

// errNoKind is Publish's answer for an event that names no kind.
var errNoKind = errors.New("an event names no kind")

// Publish hands e to the broker's subscribers.
func (b *Broker) Publish(e Event) error {
	if e.Kind == "" {
		return errNoKind
	}
	b.published = append(b.published, e)
	return nil
}
