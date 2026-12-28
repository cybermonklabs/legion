package other

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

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

// Row is a struct of the package whose exported field Kind only a scan fills: no package stores a
// value in it, so the rule reports it.
type Row struct {
	Kind string
}

func scan(row *Row, fill func(*string)) {
	fill(&row.Kind)
}

// FromRow gives an event the type a Row holds.
func FromRow(row Row) model.Event {
	return model.Event{Type: row.Kind}
}

// Fallback is an exported variable no package stores a value in, which the rule reports.
var Fallback string

// FromFallback gives an event the type Fallback holds.
func FromFallback() model.Event {
	return model.Event{Type: Fallback}
}

// Prefixed joins its parameter into an event's type: a package that calls it would be checked
// against the value unjoined, so the rule reports the parameter.
func Prefixed(kind string) model.Event {
	return model.Event{Type: "other." + kind}
}

func prefixedHere() model.Event {
	return Prefixed("listed")
}

// Tagged's exported field Tag is joined into an event's type, so the rule reports it.
type Tagged struct {
	Tag string
}

// FromTagged gives an event a type joined from the Tag a Tagged holds.
func FromTagged(t Tagged) model.Event {
	return model.Event{Type: "other." + t.Tag}
}

func taggedHere() model.Event {
	return FromTagged(Tagged{Tag: "listed"})
}
