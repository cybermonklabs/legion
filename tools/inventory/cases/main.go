// cases lists the constant subtest names, the computed subtest sites and the
// self-skips of the Go test sources supplied to the pinned rules_go test main.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type request struct {
	Label    string
	Files    []string
	Tags     []string
	Arch     string
	Run      string
	Skip     string
	ExactTag string
	Shard    int
	Shards   int
	Race     bool
}

type subtest struct {
	Test      string
	Path      []string
	Name      string
	File      string
	Line      int
	Ambiguous bool
}

type computed struct {
	Test       string
	Path       []string
	Expression string
	File       string
	Line       int
}

type skipRow struct {
	Test                   string
	Name                   string
	File                   string
	Line                   int
	Expression             string
	Environment            []string
	EnvironmentExpressions []string
	Helper                 string
}

type answer struct {
	Label    string
	Files    []string
	Subtests []subtest
	Computed []computed
	Skips    []skipRow
	Unknown  []string
}

type parsedFile struct {
	fset    *token.FileSet
	path    string
	pkg     string
	testing map[string]bool
	dotT    bool
	osAlias string
	consts  map[string]string
	funcs   []*ast.FuncDecl
}

type entry struct {
	file *parsedFile
	err  error
}

type program struct {
	cache   map[string]entry
	matched map[string]bool
}

type declKey struct {
	pkg  string
	name string
}

type helper struct {
	file  *parsedFile
	decl  *ast.FuncDecl
	param string
}

type binding struct {
	path     []string
	nameable bool
}

// envRead is what a local variable holds: the literal environment variable names its value was
// read from, and the source text of each read whose name did not resolve to a literal.
type envRead struct {
	names []string
	exprs []string
}

type scan struct {
	consts  map[declKey]string
	helpers map[declKey]helper
	local   map[declKey]bool
	subs    []subtest
	comps   []computed
	skips   []skipRow
	seen    map[string]bool
}

type walkCtx struct {
	file     *parsedFile
	bindings map[string]binding
	envs     map[string]envRead
	current  binding
	inLoop   bool
	cond     ast.Expr
	visited  map[declKey]bool
	test     string
}

func parseFile(path string) (*parsedFile, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	pf := &parsedFile{fset: fset, path: path, pkg: f.Name.Name, testing: map[string]bool{}, consts: map[string]string{}}
	for _, imp := range f.Imports {
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch imp.Path.Value {
		case `"testing"`:
			switch name {
			case "":
				pf.testing["testing"] = true
			case ".":
				pf.dotT = true
			default:
				pf.testing[name] = true
			}
		case `"os"`:
			if name == "" {
				name = "os"
			}
			pf.osAlias = name
		}
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.CONST {
				pf.readConsts(d)
			}
		case *ast.FuncDecl:
			pf.funcs = append(pf.funcs, d)
		}
	}
	return pf, nil
}

func (pf *parsedFile) readConsts(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, ident := range vs.Names {
			if i >= len(vs.Values) {
				continue
			}
			lit, ok := vs.Values[i].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			if v, err := strconv.Unquote(lit.Value); err == nil {
				pf.consts[ident.Name] = v
			}
		}
	}
}

func (pf *parsedFile) isTestingT(expr ast.Expr) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch t := star.X.(type) {
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		return ok && pf.testing[id.Name] && t.Sel.Name == "T"
	case *ast.Ident:
		return pf.dotT && t.Name == "T"
	}
	return false
}

func (pf *parsedFile) tParam(ft *ast.FuncType) (string, bool) {
	if ft.Params == nil {
		return "", false
	}
	for _, field := range ft.Params.List {
		if !pf.isTestingT(field.Type) {
			continue
		}
		if len(field.Names) >= 1 && field.Names[0].Name != "_" {
			return field.Names[0].Name, true
		}
		return "", true
	}
	return "", false
}

func (pf *parsedFile) topTests() []*ast.FuncDecl {
	var out []*ast.FuncDecl
	for _, fn := range pf.funcs {
		if fn.Recv != nil || fn.Body == nil || fn.Type.Results != nil || fn.Type.TypeParams != nil {
			continue
		}
		if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
			continue
		}
		param := fn.Type.Params.List[0]
		if len(param.Names) > 1 || !pf.isTestingT(param.Type) {
			continue
		}
		if strings.HasPrefix(fn.Name.Name, "Test") {
			out = append(out, fn)
		}
	}
	return out
}

func render(fset *token.FileSet, node ast.Node) string {
	var b strings.Builder
	if err := printer.Fprint(&b, fset, node); err != nil {
		return ""
	}
	return b.String()
}

func copySet(m map[declKey]bool) map[declKey]bool {
	n := make(map[declKey]bool, len(m)+1)
	for k, v := range m {
		n[k] = v
	}
	return n
}

func copyBindings(m map[string]binding) map[string]binding {
	n := make(map[string]binding, len(m)+1)
	for k, v := range m {
		n[k] = v
	}
	return n
}

func copyEnvReads(m map[string]envRead) map[string]envRead {
	n := make(map[string]envRead, len(m)+1)
	for k, v := range m {
		n[k] = v
	}
	return n
}

func isSpace(r rune) bool {
	if r < 0x2000 {
		switch r {
		case 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680:
			return true
		}
		return false
	}
	if r <= 0x200a {
		return true
	}
	switch r {
	case 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return false
}

func rewrite(s string) string {
	b := []byte{}
	for _, r := range s {
		switch {
		case isSpace(r):
			b = append(b, '_')
		case !strconv.IsPrint(r):
			q := strconv.QuoteRune(r)
			b = append(b, q[1:len(q)-1]...)
		default:
			b = append(b, string(r)...)
		}
	}
	return string(b)
}

func fullName(test string, path []string) string {
	parts := make([]string, 0, len(path)+1)
	parts = append(parts, test)
	for _, p := range path {
		parts = append(parts, rewrite(p))
	}
	return strings.Join(parts, "/")
}

// skipName is the name the run reports for the (sub)test a binding stands for, or "" where an
// enclosing t.Run takes a computed name and the run-reported name is therefore unknown.
func skipName(test string, b binding) string {
	if !b.nameable {
		return ""
	}
	return fullName(test, b.path)
}

func (sc *scan) resolveString(expr ast.Expr, pf *parsedFile) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if v, err := strconv.Unquote(e.Value); err == nil {
				return v, true
			}
		}
	case *ast.Ident:
		if v, ok := sc.consts[declKey{pf.pkg, e.Name}]; ok {
			return v, true
		}
	}
	return "", false
}

func (sc *scan) runReceiver(call *ast.CallExpr, ctx walkCtx) (binding, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Run" || len(call.Args) == 0 {
		return binding{}, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return binding{}, false
	}
	b, bound := ctx.bindings[id.Name]
	return b, bound
}

func (sc *scan) skipReceiver(call *ast.CallExpr, ctx walkCtx) (binding, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return binding{}, false
	}
	switch sel.Sel.Name {
	case "Skip", "Skipf", "SkipNow":
	default:
		return binding{}, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return binding{}, false
	}
	b, bound := ctx.bindings[id.Name]
	return b, bound
}

// argBinding is the binding of the first bound *testing.T a call is handed. Where the call is
// handed none, it is the (sub)test the walk is inside, and the second result is false.
func argBinding(call *ast.CallExpr, ctx walkCtx) (binding, bool) {
	for _, a := range call.Args {
		id, ok := a.(*ast.Ident)
		if !ok {
			continue
		}
		if b, bound := ctx.bindings[id.Name]; bound {
			return b, true
		}
	}
	return ctx.current, false
}

func (sc *scan) isEnvCall(call *ast.CallExpr, pf *parsedFile) bool {
	if pf.osAlias == "" {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != pf.osAlias {
		return false
	}
	return sel.Sel.Name == "Getenv" || sel.Sel.Name == "LookupEnv"
}

func (sc *scan) readsEnv(nodes []ast.Expr, pf *parsedFile) bool {
	for _, a := range nodes {
		found := false
		ast.Inspect(a, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && sc.isEnvCall(c, pf) {
				found = true
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// envNames is the literal environment variable names a node reads, and the source text of each
// read whose name it could not resolve to a literal.
func (sc *scan) envNames(node ast.Node, pf *parsedFile) ([]string, []string) {
	names, exprs := []string{}, []string{}
	seenName, seenExpr := map[string]bool{}, map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || !sc.isEnvCall(c, pf) || len(c.Args) == 0 {
			return true
		}
		if name, ok := sc.resolveString(c.Args[0], pf); ok {
			if !seenName[name] {
				seenName[name] = true
				names = append(names, name)
			}
			return true
		}
		expr := render(pf.fset, c.Args[0])
		if !seenExpr[expr] {
			seenExpr[expr] = true
			exprs = append(exprs, expr)
		}
		return true
	})
	return names, exprs
}

// condEnv is envNames of a skip's condition, with the reads of each local variable it names.
func (sc *scan) condEnv(cond ast.Expr, ctx walkCtx) ([]string, []string) {
	names, exprs := sc.envNames(cond, ctx.file)
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			ast.Inspect(v.X, visit)
			return false
		case *ast.KeyValueExpr:
			// Without types, a key can be the name of a struct field.
			ast.Inspect(v.Value, visit)
			return false
		case *ast.FuncLit:
			// A parameter or a local variable of the literal can shadow a bound name.
			return false
		case *ast.Ident:
			read := ctx.envs[v.Name]
			names, exprs = union(names, read.names), union(exprs, read.exprs)
		}
		return true
	}
	ast.Inspect(cond, visit)
	return names, exprs
}

func union(into, from []string) []string {
	for _, value := range from {
		if !slices.Contains(into, value) {
			into = append(into, value)
		}
	}
	return into
}

// bindEnv is ctx after stmt, where each local variable stmt sets holds the environment reads of
// its own right-hand side. A read does not pass on through a second variable: without types, a
// trimmed copy of a value looks the same as a row count from the database the value names. An
// assignment nested in stmt may not run, so its target then holds no known read.
func (sc *scan) bindEnv(stmt ast.Stmt, ctx walkCtx) walkCtx {
	if stmt == nil {
		return ctx
	}
	before := ctx.envs
	if len(before) > 0 {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok && a.Tok != token.DEFINE {
				for _, target := range a.Lhs {
					ctx = ctx.holding(target, envRead{})
				}
			}
			return true
		})
	}
	switch s := stmt.(type) {
	case *ast.AssignStmt:
		for i, target := range s.Lhs {
			read := sc.valueEnv(s.Rhs, i, ctx.file)
			if id, ok := target.(*ast.Ident); ok && s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
				was := before[id.Name]
				read = envRead{names: union(read.names, was.names), exprs: union(read.exprs, was.exprs)}
			}
			ctx = ctx.holding(target, read)
		}
	case *ast.DeclStmt:
		gen, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return ctx
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				ctx = ctx.holding(name, sc.valueEnv(vs.Values, i, ctx.file))
			}
		}
	}
	return ctx
}

// valueEnv is the environment reads of the value that sets the i-th variable of a statement. A
// function literal reads nothing until it is called.
func (sc *scan) valueEnv(values []ast.Expr, i int, pf *parsedFile) envRead {
	if len(values) == 1 {
		i = 0
	}
	if i >= len(values) {
		return envRead{}
	}
	if _, literal := values[i].(*ast.FuncLit); literal {
		return envRead{}
	}
	names, exprs := sc.envNames(values[i], pf)
	return envRead{names: names, exprs: exprs}
}

// holding is ctx where the variable target names holds read, or nothing where read is empty.
func (ctx walkCtx) holding(target ast.Expr, read envRead) walkCtx {
	id, ok := target.(*ast.Ident)
	if !ok {
		return ctx
	}
	empty := len(read.names) == 0 && len(read.exprs) == 0
	if _, bound := ctx.envs[id.Name]; empty && !bound {
		return ctx
	}
	ctx.envs = copyEnvReads(ctx.envs)
	if empty {
		delete(ctx.envs, id.Name)
	} else {
		ctx.envs[id.Name] = read
	}
	return ctx
}

// entering is ctx inside a function literal, whose parameters and results shadow outer variables.
func (ctx walkCtx) entering(ft *ast.FuncType) walkCtx {
	for _, list := range []*ast.FieldList{ft.Params, ft.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				ctx = ctx.holding(name, envRead{})
			}
		}
	}
	return ctx
}

func (sc *scan) runBody(call *ast.CallExpr, pf *parsedFile) (*ast.FuncType, *ast.BlockStmt, *parsedFile) {
	for _, a := range call.Args[1:] {
		switch arg := a.(type) {
		case *ast.FuncLit:
			return arg.Type, arg.Body, nil
		case *ast.Ident:
			if h, ok := sc.helpers[declKey{pf.pkg, arg.Name}]; ok && h.decl.Body != nil {
				return h.decl.Type, h.decl.Body, h.file
			}
		}
	}
	return nil, nil, nil
}

func (sc *scan) descend(call *ast.CallExpr, child binding, ctx walkCtx) {
	ftype, body, file := sc.runBody(call, ctx.file)
	if body == nil {
		return
	}
	next := ctx
	next.current = child
	next.cond = nil
	if file != nil {
		next.file = file
		next.visited = copySet(ctx.visited)
		next.envs = nil
	}
	next = next.entering(ftype)
	if name, has := next.file.tParam(ftype); has && name != "" {
		next.bindings = copyBindings(ctx.bindings)
		next.bindings[name] = child
	}
	sc.walkStmts(body.List, next)
}

func (sc *scan) handleRun(call *ast.CallExpr, parent binding, ctx walkCtx) {
	line := ctx.file.fset.Position(call.Pos()).Line
	name, literal := sc.resolveString(call.Args[0], ctx.file)
	if !literal {
		if parent.nameable {
			sc.comps = append(sc.comps, computed{
				Test:       ctx.test,
				Path:       append([]string{}, parent.path...),
				Expression: render(ctx.file.fset, call.Args[0]),
				File:       ctx.file.path,
				Line:       line,
			})
		}
		sc.descend(call, binding{nameable: false}, ctx)
		return
	}
	if !parent.nameable {
		sc.descend(call, binding{nameable: false}, ctx)
		return
	}
	path := append(append([]string{}, parent.path...), name)
	sc.subs = append(sc.subs, subtest{
		Test:      ctx.test,
		Path:      path,
		Name:      fullName(ctx.test, path),
		File:      ctx.file.path,
		Line:      line,
		Ambiguous: ctx.inLoop,
	})
	sc.descend(call, binding{path: path, nameable: true}, ctx)
}

func (sc *scan) addSkip(row skipRow) {
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%s\x00%s", row.Test, row.Name, row.File, row.Line, row.Expression, row.Helper)
	if sc.seen[key] {
		return
	}
	sc.seen[key] = true
	sc.skips = append(sc.skips, row)
}

func (sc *scan) handleSkip(call *ast.CallExpr, receiver binding, ctx walkCtx) {
	expr := ""
	env, exprs := []string{}, []string{}
	if ctx.cond != nil {
		expr = render(ctx.file.fset, ctx.cond)
		env, exprs = sc.condEnv(ctx.cond, ctx)
	}
	sc.addSkip(skipRow{
		Test:                   ctx.test,
		Name:                   skipName(ctx.test, receiver),
		File:                   ctx.file.path,
		Line:                   ctx.file.fset.Position(call.Pos()).Line,
		Expression:             expr,
		Environment:            env,
		EnvironmentExpressions: exprs,
	})
}

func (sc *scan) handleEnvCandidate(call *ast.CallExpr, ctx walkCtx) {
	if !sc.readsEnv(call.Args, ctx.file) {
		return
	}
	env, exprs := sc.envNames(call, ctx.file)
	held, _ := argBinding(call, ctx)
	sc.addSkip(skipRow{
		Test:                   ctx.test,
		Name:                   skipName(ctx.test, held),
		File:                   ctx.file.path,
		Line:                   ctx.file.fset.Position(call.Pos()).Line,
		Expression:             render(ctx.file.fset, call),
		Environment:            env,
		EnvironmentExpressions: exprs,
		Helper:                 render(ctx.file.fset, call.Fun),
	})
}

func (sc *scan) callHelper(call *ast.CallExpr, ctx walkCtx) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	key := declKey{ctx.file.pkg, id.Name}
	h, known := sc.helpers[key]
	if !known || h.decl.Body == nil || ctx.visited[key] {
		return sc.local[key]
	}
	passed, found := argBinding(call, ctx)
	if !found {
		return true
	}
	next := ctx
	next.file = h.file
	next.current = passed
	next.cond = nil
	next.envs = nil
	next.visited = copySet(ctx.visited)
	next.visited[key] = true
	next.bindings = copyBindings(ctx.bindings)
	next.bindings[h.param] = passed
	sc.walkStmts(h.decl.Body.List, next)
	return true
}

func (sc *scan) walkExpr(expr ast.Expr, ctx walkCtx) {
	switch e := expr.(type) {
	case *ast.CallExpr:
		if parent, ok := sc.runReceiver(e, ctx); ok {
			sc.handleRun(e, parent, ctx)
			return
		}
		if receiver, ok := sc.skipReceiver(e, ctx); ok {
			sc.handleSkip(e, receiver, ctx)
			return
		}
		if !sc.callHelper(e, ctx) {
			sc.handleEnvCandidate(e, ctx)
		}
		for _, a := range e.Args {
			sc.walkExpr(a, ctx)
		}
	case *ast.FuncLit:
		next := ctx
		next.cond = nil
		if name, ok := ctx.file.tParam(e.Type); ok {
			next.current = binding{nameable: false}
			if name != "" {
				next.bindings = copyBindings(ctx.bindings)
				delete(next.bindings, name)
			}
		}
		next = next.entering(e.Type)
		sc.walkStmts(e.Body.List, next)
	case *ast.ParenExpr:
		sc.walkExpr(e.X, ctx)
	case *ast.BinaryExpr:
		sc.walkExpr(e.X, ctx)
		sc.walkExpr(e.Y, ctx)
	case *ast.UnaryExpr:
		sc.walkExpr(e.X, ctx)
	case *ast.StarExpr:
		sc.walkExpr(e.X, ctx)
	case *ast.IndexExpr:
		sc.walkExpr(e.X, ctx)
		sc.walkExpr(e.Index, ctx)
	case *ast.TypeAssertExpr:
		sc.walkExpr(e.X, ctx)
	case *ast.SliceExpr:
		sc.walkExpr(e.X, ctx)
	case *ast.KeyValueExpr:
		sc.walkExpr(e.Value, ctx)
	case *ast.CompositeLit:
		for _, el := range e.Elts {
			sc.walkExpr(el, ctx)
		}
	}
}

func (sc *scan) walkStmts(stmts []ast.Stmt, ctx walkCtx) {
	for _, s := range stmts {
		sc.walkStmt(s, ctx)
		ctx = sc.bindEnv(s, ctx)
	}
}

func (sc *scan) walkStmt(stmt ast.Stmt, ctx walkCtx) {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		sc.walkExpr(s.X, ctx)
	case *ast.BlockStmt:
		sc.walkStmts(s.List, ctx)
	case *ast.IfStmt:
		if s.Init != nil {
			sc.walkStmt(s.Init, ctx)
			ctx = sc.bindEnv(s.Init, ctx)
		}
		sc.walkExpr(s.Cond, ctx)
		body := ctx
		body.cond = s.Cond
		sc.walkStmts(s.Body.List, body)
		if s.Else != nil {
			sc.walkStmt(s.Else, ctx)
		}
	case *ast.ForStmt:
		if s.Init != nil {
			sc.walkStmt(s.Init, ctx)
			ctx = sc.bindEnv(s.Init, ctx)
		}
		if s.Cond != nil {
			sc.walkExpr(s.Cond, ctx)
		}
		if s.Post != nil {
			sc.walkStmt(s.Post, ctx)
		}
		body := ctx
		body.inLoop = true
		sc.walkStmts(s.Body.List, body)
	case *ast.RangeStmt:
		sc.walkExpr(s.X, ctx)
		body := ctx.holding(s.Key, envRead{}).holding(s.Value, envRead{})
		body.inLoop = true
		sc.walkStmts(s.Body.List, body)
	case *ast.AssignStmt:
		for _, r := range s.Rhs {
			sc.walkExpr(r, ctx)
		}
	case *ast.DeclStmt:
		gen, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, v := range vs.Values {
				sc.walkExpr(v, ctx)
			}
		}
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			sc.walkExpr(r, ctx)
		}
	case *ast.GoStmt:
		sc.walkExpr(s.Call, ctx)
	case *ast.DeferStmt:
		sc.walkExpr(s.Call, ctx)
	case *ast.LabeledStmt:
		sc.walkStmt(s.Stmt, ctx)
	case *ast.SwitchStmt:
		if s.Init != nil {
			sc.walkStmt(s.Init, ctx)
			ctx = sc.bindEnv(s.Init, ctx)
		}
		if s.Tag != nil {
			sc.walkExpr(s.Tag, ctx)
		}
		sc.walkStmts(s.Body.List, ctx)
	case *ast.TypeSwitchStmt:
		sc.walkStmts(s.Body.List, sc.bindEnv(s.Assign, sc.bindEnv(s.Init, ctx)))
	case *ast.SelectStmt:
		sc.walkStmts(s.Body.List, ctx)
	case *ast.CaseClause:
		for _, e := range s.List {
			sc.walkExpr(e, ctx)
		}
		sc.walkStmts(s.Body, ctx)
	case *ast.CommClause:
		sc.walkStmts(s.Body, sc.bindEnv(s.Comm, ctx))
	}
}

func markAmbiguous(subs []subtest) {
	key := func(s subtest) string {
		return s.Test + "\x00" + strings.Join(s.Path, "\x00")
	}
	count := map[string]int{}
	for _, s := range subs {
		count[key(s)]++
	}
	for i := range subs {
		if count[key(subs[i])] > 1 {
			subs[i].Ambiguous = true
		}
	}
}

func (p *program) match(req request, ctxBuild *build.Context) ([]*parsedFile, []string, []string) {
	config := req.Arch + "\x00" + strings.Join(ctxBuild.BuildTags, "\x00") + "\x00"
	files, unknown := []string{}, []string{}
	var parsedFiles []*parsedFile
	for _, file := range req.Files {
		key := config + file
		match, known := p.matched[key]
		if !known {
			m, err := ctxBuild.MatchFile(filepath.Dir(file), filepath.Base(file))
			if err != nil {
				unknown = append(unknown, file+": "+err.Error())
				p.matched[key] = false
				continue
			}
			match = m
			p.matched[key] = match
		}
		if !match {
			continue
		}
		files = append(files, file)
		cached, ok := p.cache[file]
		if !ok {
			pf, err := parseFile(file)
			cached = entry{file: pf, err: err}
			p.cache[file] = cached
		}
		if cached.err != nil {
			unknown = append(unknown, file+": "+cached.err.Error())
			continue
		}
		parsedFiles = append(parsedFiles, cached.file)
	}
	return parsedFiles, files, unknown
}

func newScan(files []*parsedFile) *scan {
	sc := &scan{
		consts:  map[declKey]string{},
		helpers: map[declKey]helper{},
		local:   map[declKey]bool{},
		subs:    []subtest{},
		comps:   []computed{},
		skips:   []skipRow{},
		seen:    map[string]bool{},
	}
	for _, pf := range files {
		for k, v := range pf.consts {
			sc.consts[declKey{pf.pkg, k}] = v
		}
		for _, fn := range pf.funcs {
			if fn.Recv != nil {
				continue
			}
			key := declKey{pf.pkg, fn.Name.Name}
			sc.local[key] = true
			name, ok := pf.tParam(fn.Type)
			if !ok || name == "" {
				continue
			}
			sc.helpers[key] = helper{file: pf, decl: fn, param: name}
		}
	}
	return sc
}

func (p *program) answerFor(req request) answer {
	ctxBuild := build.Default
	ctxBuild.GOOS, ctxBuild.GOARCH, ctxBuild.CgoEnabled = "linux", req.Arch, true
	ctxBuild.BuildTags = append(ctxBuild.BuildTags, req.Tags...)
	if req.Race {
		ctxBuild.BuildTags = append(ctxBuild.BuildTags, "race")
	}
	parsedFiles, files, unknown := p.match(req, &ctxBuild)

	sc := newScan(parsedFiles)
	for _, pf := range parsedFiles {
		for _, test := range pf.topTests() {
			ctx := walkCtx{
				file:     pf,
				bindings: map[string]binding{},
				current:  binding{path: []string{}, nameable: true},
				visited:  map[declKey]bool{},
				test:     test.Name.Name,
			}
			if names := test.Type.Params.List[0].Names; len(names) > 0 && names[0].Name != "_" {
				ctx.bindings[names[0].Name] = binding{path: []string{}, nameable: true}
			}
			sc.walkStmts(test.Body.List, ctx)
		}
	}
	markAmbiguous(sc.subs)
	if len(files) == 0 {
		unknown = append(unknown, fmt.Sprintf("%s: no file of the request matched the build context (GOOS=linux GOARCH=%s tags=[%s])",
			req.Label, req.Arch, strings.Join(ctxBuild.BuildTags, ",")))
	}
	return answer{
		Label:    req.Label,
		Files:    files,
		Subtests: sc.subs,
		Computed: sc.comps,
		Skips:    sc.skips,
		Unknown:  unknown,
	}
}

func main() {
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	d := json.NewDecoder(os.Stdin)
	e := json.NewEncoder(os.Stdout)
	for {
		var req request
		err := d.Decode(&req)
		if err == io.EOF {
			return
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "cases: %v\n", err)
			os.Exit(1)
		}
		if err := e.Encode(p.answerFor(req)); err != nil {
			fmt.Fprintf(os.Stderr, "cases: %s: %v\n", req.Label, err)
			os.Exit(1)
		}
	}
}
