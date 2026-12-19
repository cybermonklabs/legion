package other

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Emit is exported: its parameter becomes an event's type, so the pass of each package that calls
// it follows the argument it passes.
func Emit(eventType string) model.Event {
	return model.Event{Type: eventType}
}

// Record is a struct of the package whose exported field Kind becomes an event's type.
type Record struct {
	Kind string
}

// FromRecord gives an event the type a Record holds.
func FromRecord(record Record) model.Event {
	return model.Event{Type: record.Kind}
}

// Default is an exported variable no event's type is set from here.
var Default = "other.default"

// listed calls Emit in its own package, with a type the list holds.
func listed() model.Event {
	return Emit("other.listed")
}
