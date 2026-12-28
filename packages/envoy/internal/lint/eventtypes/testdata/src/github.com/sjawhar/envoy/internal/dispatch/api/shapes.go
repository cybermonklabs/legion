package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/other"
)

// Types the list holds, in each shape: none is reported.
func listed(o owner) []model.Event {
	return []model.Event{
		{Type: "issue.closed"},
		{Type: model.GroupChanged},
		{Type: "issue." + "claimed"},
		o.event("issue.closed"),
		o.event(""),
	}
}

// A string literal, a constant of another package, and a literal by position.
func literals() []model.Event {
	return []model.Event{
		{Type: "planted.literal"},
		{Type: model.Unlisted},
		model.Event{"planted.positional", nil},
	}
}

// An assignment of the field.
func assigned() model.Event {
	var event model.Event
	event.Type = "planted.assigned"
	return event
}

// A local variable, through each of its stores.
func local(closed bool) model.Event {
	kind := "planted.local.open"
	if closed {
		kind = "planted.local.closed"
	}
	return model.Event{Type: kind}
}

// owner's event takes the type as a parameter.
type owner struct{}

func (owner) event(eventType string) model.Event {
	return model.Event{Type: eventType}
}

// A local variable, through a parameter of a method.
func closeIssue(o owner) model.Event {
	eventType := "planted.param"
	return o.event(eventType)
}

// A struct field, through two parameters.
type claimChange struct {
	eventType string
}

func claimEvent(o owner, eventType string) model.Event {
	return o.event(eventType)
}

func claim(o owner) model.Event {
	return claimEvent(o, claimChange{eventType: "planted.field"}.eventType)
}

// A struct field set in an assignment of several values.
type attempts struct {
	receiptType string
}

func receipt(a attempts) model.Event {
	var event model.Event
	event.Type, event.IssueKey = a.receiptType, nil
	return event
}

func notice() model.Event {
	return receipt(attempts{receiptType: "planted.multi"})
}

// A concatenation, a conversion, and a range over a literal.
type label string

func built() []model.Event {
	prefix := "planted."
	var converted label = "planted.conversion"
	events := []model.Event{{Type: prefix + "concat"}, {Type: string(converted)}}
	for _, ranged := range []string{"planted.range"} {
		events = append(events, model.Event{Type: ranged})
	}
	return events
}

// A function's result, and a named result.
func kindOf() string {
	return "planted.result"
}

func named() (result string) {
	result = "planted.named"
	return
}

func results() []model.Event {
	return []model.Event{{Type: kindOf()}, {Type: named()}}
}

// A package-level variable of the package.
var defaultType = "planted.var"

func byDefault() model.Event {
	return model.Event{Type: defaultType}
}

// A method an embedding type promotes, reached through an interface call alone.
type inner struct{}

func (inner) emit(t string) model.Event {
	return model.Event{Type: t}
}

type outer struct{ inner }

func (outer) other() {}

type emitter interface {
	emit(t string) model.Event
	other()
}

func promoted() model.Event {
	var e emitter = outer{}
	return e.emit("planted.promoted")
}

// Values handed to the sinks of another package: a parameter of an exported function, and an
// exported field.
func handed() []model.Event {
	return []model.Event{
		other.Emit("planted.handed"),
		other.FromRecord(other.Record{Kind: "planted.stored"}),
	}
}

// The type of another event, which adds no type and is no fault.
func copied(event model.Event) model.Event {
	return model.Event{Type: event.Type}
}

// A struct literal by position whose type is elided.
func elided() []model.Event {
	return []model.Event{{"planted.elided", nil}}
}
