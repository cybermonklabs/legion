//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type generator struct {
	p        *program
	fn       *ssa.Function
	node     *funcNode
	srcs     map[ssa.Value][]source
	sites    map[ssa.CallInstruction]*callSite
	operands []*ssa.Value
}

func newGenerator(p *program, fn *ssa.Function, n *funcNode) *generator {
	return &generator{p: p, fn: fn, node: n, srcs: map[ssa.Value][]source{}, sites: map[ssa.CallInstruction]*callSite{}}
}

func (g *generator) t() *template { return g.node.tmpl }

// flowAll records each write of the walk. A value with sources always has a location to go to, and
// a write into a variable or field of a package outside the repository hands the value to code
// outside too, so a function value code outside holds there is one the walk has entered.
func (g *generator) flowAll(from []source, to *node) {
	if to == nil {
		g.noLocation(from)
		return
	}
	for _, src := range from {
		g.t().flows = append(g.t().flows, flow{from: src, to: to})
	}
	if to.outside {
		g.t().escapes = append(g.t().escapes, from...)
	}
}

func (g *generator) noLocation(from []source) {
	if len(from) > 0 {
		defect("a value with sources in %s flows into no location", g.fn)
	}
}

func (g *generator) sockFlowAll(from []source, to *node) {
	if to == nil {
		g.noLocation(from)
		return
	}
	for _, src := range from {
		g.t().sockFlows = append(g.t().sockFlows, flow{from: src, to: to})
	}
}

func nodeSource(n *node) []source {
	if n == nil {
		return nil
	}
	return []source{{node: n}}
}

func (g *generator) unseen(pos token.Pos, at place, t types.Type, format string, args ...any) []source {
	r := unseenRead{node: g.p.readNode(t), unknown: g.p.unknown(pos, at, format, args...)}
	g.t().unseen = append(g.t().unseen, r)
	return []source{{node: r.node}}
}

func (g *generator) varRead(v *types.Var, pos token.Pos, format string, args ...any) []source {
	n := g.p.varNode(v)
	own := g.p.taken[g.node.pkg].vars[v]
	local := !v.IsField() && (v.Pkg() == nil || v.Parent() != v.Pkg().Scope())
	switch {
	case own:
		return g.unseen(pos, varPlace(v), v.Type(), format, args...)
	case local:
		return []source{{node: n}}
	}
	r := unseenRead{node: g.p.readNode(v.Type()), unknown: g.p.unknown(pos, varPlace(v), format, args...), v: v, vn: n}
	g.p.readVars.Store(r.node, v)
	g.t().unseen = append(g.t().unseen, r)
	return []source{{node: r.node}}
}

func (g *generator) scanSyntax(n *funcNode) {
	var root ast.Node
	switch {
	case n.decl != nil && n.decl.Body != nil:
		root = n.decl.Body
	case n.lit != nil:
		root = n.lit.Body
	case n.spec != nil:
		root = n.spec
	default:
		return
	}
	g.node = n
	info := n.pkg.info
	t := n.tmpl
	ast.Inspect(root, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			return false
		case *ast.Ident:
			obj := info.Uses[x]
			if obj == nil {
				break
			}
			if kind := markerKind(obj); kind >= 0 {
				t.items = append(t.items, item{kind: kind, pos: x.Pos(), text: obj.Pkg().Name() + "." + obj.Name(), in: n.holder(), site: x.Pos(), callee: obj.Pkg().Path() + "." + obj.Name()})
			}
		case *ast.AssignStmt:
			if x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs) {
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
						g.blankValue(n, x.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if name.Name == "_" && i < len(x.Values) {
					g.blankValue(n, x.Values[i])
				}
			}
			if x.Type == nil {
				break
			}
			target := info.TypeOf(x.Type)
			for i, name := range x.Names {
				if name.Name != "_" || i >= len(x.Values) {
					continue
				}
				if src := valueType(info, x.Values[i]); convertible(src, target) {
					t.convs = append(t.convs, conversion{typ: src, iface: target})
				}
			}
		}
		return true
	})
}

func (g *generator) blankValue(n *funcNode, e ast.Expr) {
	info := n.pkg.info
	x := ast.Unparen(e)
	switch ix := x.(type) {
	case *ast.FuncLit:
		if lit := g.p.lits[litKey{n.pkg, ix}]; lit != nil {
			n.tmpl.uses = append(n.tmpl.uses, valueUse{source{obj: g.p.litObj(lit)}, lit.sig})
		}
		return
	case *ast.IndexExpr:
		x = ix.X
	case *ast.IndexListExpr:
		x = ix.X
	}
	var id *ast.Ident
	switch f := x.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		switch sel := info.Selections[f]; {
		case sel == nil:
			id = f.Sel
		case sel.Kind() == types.MethodExpr:
			sig, _ := info.TypeOf(e).(*types.Signature)
			for _, src := range g.methodExpr(f, sel) {
				n.tmpl.uses = append(n.tmpl.uses, valueUse{src, sig})
			}
			return
		}
	}
	if id == nil {
		return
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok {
		return
	}
	if isSynctestStart(fn) {
		n.tmpl.starts = append(n.tmpl.starts, fn)
	}
	sig, _ := info.TypeOf(e).(*types.Signature)
	if body := g.p.decls[fn]; body != nil && generic(body.fn) {
		n.tmpl.uses = append(n.tmpl.uses, valueUse{source{obj: g.p.unknown(e.Pos(), place{}, "the generic function %s, assigned to the blank identifier, whose instance SSA does not build", types.ExprString(e))}, sig})
		return
	}
	n.tmpl.uses = append(n.tmpl.uses, valueUse{source{obj: g.p.funcObj(fn)}, sig})
}

// methodExpr is the value of a method expression assigned to the blank identifier, which SSA
// drops: the method SSA gives the receiver type, entered with its first argument as the receiver.
func (g *generator) methodExpr(e *ast.SelectorExpr, sel *types.Selection) []source {
	m := sel.Obj().(*types.Func)
	if types.IsInterface(sel.Recv()) {
		return []source{{obj: g.p.unknown(e.Pos(), place{}, "the method expression %s of an interface's method, assigned to the blank identifier", types.ExprString(e))}}
	}
	if o := g.p.targetObj(g.p.methodBody(sel.Recv(), m, g.node.pkg)); o != nil {
		return []source{{obj: o}}
	}
	return nil
}

// useValue files a function used as a value as a candidate of its signature, and a synctest
// starter used as a value as a start too.
func (g *generator) useValue(instr ssa.Instruction, fn *ssa.Function) {
	if obj, ok := fn.Object().(*types.Func); ok && isSynctestStart(obj) {
		g.t().starts = append(g.t().starts, obj)
	}
	var srcs []source
	if mc, ok := instr.(*ssa.MakeClosure); ok && mc.Fn == fn {
		srcs = g.srcOf(mc)
	} else {
		srcs = g.srcOf(fn)
	}
	for _, src := range srcs {
		g.t().uses = append(g.t().uses, valueUse{src, fn.Signature})
	}
}

func (g *generator) body() {
	for _, b := range g.fn.Blocks {
		for _, instr := range b.Instrs {
			g.transfer(instr)
		}
	}
}

func (g *generator) transfer(instr ssa.Instruction) {
	g.operands = instr.Operands(g.operands[:0])
	var callee *ssa.Value
	if call, ok := instr.(ssa.CallInstruction); ok && !call.Common().IsInvoke() {
		callee = &call.Common().Value
	}
	for _, op := range g.operands {
		if fn, ok := (*op).(*ssa.Function); ok && op != callee {
			g.useValue(instr, fn)
		}
	}
	switch x := instr.(type) {
	case *ssa.Alloc, *ssa.Phi, *ssa.BinOp, *ssa.UnOp, *ssa.Extract, *ssa.Index,
		*ssa.IndexAddr, *ssa.Lookup, *ssa.Next, *ssa.Range, *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
	case *ssa.ChangeType, *ssa.Convert, *ssa.MultiConvert, *ssa.ChangeInterface, *ssa.MakeInterface,
		*ssa.TypeAssert, *ssa.Slice, *ssa.SliceToArrayPointer, *ssa.MakeClosure:
		g.srcOf(x.(ssa.Value))
	case *ssa.Field, *ssa.FieldAddr:
	case *ssa.Panic, *ssa.RunDefers, *ssa.Jump, *ssa.If, *ssa.DebugRef:
	case *ssa.Select:
		for _, st := range x.States {
			if st.Dir == types.SendOnly {
				g.storeTo(g.p.elemNode(st.Send.Type()), g.srcOf(st.Send))
			}
		}
	case *ssa.Store:
		g.store(x)
	case *ssa.MapUpdate:
		g.storeTo(g.p.elemNode(x.Value.Type()), g.srcOf(x.Value))
		g.storeTo(g.p.elemNode(x.Key.Type()), g.srcOf(x.Key))
	case *ssa.Send:
		g.storeTo(g.p.elemNode(x.X.Type()), g.srcOf(x.X))
	case *ssa.Call:
		g.site(x)
	case *ssa.Go:
		g.site(x)
	case *ssa.Defer:
		g.site(x)
	case *ssa.Return:
		for i, r := range x.Results {
			if i < len(g.node.results) {
				g.flowAll(g.srcOf(r), g.node.results[i])
			}
		}
	default:
		defect("no rule for the SSA instruction %T in %s at %s", instr, g.fn, g.p.fset.Position(instr.Pos()))
	}
}

func (g *generator) srcOf(v ssa.Value) []source {
	if s, ok := g.srcs[v]; ok {
		return s
	}
	if phi, ok := v.(*ssa.Phi); ok {
		if !g.p.tracked(phi.Type()) {
			g.srcs[v] = nil
			return nil
		}
		n := g.p.newNode(phi.Type())
		g.srcs[v] = nodeSource(n)
		for _, e := range phi.Edges {
			g.flowAll(g.srcOf(e), n)
		}
		return g.srcs[v]
	}
	s := g.read(v)
	if len(s) == 0 && g.p.tracked(v.Type()) && changedFrom(v) == nil && !g.emptyByConstruction(v) {
		s = g.unseen(v.Pos(), place{}, v.Type(), "a value no rule of the walk gives a source (SSA %s)", ssaShape(v))
	}
	g.srcs[v] = s
	return s
}

func (g *generator) emptyByConstruction(v ssa.Value) bool {
	switch x := v.(type) {
	case *ssa.Const, *ssa.Alloc, *ssa.Global, *ssa.FreeVar, *ssa.FieldAddr, *ssa.IndexAddr,
		*ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
		return true
	case *ssa.TypeAssert:
		return false
	case *ssa.Field:
		return !g.p.tracked(x.X.Type()) || g.emptyByConstruction(x.X)
	}
	if from := changedFrom(v); from != nil {
		return g.emptyByConstruction(from)
	}
	return false
}

func ssaShape(v ssa.Value) string {
	if c, ok := v.(*ssa.Call); ok {
		if b, ok := c.Call.Value.(*ssa.Builtin); ok {
			return "call of the builtin " + b.Name()
		}
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa.")
}

func (g *generator) read(v ssa.Value) []source {
	switch x := v.(type) {
	case *ssa.Const, *ssa.Global, *ssa.Alloc, *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Builtin,
		*ssa.BinOp, *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice, *ssa.Next, *ssa.Range, *ssa.Select:
		return nil
	case *ssa.FreeVar:
		if !strings.HasPrefix(g.fn.Synthetic, "bound") || !g.p.tracked(x.Type()) {
			return nil
		}
		return nodeSource(g.p.varNode(g.p.freeVarVar(g.fn, slices.Index(g.fn.FreeVars, x))))
	case *ssa.Function:
		return g.funcValue(x)
	case *ssa.MakeClosure:
		return g.closure(x)
	case *ssa.Parameter:
		if !g.p.tracked(x.Type()) {
			return nil
		}
		return nodeSource(g.p.varNode(g.p.paramVar(g.fn, slices.Index(g.fn.Params, x))))
	case *ssa.UnOp:
		switch x.Op {
		case token.MUL:
			return g.load(x.X, g.posOr(x.Pos(), x.X), x.Type())
		case token.ARROW:
			if x.CommaOk {
				return nil
			}
			return nodeSource(g.p.elemNode(x.Type()))
		}
		return nil
	case *ssa.Field:
		return g.fieldValue(g.p.field(x.X.Type(), x.Field), x.Type(), func() []source { return g.srcOf(x.X) }, g.posOr(x.Pos(), x.X))
	case *ssa.Index:
		return nodeSource(g.p.elemNode(x.Type()))
	case *ssa.Lookup:
		if x.CommaOk {
			return nil
		}
		return nodeSource(g.p.elemNode(x.Type()))
	case *ssa.Extract:
		return g.extract(x.Tuple, x.Index)
	case *ssa.ChangeType, *ssa.Convert, *ssa.MultiConvert, *ssa.ChangeInterface, *ssa.MakeInterface,
		*ssa.TypeAssert, *ssa.Slice, *ssa.SliceToArrayPointer:
		return g.changed(x)
	case *ssa.Call:
		return g.callResult(x, 0)
	}
	defect("no rule for the SSA value %T %s in %s", v, v.Name(), g.fn)
	return nil
}

func (g *generator) posOr(pos token.Pos, v ssa.Value) token.Pos {
	if pos.IsValid() {
		return pos
	}
	return v.Pos()
}

// changed is the one rule for a value that changes type: a conversion, a change of interface, a
// value put in an interface, a type assertion or a slicing. Each part the walk follows reaches the
// new value. A value the walk follows on both sides keeps its sources; a struct's fields, located
// by field, are copied field by field, both ways through a pointer; an interface value that enters
// an interface the repository does not declare has its dynamic types converted to it; a value
// that leaves for a type the walk does not follow is handed to code outside the repository; a
// value that comes from a type the walk does not follow, or out of an interface by an assertion, is
// a value the walk cannot see; and a value of error, context.Context or fmt.Stringer that enters a
// type the walk follows for its socket values alone carries what quietValue says. The parts of any
// other value keep their locations, which are keyed by field, element, map key or channel element
// type, variable or pointee, so the new value reads them where the old one did.
func (g *generator) changed(v ssa.Value) []source {
	x := changedFrom(v)
	from, to := x.Type(), v.Type()
	pos := g.posOr(v.Pos(), x)
	var src []source
	if g.p.tracked(from) {
		src = g.srcOf(x)
	}
	switch c := v.(type) {
	case *ssa.MakeInterface:
		if convertible(from, to) {
			g.t().convs = append(g.t().convs, conversion{typ: from, iface: to, value: src})
		}
		if !g.p.tracked(to) {
			return nil
		}
		return g.typed(src, from, to)
	case *ssa.TypeAssert:
		return g.asserted(c, src)
	}
	g.convertedFields(from, to, pos)
	switch tf, tt := g.p.tracked(from), g.p.tracked(to); {
	case tf && tt && quiet(from) && !g.p.follows(to):
		return g.quietValue(src, from, to, pos, v)
	case tf && tt:
		if types.IsInterface(from) && !g.p.repoInterface(to) {
			g.retype(src, to)
		}
		return src
	case tf:
		g.leaves(src, to)
	case tt && !g.emptyByConstruction(x):
		return g.unseen(pos, place{}, to, "a value of %s, a type the walk does not follow, converted to %s (SSA %s)", types.TypeString(from, nil), types.TypeString(to, nil), ssaShape(v))
	}
	return nil
}

// quietValue is a value of error, context.Context or fmt.Stringer that enters a type the walk
// follows for its socket values alone. Such a value is never a socket value, so it carries nothing
// there unless the fixpoint holds for it a value the walk cannot see or a dynamic type that
// carries: then it is a value the walk cannot see. A value code outside the repository made
// carries nothing the walk could follow.
func (g *generator) quietValue(src []source, from, to types.Type, pos token.Pos, v ssa.Value) []source {
	n := g.p.readNode(to)
	g.t().quiets = append(g.t().quiets, quietEdge{from: src, to: n, pos: pos, text: fmt.Sprintf("a value of %s converted to %s (SSA %s)", types.TypeString(from, nil), types.TypeString(to, nil), ssaShape(v))})
	return nodeSource(n)
}

// changedFrom is the operand of a value that changes type, and nil for any other value.
func changedFrom(v ssa.Value) ssa.Value {
	switch c := v.(type) {
	case *ssa.ChangeType:
		return c.X
	case *ssa.Convert:
		return c.X
	case *ssa.MultiConvert:
		return c.X
	case *ssa.ChangeInterface:
		return c.X
	case *ssa.MakeInterface:
		return c.X
	case *ssa.TypeAssert:
		return c.X
	case *ssa.Slice:
		return c.X
	case *ssa.SliceToArrayPointer:
		return c.X
	}
	return nil
}

// leaves hands a value whose new type the walk does not follow to code outside the repository:
// an interface the walk does not follow takes the methods of each dynamic type the value holds,
// as a conversion to it does, and any other type takes the value itself.
func (g *generator) leaves(src []source, to types.Type) {
	if types.IsInterface(to) {
		g.retype(src, to)
		return
	}
	g.t().escapes = append(g.t().escapes, src...)
}

// retype converts each dynamic type an interface value holds to to, an interface the repository
// does not declare that the value enters, since code outside may call its methods there.
func (g *generator) retype(src []source, to types.Type) {
	for _, s := range src {
		g.t().retypes = append(g.t().retypes, retype{src: s, iface: to})
	}
}

func (g *generator) asserted(ta *ssa.TypeAssert, src []source) []source {
	why := "a type assertion"
	if g.p.cases[ta.Pos()] {
		why = "a type switch's value"
	}
	elem := containerElem(ta.AssertedType)
	if n := g.p.elemNode(elem); n != nil {
		g.flowAll(g.unseen(ta.Pos(), place{}, elem, "elements of %s's container", why), n)
	}
	if types.IsInterface(ta.AssertedType) && !g.p.repoInterface(ta.AssertedType) {
		g.retype(src, ta.AssertedType)
	}
	if !g.p.tracked(ta.AssertedType) {
		return nil
	}
	return g.unseen(ta.Pos(), place{}, ta.AssertedType, "%s", why)
}

func (g *generator) convertedFields(fromType, toType types.Type, pos token.Pos) {
	from, to := derefType(fromType), derefType(toType)
	fields, ok := from.Underlying().(*types.Struct)
	if !ok {
		return
	}
	if _, ok := to.Underlying().(*types.Struct); !ok {
		return
	}
	_, pointer := toType.Underlying().(*types.Pointer)
	for i := range fields.NumFields() {
		ff, tf := g.p.field(from, i), g.p.field(to, i)
		if ff == tf {
			continue
		}
		g.fieldCopy(ff, tf, pos)
		if pointer {
			g.fieldCopy(tf, ff, pos)
		}
	}
}

func (g *generator) fieldCopy(from, to *types.Var, pos token.Pos) {
	if !g.p.tracked(to.Type()) {
		return
	}
	g.storeVar(to, g.fieldValue(from, to.Type(), nil, pos))
}

func (g *generator) extract(tuple ssa.Value, i int) []source {
	switch t := tuple.(type) {
	case *ssa.Call:
		return g.callResult(t, i)
	case *ssa.TypeAssert:
		if i == 0 {
			return g.srcOf(t)
		}
		return nil
	case *ssa.Lookup:
		if i == 0 {
			return nodeSource(g.p.elemNode(tupleAt(t, 0)))
		}
		return nil
	case *ssa.UnOp:
		if t.Op == token.ARROW && i == 0 {
			return nodeSource(g.p.elemNode(tupleAt(t, 0)))
		}
		return nil
	case *ssa.Next:
		if t.IsString || i == 0 {
			return nil
		}
		return nodeSource(g.p.elemNode(tupleAt(t, i)))
	case *ssa.Select:
		if i < 2 {
			return nil
		}
		return nodeSource(g.p.elemNode(tupleAt(t, i)))
	}
	defect("no rule for a result of the SSA value %T %s in %s", tuple, tuple.Name(), g.fn)
	return nil
}

func tupleAt(v ssa.Value, i int) types.Type { return v.Type().(*types.Tuple).At(i).Type() }

func (g *generator) load(addr ssa.Value, pos token.Pos, t types.Type) []source {
	switch a := addr.(type) {
	case *ssa.Alloc:
		if v := g.p.localVar(a.Pos(), a.Type(), g.fn); v != nil {
			return g.localRead(v, pos)
		}
	case *ssa.FreeVar:
		if v := g.p.localVar(a.Pos(), a.Type(), g.fn); v != nil {
			return g.localRead(v, pos)
		}
	case *ssa.Global:
		if v, ok := a.Object().(*types.Var); ok {
			return g.globalRead(v, pos)
		}
		return nil
	case *ssa.FieldAddr:
		return g.fieldValue(g.p.field(derefType(a.X.Type()), a.Field), t, func() []source { return g.addrValue(a.X) }, g.posOr(a.Pos(), a.X))
	case *ssa.IndexAddr:
		return nodeSource(g.p.elemNode(derefType(a.Type())))
	}
	if !g.p.tracked(t) {
		return nil
	}
	return g.unseen(pos, g.p.pointerPlace(t), t, "a value read through a pointer")
}

func (g *generator) addrValue(addr ssa.Value) []source {
	switch addr.(type) {
	case *ssa.Alloc, *ssa.FreeVar, *ssa.Global, *ssa.FieldAddr, *ssa.IndexAddr:
		return g.load(addr, addr.Pos(), derefType(addr.Type()))
	}
	return g.srcOf(addr)
}

func (g *generator) localRead(v *types.Var, pos token.Pos) []source {
	if !g.p.tracked(v.Type()) {
		return nil
	}
	return g.varRead(v, pos, "%s, whose address is taken", v.Name())
}

func (g *generator) globalRead(v *types.Var, pos token.Pos) []source {
	if !g.p.tracked(v.Type()) {
		return nil
	}
	if !g.p.inRepo(v.Pkg()) {
		n := g.p.varNode(v)
		from := g.p.made(nil, nil)
		if !isFunc(v.Type()) && !quiet(v.Type()) && socketPackage(v.Pkg().Path()) {
			from = g.p.socket(v.Pkg().Name() + "." + v.Name())
		}
		g.t().flows = append(g.t().flows, flow{from: source{obj: from}, to: n})
		return []source{{node: n}}
	}
	return g.varRead(v, pos, "%s, whose address is taken", v.Name())
}

func (g *generator) fieldValue(f *types.Var, t types.Type, base func() []source, pos token.Pos) []source {
	if !g.p.tracked(f.Type()) {
		return nil
	}
	if !g.p.inRepo(f.Pkg()) {
		if isNATS(f.Type()) && !isFunc(f.Type()) {
			if base == nil {
				return g.unseen(pos, varPlace(f), f.Type(), "the field %s, copied from a struct of another type", f.Name())
			}
			return base()
		}
		n := g.p.varNode(f)
		if !n.socketOnly {
			g.t().flows = append(g.t().flows, flow{from: source{obj: g.p.made(nil, nil)}, to: n})
			return []source{{node: n}}
		}
		read := g.p.newNode(f.Type())
		g.sockFlowAll(base(), read)
		g.flowAll([]source{{node: n}}, read)
		return []source{{node: read}}
	}
	return g.varRead(f, pos, "the field %s, whose address is taken", f.Name())
}

func (g *generator) funcValue(fn *ssa.Function) []source {
	if n := g.p.bodyNode(fn, g.node.pkg); n != nil {
		return []source{{obj: g.p.bodyObj(n)}}
	}
	obj, ok := fn.Object().(*types.Func)
	if !ok {
		defect("the SSA function %s, used as a value in %s, names no function", fn, g.fn)
	}
	return []source{{obj: g.p.funcObj(obj.Origin())}}
}

func (g *generator) closure(mc *ssa.MakeClosure) []source {
	fn := mc.Fn.(*ssa.Function)
	if fn.Parent() != nil {
		return g.funcValue(fn)
	}
	m, ok := fn.Object().(*types.Func)
	if !ok || len(mc.Bindings) != 1 || !strings.HasPrefix(fn.Synthetic, "bound") {
		defect("the closure %s in %s is neither a literal nor a method value", mc, g.fn)
	}
	recv := g.srcOf(mc.Bindings[0])
	if n := g.p.bodyNode(fn, g.node.pkg); n != nil {
		if g.p.tracked(fn.FreeVars[0].Type()) {
			g.flowAll(recv, g.p.varNode(g.p.freeVarVar(fn, 0)))
		}
		return []source{{obj: g.p.bodyObj(n)}}
	}
	return []source{{obj: g.bound(m, mc.Bindings[0].Type(), recv)}}
}

// bound is the method value of m on a receiver of type t, whose sources are recv. A receiver with
// no source is a value made from none, such as &nats.Msg{}, not one the walk cannot see, which has
// a source of its own, so the method value keeps its empty receiver and a call of it is judged by
// that receiver, as a call of the method on the receiver itself is.
func (g *generator) bound(m *types.Func, t types.Type, recv []source) *object {
	rn := g.p.newNode(t)
	g.flowAll(recv, rn)
	return g.p.obj(objKey{kind: objFunc, fn: m.Origin(), recv: rn})
}

func (g *generator) typed(srcs []source, t, target types.Type) []source {
	if !convertible(t, target) || !g.p.repoInterface(target) && !quiet(target) {
		return srcs
	}
	return append(slices.Clone(srcs), source{obj: g.p.typeObj(t)})
}

func (g *generator) store(x *ssa.Store) {
	val := g.srcOf(x.Val)
	switch a := x.Addr.(type) {
	case *ssa.Alloc:
		if v := g.p.localVar(a.Pos(), a.Type(), g.fn); v != nil {
			if g.p.tracked(v.Type()) {
				g.storeVar(v, val)
			}
			return
		}
	case *ssa.FreeVar:
		if v := g.p.localVar(a.Pos(), a.Type(), g.fn); v != nil {
			if g.p.tracked(v.Type()) {
				g.storeVar(v, val)
			}
			return
		}
	case *ssa.Global:
		if v, ok := a.Object().(*types.Var); ok && g.p.tracked(v.Type()) {
			g.storeVar(v, val)
		}
		return
	case *ssa.FieldAddr:
		switch f := g.p.field(derefType(a.X.Type()), a.Field); {
		case g.p.tracked(f.Type()):
			g.storeVar(f, val)
		case g.p.tracked(x.Val.Type()):
			g.t().writes = append(g.t().writes, write{place: varPlace(f), from: g.written(x.Val, val)})
		}
		return
	case *ssa.IndexAddr:
		g.storeTo(g.p.elemNode(derefType(a.Type())), val)
		return
	}
	if t := x.Val.Type(); g.p.tracked(t) {
		g.t().writes = append(g.t().writes, write{place: g.p.pointerPlace(t), from: g.written(x.Val, val)})
	}
}

func (g *generator) storeVar(v *types.Var, from []source) {
	g.storeTo(g.p.varNode(v), from)
}

func (g *generator) storeTo(n *node, from []source) {
	g.flowAll(from, n)
	if n != nil && len(from) == 0 {
		g.t().stores = append(g.t().stores, n)
	}
}

func (g *generator) written(val ssa.Value, srcs []source) []source {
	load, ok := val.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return srcs
	}
	if v := g.addressedVar(load.X); v != nil {
		return append(slices.Clone(srcs), source{node: g.p.varNode(v)})
	}
	return srcs
}

func (g *generator) addressedVar(addr ssa.Value) *types.Var {
	switch a := addr.(type) {
	case *ssa.Alloc:
		return g.p.localVar(a.Pos(), a.Type(), g.fn)
	case *ssa.FreeVar:
		return g.p.localVar(a.Pos(), a.Type(), g.fn)
	case *ssa.Global:
		v, _ := a.Object().(*types.Var)
		return v
	case *ssa.FieldAddr:
		return g.p.field(derefType(a.X.Type()), a.Field)
	}
	return nil
}

var builtins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true, "copy": true, "delete": true,
	"imag": true, "len": true, "max": true, "min": true, "panic": true, "print": true, "println": true,
	"real": true, "recover": true, "Add": true, "Alignof": true, "Offsetof": true, "Sizeof": true,
	"Slice": true, "SliceData": true, "String": true, "StringData": true,
	"ssa:wrapnilchk": true, "ssa:deferstack": true,
}

func (g *generator) callResult(call ssa.CallInstruction, i int) []source {
	c := call.Common()
	if b, ok := c.Value.(*ssa.Builtin); ok && !c.IsInvoke() {
		if b.Name() == "ssa:wrapnilchk" && i == 0 && len(c.Args) > 0 {
			return g.srcOf(c.Args[0])
		}
		return nil
	}
	s := g.site(call)
	if s != nil && i < len(s.results) && s.results[i] != nil {
		return []source{{node: s.results[i]}}
	}
	return nil
}

func (g *generator) site(instr ssa.CallInstruction) *callSite {
	if s, ok := g.sites[instr]; ok {
		return s
	}
	c := instr.Common()
	if b, ok := c.Value.(*ssa.Builtin); ok && !c.IsInvoke() {
		if !builtins[b.Name()] {
			defect("no rule for the builtin %s called in %s at %s", b.Name(), g.fn, g.p.fset.Position(c.Pos()))
		}
		g.sites[instr] = nil
		return nil
	}
	owner := g.node
	if owner.spec != nil {
		if owner = g.p.specAt(g.node.pkg, c.Pos()); owner == nil {
			defect("the call %s of %s's initializer is in no package-level variable specification", instr, g.node.pkg.id)
		}
	}
	saved := g.node
	g.node = owner
	defer func() { g.node = saved }()
	s := &callSite{holder: owner}
	g.sites[instr] = s
	owner.tmpl.calls = append(owner.tmpl.calls, s)
	s.call = g.callExpr(instr)
	results := c.Signature().Results()
	s.results = make([]*node, results.Len())
	s.resElems = make([]*node, results.Len())
	for i := range results.Len() {
		rt := results.At(i).Type()
		if g.p.tracked(rt) {
			s.results[i] = g.p.newNode(rt)
		}
		s.resElems[i] = g.p.elemNode(containerElem(rt))
	}
	raw := c.Args
	switch {
	case c.IsInvoke():
		m := c.Method
		s.sig, _ = m.Type().(*types.Signature)
		s.method, s.iface = m, c.Value.Type()
		s.recv, s.hasRecv, s.recvType = g.srcOf(c.Value), true, c.Value.Type()
		s.natsRecv = isNATS(c.Value.Type())
		if !g.p.repoInterface(s.iface) && !g.p.inRepo(m.Pkg()) {
			s.callee = []source{{obj: g.p.funcObj(m)}}
		}
		s.fnType = c.Signature()
	default:
		s.fnType = c.Value.Type()
		s.sig = c.Signature()
		fn, static := c.Value.(*ssa.Function)
		switch {
		case static && fn.Signature.Recv() != nil:
			if len(raw) == 0 {
				defect("the method call %s in %s names no receiver", instr, g.fn)
			}
			s.sig = fn.Signature
			s.recv, s.hasRecv, s.recvType = g.srcOf(raw[0]), true, staticType(raw[0])
			s.natsRecv = isNATS(fn.Signature.Recv().Type())
			s.callee = g.funcValue(fn)
			raw = raw[1:]
		case static:
			s.callee = g.funcValue(fn)
		default:
			s.dynamic = true
			s.callee = g.srcOf(c.Value)
			if len(s.callee) == 0 && !g.p.tracked(c.Value.Type()) {
				s.callee = []source{{obj: g.p.unknown(s.call.Pos(), place{}, "a callee the type checker gave no function type")}}
			}
		}
	}
	vals := g.arguments(s, raw)
	g.atomicWrite(s, vals)
	return s
}

func (g *generator) arguments(s *callSite, raw []ssa.Value) []ssa.Value {
	vals := raw
	if s.sig != nil && s.sig.Variadic() && len(raw) == s.sig.Params().Len() {
		switch last := raw[len(raw)-1].(type) {
		case *ssa.Slice:
			if a, ok := last.X.(*ssa.Alloc); ok && a.Comment == "varargs" {
				vals = append(slices.Clone(raw[:len(raw)-1]), g.varargs(a)...)
			} else {
				s.ellipsis = true
			}
		case *ssa.Const:
			if last.IsNil() {
				vals = raw[:len(raw)-1]
			} else {
				s.ellipsis = true
			}
		default:
			s.ellipsis = true
		}
	}
	info := s.holder.pkg.info
	var exprs []ast.Expr
	var tuple *types.Tuple
	if ce := s.call; ce != nil {
		exprs = ce.Args
		if len(exprs) == 1 {
			if inner, ok := ast.Unparen(exprs[0]).(*ast.CallExpr); ok {
				if t, ok := info.TypeOf(inner).(*types.Tuple); ok && t.Len() > 1 && t.Len() == len(vals) {
					tuple = t
					exprs = slices.Repeat([]ast.Expr{inner}, len(vals))
				}
			}
		}
		if len(exprs) == len(vals)+1 {
			exprs = exprs[1:]
		}
	}
	fromSyntax := len(exprs) == len(vals)
	s.argExprs = make([]ast.Expr, len(vals))
	s.argTypes = make([]types.Type, len(vals))
	s.argConst = make([]constant.Value, len(vals))
	s.args = make([][]source, len(vals))
	s.argElems = make([]*node, len(vals))
	for i, v := range vals {
		switch {
		case tuple != nil:
			s.argExprs[i], s.argTypes[i] = exprs[i], tuple.At(i).Type()
		case fromSyntax:
			s.argExprs[i], s.argTypes[i] = exprs[i], valueType(info, exprs[i])
			s.argConst[i] = info.Types[exprs[i]].Value
		default:
			s.argExprs[i], s.argTypes[i] = &ast.Ident{Name: "_", NamePos: s.call.Pos()}, staticType(v)
			if c, ok := unconverted(v).(*ssa.Const); ok {
				s.argConst[i] = c.Value
			}
		}
		s.args[i] = g.srcOf(v)
		s.argElems[i] = g.p.elemNode(containerElem(s.argTypes[i]))
	}
	return vals
}

func (g *generator) varargs(a *ssa.Alloc) []ssa.Value {
	var out []ssa.Value
	for _, ref := range *a.Referrers() {
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		c, ok := ia.Index.(*ssa.Const)
		if !ok {
			defect("the variadic arguments of %s in %s are stored at an index that is no constant", a, g.fn)
		}
		i := int(c.Int64())
		for _, r := range *ia.Referrers() {
			if st, ok := r.(*ssa.Store); ok && st.Addr == ia {
				for len(out) <= i {
					out = append(out, nil)
				}
				out[i] = st.Val
			}
		}
	}
	if slices.Contains(out, nil) {
		defect("the variadic arguments of %s in %s leave an index with no value", a, g.fn)
	}
	return out
}

func unconverted(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.MakeInterface:
			if !x.Pos().IsValid() {
				v = x.X
				continue
			}
		case *ssa.ChangeInterface:
			if !x.Pos().IsValid() {
				v = x.X
				continue
			}
		case *ssa.ChangeType:
			if !x.Pos().IsValid() {
				v = x.X
				continue
			}
		}
		return v
	}
}

func staticType(v ssa.Value) types.Type { return unconverted(v).Type() }

func valueType(info *types.Info, e ast.Expr) types.Type {
	t := info.TypeOf(e)
	if tuple, ok := t.(*types.Tuple); ok && tuple.Len() == 2 {
		switch ast.Unparen(e).(type) {
		case *ast.TypeAssertExpr, *ast.IndexExpr, *ast.UnaryExpr:
			return tuple.At(0).Type()
		}
	}
	return t
}

func (g *generator) callExpr(instr ssa.CallInstruction) *ast.CallExpr {
	c := instr.Common()
	pos := c.Pos()
	if ce := g.p.calls[pos]; ce != nil {
		return ce
	}
	if !pos.IsValid() {
		if len(c.Args) == 1 {
			if mc, ok := c.Args[0].(*ssa.MakeClosure); ok {
				if rng, ok := mc.Fn.(*ssa.Function).Syntax().(*ast.RangeStmt); ok {
					return &ast.CallExpr{Fun: rng.X, Lparen: rng.X.End(), Rparen: rng.X.End()}
				}
			}
		}
		if fn := rootOf(g.fn); fn.Synthetic != "" && fn.Origin() == nil {
			at := syntheticPos(fn)
			name := syntheticName(fn)
			return &ast.CallExpr{Fun: &ast.Ident{Name: name, NamePos: at}, Lparen: at, Rparen: at}
		}
	}
	defect("the call %s in %s at %s has no call expression in the source", instr, g.fn, g.p.fset.Position(pos))
	return nil
}

func (g *generator) atomicWrite(s *callSite, vals []ssa.Value) {
	var m *types.Func
	for _, src := range s.callee {
		if src.obj != nil && src.obj.kind == objFunc {
			m = src.obj.fn
		}
	}
	if m == nil || m.Pkg() == nil || m.Pkg().Path() != "sync/atomic" || recvTypeName(m) != "Pointer" {
		return
	}
	i, ok := map[string]int{"Store": 0, "Swap": 0, "CompareAndSwap": 1}[m.Name()]
	if !ok || i >= len(vals) {
		return
	}
	addr := unconverted(vals[i])
	switch addr.(type) {
	case *ssa.Alloc, *ssa.FreeVar, *ssa.Global, *ssa.FieldAddr, *ssa.IndexAddr:
	default:
		return
	}
	t := derefType(addr.Type())
	if !g.p.tracked(t) {
		return
	}
	from := g.addrValue(addr)
	if v := g.addressedVar(addr); v != nil {
		from = append(slices.Clone(from), source{node: g.p.varNode(v)})
	}
	g.t().writes = append(g.t().writes, write{place: g.p.pointerPlace(t), from: from})
}
