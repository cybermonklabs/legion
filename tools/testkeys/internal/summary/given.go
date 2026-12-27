package summary

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// Code of another module can get a test only from code of the repository's own: as an argument of a
// call, inside another value or not; from a function or a method of ours that it calls; or where
// our code calls one of its functions through a value or an interface of ours. gifts reads one
// declaration for all of these, and tests a whole package.
//
// Inside a declaration it follows the values that hold a test. Between declarations it goes by
// types: a value whose type shows that a test can be got from it (shows) is followed again in the
// code that takes it. A value whose type does not show it, as one of the type any, is followed by
// the parameter, the field, the variable or the function that it goes through (loose), which no
// other package may reach.
//
// What the code of another module does with a test is read from its source (Handed) where the test
// is an argument of its own. A package that does not import testing, nor any package that does,
// has no name for the function that Run takes. So it cannot register a subtest with a value it
// gets; it can keep the value, and gives it back to code of ours alone (inert).
type gifts struct {
	a *analysis
	// is reports whether an expression is a test to follow, or holds one, whatever gave it that.
	is func(e ast.Expr) bool
	// holds are the variables that hold a test, and lits the function literals that whoever calls
	// them can get one from.
	holds map[types.Object]bool
	lits  map[*ast.FuncLit]bool
	// params holds the parameters and the named results of the declaration, with no literal, and
	// those of each function literal in it.
	params map[types.Object]*ast.FuncLit
	gift
	grew bool
}

// gift says that code of our own outside a declaration gets a test of it, and why what the
// declaration does with the test lets another module register a subtest with it, if it does.
type gift struct {
	shared bool
	why    string
}

// follows reads every declaration of the package for what it does with a test, again for as long as
// one reading finds another place that holds a test without its type saying so.
func (a *analysis) follows() {
	if a.testType() == nil {
		return
	}
	for again := true; again; {
		again = false
		known := len(a.loose)
		for _, f := range a.p.Files {
			for _, d := range f.AST.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if t := a.testingT(d.Type); t != nil {
						a.followsOne(d, t)
					}
					a.followsRest(d)
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if v, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.VAR {
							a.followsRest(v)
						}
					}
				}
			}
		}
		again = len(a.loose) > known
	}
}

// followsOne reads what a declaration does with the test t, the parameter of one scope in it.
func (a *analysis) followsOne(root ast.Node, t types.Object) {
	g := a.gifts(root, func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && a.p.Info.Uses[id] == t
	})
	a.given[t], a.tests[t] = g.gift, true
	for v := range g.holds {
		a.tests[v] = true
	}
}

// followsRest reads a declaration for the test of each closure that it runs as a subtest, and then
// for the tests that are the parameter of no scope: those that it finds in a field, a variable, the
// result of a call or the parameter of a function that other code calls. It also reads which
// functions of another module our code gets as values, since a call of such a value gives that
// module its argument.
func (a *analysis) followsRest(root ast.Node) {
	info := a.p.Info
	ast.Inspect(root, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && a.runs(call) && len(call.Args) == 2 {
			if lit, ok := ast.Unparen(call.Args[1]).(*ast.FuncLit); ok {
				if t := a.testingT(lit.Type); t != nil {
					a.followsOne(root, t)
				}
			}
		}
		return true
	})
	g := a.gifts(root, func(e ast.Expr) bool {
		if a.loose[a.nameOf(e)] {
			return true
		}
		if tv := info.Types[e]; !tv.IsValue() || !a.shows(tv.Type) || a.tests[info.Uses[rootIdent(e)]] {
			return false
		}
		switch e := e.(type) {
		case *ast.Ident:
			return true
		case *ast.TypeAssertExpr:
			return e.Type != nil
		case *ast.SelectorExpr:
			_, isMethod := info.Uses[e.Sel].(*types.Func)
			return !isMethod || info.Selections[e] == nil
		case *ast.CallExpr:
			return !info.Types[e.Fun].IsType()
		}
		return false
	})
	ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
		if why := a.supplied(n, stack); why != "" {
			g.refuse(why)
		}
		return true
	})
	a.gives[root] = g.gift
}

// nameOf is what an expression names: a variable, a field, a function or the function of a call.
func (a *analysis) nameOf(e ast.Expr) types.Object {
	switch e := e.(type) {
	case *ast.Ident:
		switch obj := a.p.Info.Uses[e].(type) {
		case *types.Func:
			return obj.Origin()
		case *types.Var:
			if !obj.IsField() {
				return obj
			}
		}
	case *ast.SelectorExpr:
		if v, ok := a.p.Info.Uses[e.Sel].(*types.Var); ok {
			return v
		}
	case *ast.CallExpr:
		if fn, ok := a.p.Info.Uses[calleeIdent(e.Fun)].(*types.Func); ok {
			return fn.Origin()
		}
	}
	return nil
}

func (a *analysis) gifts(root ast.Node, is func(e ast.Expr) bool) *gifts {
	g := &gifts{a: a, is: is, holds: map[types.Object]bool{}, lits: map[*ast.FuncLit]bool{}, params: map[types.Object]*ast.FuncLit{}}
	declare := func(lit *ast.FuncLit, lists ...*ast.FieldList) {
		for _, fields := range lists {
			for _, v := range a.variables(fields) {
				g.params[v] = lit
			}
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			declare(nil, n.Recv, n.Type.Params, n.Type.Results)
		case *ast.FuncLit:
			declare(n, n.Type.Params, n.Type.Results)
		}
		return true
	})
	for g.grew = true; g.grew; {
		g.grew = false
		ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			id, _ := e.(*ast.Ident)
			lit, _ := e.(*ast.FuncLit)
			if id != nil && g.holds[a.p.Info.Uses[id]] || g.lits[lit] || is(e) {
				g.follow(e, stack)
			}
			return true
		})
	}
	return g
}

// variables are the named variables of a list of parameters or results.
func (a *analysis) variables(fields *ast.FieldList) []types.Object {
	if fields == nil {
		return nil
	}
	var out []types.Object
	for _, field := range fields.List {
		for _, name := range field.Names {
			if v := a.p.Info.Defs[name]; v != nil {
				out = append(out, v)
			}
		}
	}
	return out
}

func (g *gifts) refuse(why string) { g.why = cmp.Or(g.why, why) }

// leaves is a value with a test that code of our own outside the declaration gets as this type,
// through a parameter, a field, a variable or the result of a function. reachable says that another
// package can get it there as well.
func (g *gifts) leaves(as types.Type, through types.Object, reachable bool) {
	g.shared = true
	if g.a.shows(as) {
		return
	}
	if through == nil || reachable || through.Pkg() != g.a.p.Types {
		g.refuse("keeps its test in a value of the type " + types.TypeString(as, (*types.Package).Name) + ", which does not say so")
		return
	}
	g.a.loose[through] = true
}

func (g *gifts) hold(v types.Object) {
	if v == nil || g.holds[v] {
		return
	}
	g.holds[v], g.grew = true, true
	if lit, ok := g.params[v]; ok && lit != nil {
		g.lits[lit] = true
	} else if ok {
		// The caller has the value that the parameter names, or gets the result.
		g.leaves(v.Type(), nil, true)
	}
}

// follow reads what the code at the top of stack does with the value of e, which holds a test.
func (g *gifts) follow(e ast.Expr, stack []ast.Node) {
	info := g.a.p.Info
	for i := len(stack) - 1; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.ParenExpr, *ast.StarExpr, *ast.UnaryExpr:
			e = p.(ast.Expr)
		case *ast.SliceExpr:
			if p.X != e {
				return
			}
			e = p
		case *ast.IndexExpr:
			if p.X != e {
				if _, isMap := info.TypeOf(p.X).Underlying().(*types.Map); isMap {
					g.store(p.X)
				}
				return
			}
			if !g.a.carries(info.TypeOf(p)) {
				return
			}
			e = p
		case *ast.TypeAssertExpr:
			if p.Type == nil {
				g.switched(stack[:i])
				return
			}
			if !g.a.carries(info.TypeOf(p.Type)) {
				return
			}
			e = p
		case *ast.SelectorExpr:
			if p.X != e {
				// e is the name of a variable of another package.
				e = p
				continue
			}
			call, _ := parentOf(stack[:i], p).(*ast.CallExpr)
			if call != nil && ast.Unparen(call.Fun) != p {
				call = nil
			}
			if !g.selected(e, p, call) {
				return
			}
			if e = p; call != nil {
				for stack[i] != call {
					i--
				}
				e = call
			}
		case *ast.CallExpr:
			at := slices.Index(p.Args, e)
			switch {
			case at < 0 && !g.a.carries(info.TypeOf(p)):
				return
			case at >= 0 && !info.Types[p.Fun].IsType() && !g.taken(p, at):
				return
			}
			e = p
		case *ast.KeyValueExpr:
			lit, ok := stack[i-1].(*ast.CompositeLit)
			if !ok || !g.placed(lit, p) {
				return
			}
			i, e = i-1, lit
		case *ast.CompositeLit:
			if !g.placed(p, e) {
				return
			}
			e = p
		case *ast.AssignStmt:
			if at := slices.Index(p.Rhs, e); at >= 0 {
				g.assigned(p.Lhs, at, len(p.Rhs))
			}
			return
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(p.Names))
			for i, name := range p.Names {
				names[i] = name
			}
			g.assigned(names, slices.Index(p.Values, e), len(p.Values))
			return
		case *ast.RangeStmt:
			for _, to := range []ast.Expr{p.Key, p.Value} {
				if p.X == e && to != nil && g.a.carries(info.TypeOf(to)) {
					g.store(to)
				}
			}
			return
		case *ast.SendStmt:
			if p.Value == e {
				g.store(p.Chan)
			}
			return
		case *ast.ReturnStmt:
			g.returned(p, e, stack[:i])
			return
		case *ast.BinaryExpr, *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.ExprStmt, *ast.IncDecStmt,
			*ast.GoStmt, *ast.DeferStmt, *ast.ForStmt:
			return
		default:
			g.refuse("does something with its test that the analysis does not follow")
			return
		}
	}
}

// parentOf is the node around n at the top of stack, through parentheses.
func parentOf(stack []ast.Node, n ast.Node) ast.Node {
	for _, p := range slices.Backward(stack) {
		if _, paren := p.(*ast.ParenExpr); !paren {
			return p
		}
	}
	return n
}

// selected reports whether the selection p from e, or the call of it, still holds the test.
func (g *gifts) selected(e ast.Expr, p *ast.SelectorExpr, call *ast.CallExpr) bool {
	info := g.a.p.Info
	sel := info.Selections[p]
	if sel == nil {
		return false
	}
	if sel.Kind() == types.FieldVal {
		return g.a.shows(sel.Type()) && (call == nil || g.a.carries(info.TypeOf(call)))
	}
	fn := sel.Obj().(*types.Func)
	switch {
	case fn.Pkg() == nil:
		return false
	case g.a.canBeTest(info.TypeOf(e)) || ofTesting(fn):
		// A test only reports by its other methods, whether they are called or kept.
		return fn.Name() == "Run" && call == nil
	case g.a.outside(fn) && !g.a.inert(fn):
		g.refuse("gives its test to " + fn.FullName() + ", which gets it inside a value")
		return false
	case g.a.outside(fn):
		// The method is one of a value that keeps the test for our own code.
		if call == nil {
			return g.a.carries(fn.Signature())
		}
		g.callsBack(call)
		return g.a.carries(info.TypeOf(call))
	case !ofInterface(fn):
		g.leaves(fn.Signature().Recv().Type(), fn.Origin().Signature().Recv(), false)
	}
	g.shared = true
	if call != nil {
		return g.a.shows(info.TypeOf(call)) || g.a.loose[fn.Origin()]
	}
	return g.a.shows(fn.Signature()) || g.a.loose[fn.Origin()]
}

// taken reports whether the value of a call holds the test after the call took it as the argument at.
func (g *gifts) taken(call *ast.CallExpr, at int) bool {
	info := g.a.p.Info
	switch fn := info.Uses[calleeIdent(call.Fun)].(type) {
	case *types.Builtin:
		if fn.Name() == "copy" && at == 1 {
			g.store(call.Args[0])
		}
		return fn.Name() == "append"
	case *types.Func:
		if ofTesting(fn) {
			return false
		}
		if g.a.outside(fn) {
			return g.foreign(call, at)
		}
		of := fn.Origin().Signature()
		if info.TypeOf(call.Fun).Underlying().(*types.Signature).Params().Len() > of.Params().Len() {
			// A method called by the name of its type gets its receiver as the first argument.
			at--
		}
		param := of.Recv()
		if at >= 0 {
			param = of.Params().At(min(at, of.Params().Len()-1))
		}
		g.leaves(param.Type(), param, ofInterface(fn))
		return g.a.shows(info.TypeOf(call)) || g.a.loose[fn.Origin()]
	case *types.Var:
		if g.a.outside(fn) {
			return g.foreign(call, at)
		}
		// A function that a literal gets from its caller gives that caller its argument. The
		// caller of a declaration has the function that it gives in its own code.
		if g.params[fn] != nil {
			g.hold(fn)
		}
		g.takenByValue(call, at)
	default:
		lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit)
		if !ok {
			g.takenByValue(call, at)
			break
		}
		if params := g.a.variables(lit.Type.Params); len(params) > 0 {
			g.hold(params[min(at, len(params)-1)])
		}
		g.shared = true
	}
	// A function that returns the test as a value that does not show it is followed by what holds
	// the function.
	return g.a.shows(info.TypeOf(call))
}

// takenByValue is a call of a function that the source does not name, with the argument at.
func (g *gifts) takenByValue(call *ast.CallExpr, at int) {
	params := g.a.p.Info.TypeOf(call.Fun).Underlying().(*types.Signature).Params()
	g.leaves(params.At(min(at, params.Len()-1)).Type(), nil, true)
}

// foreign is a call that gives code of another module the argument at, and reports whether the
// value of the call holds the test then.
func (g *gifts) foreign(call *ast.CallExpr, at int) bool {
	info := g.a.p.Info
	callee := info.Uses[calleeIdent(call.Fun)]
	method, _ := callee.(*types.Func)
	what, of := "its test", func(*types.Func, int) string { return "gets it inside a value" }
	switch t := info.TypeOf(call.Args[at]); {
	case isRun(t):
		what, of = "the method Run of its test", func(*types.Func, int) string { return "can call it" }
	case g.a.inert(callee) && (method == nil || !ofInterface(method)):
		// What the function keeps of its argument is in the value it returns, in the value that it
		// is a method of, or in what another argument refers to.
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && info.Selections[sel] != nil && g.a.carries(info.TypeOf(sel.X)) {
			g.store(sel.X)
		}
		for i, arg := range call.Args {
			switch info.TypeOf(arg).Underlying().(type) {
			case *types.Pointer, *types.Map, *types.Slice, *types.Chan:
				if i != at && g.a.carries(info.TypeOf(arg)) {
					g.store(arg)
				}
			}
		}
		g.callsBack(call)
		return g.a.carries(info.TypeOf(call))
	case g.a.isTest(t):
		of = func(fn *types.Func, param int) string { return g.a.p.Handed(fn, param).Why }
	}
	if why := givenTo(info, call, at, of); why != "" {
		g.refuse("gives " + what + " to " + why)
	}
	return false
}

// callsBack is a call that gives an inert function, one that has a test already, other functions or
// values with methods: it may call each of them with the test.
func (g *gifts) callsBack(call *ast.CallExpr) {
	for _, arg := range call.Args {
		if lit, ok := ast.Unparen(arg).(*ast.FuncLit); ok {
			for _, v := range g.a.variables(lit.Type.Params) {
				if g.a.carries(v.Type()) && !g.holds[v] {
					g.holds[v], g.grew = true, true
				}
			}
			continue
		}
		var called []*types.Func
		if fn, ok := g.a.p.Info.Uses[calleeIdent(arg)].(*types.Func); ok {
			called = append(called, fn)
		}
		for sel := range types.NewMethodSet(g.a.p.Info.TypeOf(arg)).Methods() {
			called = append(called, sel.Obj().(*types.Func))
		}
		for _, fn := range called {
			foreign := g.a.outside(fn) && !g.a.inert(fn)
			if fn.Pkg() == nil || !foreign && !g.a.p.Own(fn.Pkg().Path()) {
				continue
			}
			for v := range fn.Origin().Signature().Params().Variables() {
				if foreign && g.a.carries(v.Type()) {
					g.refuse("gives its test to " + types.ExprString(call.Fun) + ", which can call " + fn.FullName() + " with it")
				} else if i, ok := v.Type().Underlying().(*types.Interface); ok && i.Empty() {
					g.leaves(v.Type(), v, ofInterface(fn))
				}
			}
		}
	}
}

// inert reports whether a function or a variable is of a package that neither imports testing nor
// any package that does. A generic function is not where a caller can tell it the types of Run, nor
// is one that calls another by reflection.
func (a *analysis) inert(obj types.Object) bool {
	if obj == nil || obj.Pkg() == nil || a.p.Tests(obj.Pkg().Path()) {
		return false
	}
	switch obj.Pkg().Path() {
	case "reflect":
		if obj.Name() == "Call" || obj.Name() == "CallSlice" {
			return false
		}
	case "text/template", "html/template":
		return false
	}
	if fn, ok := obj.(*types.Func); ok {
		for p := range fn.Origin().Signature().TypeParams().TypeParams() {
			for m := range p.Underlying().(*types.Interface).Methods() {
				if m.Name() == "Run" {
					return false
				}
			}
		}
	}
	return true
}

// placed reports whether a composite literal holds the test that is in one of its elements.
func (g *gifts) placed(lit *ast.CompositeLit, element ast.Expr) bool {
	t := pointee(g.a.p.Info.TypeOf(lit))
	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return true
	}
	if kv, ok := element.(*ast.KeyValueExpr); ok {
		field, _ := g.a.p.Info.Uses[calleeIdent(kv.Key)].(*types.Var)
		return g.kept(field, t)
	}
	return g.kept(s.Field(slices.Index(lit.Elts, element)), t)
}

// kept is a test that a struct gets in a field, and reports whether the struct holds it for
// whoever gets the struct. A struct of our own that does not show the test hides it from other
// modules, and our own code gets it back as the field.
func (g *gifts) kept(field *types.Var, in types.Type) bool {
	if named, ok := types.Unalias(in).(*types.Named); ok && g.a.outside(named.Obj()) && !g.a.inert(named.Obj()) &&
		types.NewMethodSet(types.NewPointer(in)).Len() > 0 {
		// An interface of ours could call its methods.
		g.refuse("keeps its test in a value of the type " + types.TypeString(in, (*types.Package).Name) + ", which has methods of another module")
	}
	if field != nil && !g.a.shows(field.Type()) {
		g.leaves(field.Type(), field, field.Exported())
	}
	shown := g.a.shows(in)
	g.shared = g.shared || !shown
	return shown
}

func pointee(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// assigned is an assignment of the value at of n to these expressions. One value for several of
// them is a call or an assertion that gives each.
func (g *gifts) assigned(to []ast.Expr, at, n int) {
	if n == len(to) {
		g.store(to[at])
		return
	}
	for _, e := range to {
		if g.a.carries(g.a.p.Info.TypeOf(e)) {
			g.store(e)
		}
	}
}

// store puts a value with a test into what an assignment names: the variable at its root holds the
// test then, unless a struct on the way hides it.
func (g *gifts) store(to ast.Expr) {
	info := g.a.p.Info
	for {
		if sel, ok := to.(*ast.SelectorExpr); ok {
			field, _ := info.Uses[sel.Sel].(*types.Var)
			if info.Selections[sel] == nil {
				g.variable(field)
				return
			}
			if !g.kept(field, pointee(info.TypeOf(sel.X))) {
				return
			}
		}
		if id, ok := to.(*ast.Ident); ok {
			if id.Name != "_" {
				g.variable(cmp.Or(info.Defs[id], info.Uses[id]))
			}
			return
		}
		in := operand(to)
		if _, isCall := to.(*ast.CallExpr); isCall || in == nil {
			// What a call returns is a value of its own, or one that code elsewhere has as well.
			g.leaves(info.TypeOf(to), nil, true)
			return
		}
		to = in
	}
}

func (g *gifts) variable(v types.Object) {
	switch {
	case v == nil || v.Pkg() == nil:
	case g.a.outside(v) && !g.a.inert(v):
		g.refuse("keeps its test in " + v.Pkg().Name() + "." + v.Name() + ", a variable of another module")
	case v.Parent() == v.Pkg().Scope():
		g.leaves(v.Type(), v, v.Exported())
	default:
		g.hold(v)
	}
}

func (g *gifts) switched(stack []ast.Node) {
	for _, n := range slices.Backward(stack) {
		if s, ok := n.(*ast.TypeSwitchStmt); ok {
			for _, clause := range s.Body.List {
				if v := g.a.p.Info.Implicits[clause]; v != nil && g.a.carries(v.Type()) {
					g.hold(v)
				}
			}
			return
		}
	}
}

// returnsWith are the types of the results of a function that hold a test after a return of e.
func (a *analysis) returnsWith(fn types.Type, p *ast.ReturnStmt, e ast.Expr) []types.Type {
	var out []types.Type
	results := fn.Underlying().(*types.Signature).Results()
	for i := range results.Len() {
		if t := results.At(i).Type(); a.carries(t) && (len(p.Results) != results.Len() || p.Results[i] == e) {
			out = append(out, t)
		}
	}
	return out
}

func (g *gifts) returned(p *ast.ReturnStmt, e ast.Expr, stack []ast.Node) {
	for _, n := range slices.Backward(stack) {
		switch fn := n.(type) {
		case *ast.FuncLit:
			if leaks := g.a.returnsWith(g.a.p.Info.TypeOf(fn), p, e); len(leaks) > 0 && !g.lits[fn] {
				g.lits[fn], g.grew = true, true
			}
			return
		case *ast.FuncDecl:
			obj := g.a.p.Info.Defs[fn.Name].(*types.Func)
			for _, result := range g.a.returnsWith(obj.Type(), p, e) {
				g.leaves(result, obj, obj.Exported())
			}
			return
		}
	}
}

// supplied is what the code at n takes from another module that gets a test when our code calls it:
// a function as a value, a variable or a result that holds such functions, or a value with a method
// that an interface of ours may call.
func (a *analysis) supplied(n ast.Node, stack []ast.Node) string {
	info := a.p.Info
	switch n := n.(type) {
	case *ast.TypeAssertExpr:
		if n.Type != nil {
			if why := a.unknownTakes(info.TypeOf(n.Type)); why != "" {
				return why
			}
		}
	case *ast.CaseClause:
		for _, e := range n.List {
			if info.Types[e].IsType() {
				if why := a.unknownTakes(info.TypeOf(e)); why != "" {
					return why
				}
			}
		}
	}
	if e, ok := n.(ast.Expr); ok && info.Types[e].IsValue() {
		if sel, ok := parentOf(stack, n).(*ast.SelectorExpr); !ok || ast.Unparen(sel.X) != e {
			if why := a.methodTakes(info.Types[e].Type); why != "" {
				return why
			}
		}
	}
	if call, ok := n.(*ast.CallExpr); ok && info.Types[call].IsValue() {
		fn, ok := info.Uses[calleeIdent(call.Fun)].(*types.Func)
		if ok && a.outside(fn) && !a.inert(fn) && a.takes(info.TypeOf(call)) {
			return "gets a function that takes a test from " + fn.FullName() + ", which is of another module"
		}
		if ok && !a.outside(fn) && fn.Origin().Signature().TypeParams().Len() > 0 {
			// A function of ours can take a value out of an interface as the type that its caller names.
			if why := a.unknownTakes(info.TypeOf(call)); why != "" {
				return why
			}
		}
	}
	id, ok := n.(*ast.Ident)
	if !ok || info.Uses[id] == nil || !a.outside(info.Uses[id]) || a.inert(info.Uses[id]) {
		return ""
	}
	switch obj := info.Uses[id].(type) {
	case *types.Var:
		if a.takes(obj.Type()) {
			return "gets a function that takes a test from " + obj.Pkg().Name() + "." + obj.Name() + ", which is of another module"
		}
	case *types.Func:
		if sel, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && sel.Sel == id {
			stack = stack[:len(stack)-1]
		}
		if call, ok := parentOf(stack, id).(*ast.CallExpr); ok && (calleeIdent(call.Fun) == id || a.runs(call)) {
			return ""
		}
		if why := a.takesAndUses(obj); why != "" {
			return "keeps " + obj.FullName() + " as a value, which " + why
		}
	}
	return ""
}

// methodTakes is what a method of another module does with a test that it is given, where a value of
// the type has such a method, its own or that of an embedded field.
func (a *analysis) methodTakes(t types.Type) string {
	why, known := a.methods[t]
	if known {
		return why
	}
	of := t
	if _, isPointer := t.Underlying().(*types.Pointer); !isPointer && !types.IsInterface(t) {
		of = types.NewPointer(t)
	}
	for sel := range types.NewMethodSet(of).Methods() {
		if fn := sel.Obj().(*types.Func); a.outside(fn) && !a.inert(fn) {
			if does := a.takesAndUses(fn); does != "" {
				why = "keeps a value of the type " + types.TypeString(t, (*types.Package).Name) + " with the method " + fn.FullName() + ", which " + does
				break
			}
		}
	}
	a.methods[t] = why
	return why
}

// takesAndUses is what a function of another module does with a test beyond reporting by it. It is
// not read for a parameter whose type is a parameter as well.
func (a *analysis) takesAndUses(fn *types.Func) string {
	params := fn.Origin().Signature().Params()
	for i := range params.Len() {
		_, generic := types.Unalias(params.At(i).Type()).(*types.TypeParam)
		if generic || a.shows(params.At(i).Type()) {
			if why := a.p.Handed(fn, i).Why; why != "" {
				return why
			}
		}
	}
	return ""
}

// unknownTakes is why a value that the code takes out of an interface as this type may be another
// module's: the type is that of a function that takes a test, or an interface with such a method.
func (a *analysis) unknownTakes(t types.Type) string {
	takes := a.takes(t)
	if i, ok := t.Underlying().(*types.Interface); ok {
		for m := range i.Methods() {
			takes = takes || a.takes(m.Signature())
		}
	}
	if !takes {
		return ""
	}
	return "takes a value out of an interface as a " + types.TypeString(t, (*types.Package).Name) + ", which gets a test, and the source does not say whose code that is"
}

// outside reports whether a function, a variable or a type is of another module. The package
// testing is none of these, nor is testing/synctest: its function Test runs our function with a
// test on which Run panics, so no subtest comes of it.
func (a *analysis) outside(obj types.Object) bool {
	return obj.Pkg() != nil && !ofTesting(obj) && !a.p.Own(obj.Pkg().Path())
}

func ofTesting(obj types.Object) bool {
	return obj.Pkg().Path() == "testing" || obj.Pkg().Path() == "testing/synctest"
}

// operand is what an expression selects from, indexes, calls or changes, or nil.
func operand(e ast.Expr) ast.Expr {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return e.X
	case *ast.StarExpr:
		return e.X
	case *ast.UnaryExpr:
		return e.X
	case *ast.IndexExpr:
		return e.X
	case *ast.SliceExpr:
		return e.X
	case *ast.TypeAssertExpr:
		return e.X
	case *ast.SelectorExpr:
		return e.X
	case *ast.CallExpr:
		return e.Fun
	}
	return nil
}

func rootIdent(e ast.Expr) *ast.Ident {
	for e != nil {
		if id, ok := e.(*ast.Ident); ok {
			return id
		}
		e = operand(e)
	}
	return nil
}

// testType is the type *testing.T, or nil where the package does not import testing, also not
// through another package, so that no type of it shows a test.
func (a *analysis) testType() types.Type {
	if a.test != nil || a.noTest || a.p.Types == nil {
		return a.test
	}
	seen := map[*types.Package]bool{}
	var find func(pkg *types.Package) *types.Package
	find = func(pkg *types.Package) *types.Package {
		if pkg.Path() == "testing" {
			return pkg
		}
		for _, p := range pkg.Imports() {
			if !seen[p] {
				seen[p] = true
				if found := find(p); found != nil {
					return found
				}
			}
		}
		return nil
	}
	if pkg := find(a.p.Types); pkg != nil {
		if t, ok := pkg.Scope().Lookup("T").(*types.TypeName); ok {
			a.test = types.NewPointer(t.Type())
		}
	}
	a.noTest = a.test == nil
	return a.test
}

// isTest reports whether the type is one for a test: a *testing.T, or an interface that a
// *testing.T has the methods of, with one that few other types have.
func (a *analysis) isTest(t types.Type) bool {
	if t == nil || a.testType() == nil || !a.canBeTest(t) {
		return false
	}
	if takesTest(t) {
		return true
	}
	for m := range t.Underlying().(*types.Interface).Methods() {
		switch m.Name() {
		case "Log", "Logf", "Skip", "Skipf", "SkipNow", "TempDir", "Setenv", "Chdir":
			return true
		}
	}
	return false
}

// canBeTest reports whether a value of the type can be a test: a *testing.T, or an interface that a
// *testing.T has the methods of.
func (a *analysis) canBeTest(t types.Type) bool {
	if isTesting(t, "T") {
		return true
	}
	if _, generic := types.Unalias(t).(*types.TypeParam); generic {
		return false
	}
	i, ok := t.Underlying().(*types.Interface)
	return ok && i.NumMethods() > 0 && types.Implements(a.test, i)
}

// memo keeps the answers to a question about types that is yes for a type where it is yes for one
// of its parts. A type inside itself is no part that says anything, so the question is no there
// while the type is being asked. Where the type turns out a yes, a no that a part got meanwhile may
// be for want of that answer, so it is not kept.
type memo struct {
	known map[types.Type]bool
	asked []types.Type
	depth int
}

func (m *memo) ask(t types.Type, answer func() bool) bool {
	if known, ok := m.known[t]; ok {
		return known
	}
	if m.known == nil {
		m.known = map[types.Type]bool{}
	}
	m.known[t], m.asked = false, append(m.asked, t)
	m.depth++
	yes := answer()
	m.depth--
	m.known[t] = yes
	if m.depth == 0 {
		for _, part := range m.asked {
			if yes && !m.known[part] {
				delete(m.known, part)
			}
		}
		m.asked = nil
	}
	return yes
}

// shows reports whether the type says that whoever gets a value of it can get a test from it: the
// type is a test's, or a container of such a type, a function that returns one or gives one to its
// argument, or a type of ours with a method that does. A struct shows what its exported and its
// embedded fields show: other modules reach no more of a struct of ours, and our code can put no
// test in another field of one of theirs.
func (a *analysis) shows(t types.Type) bool {
	if t == nil || a.testType() == nil {
		return false
	}
	return a.shown.ask(t, func() bool { return a.isTest(t) || isRun(t) || a.showsWithin(t) })
}

func (a *analysis) showsWithin(t types.Type) bool {
	if named, ok := types.Unalias(t).(*types.Named); ok {
		if named.Obj().Pkg() == nil || named.Obj().Pkg().Path() == "testing" {
			return false
		}
		for m := range named.Origin().Methods() {
			if !a.outside(named.Obj()) && a.givesTest(m.Signature()) {
				return true
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return a.shows(u.Elem())
	case *types.Slice:
		return a.shows(u.Elem())
	case *types.Array:
		return a.shows(u.Elem())
	case *types.Chan:
		return a.shows(u.Elem())
	case *types.Map:
		return a.shows(u.Key()) || a.shows(u.Elem())
	case *types.Struct:
		for f := range u.Fields() {
			if (f.Exported() || f.Embedded()) && a.shows(f.Type()) {
				return true
			}
		}
	case *types.Signature:
		return a.givesTest(u)
	case *types.Interface:
		if _, generic := types.Unalias(t).(*types.TypeParam); generic {
			return false
		}
		for m := range u.Methods() {
			if a.givesTest(m.Signature()) {
				return true
			}
		}
	case *types.Tuple:
		for v := range u.Variables() {
			if a.shows(v.Type()) {
				return true
			}
		}
	}
	return false
}

// givesTest reports whether a caller of such a function can get a test from it: as a result, or
// through an argument that the function fills in or calls. A plain test as a parameter goes the
// other way.
func (a *analysis) givesTest(sig *types.Signature) bool {
	if a.shows(sig.Results()) {
		return true
	}
	for v := range sig.Params().Variables() {
		if !a.isTest(v.Type()) && a.shows(v.Type()) || a.takes(v.Type()) {
			return true
		}
	}
	return false
}

// takes reports whether a value of the type is a function that a test can be given to, or holds one.
func (a *analysis) takes(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Signature:
		for v := range u.Params().Variables() {
			if a.shows(v.Type()) {
				return true
			}
		}
	case *types.Slice:
		return a.takes(u.Elem())
	case *types.Array:
		return a.takes(u.Elem())
	case *types.Chan:
		return a.takes(u.Elem())
	case *types.Map:
		return a.takes(u.Elem())
	}
	return false
}

// carries reports whether a value of the type can hold a test, though the type need not show it: the
// type shows one, is the type any or an interface that something of ours with a test implements,
// contains one of these, or is of another module and has an exported field or a method that gives
// one, as sync.Map does.
func (a *analysis) carries(t types.Type) bool {
	if t == nil {
		return false
	}
	return a.carried.ask(t, func() bool { return a.shows(t) || a.carriesWithin(t) })
}

func (a *analysis) carriesWithin(t types.Type) bool {
	if named, ok := types.Unalias(t).(*types.Named); ok && a.outside(named.Obj()) {
		for m := range named.Origin().Methods() {
			if m.Exported() && a.carries(m.Signature().Results()) {
				return true
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return a.carries(u.Elem())
	case *types.Slice:
		return a.carries(u.Elem())
	case *types.Array:
		return a.carries(u.Elem())
	case *types.Chan:
		return a.carries(u.Elem())
	case *types.Map:
		return a.carries(u.Key()) || a.carries(u.Elem())
	case *types.Struct:
		// What a field of ours holds without its type saying so is followed by the field.
		named, _ := types.Unalias(t).(*types.Named)
		for f := range u.Fields() {
			if f.Exported() && (named == nil || a.outside(named.Obj())) && a.carries(f.Type()) {
				return true
			}
		}
	case *types.Signature:
		if a.carries(u.Results()) {
			return true
		}
		for v := range u.Params().Variables() {
			if _, isInterface := v.Type().Underlying().(*types.Interface); !isInterface && !a.isTest(v.Type()) && a.carries(v.Type()) {
				return true
			}
		}
	case *types.Interface:
		if u.Empty() || a.canBeTest(t) {
			return true
		}
		return slices.ContainsFunc(a.holders(), func(holder types.Type) bool { return types.Implements(holder, u) })
	case *types.Tuple:
		for v := range u.Variables() {
			if a.carries(v.Type()) {
				return true
			}
		}
	}
	return false
}

// holders are the pointers to the types of ours that show a test, of this package and of those that
// it imports.
func (a *analysis) holders() []types.Type {
	if a.holding != nil {
		return a.holding
	}
	a.holding = []types.Type{}
	add := func(obj types.Object) {
		name, ok := obj.(*types.TypeName)
		if !ok || name.IsAlias() || types.IsInterface(name.Type()) {
			return
		}
		if t := types.NewPointer(name.Type()); a.shows(t) {
			a.holding = append(a.holding, t)
		}
	}
	for _, obj := range a.p.Info.Defs {
		add(obj)
	}
	seen := map[*types.Package]bool{}
	var visit func(pkg *types.Package)
	visit = func(pkg *types.Package) {
		for _, p := range pkg.Imports() {
			if !seen[p] && a.p.Own(p.Path()) {
				seen[p] = true
				for _, name := range p.Scope().Names() {
					add(p.Scope().Lookup(name))
				}
				visit(p)
			}
		}
	}
	visit(a.p.Types)
	return a.holding
}

// isRun reports whether a type is that of the method Run of a *testing.T.
func isRun(t types.Type) bool {
	if t == nil {
		return false
	}
	sig, ok := t.Underlying().(*types.Signature)
	return ok && sig.Params().Len() == 2 && sig.Results().Len() == 1 && types.Identical(sig.Params().At(0).Type(), types.Typ[types.String]) &&
		isTestFunc(sig.Params().At(1).Type())
}

// isTestFunc reports whether a type is that of the functions that a test runs as a subtest.
func isTestFunc(t types.Type) bool {
	sig, ok := t.Underlying().(*types.Signature)
	return ok && sig.Params().Len() == 1 && sig.Results().Len() == 0 && isTesting(sig.Params().At(0).Type(), "T")
}
