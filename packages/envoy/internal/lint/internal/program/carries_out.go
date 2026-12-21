package program

import (
	"fmt"
	"go/types"
	"slices"
	"strconv"
)

// CarriesOut is each way a function of signature sig, declared in package pkg, can carry an error
// out to its caller: a result whose type can hold an error (HoldsError); a receiver or a parameter
// that is an http.ResponseWriter, a func or a chan whose type can hold an error, or a struct value
// with a field of such a func or chan (passesOut). A pointer, an interface, a slice and a map that
// a parameter is pass nothing out by their type. Each way names a type of a package other than pkg
// by that package's name. A Drops stop of the capability census holds only where it is empty.
func CarriesOut(sig *types.Signature, pkg *types.Package) []string {
	qualify := func(other *types.Package) string {
		if other == pkg {
			return ""
		}
		return other.Name()
	}
	var ways []string
	passing := func(what string, index int, each *types.Var) {
		if how := passesOut(each.Type()); how != "" {
			ways = append(ways, fmt.Sprintf("its %s %s (%s) %s", what, varName(index, each), types.TypeString(each.Type(), qualify), how))
		}
	}
	if receiver := sig.Recv(); receiver != nil {
		passing("receiver", 0, receiver)
	}
	for index, param := range slices.Collect(sig.Params().Variables()) {
		passing("parameter", index, param)
	}
	for index, result := range slices.Collect(sig.Results().Variables()) {
		if HoldsError(result.Type()) {
			ways = append(ways, fmt.Sprintf("its result %s (%s) can hold an error", varName(index, result), types.TypeString(result.Type(), qualify)))
		}
	}
	return ways
}

// varName is how a way names each, a parameter or a result at index: by its name, or by its place
// where it has none.
func varName(index int, each *types.Var) string {
	if name := each.Name(); name != "" && name != "_" {
		return name
	}
	return strconv.Itoa(index + 1)
}

// passesOut is how a receiver or a parameter of type t can carry an error out of its function,
// and "" where it cannot: an http.ResponseWriter writes the answer, a func or a chan can hand out
// an error where its type can hold one (HoldsError), and a struct value can where a field of it, or
// of a struct value it holds, is such a func or chan.
func passesOut(t types.Type) string {
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil && objectName(named.Obj()) == "net/http.ResponseWriter" {
		return "is the answer's http.ResponseWriter"
	}
	switch t.Underlying().(type) {
	case *types.Signature, *types.Chan:
		if HoldsError(t) {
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
			if HoldsError(field.Type()) {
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
