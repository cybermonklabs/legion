package contractsource

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// closedReceiver reports that each type an interface receiver can hold runs its SQL argument as it
// is, or is an application type whose own executions this analysis reads. A Go value holds only a
// type of the program, so it is enough that no other module declares one with these methods. Some
// value must reach the receiver, or it is a parameter that nothing in a complete program gives.
func (a *analyzer) closedReceiver(receiver ssa.Value) bool {
	if receiver == nil {
		return false
	}
	iface, ok := receiver.Type().Underlying().(*types.Interface)
	if !ok {
		return false
	}
	node := a.textFlow().node(receiver)
	if !a.textFlow().neverGiven(receiver) && !(a.program.complete() && node.ungiven != "") && node.outside == "" && !slices.ContainsFunc(node.types, func(typ types.Type) bool { return !types.IsInterface(typ) }) {
		return false
	}
	closed, known := a.closed[iface]
	if !known {
		closed = !a.declares(func(typ types.Type, pkg string) bool {
			if apiPackage(pkg) || !types.Implements(typ, iface) {
				return false
			}
			return !a.flow.application[pkg] || !a.bodied(typ, iface)
		})
		if a.closed == nil {
			a.closed = map[*types.Interface]bool{}
		}
		a.closed[iface] = closed
	}
	return closed
}

// bodied reports that the application's type has Go source for each method of the interface.
func (a *analyzer) bodied(typ types.Type, iface *types.Interface) bool {
	for index := range iface.NumMethods() {
		method := iface.Method(index)
		selection := a.program.SSA.MethodSets.MethodSet(typ).Lookup(method.Pkg(), method.Name())
		if selection == nil {
			return false
		}
		if fn := a.program.SSA.MethodValue(selection); fn == nil || len(fn.Blocks) == 0 {
			return false
		}
	}
	return true
}

// rewrites reports whether the program has a query rewriter that the driver does not declare. The
// driver's own rewriters only number the arguments that a statement names.
func (a *analyzer) rewrites() bool {
	if a.rewriter == nil {
		found := a.declares(func(typ types.Type, pkg string) bool {
			return !apiPackage(pkg) && types.NewMethodSet(typ).Lookup(nil, "RewriteQuery") != nil
		})
		a.rewriter = &found
	}
	return *a.rewriter
}

// declares reports whether a package of the program declares a type, or a pointer to one, that
// matches.
func (a *analyzer) declares(match func(typ types.Type, pkg string) bool) bool {
	if a.declared == nil {
		for _, pkg := range a.program.SSA.AllPackages() {
			scope := pkg.Pkg.Scope()
			for _, name := range scope.Names() {
				declared, ok := scope.Lookup(name).(*types.TypeName)
				if !ok || declared.IsAlias() || types.IsInterface(declared.Type()) {
					continue
				}
				for _, typ := range []types.Type{declared.Type(), types.NewPointer(declared.Type())} {
					if types.NewMethodSet(typ).Len() != 0 {
						a.declared = append(a.declared, declaredType{typ, pkg.Pkg.Path()})
					}
				}
			}
		}
	}
	return slices.ContainsFunc(a.declared, func(declared declaredType) bool { return match(declared.typ, declared.pkg) })
}

// declaredType is a type with methods that a package of the program declares.
type declaredType struct {
	typ types.Type
	pkg string
}

func (a *analyzer) textFlow() *textFlow {
	if a.text == nil {
		a.text = newTextFlow(a.flow, a.judged)
		a.text.catalogName, a.text.catalogDefinition = a.catalogName, a.catalogDefinition
	}
	return a.text
}

// replacement is one pair of a strings.Replacer.
type replacement struct {
	old string
	new ssa.Value
}

// oneOf lists the few constant texts that a value can be.
func (r *textReader) oneOf(value ssa.Value, frame *textFrame) ([]string, bool) {
	composed, unknown := r.t.composition(framedValue{value, frame})
	texts, few := composed.spell(replacedLimit)
	return texts, len(unknown) == 0 && few && !slices.ContainsFunc(texts, func(text string) bool { return strings.ContainsAny(text, TextQuoted+TextStatement+TextCatalogName) })
}

// replacedLimit bounds the constant texts that one replacement reads.
const replacedLimit = 1024

// replaced reads a call of a strings.Replacer on constant text. A text that is built from parts is not
// read, because one pair can match where another starts.
func (r *textReader) replaced(call *ssa.Call, frame *textFrame) ([][]TextPart, bool) {
	arguments := call.Common().Args
	made := r.replacer(arguments[0])
	if made == nil {
		return nil, false
	}
	elements, known := r.t.flow.elements(made.Common().Args[0], made)
	if !known || len(elements)%2 != 0 {
		return nil, false
	}
	var pairs []replacement
	for index := 0; index < len(elements); index += 2 {
		old, known := foldText(elements[index], 0)
		if !known || old == "" {
			return nil, false
		}
		pairs = append(pairs, replacement{old, elements[index+1]})
	}
	texts, few := r.oneOf(arguments[1], frame)
	if !few {
		return nil, false
	}
	if made.Parent() != call.Parent() {
		frame = nil
	}
	choices := make([][]TextPart, 0, len(texts))
	for _, text := range texts {
		choices = append(choices, r.replaceIn(text, pairs, frame))
	}
	return choices, true
}

// replaceIn replaces from the left, as a strings.Replacer does.
func (r *textReader) replaceIn(text string, pairs []replacement, frame *textFrame) []TextPart {
	var parts []TextPart
	start := 0
	for at := 0; at < len(text); {
		index := slices.IndexFunc(pairs, func(pair replacement) bool { return strings.HasPrefix(text[at:], pair.old) })
		if index < 0 {
			at++
			continue
		}
		parts = r.joined(pairs[index].new, frame, addText(parts, text[start:at]))
		at += len(pairs[index].old)
		start = at
	}
	return addText(parts, text[start:])
}

// replacer is the one call of strings.NewReplacer that a value comes from.
func (r *textReader) replacer(value ssa.Value) *ssa.Call {
	for range 8 {
		if made, ok := value.(*ssa.Call); ok {
			if target := made.Common().StaticCallee(); target != nil && libraryIdentity(target).Package == "strings" && target.Name() == "NewReplacer" {
				return made
			}
			return nil
		}
		sources, known := r.t.flow.sources(value)
		if !known || len(sources) != 1 {
			return nil
		}
		value = sources[0]
	}
	return nil
}
