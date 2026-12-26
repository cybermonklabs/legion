package pgmigrate

import "slices"

// FunctionDefinitions keeps deterministic overloads and possible executable-body definitions.
// Read replaces possible definitions only while their argument-type bindings are unchanged.
// ReadPossible retains every candidate alongside entry definitions. The zero value is empty;
// it is not safe for concurrent use.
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

// ReadPossible adds an executable body's possible definition without replacing entry candidates.
// Other statements update the same type-name move history as Read. It reports a new candidate.
func (d *FunctionDefinitions) ReadPossible(st Statement) bool {
	f, ok := st.(CreateFunction)
	if !ok {
		d.overloads.Read(st)
		return false
	}
	if !f.Name.Known() || slices.ContainsFunc(d.possible, func(old definedAt) bool { return old.function == f }) {
		return false
	}
	d.overloads.read++
	d.possible = append(d.possible, definedAt{f, d.overloads.read})
	return true
}

// Define returns each deterministic or possible definition matching call, without duplicates.
func (d *FunctionDefinitions) Define(call RelationName) []CreateFunction {
	return d.define(call, nil)
}

func (d *FunctionDefinitions) define(call RelationName, found []CreateFunction) []CreateFunction {
	matches := definitionMatches{call: call, functions: found, shared: found != nil}
	for _, key := range d.overloads.order {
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
	for _, key := range o.order {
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
