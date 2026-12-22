package program

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What the types of a body's values tell of what reads cannot: how far below a value a write
// through it can reach (typeBound), how near below a call's result it can hold an operand
// (throughReader.resultDepth), what a call whose code the summary does not read is handed
// (Opening), and what the result of a call outside the module can hold (OutsideHolds).

// typeCache keeps what the read answers of types across the bodies of a package: each type's
// bound (typeBound) and each result type's depth for an operand type (resultDepth).
type typeCache struct {
	bounds  map[types.Type]int
	results map[[2]types.Type]int
}

func newTypeCache() *typeCache {
	return &typeCache{bounds: map[types.Type]int{}, results: map[[2]types.Type]int{}}
}

// topShared is each type of the pointers a value of type t holds in its own storage: t where it
// is a pointer, a slice, a map, a channel, a func, an interface or an unsafe.Pointer, and its
// fields' or its elements' where it is a struct, an array or a tuple.
func topShared(t types.Type) []types.Type {
	var top []types.Type
	seen := map[types.Type]bool{}
	var walk func(types.Type)
	walk = func(t types.Type) {
		t = types.Unalias(t)
		if seen[t] {
			return
		}
		seen[t] = true
		switch u := t.Underlying().(type) {
		case *types.Struct:
			for field := range u.Fields() {
				walk(field.Type())
			}
		case *types.Array:
			walk(u.Elem())
		case *types.Tuple:
			for each := range u.Variables() {
				walk(each.Type())
			}
		case *types.Basic:
			if u.Kind() == types.UnsafePointer {
				top = append(top, t)
			}
		default:
			top = append(top, t)
		}
	}
	walk(t)
	return top
}

// typeBound is how far below a value of type t a write through it can reach: 0 for a type that
// shares no memory, one more than its element's for a pointer, a slice, a map or a channel, the
// deepest of its fields' or its element's for a struct or an array, and unbounded for an
// interface, a func, an unsafe.Pointer, a type parameter or a type that reaches itself. bounds
// keeps each answer.
func typeBound(t types.Type, bounds map[types.Type]int) int {
	return boundOf(t, bounds, map[types.Type]bool{})
}

func boundOf(t types.Type, bounds map[types.Type]int, open map[types.Type]bool) int {
	if t == nil {
		return unbounded
	}
	t = types.Unalias(t)
	if held, ok := bounds[t]; ok {
		return held
	}
	if open[t] {
		return unbounded
	}
	open[t] = true
	below := func(depth int) int {
		if depth >= unbounded {
			return unbounded
		}
		return depth + 1
	}
	bound := unbounded
	switch u := t.Underlying().(type) {
	case *types.Basic:
		if u.Kind() != types.UnsafePointer {
			bound = 0
		}
	case *types.Pointer:
		bound = below(boundOf(u.Elem(), bounds, open))
	case *types.Slice:
		bound = below(boundOf(u.Elem(), bounds, open))
	case *types.Chan:
		bound = below(boundOf(u.Elem(), bounds, open))
	case *types.Map:
		bound = below(max(boundOf(u.Key(), bounds, open), boundOf(u.Elem(), bounds, open)))
	case *types.Array:
		bound = boundOf(u.Elem(), bounds, open)
	case *types.Struct:
		bound = 0
		for field := range u.Fields() {
			bound = max(bound, boundOf(field.Type(), bounds, open))
		}
	case *types.Tuple:
		bound = 0
		for each := range u.Variables() {
			bound = max(bound, boundOf(each.Type(), bounds, open))
		}
	}
	delete(open, t)
	bounds[t] = bound
	return bound
}

// ThroughCallee is what c runs, as a read of what it is handed: fn, a function or a method it
// names, which is no interface's; or iface, the named interface whose method it calls,
// "<path>.<name>", or "error"; neither for a call of a func value, of a type parameter's method or
// of a method of an interface no name names, whose callees the read cannot tell.
func ThroughCallee(info *types.Info, c *ast.CallExpr) (fn *types.Func, iface string) {
	fn = calledFunc(info, c)
	if fn == nil {
		return nil, ""
	}
	receiver := fn.Signature().Recv()
	if receiver == nil || !types.IsInterface(receiver.Type()) {
		return fn, ""
	}
	selector, ok := ast.Unparen(withoutInstance(c.Fun)).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	operand := info.TypeOf(selector.X)
	if _, param := types.Unalias(operand).(*types.TypeParam); param || operand == nil || !types.IsInterface(operand) {
		return nil, ""
	}
	if types.Identical(operand, errorType) {
		return nil, "error"
	}
	return nil, namedName(operand)
}

// Opening is a call whose code the summary does not read that a value is handed to at its
// parameter Param, -1 for its receiver (ThroughOpen, with its names): a function or a method
// outside the module, Callee by TextName, or a method of an interface, Callee
// "<interface>.<method>" and Interface the interface. Own and OwnDynamic are the methods of the
// module the handed value's types hold and whether it can hold a type the read cannot tell, and
// Others and OthersDynamic the same of the call's other operands (ThroughOpen). Calls is set where
// another operand is a func value that is no function literal, whose code the callee can run with
// what it is handed.
type Opening struct {
	Callee, Interface         string
	Param                     int
	Own, Others               []*types.Func
	OwnDynamic, OthersDynamic bool
	Calls                     bool
}

// OpeningOf is what c, handed arg, its operand at its parameter param, opens (Opening); false for
// a call of a function of the module, or one whose callee the read cannot tell (ThroughCallee).
func OpeningOf(info *types.Info, c *ast.CallExpr, param int, arg ast.Expr) (Opening, bool) {
	fn, iface := ThroughCallee(info, c)
	var open Opening
	switch {
	case iface != "":
		open = Opening{Callee: iface + "." + calledFunc(info, c).Name(), Interface: iface}
	case fn != nil && fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()):
		open = Opening{Callee: TextName(fn)}
	default:
		return Opening{}, false
	}
	open.Param = param
	own, others := map[*types.Func]bool{}, map[*types.Func]bool{}
	operand := func(expression ast.Expr) {
		if expression == arg {
			open.OwnDynamic = operandMethods(info.TypeOf(expression), own, map[types.Type]bool{}) || open.OwnDynamic
			return
		}
		open.OthersDynamic = operandMethods(info.TypeOf(expression), others, map[types.Type]bool{}) || open.OthersDynamic
		if _, literal := ast.Unparen(expression).(*ast.FuncLit); !literal {
			if typ := info.TypeOf(expression); typ != nil {
				if _, function := typ.Underlying().(*types.Signature); function {
					open.Calls = true
				}
			}
		}
	}
	if selector, ok := ast.Unparen(withoutInstance(c.Fun)).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			operand(selector.X)
		}
	}
	for _, argument := range c.Args {
		operand(argument)
	}
	byName := func(x, y *types.Func) int { return strings.Compare(TextName(x), TextName(y)) }
	open.Own = slices.SortedFunc(maps.Keys(own), byName)
	open.Others = slices.SortedFunc(maps.Keys(others), byName)
	return open, true
}

// Read is open with its methods by TextName (OpenRead).
func (open Opening) Read() OpenRead {
	read := OpenRead{Callee: open.Callee, Interface: open.Interface, Param: open.Param, OwnDynamic: open.OwnDynamic, OthersDynamic: open.OthersDynamic}
	for _, method := range open.Own {
		read.Own = append(read.Own, TextName(method))
	}
	for _, method := range open.Others {
		read.Others = append(read.Others, TextName(method))
	}
	return read
}

// operandMethods adds to methods each method of the module of each named type a value of type t
// can hold, itself or through its fields, elements and pointees, and reports whether such a value
// can hold a value whose type the read cannot tell: an interface's or a type parameter's, or one
// a method of those types hands back as an interface.
func operandMethods(t types.Type, methods map[*types.Func]bool, seen map[types.Type]bool) bool {
	if t == nil {
		return true
	}
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	dynamic := false
	if named, ok := t.(*types.Named); ok && !types.IsInterface(named) {
		set := types.NewMethodSet(types.NewPointer(named))
		for selection := range set.Methods() {
			method, ok := selection.Obj().(*types.Func)
			if !ok {
				continue
			}
			signature := method.Signature()
			if types.IsInterface(signature.Recv().Type()) {
				dynamic = true
				continue
			}
			for result := range signature.Results().Variables() {
				dynamic = dynamic || reachesInterface(result.Type(), map[types.Type]bool{})
			}
			if method.Pkg() != nil && report.InModule(method.Pkg().Path()) {
				methods[method] = true
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Pointer:
		dynamic = operandMethods(u.Elem(), methods, seen) || dynamic
	case *types.Slice:
		dynamic = operandMethods(u.Elem(), methods, seen) || dynamic
	case *types.Array:
		dynamic = operandMethods(u.Elem(), methods, seen) || dynamic
	case *types.Chan:
		dynamic = operandMethods(u.Elem(), methods, seen) || dynamic
	case *types.Map:
		dynamic = operandMethods(u.Key(), methods, seen) || dynamic
		dynamic = operandMethods(u.Elem(), methods, seen) || dynamic
	case *types.Struct:
		for field := range u.Fields() {
			dynamic = operandMethods(field.Type(), methods, seen) || dynamic
		}
	}
	return dynamic
}

// reachesInterface reports whether a value of type t can hold an interface's value, itself or
// through its fields, elements and pointees.
func reachesInterface(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Pointer:
		return reachesInterface(u.Elem(), seen)
	case *types.Slice:
		return reachesInterface(u.Elem(), seen)
	case *types.Array:
		return reachesInterface(u.Elem(), seen)
	case *types.Chan:
		return reachesInterface(u.Elem(), seen)
	case *types.Map:
		return reachesInterface(u.Key(), seen) || reachesInterface(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if reachesInterface(field.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// OutsideHolds reports whether the result of arg's call, a call of a function or a method outside
// the module, can hold what its operand at arg reaches: where a type of memory the result can hold
// (sharedTypes) can be one the operand holds, the same type, an interface the other can be the
// value of, an interface of each, or a func or an unsafe.Pointer, which can hold anything. An error
// result can hold a wrapped error operand; a bool or a string holds nothing.
func OutsideHolds(info *types.Info, arg CallArg) bool {
	result := info.TypeOf(arg.Call)
	if result == nil || arg.Arg == nil {
		return true
	}
	operand := info.TypeOf(arg.Arg)
	if operand == nil {
		return true
	}
	if arg.Param == -1 {
		if fn := calledFunc(info, arg.Call); fn != nil {
			if _, pointer := fn.Signature().Recv().Type().(*types.Pointer); pointer {
				if _, already := operand.Underlying().(*types.Pointer); !already {
					operand = types.NewPointer(operand)
				}
			}
		}
	}
	held := sharedTypes(result)
	for _, u := range sharedTypes(operand) {
		for _, each := range held {
			if typesMeet(each, u) {
				return true
			}
		}
	}
	return false
}

// sharedTypes is each type of a value of type t, itself or through its fields, elements and
// pointees, whose copy shares memory: a pointer, a slice, a map, a channel, a func, an interface
// or an unsafe.Pointer.
func sharedTypes(t types.Type) []types.Type {
	var shared []types.Type
	seen := map[types.Type]bool{}
	var walk func(types.Type)
	walk = func(t types.Type) {
		t = types.Unalias(t)
		if seen[t] {
			return
		}
		seen[t] = true
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			shared = append(shared, t)
			walk(u.Elem())
		case *types.Slice:
			shared = append(shared, t)
			walk(u.Elem())
		case *types.Chan:
			shared = append(shared, t)
			walk(u.Elem())
		case *types.Map:
			shared = append(shared, t)
			walk(u.Key())
			walk(u.Elem())
		case *types.Array:
			walk(u.Elem())
		case *types.Struct:
			for field := range u.Fields() {
				walk(field.Type())
			}
		case *types.Tuple:
			for each := range u.Variables() {
				walk(each.Type())
			}
		case *types.Signature, *types.Interface:
			shared = append(shared, t)
		case *types.Basic:
			if u.Kind() == types.UnsafePointer {
				shared = append(shared, t)
			}
		}
	}
	walk(t)
	return shared
}

// typesMeet reports whether memory of type x and memory of type y can be the same.
func typesMeet(x, y types.Type) bool {
	anything := func(t types.Type) bool {
		switch u := t.Underlying().(type) {
		case *types.Signature:
			return true
		case *types.Basic:
			return u.Kind() == types.UnsafePointer
		}
		return false
	}
	if anything(x) || anything(y) {
		return true
	}
	xInterface, yInterface := types.IsInterface(x), types.IsInterface(y)
	switch {
	case xInterface && yInterface:
		return true
	case xInterface:
		return types.AssignableTo(y, x)
	case yInterface:
		return types.AssignableTo(x, y)
	}
	return types.Identical(x, y)
}
