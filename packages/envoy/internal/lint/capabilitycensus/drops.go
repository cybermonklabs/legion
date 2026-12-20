package capabilitycensus

import (
	"fmt"
	"go/types"
	"maps"
	"slices"
	"strconv"
)

// drops is the fault of each walk or route stop with no kind, of each route stop that ends the
// step at an at-call and has one, and of each way the signature of a Drops stop's function can
// carry an error out (carriesOut): a Drops stop's reason holds only while its function cannot hand
// a refusal beneath it to its caller, which its signature shows.
func (r *run) drops(table Census) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(table.Walk)) {
		faults = append(faults, r.c.kindFaults(name, "the walk stop of "+name, table.Walk[name].Kind, false)...)
	}
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		for _, name := range slices.Sorted(maps.Keys(table.Routes[route])) {
			stop := table.Routes[route][name]
			faults = append(faults, r.c.kindFaults(name, route+": the route stop of "+name, stop.Kind, stop.AtCall != "")...)
		}
	}
	return faults
}

const (
	kindAdvice = "make it Drops (capabilitycensus.Stops) where its reason is that a refusal beneath it is logged, recorded or dropped and the call answers on, " +
		"or Holds where no input of a step and no stored row can make the refusals beneath it refuse"
	dropsAdvice = "a Drops stop holds only while its function's signature can carry no error out, so answer the value alone and log the dropped error inside the " +
		"function (slog.Warn with docs.LoggedError), or make the stop Holds (capabilitycensus.Stops) where no input of a step and no stored row can make the " +
		"refusals beneath it refuse"
)

// kindFaults is the fault of a stop of name, named as a finding names it, whose kind is not one
// its shape takes, and for a Drops stop each fault of its function's signature.
func (c *checker) kindFaults(name, named string, kind Kind, atCall bool) []finding {
	switch {
	case atCall && kind != 0:
		return []finding{c.stopAt(name, checkStop, named+" ends the step at an at-call, which takes no kind: take its Kind off (capabilitycensus.Stops)")}
	case atCall, kind == Holds:
		return nil
	case kind != Drops:
		return []finding{c.stopAt(name, checkStop, named+" has no kind: "+kindAdvice)}
	}
	var faults []finding
	for _, n := range c.named[name] {
		faults = append(faults, c.carriesOut(n, named)...)
	}
	return faults
}

// stopAt is a finding of check about the stop of name: at the declaration of the function it
// names, or, where the program holds none, where staleAt puts it.
func (c *checker) stopAt(name, check, message string) finding {
	if nodes := c.named[name]; len(nodes) > 0 {
		return c.findingAt(nodes[0], check, message)
	}
	return c.staleAt(name, check, message)
}

// carriesOut is the fault of each way the signature of n, the function of a Drops stop named
// named, can carry an error out: a result whose type can hold an error (holdsError); a receiver or
// a parameter that is an http.ResponseWriter, a func or a chan whose type can hold an error, or a
// struct value with a field of such a func or chan (passesOut). A pointer, an interface, a slice
// and a map that a parameter is pass nothing out by their type. A function of another package is a
// fault of its own, since the summary keeps no signature of it.
func (c *checker) carriesOut(n *node, named string) []finding {
	if !n.api || n.object == nil {
		return []finding{c.findingAt(n, checkDrops, named+" is Drops, and the census keeps no signature of a function of another package: point the stop at the "+
			"function of package api that drops the error, or make it Holds (capabilitycensus.Stops) where no input of a step and no stored row can make the "+
			"refusals beneath it refuse")}
	}
	signature := n.object.Signature()
	var ways []string
	passing := func(what string, index int, each *types.Var) {
		if how := passesOut(each.Type()); how != "" {
			ways = append(ways, fmt.Sprintf("its %s %s (%s) %s", what, varName(index, each), c.typeText(each.Type()), how))
		}
	}
	if receiver := signature.Recv(); receiver != nil {
		passing("receiver", 0, receiver)
	}
	for index, param := range slices.Collect(signature.Params().Variables()) {
		passing("parameter", index, param)
	}
	for index, result := range slices.Collect(signature.Results().Variables()) {
		if holdsError(result.Type(), map[types.Type]bool{}) {
			ways = append(ways, fmt.Sprintf("its result %s (%s) can hold an error", varName(index, result), c.typeText(result.Type())))
		}
	}
	faults := make([]finding, 0, len(ways))
	for _, way := range ways {
		faults = append(faults, c.findingAt(n, checkDrops, named+" is Drops, and "+way+": "+dropsAdvice))
	}
	return faults
}

// varName is how a finding names each, a parameter or a result at index: by its name, or by its
// place where it has none.
func varName(index int, each *types.Var) string {
	if name := each.Name(); name != "" && name != "_" {
		return name
	}
	return strconv.Itoa(index + 1)
}

// typeText is t as a finding writes it, a type of another package qualified by its package's name.
func (c *checker) typeText(t types.Type) string {
	return types.TypeString(t, func(pkg *types.Package) string {
		if pkg == c.pass.Pkg {
			return ""
		}
		return pkg.Name()
	})
}

// passesOut is how a receiver or a parameter of type t can carry an error out of its function,
// and "" where it cannot: an http.ResponseWriter writes the answer, a func or a chan can hand out
// an error where its type can hold one (holdsError), and a struct value can where a field of it,
// or of a struct value it holds, is such a func or chan.
func passesOut(t types.Type) string {
	if namedKey(t) == "net/http.ResponseWriter" {
		return "is the answer's http.ResponseWriter"
	}
	switch t.Underlying().(type) {
	case *types.Signature, *types.Chan:
		if holdsError(t, map[types.Type]bool{}) {
			return "is a func or a chan that can hold an error"
		}
	case *types.Struct:
		if handsOut(t, map[types.Type]bool{}) {
			return "is a struct value with a func or a chan field that can hold an error"
		}
	}
	return ""
}

// handsOut reports whether t, a struct value, holds a func or a chan that can hold an error in a
// field of its own or of a struct value it holds.
func handsOut(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for field := range fields.Fields() {
		switch field.Type().Underlying().(type) {
		case *types.Signature, *types.Chan:
			if holdsError(field.Type(), map[types.Type]bool{}) {
				return true
			}
		case *types.Struct:
			if handsOut(field.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// holdsError reports whether a value of type t can hold an error: t is error or any type whose
// value or pointer implements it, apicode.Code, or any interface but context.Context and package
// api's queryer, or reaches one through a struct field, an element, a map's key, a pointer, a
// func's parameters or results, or a chan's element.
func holdsError(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if named, ok := t.(*types.Named); ok {
		switch objectKey(named.Obj()) {
		case "context.Context", apiPath + ".queryer":
			return false
		case codePath + ".Code":
			return true
		}
	}
	if _, isInterface := t.Underlying().(*types.Interface); isInterface {
		return true
	}
	if isErrorType(t) || isErrorType(types.NewPointer(t)) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holdsError(u.Elem(), seen)
	case *types.Slice:
		return holdsError(u.Elem(), seen)
	case *types.Array:
		return holdsError(u.Elem(), seen)
	case *types.Chan:
		return holdsError(u.Elem(), seen)
	case *types.Map:
		return holdsError(u.Key(), seen) || holdsError(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if holdsError(field.Type(), seen) {
				return true
			}
		}
	case *types.Signature:
		for _, tuple := range []*types.Tuple{u.Params(), u.Results()} {
			for each := range tuple.Variables() {
				if holdsError(each.Type(), seen) {
					return true
				}
			}
		}
	}
	return false
}
