package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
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
// assigns, or -1; nil and -1 for any other.
type OutsideCall struct {
	At       Pos
	Callee   int
	Kind     OutsideKind
	Via      int
	Receiver int
	SQL      *SQL
}

// UnkeptFunc is a function the summary does not keep (Package.Unkept), by its Function.Name, and
// each call outside the module it runs, by Callee and Kind alone.
type UnkeptFunc struct {
	Name  string
	Calls []OutsideCall
}

// pgxBatchQueue is the method that queues a statement a pgx batch sends.
var pgxBatchQueue = Ref{Path: pgxPath, Name: "Batch.Queue"}

// outsideRef is a call outside the module by what it runs and how.
type outsideRef struct {
	ref  Ref
	kind OutsideKind
}

// unkeptIn is what each function of closure's packages that no summary keeps runs outside the
// module (Package.Unkept), by its Ref.
func unkeptIn(closure map[string]*Package) map[Ref][]outsideRef {
	unkept := map[Ref][]outsideRef{}
	for _, pkg := range closure {
		for _, fn := range pkg.Unkept {
			var calls []outsideRef
			for _, call := range fn.Calls {
				calls = append(calls, outsideRef{ref: pkg.Refs[call.Callee], kind: call.Kind})
			}
			unkept[Ref{Path: pkg.Path, Name: fn.Name}] = calls
		}
	}
	return unkept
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

// valueOutside is the func type another module declares that c runs a value of, if any.
func valueOutside(c *call) (outsideRef, bool) {
	if c.variable == nil {
		return outsideRef{}, false
	}
	named, ok := types.Unalias(c.variable.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || report.InModule(named.Obj().Pkg().Path()) {
		return outsideRef{}, false
	}
	return outsideRef{ref: Ref{Path: named.Obj().Pkg().Path(), Name: named.Obj().Name()}, kind: OutsideValue}, true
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
					if !slices.Contains(calls, held) {
						calls, changed = append(calls, held), true
					}
				}
			}
			for _, c := range each.calls {
				if held, ok := valueOutside(c); ok {
					add(held)
				}
				for _, t := range c.targets() {
					if held, ok := outsideOf(t); ok {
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
		if held, ok := valueOutside(c); ok {
			calls = append(calls, OutsideCall{At: at, Callee: b.ref(held.ref), Kind: held.kind, Receiver: -1})
		}
		for index, t := range c.targets() {
			if held, ok := outsideOf(t); ok {
				call := OutsideCall{At: at, Callee: b.ref(held.ref), Kind: held.kind, Receiver: -1}
				if index == 0 {
					call.Receiver, call.SQL = b.statementOf(n, c, held)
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
				calls = append(calls, OutsideCall{At: at, Callee: b.ref(each.ref), Kind: each.kind, Via: b.ref(ref) + 1, Receiver: -1})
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

// recordUnkept is Package.Unkept: each exported function and method the summary does not keep, with
// each call outside the module it runs.
func (b *builder) recordUnkept() {
	for _, n := range b.nodes {
		if n.recorded || n.object == nil || !token.IsExported(n.object.Name()) {
			continue
		}
		reached := b.reaches(n)
		if len(reached) == 0 {
			continue
		}
		fn := UnkeptFunc{Name: n.name}
		for _, each := range reached {
			fn.Calls = append(fn.Calls, OutsideCall{Callee: b.ref(each.ref), Kind: each.kind, Receiver: -1})
		}
		b.pkg.Unkept = append(b.pkg.Unkept, fn)
	}
}

// recordIdle is Package.Idle: each exported function and method the summary does not keep that
// runs nothing outside the module.
func (b *builder) recordIdle() {
	for _, n := range b.nodes {
		if n.recorded || n.object == nil || !token.IsExported(n.object.Name()) || len(b.reaches(n)) > 0 {
			continue
		}
		b.pkg.Idle = append(b.pkg.Idle, n.name)
	}
}
