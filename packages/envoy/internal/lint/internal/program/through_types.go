package program

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What the types of a body's values tell of what reads cannot: how far below a value a write
// through it can reach (typeBound), how near below a call's result it can hold an operand
// (throughReader.resultDepth), what a call whose code the summary does not read is handed
// (Opening) and what that value holds (Holding), and what the result of such a call can hold
// (ResultHolds).

// typeCache keeps what the read answers of types across the bodies of a package: each type's
// bound (typeBound), each result type's depth for an operand type (resultDepth), and what a value
// of each type holds (describe).
type typeCache struct {
	bounds   map[types.Type]int
	results  map[[2]types.Type]int
	describe *Describer
}

func newTypeCache() *typeCache {
	return &typeCache{bounds: map[types.Type]int{}, results: map[[2]types.Type]int{}, describe: NewDescriber()}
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
// parameter Param, -1 for its receiver (ThroughOpen): a function or a method outside the module,
// Callee by TextName, or a method of an interface, Callee "<interface>.<method>", Interface the
// interface and Marker its marker (interfaceMarker). Own is what the handed value holds as the
// callee is handed it, and Others what the call's other operands hold (Holding). Calls is set where
// another operand is a func value that is no function literal, whose code the callee can run with
// what it is handed.
type Opening struct {
	Callee, Interface, Marker string
	Param                     int
	Own, Others               *Holding
	Calls                     bool
}

// OpeningOf is what c, handed arg, its operand at its parameter param, opens (Opening), each Holding
// as describe reads it; false for a call of a function of the module, or one whose callee the read
// cannot tell (ThroughCallee).
func OpeningOf(info *types.Info, describe *Describer, c *ast.CallExpr, param int, arg ast.Expr) (Opening, bool) {
	fn, iface := ThroughCallee(info, c)
	selector, _ := ast.Unparen(withoutInstance(c.Fun)).(*ast.SelectorExpr)
	var open Opening
	switch {
	case iface != "":
		open = Opening{Callee: iface + "." + calledFunc(info, c).Name(), Interface: iface, Marker: interfaceMarker(info.TypeOf(selector.X))}
	case fn != nil && fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()):
		open = Opening{Callee: TextName(fn)}
	default:
		return Opening{}, false
	}
	open.Param = param
	var others []*Holding
	operand := func(expression ast.Expr, typ types.Type) {
		if expression == arg {
			open.Own = describe.Of(typ)
			return
		}
		others = append(others, describe.Of(typ))
		if _, literal := ast.Unparen(expression).(*ast.FuncLit); !literal && typ != nil {
			if _, function := typ.Underlying().(*types.Signature); function {
				open.Calls = true
			}
		}
	}
	if selector != nil {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			operand(selector.X, handedReceiver(selection, info.TypeOf(selector.X)))
		}
	}
	for _, argument := range c.Args {
		operand(argument, info.TypeOf(argument))
	}
	open.Others = describe.Merge(others)
	return open, true
}

// handedReceiver is the type of what a call of selection's method on an operand of type operand
// hands as its receiver: the operand's pointer where the method takes one and the operand is none.
func handedReceiver(selection *types.Selection, operand types.Type) types.Type {
	method, ok := selection.Obj().(*types.Func)
	if !ok || operand == nil {
		return operand
	}
	_, pointerReceiver := method.Signature().Recv().Type().(*types.Pointer)
	_, pointerOperand := operand.Underlying().(*types.Pointer)
	if pointerReceiver && !pointerOperand {
		return types.NewPointer(operand)
	}
	return operand
}

// Read is open as a record holds it (OpenRead).
func (open Opening) Read() OpenRead {
	return OpenRead{Callee: open.Callee, Interface: open.Interface, Marker: open.Marker, Param: open.Param, Own: HeldRef{Held: open.Own},
		Others: HeldRef{Held: open.Others}}
}

// Holding is what a value of a type holds of memory that a copy of it shares, by type keys (typeKey):
// Root, the type of each part of the value's own storage, its own first; Objects, the type of each
// value it reaches through a pointer, a slice's element, a map or a channel, which a write through
// what it holds changes; and Contents, the type of each part of those values' storage. A named
// type with no type arguments that is no interface stands for what its own record holds
// (ThroughType: Package.ThroughTypes for a type of the module, Package.ThroughOutside for one
// outside it), past which the read does not go; a named interface outside the module with no type
// arguments is read through and has its record in Package.ThroughOutside too, so that each key of
// a type outside the module names a record; any other type is read through, and Instances is
// each named type of the module with type arguments so read, by its origin, whose methods a callee
// can run. Interfaces is the marker of each interface it reaches a value of (interfaceMarker), and
// Returns that of each interface a method of a named type it holds hands back, whose dynamic
// values a callee that runs such methods runs the methods of in turn. Wide is set where it can hold
// a value whose type the read cannot tell (a type parameter's, an unsafe.Pointer's), and Funcs
// where it holds a func value.
type Holding struct {
	Root, Objects, Contents, Interfaces, Returns, Instances []string
	Wide, Funcs                                             bool
}

// Describer reads what a value of each type holds (Holding), each type once, and keeps each named
// type outside the module it stops at or, an interface, reads through (outside), those not yet
// taken in pending (takeOutside).
type Describer struct {
	held    map[types.Type]*Holding
	returns map[*types.Named][]string
	outside map[string]*types.Named
	pending []*types.Named
	empty   *Holding
	wide    *Holding
}

// NewDescriber is a Describer that has read no type.
func NewDescriber() *Describer {
	return &Describer{held: map[types.Type]*Holding{}, returns: map[*types.Named][]string{}, outside: map[string]*types.Named{}, empty: &Holding{},
		wide: &Holding{Wide: true}}
}

// Of is what a value of type t holds; Wide where the read cannot tell t.
func (d *Describer) Of(t types.Type) *Holding {
	if t == nil {
		return d.wide
	}
	if held, ok := d.held[t]; ok {
		return held
	}
	walk := heldWalk{d: d, seen: map[heldStep]bool{}, has: map[heldItem]bool{}}
	walk.storage(t, false, false)
	d.held[t] = &walk.held
	return &walk.held
}

// record is what a value of named holds past its own name, as its own record keeps it
// (ThroughType.Value).
func (d *Describer) record(named *types.Named) *Holding {
	walk := heldWalk{d: d, seen: map[heldStep]bool{}, has: map[heldItem]bool{}}
	walk.storage(named, false, true)
	return &walk.held
}

// keepOutside keeps named, a named type outside the module, for its record, once.
func (d *Describer) keepOutside(named *types.Named) {
	if _, seen := d.outside[typeKey(named)]; !seen {
		d.outside[typeKey(named)] = named
		d.pending = append(d.pending, named)
	}
}

// takeOutside is each named type outside the module the Describer kept since it last took them,
// by key.
func (d *Describer) takeOutside() []*types.Named {
	taken := d.pending
	d.pending = nil
	slices.SortFunc(taken, func(x, y *types.Named) int { return strings.Compare(typeKey(x), typeKey(y)) })
	return taken
}

// OutsideRead is the record of the named type outside the module key that the Describer kept, as
// Package.ThroughOutside would keep it, with its keys read; false where it met none.
func (d *Describer) OutsideRead(key string) (TypeRead, bool) {
	named, ok := d.outside[key]
	if !ok {
		return TypeRead{}, false
	}
	read := TypeRead{Value: d.record(named)}
	for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
		read.Names = append(read.Names, selection.Obj().Name())
	}
	return read, true
}

// Merge is what values that hold each of helds hold together.
func (d *Describer) Merge(helds []*Holding) *Holding {
	switch len(helds) {
	case 0:
		return d.empty
	case 1:
		return helds[0]
	}
	walk := heldWalk{has: map[heldItem]bool{}}
	for _, held := range helds {
		walk.merge(held)
	}
	return &walk.held
}

// heldWalk is one reading of a Holding: what it holds so far, each list's keys once (has), and the
// storage of each type it read (seen).
type heldWalk struct {
	d    *Describer
	held Holding
	seen map[heldStep]bool
	has  map[heldItem]bool
}

// heldStep is a type whose storage a heldWalk read: the value's own, or a part of a value beyond it.
type heldStep struct {
	t      types.Type
	beyond bool
}

// heldItem is a key of one of Holding's lists.
type heldItem struct {
	list heldList
	key  string
}

// heldList is one of Holding's lists.
type heldList int8

const (
	heldRoot heldList = iota
	heldObjects
	heldContents
	heldInterfaces
	heldReturns
	heldInstances
)

func (w *heldWalk) add(list heldList, key string) {
	item := heldItem{list, key}
	if w.has[item] {
		return
	}
	w.has[item] = true
	switch list {
	case heldRoot:
		w.held.Root = append(w.held.Root, key)
	case heldObjects:
		w.held.Objects = append(w.held.Objects, key)
	case heldContents:
		w.held.Contents = append(w.held.Contents, key)
	case heldInterfaces:
		w.held.Interfaces = append(w.held.Interfaces, key)
	case heldReturns:
		w.held.Returns = append(w.held.Returns, key)
	case heldInstances:
		w.held.Instances = append(w.held.Instances, key)
	}
}

// merge adds what held holds.
func (w *heldWalk) merge(held *Holding) {
	for list, keys := range [][]string{held.Root, held.Objects, held.Contents, held.Interfaces, held.Returns, held.Instances} {
		for _, key := range keys {
			w.add(heldList(list), key)
		}
	}
	w.held.Wide = w.held.Wide || held.Wide
	w.held.Funcs = w.held.Funcs || held.Funcs
}

// storage reads the storage of a value of type t: the value's own, or a part of a value beyond it
// (beyond); past reads a named type with no type arguments through, as its own record does.
func (w *heldWalk) storage(t types.Type, beyond, past bool) {
	t = types.Unalias(t)
	if _, param := t.(*types.TypeParam); param {
		w.held.Wide = true
		return
	}
	list := heldRoot
	if beyond {
		list = heldContents
	}
	w.add(list, typeKey(t))
	named, _ := t.(*types.Named)
	if named != nil && named.Obj().Pkg() != nil {
		module := report.InModule(named.Obj().Pkg().Path())
		switch {
		case types.IsInterface(named):
			if !module && named.TypeArgs().Len() == 0 {
				w.d.keepOutside(named)
			}
		case named.TypeArgs().Len() > 0:
			if module {
				w.add(heldInstances, typeKey(named.Origin()))
			}
		case past:
		case module:
			return
		default:
			w.d.keepOutside(named)
			return
		}
	}
	step := heldStep{t, beyond}
	if w.seen[step] {
		return
	}
	w.seen[step] = true
	if named != nil && !types.IsInterface(named) {
		for _, marker := range w.d.returnsOf(named) {
			w.add(heldReturns, marker)
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for field := range u.Fields() {
			w.storage(field.Type(), beyond, false)
		}
	case *types.Array:
		w.storage(u.Elem(), beyond, false)
	case *types.Pointer:
		w.object(u.Elem())
	case *types.Slice:
		w.object(u.Elem())
	case *types.Map:
		w.add(heldObjects, typeKey(t))
		w.storage(u.Key(), true, false)
		w.storage(u.Elem(), true, false)
	case *types.Chan:
		w.add(heldObjects, typeKey(t))
		w.storage(u.Elem(), true, false)
	case *types.Interface:
		w.add(heldInterfaces, interfaceMarker(t))
	case *types.Signature:
		w.held.Funcs = true
	case *types.Basic:
		if u.Kind() == types.UnsafePointer {
			w.held.Wide = true
		}
	}
}

// object reads a value of type t beyond the value read, which a write through what it holds
// changes.
func (w *heldWalk) object(t types.Type) {
	if _, param := types.Unalias(t).(*types.TypeParam); param {
		w.held.Wide = true
		return
	}
	w.add(heldObjects, typeKey(t))
	w.storage(t, true, false)
}

// returnsOf is the marker of each interface a method of named's pointer's method set hands back,
// as a result or as an element, a pointee or a field of one; "{}" for a type parameter.
func (d *Describer) returnsOf(named *types.Named) []string {
	if markers, ok := d.returns[named]; ok {
		return markers
	}
	d.returns[named] = nil
	var markers []string
	seen := map[types.Type]bool{}
	var walk func(types.Type)
	walk = func(t types.Type) {
		t = types.Unalias(t)
		if seen[t] {
			return
		}
		seen[t] = true
		if _, param := t.(*types.TypeParam); param {
			if !slices.Contains(markers, "{}") {
				markers = append(markers, "{}")
			}
			return
		}
		switch u := t.Underlying().(type) {
		case *types.Interface:
			if marker := interfaceMarker(t); !slices.Contains(markers, marker) {
				markers = append(markers, marker)
			}
		case *types.Pointer:
			walk(u.Elem())
		case *types.Slice:
			walk(u.Elem())
		case *types.Array:
			walk(u.Elem())
		case *types.Chan:
			walk(u.Elem())
		case *types.Map:
			walk(u.Key())
			walk(u.Elem())
		case *types.Struct:
			for field := range u.Fields() {
				walk(field.Type())
			}
		}
	}
	for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
		for result := range selection.Obj().(*types.Func).Signature().Results().Variables() {
			walk(result.Type())
		}
	}
	slices.Sort(markers)
	d.returns[named] = markers
	return markers
}

// typeKey names t in a Holding: "<package path>.<name>" for a named type with no type arguments,
// and the type as it reads, its packages by path, for any other, a named type with type arguments
// among them, whose own record cannot stand for it.
func typeKey(t types.Type) string {
	t = types.Unalias(t)
	if named, ok := t.(*types.Named); ok && named.TypeArgs().Len() == 0 {
		if named.Obj().Pkg() == nil {
			return named.Obj().Name()
		}
		return named.Obj().Pkg().Path() + "." + named.Obj().Name()
	}
	return types.TypeString(t, (*types.Package).Path)
}

// interfaceMarker names the interface t in a Holding: typeKey for a named one, then its methods' names
// in braces ("error{Error}", "{}" for any), after a "~" where one of them is an unexported method
// of a package of the module, which no type outside the module can declare.
func interfaceMarker(t types.Type) string {
	iface, _ := t.Underlying().(*types.Interface)
	names := make([]string, 0, iface.NumMethods())
	closed := false
	for method := range iface.Methods() {
		names = append(names, method.Name())
		closed = closed || !method.Exported() && method.Pkg() != nil && report.InModule(method.Pkg().Path())
	}
	slices.Sort(names)
	marker := "{" + strings.Join(names, " ") + "}"
	if _, named := types.Unalias(t).(*types.Named); named {
		marker = typeKey(t) + marker
	}
	if closed {
		marker = "~" + marker
	}
	return marker
}

// MarkerOf reads a marker of interfaceMarker's: the interface's name, "" for none, its methods'
// names, and whether only a type of the module can be its value.
func MarkerOf(marker string) (name string, methods []string, closed bool) {
	closed = strings.HasPrefix(marker, "~")
	marker = strings.TrimPrefix(marker, "~")
	brace := strings.LastIndexByte(marker, '{')
	return marker[:brace], strings.Fields(marker[brace+1 : len(marker)-1]), closed
}

// OutsideResult is an entry of outsideResults, read in its callee's source at the version go.mod
// names: Reason, which names the files and the lines it rests on; Holds, each parameter of the
// callee's signature, -1 for the receiver, whose operand's memory its result can hold; and Wraps,
// each parameter whose operand its result holds only where the operand is an error it wraps, so
// only where the operand's value can be an error. It holds none of any other operand's.
type OutsideResult struct {
	Reason       string
	Holds, Wraps []int
}

// outsideResults are the callees whose code the summary does not read, functions and methods
// outside the module by TextName and methods of interfaces by "<interface>.<method>", whose
// results the summary and the capability census read by the entry's word rather than by their
// types (ResultHolds).
var outsideResults = map[string]OutsideResult{
	"bytes.Clone": {Reason: "it answers nil or append([]byte{}, b...), a new array that holds b's bytes and no memory of b's " +
		"(Go 1.27.3 bytes/bytes.go:1391-1396)"},
	"fmt.Errorf": {Reason: "it formats every operand into a new string, and the error it answers holds, beside that string, only " +
		"each operand of a %w verb that is an error, a[n].(error) (Go 1.27.3 fmt/errors.go:23-68)", Wraps: []int{1}},
	"slices.Clip": {Reason: "it answers s[:len(s):len(s)], the elements of s's own array (Go 1.27.3 slices/slices.go:435-437)", Holds: []int{0}},
}

// ResultHolds reports whether the result of arg's call, a call of a function or a method outside
// the module or of a method of an interface (ThroughCallee), can hold memory its operand at arg
// reaches: as the callee's entry of outsideResults says, and by type (typeHolds) where it has none.
func ResultHolds(info *types.Info, arg CallArg) bool {
	entry, ok := outsideResults[resultCallee(info, arg.Call)]
	switch {
	case !ok:
		return typeHolds(info, arg)
	case slices.Contains(entry.Wraps, arg.Param):
		operand := info.TypeOf(arg.Arg)
		return operand == nil || types.IsInterface(operand) || types.Implements(operand, errorType.Underlying().(*types.Interface))
	}
	return slices.Contains(entry.Holds, arg.Param)
}

// resultCallee is c's callee as outsideResults names it; "" where ThroughCallee tells none.
func resultCallee(info *types.Info, c *ast.CallExpr) string {
	fn, iface := ThroughCallee(info, c)
	switch {
	case iface != "":
		return iface + "." + calledFunc(info, c).Name()
	case fn != nil:
		return TextName(fn)
	}
	return ""
}

// typeHolds reports whether the result of arg's call can hold memory its operand at arg reaches,
// as their types tell: where a type of memory the result can hold (sharedTypes) can be one the
// operand holds, the same type, or a func or an unsafe.Pointer, which can hold anything; and where
// either holds an interface and the other shares memory, since an interface's value can be of a
// type the callee makes that keeps the operand (pgx's QueryRow answers a row that keeps its
// arguments: pgx v5.13.0 conn.go:638-646, 940-943), or one the operand's value holds. A bool, a
// string or a number holds nothing.
func typeHolds(info *types.Info, arg CallArg) bool {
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
	held, reached := sharedTypes(result), sharedTypes(operand)
	if len(held) == 0 || len(reached) == 0 {
		return false
	}
	if slices.ContainsFunc(held, types.IsInterface) || slices.ContainsFunc(reached, types.IsInterface) {
		return true
	}
	for _, u := range reached {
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
