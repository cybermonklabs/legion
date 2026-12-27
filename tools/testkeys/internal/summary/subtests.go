package summary

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"hash"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// Scope is what the body of a function that takes a test, or of the closure that a subtest runs,
// registers with that test, in source order.
//
// Escaping says that the body also gives its test to code whose registrations are not among the
// Items: a value keeps the test, a function takes it as an interface of another name than
// testing.TB, a function literal registers with it, or a function of another module gets it. What
// such code of the repository's own modules does is in the body or in what the body mentions, and
// a module's version fixes what its code does, so each name of the scope then holds every closure
// of it.
//
// Open says that the body can register a name that the Items do not list: a name that the code
// computes, or what a function value or a method of an interface that gets the test registers; for
// the scope of an Item, that the analysis does not read the body it runs. testing counts each
// registration, so a name the Items list can then take another number than they say.
type Scope struct {
	Items    []Item `json:"items,omitempty"`
	Escaping bool   `json:"escaping,omitempty"`
	Open     bool   `json:"open,omitempty"`
}

// Item is one registration that a scope makes with its own *testing.T: of the constant Name, on
// the line Line of the scope's file.
//
// Sub is the ID of the node that holds what the subtest runs. It is the body of the closure
// written at the call, whose own scope is the Item's, or the declaration of the function or the
// method that the call names, whose scope is the declaration's. The scope mentions such a
// declaration as it mentions any other, and the receiver of a method value with what that is made
// from, so every name of the scope holds them: a subtest that changes the receiver is in the key
// of the next one that uses it.
//
// Refused is why the name has no key, nor any name below it. What it runs is then in the scope's
// own node like the rest of its code, and Sub is empty where that is a closure. A name that a
// function of another module registers is such an Item too, on the line of the scope's call.
//
// With Call, the scope hands its *testing.T to the function of that ID, which is a scope too and
// registers under the same parent.
//
// Many says that a loop or a function literal holds the call, so the source does not say how often
// it registers the name, or how often the function registers its own.
type Item struct {
	Name    string `json:"name,omitempty"`
	Line    int    `json:"line,omitempty"`
	Sub     string `json:"sub,omitempty"`
	Call    string `json:"call,omitempty"`
	Refused string `json:"refused,omitempty"`
	Many    bool   `json:"many,omitempty"`
	Scope
}

// Site is a registration of the constant Name whose test the source does not say, on the line Line
// of its declaration's file. Refused is why.
type Site struct {
	Name    string `json:"name,omitempty"`
	Line    int    `json:"line"`
	Refused string `json:"refused"`
}

const (
	inLoop    = "a loop registers it, so the source does not say how often"
	inGoto    = "a goto can run it again, so the source does not say how often"
	inLiteral = "a function literal registers it, so the source does not say when or how often"
	byType    = "the method that registers it is called by the name of its type"
)

// scope is a body that the analysis reads for its registrations. A dry one is the body of a subtest
// without a key: the analysis reads which names it registers, and gives it no node.
type scope struct {
	fs   *fileScan
	from token.Pos
	decl *ast.FuncDecl
	id   string
	node ast.Node
	body *ast.BlockStmt
	t    types.Object
	dry  bool
}

// subtests analyses the scope of a declaration that takes a test, a method of a value among them:
// a helper registers under the test it is given, whoever declares it.
func (a *analysis) subtests(fs *fileScan, from token.Pos, d *ast.FuncDecl, id string) Scope {
	if d.Body == nil {
		return Scope{}
	}
	return a.scope(scope{fs: fs, from: from, decl: d, id: id, node: d, body: d.Body, t: a.testingT(d.Type)})
}

func (a *analysis) scope(sc scope) Scope {
	var out Scope
	if sc.t == nil {
		return out
	}
	// parts are the closures the scope registers and the functions it hands its test to, which its
	// self node leaves out, and writers are those of them that another one can see.
	var parts, writers []string
	observed := false
	cut, callees := []*ast.BlockStmt{}, map[*ast.Ident]bool{}
	// A goto back to a label before it can run any statement of the body again, as a loop does.
	again := jumpsBack(sc.body)
	repeated := func(stack []ast.Node) bool { return again || insideLoop(stack) }
	ast.PreorderStack(sc.body, nil, func(n ast.Node, stack []ast.Node) bool {
		t, ok := n.(*ast.Ident)
		if !ok || a.p.Info.Uses[t] != sc.t {
			return true
		}
		parent := stack[len(stack)-1]
		sel, _ := parent.(*ast.SelectorExpr)
		if sel != nil && sel.Sel.Name != "Run" {
			// The scope reads its own test, as t.Failed does, so what it does next can turn on how
			// a subtest of it went. A read written before every registration still comes after one
			// where a closure or a loop decides when it runs, and the source does not say when
			// that is; a read whose value the code drops, such as t.Log, decides nothing.
			observed = observed || len(parts) > 0 ||
				usedValue(stack) && (insideFuncLit(stack) || repeated(stack))
			return true
		}
		if sel != nil {
			call, _ := stack[len(stack)-2].(*ast.CallExpr)
			if call == nil || call.Fun != sel {
				out.Escaping = true
				return true
			}
			lit, declared, why := a.runBody(call)
			many := insideFuncLit(stack) || repeated(stack)
			if insideFuncLit(stack) {
				out.Escaping, why = true, inLiteral
			} else if insideLoop(stack) {
				why = inLoop
			} else if again {
				why = inGoto
			}
			name, constant := a.constantName(call)
			if !constant {
				out.Open = true
				return true
			}
			a.named[call] = true
			item := Item{Name: name, Line: a.line(call), Sub: declared, Refused: why, Many: many}
			item.Open = lit == nil && declared == ""
			if lit != nil {
				inner := sc
				inner.dry = sc.dry || why != ""
				if !inner.dry {
					item.Sub = sc.id + "#run#" + strconv.Itoa(len(cut))
					a.sub(sc, item.Sub, lit)
					parts, cut = append(parts, item.Sub), append(cut, lit.Body)
					if a.capturesLocal(lit) || usedValue(stack) {
						writers = append(writers, item.Sub)
					}
				}
				inner.id, inner.node, inner.body, inner.t = item.Sub, lit, lit.Body, a.testingT(lit.Type)
				item.Scope = a.scope(inner)
			}
			out.Items = append(out.Items, item)
			return true
		}
		call, _ := parent.(*ast.CallExpr)
		if callee := a.scopeCallee(call, t); callee != nil && !insideFuncLit(stack) {
			// Code outside the scope now holds the test. It can read how any subtest of the scope
			// went, at a time the source does not say, so every registration of the scope joins
			// the key of every other.
			observed = true
			id := declID(a.p.Info.Uses[callee])
			parts, callees[callee] = append(parts, id), true
			out.Items = append(out.Items, Item{Call: id, Many: repeated(stack)})
			return true
		}
		if !a.handsOver(parent, t) {
			out.Escaping = true
			out.Items = append(out.Items, a.registeredBy(call, t)...)
			return true
		}
		observed = true
		if fn, ok := a.p.Info.Uses[calleeIdent(call.Fun)].(*types.Func); ok && declID(fn) != "" {
			why := byType
			if insideFuncLit(stack) {
				why = inLiteral
			}
			out.Items = append(out.Items, Item{Call: declID(fn), Refused: why, Many: insideFuncLit(stack) || repeated(stack)})
		} else {
			out.Open = true
		}
		return true
	})
	if observed {
		writers = parts
	}
	if len(parts) > 0 && !sc.dry {
		a.self(sc, cut, callees, writers)
	}
	return out
}

// sub emits the node that holds the whole body of a closure that a scope registers.
func (a *analysis) sub(sc scope, id string, lit *ast.FuncLit) {
	m := a.mentions(lit.Body)
	h := a.start(sc.fs, "sub", sc.from, sc.decl)
	a.source(sc.fs, h, lit.Body, m)
	a.add(Decl{ID: id, Kind: "sub", File: sc.fs.Name}, h, m)
}

// self emits the node that holds a scope without the bodies of the closures it registers. The
// scope is a part of its declaration, so it does not reference the declaration, which holds those
// closures: the name of a function declaration is in its own self node's source alone. It does
// reference each closure that another closure of the scope can see, since what that one reads
// then turns on this one's code.
func (a *analysis) self(sc scope, cut []*ast.BlockStmt, callees map[*ast.Ident]bool, writers []string) {
	m := a.newMentions()
	skip := map[ast.Node]bool{}
	for _, body := range cut {
		skip[body] = true
	}
	a.mention(m, sc.node, skip, callees)
	if _, declared := sc.node.(*ast.FuncDecl); declared {
		delete(m.refs, sc.id)
	}
	for _, id := range writers {
		m.refs[id] = true
	}
	h := a.start(sc.fs, "self", sc.from, sc.decl)
	a.sourceWithout(sc.fs, h, sc.node, cut, m)
	a.add(Decl{ID: sc.id + "#self", Kind: "self", File: sc.fs.Name}, h, m)
}

func (a *analysis) sourceWithout(fs *fileScan, h hash.Hash, node ast.Node, cut []*ast.BlockStmt, m *mentions) {
	name := func(offset int) string { return m.names[fs.tf.Pos(offset)] }
	at := fs.tf.Offset(node.Pos())
	for _, body := range cut {
		writeTokens(h, fs.Src, at, fs.tf.Offset(body.Pos()), name)
		store.WriteParts(h, "subtest")
		for _, c := range fs.comment {
			if body.Pos() <= c.Pos() && c.Pos() < body.End() && isLineDirective(c.Text) {
				store.WriteParts(h, "line", c.Text)
			}
		}
		at = fs.tf.Offset(body.End())
	}
	writeTokens(h, fs.Src, at, fs.tf.Offset(node.End()), name)
}

func (a *analysis) line(n ast.Node) int { return a.p.Fset.PositionFor(n.Pos(), false).Line }

// constantName is the name that a call of Run gives its subtest, and whether a constant fixes it.
func (a *analysis) constantName(call *ast.CallExpr) (string, bool) {
	if len(call.Args) != 2 {
		return "", false
	}
	name := a.p.Info.Types[call.Args[0]].Value
	if name == nil || name.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(name), true
}

// runBody is what a call of Run gives its subtest to run: the function literal written there, or
// the ID of the declaration that the name written there stands for, or why it is neither.
func (a *analysis) runBody(call *ast.CallExpr) (lit *ast.FuncLit, declared, why string) {
	if len(call.Args) != 2 {
		return nil, "", ""
	}
	body := ast.Unparen(call.Args[1])
	switch body := body.(type) {
	case *ast.FuncLit:
		return body, "", ""
	case *ast.CallExpr:
		return nil, "", "its body is what " + types.ExprString(body.Fun) + " returns"
	}
	switch obj := a.p.Info.Uses[calleeIdent(body)].(type) {
	case *types.Func:
		if ofInterface(obj) {
			return nil, "", "its body is " + types.ExprString(body) + ", a method of an interface"
		}
		if !a.p.Own(obj.Pkg().Path()) {
			return nil, "", "its body is " + types.ExprString(body) + ", a function of another module"
		}
		if id := declID(obj); id != "" {
			return nil, id, ""
		}
	case *types.Var:
		return nil, "", "its body is the value of " + types.ExprString(body)
	}
	return nil, "", "its body is an expression that names no function"
}

func ofInterface(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	return recv != nil && types.IsInterface(recv.Type())
}

// sites lists the registrations of constant names in a declaration that no scope of it holds,
// because their test is not the parameter of the scope, and the constant strings that it gives to
// a function together with the code of a subtest, which that function may register by such a name.
func (a *analysis) sites(root ast.Node) []Site {
	var out []Site
	ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || a.named[call] {
			return true
		}
		var names []string
		why := "a value of the method Run registers it, and the source does not say of which test"
		if a.runs(call) {
			if name, constant := a.constantName(call); constant {
				names = append(names, name)
			}
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" {
				why = "it is registered with " + types.ExprString(sel.X) + ", and the source does not say which test that is"
				if t, ok := ast.Unparen(sel.X).(*ast.Ident); ok && literalParam(a.p.Info.Uses[t], stack) {
					why = "it is registered with the parameter of a function literal, and the source does not say which test that is"
				}
			}
		} else {
			names = a.givenNames(call)
			why = "it is given to " + types.ExprString(call.Fun) + " with the code of a subtest, and the source does not say what that registers"
		}
		if a.belowComputed(stack) {
			why = "it is below a subtest whose name the code computes"
		}
		for _, name := range names {
			out = append(out, Site{Name: name, Line: a.line(call), Refused: why})
		}
		return true
	})
	return out
}

// givenNames are the constant strings among the arguments of a call that also gets a function of a
// test alone, whatever it returns: such a function can be the code of a subtest.
func (a *analysis) givenNames(call *ast.CallExpr) []string {
	var names []string
	body := false
	for _, arg := range call.Args {
		tv := a.p.Info.Types[arg]
		if tv.Value != nil && tv.Value.Kind() == constant.String {
			names = append(names, constant.StringVal(tv.Value))
		}
		if tv.Type != nil {
			sig, ok := tv.Type.Underlying().(*types.Signature)
			body = body || ok && sig.Params().Len() == 1 && isTesting(sig.Params().At(0).Type(), "T")
		}
	}
	if !body {
		return nil
	}
	return names
}

// runs reports whether a call calls the method Run of a *testing.T, by its name, as the method of
// an interface or as a function value of that method's type.
func (a *analysis) runs(call *ast.CallExpr) bool {
	switch obj := a.p.Info.Uses[calleeIdent(call.Fun)].(type) {
	case *types.Func:
		if obj.Name() != "Run" || !ofInterface(obj) && (obj.Pkg() == nil || obj.Pkg().Path() != "testing") {
			return false
		}
	case *types.Var:
	default:
		return false
	}
	return isRun(a.p.Info.TypeOf(call.Fun))
}

// belowComputed reports whether a registration at the top of stack stands in the closure of another
// one whose name no constant fixes.
func (a *analysis) belowComputed(stack []ast.Node) bool {
	return slices.ContainsFunc(stack, func(n ast.Node) bool {
		around, ok := n.(*ast.CallExpr)
		if !ok || !a.runs(around) {
			return false
		}
		_, constant := a.constantName(around)
		return !constant
	})
}

func literalParam(t types.Object, stack []ast.Node) bool {
	return t != nil && slices.ContainsFunc(stack, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		return ok && lit.Type.Pos() <= t.Pos() && t.Pos() < lit.Type.End()
	})
}

func (a *analysis) scopeCallee(call *ast.CallExpr, t *ast.Ident) *ast.Ident {
	if call == nil {
		return nil
	}
	callee := calleeIdent(call.Fun)
	if callee == nil {
		return nil
	}
	fn, ok := a.p.Info.Uses[callee].(*types.Func)
	if !ok || declID(fn) == "" || !a.p.Own(fn.Pkg().Path()) {
		return nil
	}
	params, at := fn.Signature().Params(), -1
	for i := range params.Len() {
		if isTestingParam(params.At(i).Type()) {
			if at >= 0 {
				return nil
			}
			at = i
		}
	}
	if at < 0 || at >= len(call.Args) || call.Args[at] != t {
		return nil
	}
	return callee
}

// calleeIdent is the name a call calls, through parentheses, type arguments and a selector.
func calleeIdent(fun ast.Expr) *ast.Ident {
	fun = ast.Unparen(fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(f.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(f.X)
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		return sel.Sel
	}
	id, _ := fun.(*ast.Ident)
	return id
}

// handsOver reports whether the scope gives its test to code of the repository's own modules that
// every key of the scope holds already: a function or a method it names, or a function value it
// holds, at a parameter of the test's own type. The walk gives no name to what such code
// registers, since it cannot say how often that code runs, but its source is in the scope's own
// node or in a declaration that node mentions, so each name of the scope covers it.
func (a *analysis) handsOver(parent ast.Node, t *ast.Ident) bool {
	call, ok := parent.(*ast.CallExpr)
	if !ok {
		return false
	}
	at := -1
	for i, arg := range call.Args {
		if arg == t {
			at = i
		}
	}
	sig, _ := a.p.Info.TypeOf(call.Fun).Underlying().(*types.Signature)
	if at < 0 || sig == nil || at >= sig.Params().Len() || !isTestingParam(sig.Params().At(at).Type()) {
		return false
	}
	switch obj := a.p.Info.Uses[calleeIdent(call.Fun)].(type) {
	case *types.Func:
		return obj.Pkg() != nil && a.p.Own(obj.Pkg().Path())
	case *types.Var:
		_, held := obj.Type().Underlying().(*types.Signature)
		return held && obj.Pkg() != nil && a.p.Own(obj.Pkg().Path())
	}
	return false
}

// registeredBy are the constant names that a function of another module registers with the test t,
// which this call gives it.
func (a *analysis) registeredBy(call *ast.CallExpr, t *ast.Ident) []Item {
	if call == nil {
		return nil
	}
	fn, ok := a.p.Info.Uses[calleeIdent(call.Fun)].(*types.Func)
	if !slices.Contains(call.Args, ast.Expr(t)) || !ok || !a.outside(fn) {
		return nil
	}
	items := slices.Clone(a.p.Registrars[declID(fn)].Items)
	for i := range items {
		items[i].Line, items[i].Refused, items[i].Many = a.line(call), fn.FullName()+", a function of another module, registers it", true
	}
	return items
}

// capturesLocal reports whether a registered closure uses a variable that the code around it
// declares. Such a closure can change what a later one reads, through a write of its own, a method
// on it, a call it is passed to or an alias of it, and the analysis cannot tell those apart from a
// read; so the closure joins the node that every subtest of the scope reaches.
func (a *analysis) capturesLocal(lit *ast.FuncLit) bool {
	found := false
	ast.PreorderStack(lit.Body, nil, func(n ast.Node, stack []ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || found {
			return !found
		}
		v, ok := a.p.Info.Uses[id].(*types.Var)
		if !ok || v.IsField() || declID(v) != "" || lit.Pos() <= v.Pos() && v.Pos() < lit.End() {
			return true
		}
		found = true
		return false
	})
	return found
}

// usedValue reports whether the code takes the value of the Run call at the top of stack, rather
// than writing that call as a statement of its own. A scope that reads whether a subtest passed
// decides by it what it does next, so that subtest joins the key of each one after it.
func usedValue(stack []ast.Node) bool {
	if len(stack) < 3 {
		return false
	}
	_, statement := stack[len(stack)-3].(*ast.ExprStmt)
	return !statement
}

// jumpsBack reports whether a goto in body names a label that stands before it, which runs the
// statements between them again.
func jumpsBack(body *ast.BlockStmt) bool {
	labels := map[string][]token.Pos{}
	var gotos []*ast.BranchStmt
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.LabeledStmt:
			labels[n.Label.Name] = append(labels[n.Label.Name], n.Pos())
		case *ast.BranchStmt:
			if n.Tok == token.GOTO && n.Label != nil {
				gotos = append(gotos, n)
			}
		}
		return true
	})
	return slices.ContainsFunc(gotos, func(g *ast.BranchStmt) bool {
		return slices.ContainsFunc(labels[g.Label.Name], func(at token.Pos) bool { return at < g.Pos() })
	})
}

func insideLoop(stack []ast.Node) bool {
	for _, n := range stack {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		}
	}
	return false
}

func (a *analysis) testingT(f *ast.FuncType) types.Object {
	var found types.Object
	for _, field := range f.Params.List {
		if !isTestingParam(a.p.Info.TypeOf(field.Type)) {
			continue
		}
		if found != nil || len(field.Names) != 1 {
			return nil
		}
		found = a.p.Info.Defs[field.Names[0]]
	}
	return found
}

// isTestingParam reports whether a parameter takes the *testing.T of its caller: that type, or the
// testing.TB interface, which a helper takes where it reports and cleans up alone. testing.TB has
// no Run method, so code cannot register a subtest through it without taking the *testing.T back
// out of it, and what it registers then has no name here.
func isTestingParam(t types.Type) bool {
	if isTesting(t, "T") {
		return true
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" && named.Obj().Name() == "TB"
}

func isTesting(t types.Type, name string) bool {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" && named.Obj().Name() == name
}
