package summary

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"hash"
	"strconv"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// Item is one registration that a scope makes with its own *testing.T. A scope is the body of a
// function that takes one *testing.T, or of a closure that registers a subtest.
//
// With Sub, the scope calls Run outside every loop with the constant Name and a closure written
// at the call. Sub is the ID of the node that holds the closure's whole body, and Items and
// Escaping are those of the closure's own scope. Every other call of Run stays in the scope's
// self node, and so in the key of each subtest that the scope registers.
//
// With Call, the scope hands its *testing.T to the function of that ID, which is a scope too and
// registers under the same parent.
type Item struct {
	Sub      string `json:"sub,omitempty"`
	Name     string `json:"name,omitempty"`
	Items    []Item `json:"items,omitempty"`
	Escaping bool   `json:"escaping,omitempty"`
	Call     string `json:"call,omitempty"`
}

type scope struct {
	fs   *fileScan
	from token.Pos
	decl *ast.FuncDecl
	id   string
	node ast.Node
	body *ast.BlockStmt
	t    types.Object
}

// subtests analyses the scope of a declaration that takes a test, a method of a value among them:
// a helper registers under the test it is given, whoever declares it.
func (a *analysis) subtests(fs *fileScan, from token.Pos, d *ast.FuncDecl, id string) ([]Item, bool) {
	if d.Body == nil {
		return nil, false
	}
	return a.scope(scope{fs: fs, from: from, decl: d, id: id, node: d, body: d.Body, t: a.testingT(d.Type)})
}

func (a *analysis) scope(sc scope) ([]Item, bool) {
	if sc.t == nil {
		return nil, false
	}
	var items []Item
	var writers []string
	observed := false
	cut, callees, escaping := []*ast.BlockStmt{}, map[*ast.Ident]bool{}, false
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
			observed = observed || len(items) > 0 ||
				usedValue(stack) && (insideFuncLit(stack) || insideLoop(stack))
			return true
		}
		if insideFuncLit(stack) {
			if !a.handsOver(parent, t) {
				escaping = true
			} else {
				observed = true
			}
			return true
		}
		if sel != nil {
			call, _ := stack[len(stack)-2].(*ast.CallExpr)
			if call == nil || call.Fun != sel {
				escaping = true
				return true
			}
			name, lit := a.constantRun(call)
			if lit == nil || insideLoop(stack) {
				return true
			}
			id := sc.id + "#run#" + strconv.Itoa(len(cut))
			items = append(items, a.sub(sc, id, name, lit))
			cut = append(cut, lit.Body)
			if a.capturesLocal(lit) || usedValue(stack) {
				writers = append(writers, id)
			}
			return true
		}
		call, _ := parent.(*ast.CallExpr)
		if callee := a.scopeCallee(call, t); callee != nil {
			// Code outside the scope now holds the test. It can read how any subtest of the scope
			// went, at a time the source does not say, so every registration of the scope joins
			// the key of every other.
			observed = true
			items = append(items, Item{Call: declID(a.p.Info.Uses[callee])})
			callees[callee] = true
			return true
		}
		if !a.handsOver(parent, t) {
			escaping = true
		} else {
			observed = true
		}
		return true
	})
	if observed {
		writers = writers[:0]
		for _, item := range items {
			writers = append(writers, cmp.Or(item.Sub, item.Call))
		}
	}
	if len(items) > 0 {
		a.self(sc, cut, callees, writers)
	}
	return items, escaping
}

func (a *analysis) sub(sc scope, id, name string, lit *ast.FuncLit) Item {
	m := a.mentions(lit.Body)
	h := a.start(sc.fs, "sub", sc.from, sc.decl)
	a.source(sc.fs, h, lit.Body, m)
	a.add(Decl{ID: id, Kind: "sub", File: sc.fs.Name}, h, m)
	item := Item{Sub: id, Name: name}
	sc.id, sc.node, sc.body, sc.t = id, lit, lit.Body, a.testingT(lit.Type)
	item.Items, item.Escaping = a.scope(sc)
	return item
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

func (a *analysis) constantRun(call *ast.CallExpr) (string, *ast.FuncLit) {
	if len(call.Args) != 2 {
		return "", nil
	}
	lit, _ := call.Args[1].(*ast.FuncLit)
	name := a.p.Info.Types[call.Args[0]].Value
	if lit == nil || name == nil || name.Kind() != constant.String {
		return "", nil
	}
	return constant.StringVal(name), lit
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
// out of it, which makes the scope of that parameter escape.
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
