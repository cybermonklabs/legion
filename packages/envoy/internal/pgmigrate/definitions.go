package pgmigrate

import (
	"iter"
	"slices"
)

// FunctionDefinitions keeps deterministic overloads and possible executable-body definitions.
// Read replaces possible definitions only while their argument-type bindings are unchanged.
// ReadPossible retains entry definitions and treats each batch as unordered execution effects.
// The zero value is empty; it is not safe for concurrent use.
type FunctionDefinitions struct {
	overloads Overloads
	possible  []definedAt
}

// Read reads one deterministic statement in order, with Overloads.Read's replacement semantics.
func (d *FunctionDefinitions) Read(st Statement) {
	if f, ok := st.(CreateFunction); ok && f.Name.Known() {
		d.possible = slices.DeleteFunc(d.possible, func(earlier definedAt) bool {
			return d.overloads.replaces(f, earlier)
		})
	}
	d.overloads.Read(st)
}

// ReadPossible reads one execution unit's possible statements without replacing entry definitions.
// Every type-name move may precede or follow every definition in the unit, regardless of source
// order. A later Read replaces a candidate only if no move in or after its unit can change its
// argument-type binding. It reports whether the unit adds a new candidate.
func (d *FunctionDefinitions) ReadPossible(statements ...Statement) bool {
	return d.readPossible(slices.Values(statements), d.overloads.read)
}

func (d *FunctionDefinitions) readPossible(statements iter.Seq[Statement], at int) bool {
	changed := false
	for st := range statements {
		f, ok := st.(CreateFunction)
		if !ok || !f.Name.Known() || slices.ContainsFunc(d.possible, func(old definedAt) bool { return old.function == f }) {
			continue
		}
		d.possible = append(d.possible, definedAt{f, at})
		changed = true
	}
	for st := range statements {
		if _, ok := st.(CreateFunction); !ok {
			d.overloads.Read(st)
		}
	}
	return changed
}

// Define returns each deterministic or possible definition matching call, without duplicates.
// found must already match call and contain no duplicates; it is neither changed nor copied
// unless this set adds a match.
func (d *FunctionDefinitions) Define(call RelationName, found ...CreateFunction) []CreateFunction {
	return d.define(call, found)
}

func (d *FunctionDefinitions) define(call RelationName, found []CreateFunction) []CreateFunction {
	matches := definitionMatches{call: call, functions: found, shared: found != nil}
	for _, key := range d.overloads.order[call.Name] {
		matches.add(d.overloads.defined[key].function)
	}
	for _, candidate := range d.possible {
		matches.add(candidate.function)
	}
	return matches.functions
}

func matchesFunction(f CreateFunction, call RelationName) bool {
	return call.Known() && f.Name.Known() && f.Name.Name == call.Name &&
		(call.Schema == "" || f.Name.Schema == "" || f.Name.Schema == call.Schema)
}

func (o *Overloads) define(call RelationName, found []CreateFunction) []CreateFunction {
	for _, key := range o.order[call.Name] {
		if f := o.defined[key].function; matchesFunction(f, call) {
			found = append(found, f)
		}
	}
	return found
}

type definitionMatches struct {
	call      RelationName
	functions []CreateFunction
	shared    bool
}

func (m *definitionMatches) add(f CreateFunction) {
	if !matchesFunction(f, m.call) || slices.Contains(m.functions, f) {
		return
	}
	if m.shared {
		m.functions = slices.Clone(m.functions)
		m.shared = false
	}
	m.functions = append(m.functions, f)
}

func (o *Overloads) replaces(f CreateFunction, earlier definedAt) bool {
	return f.Overload() == earlier.function.Overload() && !o.movedSince(f, earlier.at)
}
