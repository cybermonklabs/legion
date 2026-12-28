package api

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/other"
)

// A call of a function of another package.
func sprinted(k string) model.Event {
	return model.Event{Type: fmt.Sprintf("planted.%s", k)}
}

// A parameter of a function literal, whose store the rule must not follow.
func literalParam() model.Event {
	build := func(t string) model.Event {
		t = "planted.literal.store"
		return model.Event{Type: t}
	}
	return build("x")
}

// A parameter of a function the package also uses as a value.
func valued(t string) model.Event {
	return model.Event{Type: t}
}

var handler = valued

// A parameter of a method whose name is exported: the call of the package is followed too.
type Service struct{}

func (Service) Append(t string) model.Event {
	return model.Event{Type: t}
}

func appended() model.Event {
	return Service{}.Append("planted.method")
}

// A field of another package.
func noted(note model.Note) model.Event {
	return model.Event{Type: note.Type}
}

// A parameter of an unexported function no call of the package reaches.
func orphan(t string) model.Event {
	return model.Event{Type: t}
}

// One of several values, and a compound assignment.
func split() (string, string) {
	return "planted.one", "planted.two"
}

func several() []model.Event {
	first, _ := split()
	compound := "planted."
	compound += "compound"
	return []model.Event{{Type: first}, {Type: compound}}
}

// A variable of another package, an interface method's result, and a read of a map.
type namer interface {
	Kind() string
}

func elsewhere(n namer, kinds map[string]string) []model.Event {
	return []model.Event{{Type: other.Default}, {Type: n.Kind()}, {Type: kinds["x"]}}
}

// A sink function of another package used as a value.
var emit = other.Emit

// A call that passes another call's several results.
func (owner) pairEvent(a, b string) model.Event {
	return model.Event{Type: b}
}

func paired(o owner) model.Event {
	return o.pairEvent(split())
}

// A range over a variable an element write changes.
func elementWritten() []model.Event {
	kinds := []string{"issue.closed"}
	kinds[0] = "planted.element"
	var events []model.Event
	for _, kind := range kinds {
		events = append(events, model.Event{Type: kind})
	}
	return events
}

// A range over an exported package-level variable, which another package may store in.
var DefaultKinds = []string{"issue.closed"}

func rangedExported() []model.Event {
	var events []model.Event
	for _, kind := range DefaultKinds {
		events = append(events, model.Event{Type: kind})
	}
	return events
}

// A receiver the body assigns, whose value the rule does not follow.
type kind string

func (k kind) event(reset bool) model.Event {
	if reset {
		k = "issue.closed"
	}
	return model.Event{Type: string(k)}
}

func received() model.Event {
	return kind("planted.recv").event(false)
}

// A range over a receiver the body assigns, whose value the rule does not follow.
type kindList []string

func (k kindList) events() []model.Event {
	if len(k) == 0 {
		k = kindList{"issue.closed"}
	}
	var events []model.Event
	for _, t := range k {
		events = append(events, model.Event{Type: t})
	}
	return events
}

func rangedReceiver() []model.Event {
	return kindList{"planted.recvrange"}.events()
}

// A concatenation onto another event's type, and onto its own value through a cycle.
func concatenated(event model.Event, closed bool) []model.Event {
	suffixed := "issue.closed"
	if closed {
		suffixed = suffixed + ".x"
	}
	return []model.Event{{Type: event.Type + ".x"}, {Type: suffixed}}
}
