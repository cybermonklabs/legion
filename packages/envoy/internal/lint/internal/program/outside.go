package program

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// OutsideKind is what an OutsideCall runs.
type OutsideKind uint8

const (
	// OutsideFunc is a function another module declares.
	OutsideFunc OutsideKind = iota + 1
	// OutsideMethod and OutsidePointerMethod are a method of a type another module declares, of
	// a value receiver and of a pointer receiver.
	OutsideMethod
	OutsidePointerMethod
	// OutsideInterface is a method of an interface another module declares.
	OutsideInterface
	// OutsideValue is a call through a value of a func type another module declares, by the type.
	OutsideValue
)

// OutsideCall is one call that runs code outside the module (Function.Outside): Refs[Callee], what
// it runs (a type, "<Type>", for an OutsideValue), and how. Via is Refs[Via-1], the function of the
// module no summary keeps that a call of the body runs and that makes this call itself or further
// down, 0 for a call of the body's own. For a statement method's call of the body's own (an Exec, a
// Query or a QueryRow that takes a context.Context and a string, or the Queue of a pgx.Batch) SQL
// is its statement, and Receiver the function's own parameter it is sent on, which it never
// assigns, or -1; nil and -1 for any other. For a call of the body's own, Within is Refs[Within-1],
// the method as the named interface of the call's operand holds it where that embeds the method's
// own (a hash.Hash's Write, which io.Writer declares), and Arg is Strings[Arg-1], the call's first
// argument where that is a constant, as go/constant's ExactString writes it; each is 0 otherwise.
// HandedTypes and HandedInterfaces are what the call hands that the code it runs can run the
// methods of (handedOf): HandedTypes each type of the module, Strings[h] ("<package path>.<type
// name>"), of a value it hands or that a value it hands holds, and HandedInterfaces, Strings[h],
// the method names of each interface of a value it hands or holds as one ("{Read Write}", "{}"
// for any or a type parameter), whose dynamic type is one a conversion gives it.
type OutsideCall struct {
	At               Pos
	Callee           int
	Kind             OutsideKind
	Via              int
	Receiver         int
	SQL              *SQL
	Within           int
	Arg              int
	HandedTypes      []int
	HandedInterfaces []int
}

// UnkeptFunc is a function the summary does not keep (Package.Unkept), by its Function.Name or a
// literal's literalName, and each call outside the module it runs, by Callee, Kind, HandedTypes and
// HandedInterfaces alone.
type UnkeptFunc struct {
	Name  string
	Calls []OutsideCall
}

// pgxBatchQueue is the method that queues a statement a pgx batch sends.
var pgxBatchQueue = Ref{Path: pgxPath, Name: "Batch.Queue"}

// outsideRef is a call outside the module by what it runs and how, and what it is handed.
type outsideRef struct {
	ref    Ref
	kind   OutsideKind
	handed handedValues
}

func (o outsideRef) equal(other outsideRef) bool {
	return o.ref == other.ref && o.kind == other.kind && slices.Equal(o.handed.types, other.handed.types) &&
		slices.Equal(o.handed.ifaces, other.handed.ifaces)
}

// handedValues is what a call hands (handedOf), as OutsideCall's HandedTypes and HandedInterfaces
// write it: types each type key and ifaces each interface's method names, each sorted.
type handedValues struct {
	types, ifaces []string
}

// unkeptIn is what each function of closure's packages that no summary keeps runs outside the
// module (Package.Unkept), by its Ref.
func unkeptIn(closure map[string]*Package) map[Ref][]outsideRef {
	unkept := map[Ref][]outsideRef{}
	for _, pkg := range closure {
		for _, fn := range pkg.Unkept {
			var calls []outsideRef
			for _, call := range fn.Calls {
				calls = append(calls, outsideRef{ref: pkg.Refs[call.Callee], kind: call.Kind,
					handed: handedValues{types: pkg.StringsOf(call.HandedTypes), ifaces: pkg.StringsOf(call.HandedInterfaces)}})
			}
			unkept[Ref{Path: pkg.Path, Name: fn.Name}] = calls
		}
	}
	return unkept
}

// StringsOf is Strings[h] for each h of indexes, as OutsideCall's HandedTypes and HandedInterfaces
// index them.
func (pkg *Package) StringsOf(indexes []int) []string {
	held := make([]string, 0, len(indexes))
	for _, index := range indexes {
		held = append(held, pkg.Strings[index])
	}
	return held
}

// recordHanded writes handed into call's HandedTypes and HandedInterfaces.
func (b *builder) recordHanded(call *OutsideCall, handed handedValues) {
	indexes := func(held []string) []int {
		var indexes []int
		for _, each := range held {
			indexes = append(indexes, b.str(each))
		}
		return indexes
	}
	call.HandedTypes, call.HandedInterfaces = indexes(handed.types), indexes(handed.ifaces)
}

// handedOf is what c, a call of a function, a method or a func value of the signature sig, hands
// (Handed); nothing for a range statement's call, which hands its func value no argument.
func (b *builder) handedOf(c *call, sig *types.Signature) handedValues {
	if c.ranges != nil {
		return handedValues{}
	}
	held, ifaces := Handed(b.pass.TypesInfo, c.expr, sig)
	return handedValues{types: held, ifaces: ifaces}
}

// Handed is what call, of a function, a method or a func value of the signature sig, as its
// declaration writes it, hands that can hold a value of a type of the module (holdsValue): each
// argument it gives a parameter whose type can, and the receiver of a method of a type that is no
// interface, where that type can, which a value of another module's type built over a value of the
// module carries to each call of its methods. Each is sorted: held, each type of the module a value
// it hands is or holds (handedIn), and ifaces the method names of each interface a value it hands
// is or holds ("{Read Write}"), "{}" for any or a type parameter of the caller's.
var debugNoFuncs = types.NewNamed(types.NewTypeName(token.NoPos, nil, "debugNoFuncs", nil), types.Typ[types.Int], nil)

func debugSeen(noFuncs bool) namedSeen {
	seen := namedSeen{}
	if noFuncs {
		seen[debugNoFuncs] = nil
	}
	return seen
}

func Handed(info *types.Info, call *ast.CallExpr, sig *types.Signature) (held, ifaces []string) {
	held, ifaces = handedWith(info, call, sig, false)
	oldHeld, oldIfaces := handedWith(info, call, sig, true)
	if !slices.Equal(held, oldHeld) || !slices.Equal(ifaces, oldIfaces) {
		var args []string
		for _, a := range call.Args {
			args = append(args, types.TypeString(info.TypeOf(a), nil))
		}
		fmt.Fprintf(os.Stderr, "HANDEDDIFF %s | args %v | types %v -> %v | ifaces %v -> %v\n", types.ExprString(call.Fun), args, oldHeld, held, oldIfaces, ifaces)
	}
	return held, ifaces
}

func handedWith(info *types.Info, call *ast.CallExpr, sig *types.Signature, noFuncs bool) (held, ifaces []string) {
	if sig == nil {
		return nil, nil
	}
	var arguments []types.Type
	if len(call.Args) == 1 {
		if tuple, ok := info.TypeOf(call.Args[0]).(*types.Tuple); ok {
			for each := range tuple.Variables() {
				arguments = append(arguments, each.Type())
			}
		}
	}
	if arguments == nil {
		for _, argument := range call.Args {
			arguments = append(arguments, info.TypeOf(argument))
		}
	}
	keys, interfaces := map[string]bool{}, map[string]bool{}
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() != types.FieldVal {
			// A method expression's first argument is the receiver its signature's parameters leave
			// out.
			if selection.Kind() == types.MethodExpr && len(arguments) > 0 {
				arguments = arguments[1:]
			}
			if recv := selection.Obj().(*types.Func).Signature().Recv().Type(); !types.IsInterface(recv) {
				handedInWith(recv, keys, interfaces, noFuncs)
			}
		}
	}
	params := sig.Params()
	for at, argument := range arguments {
		var param types.Type
		switch {
		case sig.Variadic() && at >= params.Len()-1:
			param = params.At(params.Len() - 1).Type()
			if slice, ok := param.Underlying().(*types.Slice); ok && !call.Ellipsis.IsValid() {
				param = slice.Elem()
			}
		case at < params.Len():
			param = params.At(at).Type()
		}
		if param != nil && argument != nil && !eachHeld(param, debugSeen(noFuncs), func(types.Type) bool { return false }) {
			handedInWith(argument, keys, interfaces, noFuncs)
		}
	}
	return slices.Sorted(maps.Keys(keys)), slices.Sorted(maps.Keys(interfaces))
}

// holdsValue reports whether a value of type t can hold a value of a type of the module
// (eachHeld).
func holdsValue(t types.Type) bool {
	return !eachHeld(t, namedSeen{}, func(types.Type) bool { return false })
}

// handedIn adds to held each type of the module a value of type t is or holds, and to ifaces the
// method names of each interface it is or holds, "{}" for a type parameter (eachHeld).
func handedIn(t types.Type, held, ifaces map[string]bool) {
	handedInWith(t, held, ifaces, false)
}

func handedInWith(t types.Type, held, ifaces map[string]bool, noFuncs bool) {
	eachHeld(t, debugSeen(noFuncs), func(each types.Type) bool {
		if key := moduleTypeKey(each); key != "" {
			held[key] = true
			return true
		}
		if _, param := each.(*types.TypeParam); param {
			ifaces["{}"] = true
			return true
		}
		set := each.Underlying().(*types.Interface)
		names := make([]string, 0, set.NumMethods())
		for method := range set.Methods() {
			names = append(names, method.Name())
		}
		slices.Sort(names)
		ifaces["{"+strings.Join(names, " ")+"}"] = true
		return true
	})
}

// eachHeld hands visit, until it answers false, each type of the module (moduleTypeKey), interface
// and type parameter that a value of type t is, or holds as a pointee, an element, a key, a field,
// embedded or not and exported or not, or a parameter or a result of a func, of a type outside the
// module. A func carries values both ways: the code that calls it gets what it returns, and a func
// that code passes it gets what the module's code passes that func. A value of a type of the module
// is held as itself, whose methods reach what it holds. It answers false where visit did. seen is
// each named type outside the module it read, by origin, so a type that holds itself is read once.
func eachHeld(t types.Type, seen namedSeen, visit func(types.Type) bool) bool {
	if moduleTypeKey(t) != "" {
		return visit(t)
	}
	switch t := types.Unalias(t).(type) {
	case *types.TypeParam, *types.Interface:
		return visit(t)
	case *types.Named:
		if types.IsInterface(t) {
			return visit(t)
		}
		if !seen.add(t) {
			return true
		}
		return eachHeld(t.Underlying(), seen, visit)
	case *types.Pointer:
		return eachHeld(t.Elem(), seen, visit)
	case *types.Slice:
		return eachHeld(t.Elem(), seen, visit)
	case *types.Array:
		return eachHeld(t.Elem(), seen, visit)
	case *types.Chan:
		return eachHeld(t.Elem(), seen, visit)
	case *types.Map:
		return eachHeld(t.Key(), seen, visit) && eachHeld(t.Elem(), seen, visit)
	case *types.Struct:
		for field := range t.Fields() {
			if !eachHeld(field.Type(), seen, visit) {
				return false
			}
		}
	case *types.Signature:
		if _, off := seen[debugNoFuncs]; off {
			break
		}
		for _, tuple := range []*types.Tuple{t.Params(), t.Results()} {
			for each := range tuple.Variables() {
				if !eachHeld(each.Type(), seen, visit) {
					return false
				}
			}
		}
	}
	return true
}

// namedSeen is each named type a reading met, by its origin.
type namedSeen map[*types.Named][]*types.Named

// add reports whether t is new to seen, and adds it.
func (seen namedSeen) add(t *types.Named) bool {
	if slices.ContainsFunc(seen[t.Origin()], func(each *types.Named) bool { return types.Identical(each, t) }) {
		return false
	}
	seen[t.Origin()] = append(seen[t.Origin()], t)
	return true
}

// targetSignature is the signature t's declaration writes, a generic function's or method's with
// its type parameters; nil for a target of no function.
func targetSignature(t target) *types.Signature {
	switch {
	case t.iface != nil:
		return t.iface.Signature()
	case t.fn != nil:
		return t.fn.Origin().Signature()
	}
	return nil
}

// outsideOf is what a call of t runs outside the module, if anything: a function or method
// another module declares, or a method of an interface another module declares.
func outsideOf(t target) (outsideRef, bool) {
	var fn *types.Func
	kind := OutsideFunc
	switch {
	case t.iface != nil:
		fn, kind = t.iface, OutsideInterface
	case t.fn != nil:
		fn = t.fn
		if recv := fn.Signature().Recv(); recv != nil {
			kind = OutsideMethod
			if _, pointer := recv.Type().(*types.Pointer); pointer {
				kind = OutsidePointerMethod
			}
		}
	default:
		return outsideRef{}, false
	}
	if fn.Pkg() == nil || report.InModule(fn.Pkg().Path()) {
		return outsideRef{}, false
	}
	return outsideRef{ref: Ref{Path: fn.Pkg().Path(), Name: functionName(fn)}, kind: kind}, true
}

// valueOutside is the func type another module declares that c runs a value of, if any, with what
// c hands it; none for a range statement's call (RangeCall), which runs what its value holds, as a
// call through a value of a func type of the module does.
func (b *builder) valueOutside(c *call) (outsideRef, bool) {
	if c.variable == nil || c.ranges != nil {
		return outsideRef{}, false
	}
	named, ok := types.Unalias(c.variable.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || report.InModule(named.Obj().Pkg().Path()) {
		return outsideRef{}, false
	}
	sig, _ := named.Origin().Underlying().(*types.Signature)
	return outsideRef{ref: Ref{Path: named.Obj().Pkg().Path(), Name: named.Obj().Name()}, kind: OutsideValue, handed: b.handedOf(c, sig)}, true
}

// unkeptCallee is the Ref of a function of the module t names that no summary keeps: another
// package's, whose summary's Unkept says what it runs, or, with its node, this one's.
func (b *builder) unkeptCallee(t target) (Ref, *node, bool) {
	switch {
	case t.node != nil && !t.node.recorded:
		return b.nodeRef(t.node), t.node, true
	case t.fn != nil && t.fn.Pkg() != nil && report.InModule(t.fn.Pkg().Path()) && t.fn.Pkg() != b.pass.Pkg:
		ref := Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}
		return ref, nil, !b.live[ref]
	}
	return Ref{}, nil, false
}

// nodeRef names n, a function of the package: a literal by the declared function that holds it.
func (b *builder) nodeRef(n *node) Ref {
	for n.name == "" && n.declaring != nil {
		n = n.declaring
	}
	return Ref{Path: b.pkg.Path, Name: n.name}
}

// targets is what c runs, then what it is handed.
func (c *call) targets() []target {
	return append([]target{c.names}, c.passed...)
}

// reaches is each call outside the module n runs, its own and each that a function of the module
// no summary keeps runs where n calls it or is handed it, each once; read for every function of
// the package at once, to a fixpoint, so functions that call each other hold each other's.
func (b *builder) reaches(n *node) []outsideRef {
	if b.reached != nil {
		return b.reached[n]
	}
	b.reached = map[*node][]outsideRef{}
	for changed := true; changed; {
		changed = false
		for _, each := range b.nodes {
			calls := b.reached[each]
			add := func(more ...outsideRef) {
				for _, held := range more {
					if !slices.ContainsFunc(calls, held.equal) {
						calls, changed = append(calls, held), true
					}
				}
			}
			for _, c := range each.calls {
				if held, ok := b.valueOutside(c); ok {
					add(held)
				}
				for index, t := range c.targets() {
					if held, ok := outsideOf(t); ok {
						if index == 0 {
							held.handed = b.handedOf(c, targetSignature(t))
						}
						add(held)
						continue
					}
					if ref, callee, ok := b.unkeptCallee(t); ok {
						if callee != nil {
							add(b.reached[callee]...)
						} else {
							add(b.unkept[ref]...)
						}
					}
				}
			}
			b.reached[each] = calls
		}
	}
	return b.reached[n]
}

// recordOutside is n's Function.Outside: each call of its own body that runs code outside the
// module, with a statement's SQL and receiver, and, at each call of a function of the module no
// summary keeps, each call outside the module that function runs.
func (b *builder) recordOutside(n *node) []OutsideCall {
	var calls []OutsideCall
	for _, c := range n.calls {
		at := b.pos(c.expr.Pos())
		if held, ok := b.valueOutside(c); ok {
			call := OutsideCall{At: at, Callee: b.ref(held.ref), Kind: held.kind, Receiver: -1}
			b.recordHanded(&call, held.handed)
			calls = append(calls, call)
		}
		for index, t := range c.targets() {
			if held, ok := outsideOf(t); ok {
				call := OutsideCall{At: at, Callee: b.ref(held.ref), Kind: held.kind, Receiver: -1}
				if index == 0 {
					call.Receiver, call.SQL = b.statementOf(n, c, held)
					b.recordHanded(&call, b.handedOf(c, targetSignature(t)))
				}
				if index == 0 && t.within != nil && t.within.Obj().Pkg() != nil {
					call.Within = b.ref(Ref{Path: t.within.Obj().Pkg().Path(), Name: t.within.Obj().Name() + "." + t.iface.Name()}) + 1
				}
				if index == 0 && len(c.expr.Args) > 0 {
					if value := b.pass.TypesInfo.Types[c.expr.Args[0]].Value; value != nil {
						call.Arg = b.str(value.ExactString()) + 1
					}
				}
				calls = append(calls, call)
				continue
			}
			ref, callee, ok := b.unkeptCallee(t)
			if !ok {
				continue
			}
			reached := b.unkept[ref]
			if callee != nil {
				reached = b.reaches(callee)
			}
			for _, each := range reached {
				call := OutsideCall{At: at, Callee: b.ref(each.ref), Kind: each.kind, Via: b.ref(ref) + 1, Receiver: -1}
				b.recordHanded(&call, each.handed)
				calls = append(calls, call)
			}
		}
	}
	return calls
}

// statementOf is the receiver and the SQL of c, a call of n's own body of held, where held is a
// statement method: an Exec, a Query or a QueryRow that takes a context.Context and a string, or a
// pgx.Batch's Queue. The receiver is the parameter of n it is sent on, which n never assigns.
func (b *builder) statementOf(n *node, c *call, held outsideRef) (int, *SQL) {
	sql := -1
	if held.ref == pgxBatchQueue {
		sql = 0
	} else if signature, ok := callSignature(b.pass.TypesInfo, c.expr); ok && signature.Params().Len() >= 2 &&
		slices.Contains(statementMethods, held.ref.Name[strings.LastIndex(held.ref.Name, ".")+1:]) &&
		types.TypeString(signature.Params().At(0).Type(), nil) == "context.Context" && isString(signature.Params().At(1).Type()) {
		sql = 1
	}
	if sql < 0 || sql >= len(c.expr.Args) {
		return -1, nil
	}
	receiver := -1
	if selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr); ok {
		if index, ok := b.parameter(n, selector.X); ok && !n.assigned[index] {
			receiver = index
		}
	}
	return receiver, b.sql(n, c.expr.Args[sql])
}

// recordUnkept is Package.Unkept and Package.Idle: each function the summary does not keep that
// code can run by other than a call naming it that a summary keeps (unkeptListed), in Unkept with
// each call outside the module it runs, or in Idle where it runs none.
func (b *builder) recordUnkept() {
	for _, n := range b.unkeptListed() {
		reached := b.reaches(n)
		if len(reached) == 0 {
			b.pkg.Idle = append(b.pkg.Idle, b.unkeptName(n))
			continue
		}
		fn := UnkeptFunc{Name: b.unkeptName(n)}
		for _, each := range reached {
			call := OutsideCall{Callee: b.ref(each.ref), Kind: each.kind, Receiver: -1}
			b.recordHanded(&call, each.handed)
			fn.Calls = append(fn.Calls, call)
		}
		b.pkg.Unkept = append(b.pkg.Unkept, fn)
	}
}

// unkeptListed is each function the summary does not keep that code can run by other than a call
// naming it that a summary keeps, so the capability census reads what it runs from Package.Unkept
// and Package.Idle: an exported function or method, which an importer calls; a method of any
// name, which a call of an interface method runs through its type's method set; a function
// literal, which its holder hands on or keeps as a value where it does not call it in place (a
// call in place runs it as its holder's own call, Function.Outside); and a function its package
// takes as a value.
func (b *builder) unkeptListed() []*node {
	inPlace := map[*node]bool{}
	for _, n := range b.nodes {
		for _, c := range n.calls {
			if _, ok := ast.Unparen(c.expr.Fun).(*ast.FuncLit); ok && c.names.node != nil {
				inPlace[c.names.node] = true
			}
		}
	}
	taken := map[*types.Func]bool{}
	for _, file := range b.sources {
		for _, fn := range takenIn(b.pass.TypesInfo, file) {
			taken[fn] = true
		}
	}
	var listed []*node
	for _, n := range b.nodes {
		switch {
		case n.recorded, n == b.initial:
		case n.object == nil && !inPlace[n],
			n.object != nil && (token.IsExported(n.object.Name()) || n.object.Signature().Recv() != nil || taken[n.object]):
			listed = append(listed, n)
		}
	}
	return listed
}

// unkeptName is n's name in Package.Unkept and Package.Idle: a declared function's Function.Name,
// and a literal's literalName.
func (b *builder) unkeptName(n *node) string {
	if n.object == nil {
		return b.literalName(n)
	}
	return n.name
}

// literalName names n, a function literal, by where it is: "function literal at <file>:<line>:
// <column>", the file's base name, so a Ref of it ("<path>.<name>") holds no slash past its path.
func (b *builder) literalName(n *node) string {
	position := b.pass.Fset.Position(n.at)
	return "function literal at " + filepath.Base(position.Filename) + ":" + strconv.Itoa(position.Line) + ":" + strconv.Itoa(position.Column)
}

// literalRef is t, a func value, as a Ref by its literalName where it names a literal the summary
// does not keep, which Package.Unkept or Package.Idle lists; ok is false for any other value.
func (b *builder) literalRef(t target) (Ref, bool) {
	if t.node == nil || t.node.object != nil || t.node.recorded {
		return Ref{}, false
	}
	return Ref{Path: b.pkg.Path, Name: b.literalName(t.node)}, true
}

// inertName is t's literalRef as "<path>.<name>", and "" where t names no literal the summary does
// not keep.
func (b *builder) inertName(t target) string {
	if ref, ok := b.literalRef(t); ok {
		return ref.Path + "." + ref.Name
	}
	return ""
}
