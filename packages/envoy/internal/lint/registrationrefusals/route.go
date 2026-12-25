package registrationrefusals

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	routeConstant = "subscribeRoute"
	refusalWriter = "registrationRefusals"
	remedy        = "write the refusal through a method of registrationRefusals, which counts it under its cause"
)

type hop struct {
	fn      *types.Func
	at      token.Pos
	handing bool
}

type write struct {
	at   token.Pos
	in   *types.Func
	what string
}

type finding struct {
	at      token.Pos
	message string
}

type mount struct {
	name    string
	path    string
	method  bool
	handler ast.Expr
}

type definition struct {
	expr  ast.Expr
	index int
}

const ranged = -2

type parameter struct {
	fn    *types.Func
	index int
}

type walk struct {
	pass       *analysis.Pass
	route      string
	refusals   *types.TypeName
	http       *types.Package
	writerType types.Type
	writer     *types.Interface
	handler    *types.Interface

	callees    map[*ast.Ident]bool
	decls      map[*types.Func]*ast.FuncDecl
	defs       map[types.Object][]definition
	unread     map[types.Object]bool
	fields     map[*types.Var][]ast.Expr
	parameters map[*types.Var]parameter
	calls      map[*types.Func][]*ast.CallExpr
	values     map[*types.Func]bool
	writers    map[types.Object]bool
	results    map[*types.Func]map[int]bool

	reached  map[*types.Func]hop
	callers  map[*types.Func][]hop
	hops     map[hop]map[*types.Func]bool
	queue    []*types.Func
	pending  []ast.Expr
	walked   map[ast.Expr]bool
	current  *types.Func
	counted  int
	writes   []write
	findings []finding
}

func checkRoute(pass *analysis.Pass, files []*ast.File) {
	routeName, _ := pass.Pkg.Scope().Lookup(routeConstant).(*types.Const)
	if routeName == nil || routeName.Val().Kind() != constant.String {
		report.Absence(pass, token.NoPos, "the listener declares no string constant %s, so the rule has no registration route to read", routeConstant)
		return
	}
	refusals := typeNamed(pass, refusalWriter)
	if refusals == nil {
		report.Absence(pass, token.NoPos, "the listener declares no type %s, so the rule has no registration refusal writer to read", refusalWriter)
		return
	}
	http := netHTTP(pass)
	if http == nil {
		report.Absence(pass, token.NoPos, "the listener imports no net/http, so the rule reads no route")
		return
	}
	w := &walk{
		pass:       pass,
		route:      constant.StringVal(routeName.Val()),
		refusals:   refusals,
		http:       http,
		writerType: http.Scope().Lookup("ResponseWriter").Type(),
		writer:     http.Scope().Lookup("ResponseWriter").Type().Underlying().(*types.Interface),
		handler:    http.Scope().Lookup("Handler").Type().Underlying().(*types.Interface),
		callees:    map[*ast.Ident]bool{},
		decls:      map[*types.Func]*ast.FuncDecl{},
		defs:       map[types.Object][]definition{},
		unread:     map[types.Object]bool{},
		fields:     map[*types.Var][]ast.Expr{},
		parameters: map[*types.Var]parameter{},
		calls:      map[*types.Func][]*ast.CallExpr{},
		values:     map[*types.Func]bool{},
		writers:    map[types.Object]bool{},
		results:    map[*types.Func]map[int]bool{},
	}
	for _, file := range files {
		w.index(file)
	}
	var fixed []finding
	mounts := w.mounts(files, &fixed)
	routeMounted := slices.ContainsFunc(mounts, func(m mount) bool { return m.path == w.route })

	for handed := -1; handed != len(w.writers); {
		w.flow()
		handed = len(w.writers)
		w.reached, w.callers, w.hops, w.queue = map[*types.Func]hop{}, map[*types.Func][]hop{}, map[hop]map[*types.Func]bool{}, nil
		w.pending, w.walked = nil, map[ast.Expr]bool{}
		w.counted, w.writes, w.findings = 0, nil, nil
		for _, m := range mounts {
			w.current = nil
			w.walk(m.handler)
			if at, why := w.resolve(m.handler, map[ast.Node]bool{}); why != "" {
				w.report(at, "the handler of %s, which can serve the registration route (POST %s), is %s: serve the route through code of the package", m.name, w.route, why)
			}
		}
		for len(w.queue) > 0 || len(w.pending) > 0 {
			for len(w.queue) > 0 {
				w.current, w.queue = w.queue[0], w.queue[1:]
				w.walk(w.decls[w.current].Body)
			}
			pending := w.pending
			w.pending = nil
			for _, expr := range pending {
				if _, inReached := w.reached[w.enclosing(expr)]; inReached || w.walked[expr] {
					continue
				}
				w.walked[expr] = true
				w.current = nil
				w.walk(expr)
			}
		}
		w.current = nil
	}

	all := slices.Concat(fixed, w.findings, w.writeFindings())
	if !routeMounted {
		all = append(all, finding{message: fmt.Sprintf("no Handle or HandleFunc of the listener serves POST %s with a pattern the rule reads, so the rule reads no handler of the route", w.route)})
	} else if w.counted == 0 {
		all = append(all, finding{at: refusals.Pos(), message: fmt.Sprintf("the code of the registration route (POST %s) makes no call of a method of %s, so the rule reads none of its refusals", w.route, refusalWriter)})
	}
	all = append(all, w.middleware()...)
	reported := map[token.Pos]bool{}
	for _, f := range all {
		if f.at.IsValid() && reported[f.at] {
			continue
		}
		reported[f.at] = true
		report.Absence(pass, f.at, "%s", f.message)
	}
}

func (w *walk) middleware() []finding {
	var missing []finding
	gate := typeNamed(w.pass, "startingGate")
	var ahead *types.Func
	if gate != nil {
		found, _, _ := types.LookupFieldOrMethod(types.NewPointer(gate.Type()), false, w.pass.Pkg, "ahead")
		ahead, _ = found.(*types.Func)
	}
	auth, _ := w.pass.Pkg.Scope().Lookup("apiAuth").(*types.Func)
	for _, required := range []struct {
		name string
		fn   *types.Func
	}{{"apiAuth", auth}, {"startingGate.ahead", ahead}} {
		if required.fn == nil {
			missing = append(missing, finding{message: fmt.Sprintf("the listener declares no %s, the /v1/ middleware the walk of the registration route must reach", required.name)})
			continue
		}
		if _, reached := w.reached[required.fn]; !reached {
			missing = append(missing, finding{at: required.fn.Pos(), message: fmt.Sprintf("%s, the /v1/ middleware, is not on the walk of the registration route (POST %s), so the refusals it writes there go unread: serve the route through it", required.name, w.route)})
		}
	}
	return missing
}

func (w *walk) report(at token.Pos, format string, args ...any) {
	w.findings = append(w.findings, finding{at: at, message: fmt.Sprintf(format, args...)})
}

func (w *walk) wrote(at token.Pos, format string, args ...any) {
	w.writes = append(w.writes, write{at: at, in: w.current, what: fmt.Sprintf(format, args...)})
}

func (w *walk) index(file *ast.File) {
	info := w.pass.TypesInfo
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id := calleeIdent(call.Fun); id != nil {
				w.callees[id] = true
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			fn, ok := info.Defs[n.Name].(*types.Func)
			if !ok {
				break
			}
			if n.Body != nil {
				w.decls[fn] = n
			}
			params := fn.Signature().Params()
			for i := range params.Len() {
				w.parameters[params.At(i)] = parameter{fn: fn, index: i}
			}
		case *ast.CallExpr:
			if fn, ok := callee(info, n.Fun).(*types.Func); ok && fn.Pkg() == w.pass.Pkg {
				w.calls[fn.Origin()] = append(w.calls[fn.Origin()], n)
			}
		case *ast.Ident:
			if fn, ok := info.Uses[n].(*types.Func); ok && fn.Pkg() == w.pass.Pkg && !w.callees[n] {
				w.values[fn.Origin()] = true
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if obj := w.object(n.X); obj != nil {
					w.unread[obj] = true
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				obj := info.Defs[name]
				switch {
				case obj == nil:
				case len(n.Values) == len(n.Names):
					w.defs[obj] = append(w.defs[obj], definition{expr: n.Values[i], index: -1})
				case len(n.Values) == 1:
					w.defs[obj] = append(w.defs[obj], definition{expr: n.Values[0], index: i})
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				obj := w.object(lhs)
				if obj == nil {
					continue
				}
				switch {
				case n.Tok != token.ASSIGN && n.Tok != token.DEFINE:
					w.unread[obj] = true
				case len(n.Lhs) == len(n.Rhs):
					w.assign(obj, definition{expr: n.Rhs[i], index: -1})
				default:
					w.assign(obj, definition{expr: n.Rhs[0], index: i})
				}
			}
		case *ast.RangeStmt:
			for _, lhs := range []ast.Expr{n.Key, n.Value} {
				if obj := w.object(lhs); obj != nil {
					w.assign(obj, definition{expr: n.X, index: ranged})
				}
			}
		case *ast.CompositeLit:
			w.literalFields(n)
		}
		return true
	})
}

func (w *walk) object(expr ast.Expr) types.Object {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if obj := w.pass.TypesInfo.Defs[e]; obj != nil {
			return obj
		}
		return w.pass.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		if field, ok := w.pass.TypesInfo.Uses[e.Sel].(*types.Var); ok && field.IsField() {
			return field.Origin()
		}
	}
	return nil
}

func (w *walk) assign(obj types.Object, def definition) {
	if field, ok := obj.(*types.Var); ok && field.IsField() {
		if def.index != -1 {
			w.unread[field] = true
			return
		}
		w.fields[field] = append(w.fields[field], def.expr)
		return
	}
	w.defs[obj] = append(w.defs[obj], def)
}

func (w *walk) literalFields(lit *ast.CompositeLit) {
	t := w.pass.TypesInfo.TypeOf(lit)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	written := map[*types.Var]ast.Expr{}
	for i, elt := range lit.Elts {
		if pair, keyed := elt.(*ast.KeyValueExpr); keyed {
			if key, ok := pair.Key.(*ast.Ident); ok {
				if field, ok := w.pass.TypesInfo.Uses[key].(*types.Var); ok {
					written[field.Origin()] = pair.Value
				}
			}
			continue
		}
		if i < fields.NumFields() {
			written[fields.Field(i).Origin()] = elt
		}
	}
	for i := range fields.NumFields() {
		field := fields.Field(i).Origin()
		if field.Pkg() == w.pass.Pkg {
			w.fields[field] = append(w.fields[field], written[field])
		}
	}
}

func (w *walk) mounts(files []*ast.File, fixed *[]finding) []mount {
	info := w.pass.TypesInfo
	type group struct {
		mux  any
		host string
	}
	best := map[group]int{}
	var mounts, roots []mount
	root := func(handler ast.Expr) {
		roots = append(roots, mount{name: "the server at " + w.position(handler.Pos()), handler: handler})
	}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if fn, ok := info.Uses[n].(*types.Func); ok && w.registration(fn) && !w.callees[n] {
					*fixed = append(*fixed, finding{at: n.Pos(), message: fmt.Sprintf("%s taken as a value registers routes the rule cannot read: call it with a constant pattern", types.ExprString(n))})
				}
				return true
			case *ast.CompositeLit:
				if w.isServer(info.TypeOf(n)) {
					for _, elt := range n.Elts {
						if pair, ok := elt.(*ast.KeyValueExpr); ok && types.ExprString(pair.Key) == "Handler" {
							root(pair.Value)
						}
					}
				}
				return true
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handler" && w.isServer(info.TypeOf(sel.X)) && len(n.Lhs) == len(n.Rhs) {
						root(n.Rhs[i])
					}
				}
				return true
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, ok := callee(info, call.Fun).(*types.Func)
			if !ok {
				return true
			}
			if at, serves := serverHandlerArg[fn.Name()]; serves && fn.Pkg() == w.http && fn.Signature().Recv() == nil && at < len(call.Args) {
				root(call.Args[at])
				return true
			}
			if !w.registration(fn) {
				return true
			}
			if len(call.Args) != 2 {
				*fixed = append(*fixed, finding{at: call.Pos(), message: fmt.Sprintf("%s registers a route in a form the rule cannot read: call it on its mux with a pattern and a handler", types.ExprString(call.Fun))})
				return true
			}
			var mux any = "http.DefaultServeMux"
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && fn.Signature().Recv() != nil {
				mux = call
				if v, ok := w.object(sel.X).(*types.Var); ok && !v.IsField() && !w.unread[v] && len(w.defs[v]) <= 1 {
					mux = v
				}
			}
			patterns, why := w.patterns(call.Args[0])
			if why != "" {
				*fixed = append(*fixed, finding{at: call.Args[0].Pos(), message: fmt.Sprintf("the route pattern %s is %s, so the rule cannot tell whether it serves the registration route (POST %s): register each route with a constant pattern", types.ExprString(call.Args[0]), why, w.route)})
				return true
			}
			for _, pattern := range patterns {
				host, path, method, serves, wild := w.serves(pattern)
				if wild {
					*fixed = append(*fixed, finding{at: call.Args[0].Pos(), message: fmt.Sprintf("the route pattern %q holds a wildcard that can serve the registration route (POST %s), and the rule does not rank wildcards against the route's other patterns: serve the route by its literal path", pattern, w.route)})
					continue
				}
				if !serves {
					continue
				}
				candidate := mount{name: strconv.Quote(pattern), path: path, method: method, handler: call.Args[1]}
				at, known := best[group{mux, host}]
				switch {
				case !known:
					best[group{mux, host}] = len(mounts)
					mounts = append(mounts, candidate)
				case cmp.Or(cmp.Compare(len(path), len(mounts[at].path)), compareBool(method, mounts[at].method)) > 0:
					mounts[at] = candidate
				}
			}
			return true
		})
	}
	return append(mounts, roots...)
}

var serverHandlerArg = map[string]int{"ListenAndServe": 1, "ListenAndServeTLS": 3, "Serve": 1, "ServeTLS": 1}

func (w *walk) isServer(t types.Type) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() == w.http && named.Obj().Name() == "Server"
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func (w *walk) registration(fn *types.Func) bool {
	if fn.Pkg() != w.http || (fn.Name() != "Handle" && fn.Name() != "HandleFunc") {
		return false
	}
	recv := fn.Signature().Recv()
	return recv == nil || w.isMux(recv.Type())
}

func (w *walk) isMux(t types.Type) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() == w.http && named.Obj().Name() == "ServeMux"
}

func (w *walk) patterns(expr ast.Expr) ([]string, string) {
	if value, ok := w.constantString(expr); ok {
		return []string{value}, ""
	}
	field, ok := w.object(expr).(*types.Var)
	if !ok || !field.IsField() || field.Pkg() != w.pass.Pkg {
		return nil, "no constant"
	}
	if w.unread[field] {
		return nil, fmt.Sprintf("a field, %s, written where the rule cannot read it", field.Name())
	}
	var patterns []string
	for _, written := range w.fields[field] {
		if written == nil {
			patterns = append(patterns, "")
			continue
		}
		value, ok := w.constantString(written)
		if !ok {
			return nil, fmt.Sprintf("a field, %s, written with %s, which is no constant", field.Name(), types.ExprString(written))
		}
		patterns = append(patterns, value)
	}
	return patterns, ""
}

func (w *walk) serves(pattern string) (host, path string, method, serves, wild bool) {
	if verb, rest, found := strings.Cut(pattern, " "); found {
		if verb != "POST" {
			return "", "", false, false, false
		}
		method, pattern = true, strings.TrimLeft(rest, " \t")
	}
	host, path, found := strings.Cut(pattern, "/")
	if !found {
		return "", "", false, false, false
	}
	path = "/" + path
	if strings.Contains(path, "{") {
		return host, path, method, false, wildcardMatches(path, w.route)
	}
	return host, path, method, path == w.route || (strings.HasSuffix(path, "/") && strings.HasPrefix(w.route, path)), false
}

func wildcardMatches(pattern, path string) bool {
	segments, parts := strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(path, "/"), "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "...}") {
			return true
		}
		if segment == "{$}" {
			return i == len(parts)
		}
		if i >= len(parts) {
			return false
		}
		if !strings.Contains(segment, "{") && segment != parts[i] {
			return false
		}
	}
	return len(segments) == len(parts) || strings.HasSuffix(pattern, "/")
}

func (w *walk) constantString(expr ast.Expr) (string, bool) {
	value := w.pass.TypesInfo.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

func (w *walk) flow() {
	for changed := true; changed; {
		changed = false
		for obj, defs := range w.defs {
			if w.writers[obj] {
				continue
			}
			if slices.ContainsFunc(defs, w.writerDefinition) {
				w.writers[obj], changed = true, true
			}
		}
		for fn, decl := range w.decls {
			results := fn.Signature().Results()
			returns(decl.Body, func(ret *ast.ReturnStmt) {
				for i := range results.Len() {
					if w.results[fn][i] {
						continue
					}
					var writes bool
					switch {
					case len(ret.Results) == results.Len():
						writes = w.isWriter(ret.Results[i])
					case len(ret.Results) == 1:
						writes = w.writerDefinition(definition{expr: ret.Results[0], index: i})
					case len(ret.Results) == 0:
						writes = w.writerTyped(results.At(i).Type()) || w.writers[results.At(i)]
					}
					if writes {
						if w.results[fn] == nil {
							w.results[fn] = map[int]bool{}
						}
						w.results[fn][i], changed = true, true
					}
				}
			})
		}
	}
}

func returns(body *ast.BlockStmt, each func(*ast.ReturnStmt)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			each(n)
		}
		return true
	})
}

func (w *walk) writerDefinition(def definition) bool {
	switch def.index {
	case -1:
		return w.isWriter(def.expr)
	case ranged:
		return false
	}
	switch e := ast.Unparen(def.expr).(type) {
	case *ast.CallExpr:
		if fn, ok := callee(w.pass.TypesInfo, e.Fun).(*types.Func); ok && fn.Pkg() == w.pass.Pkg {
			return w.results[fn.Origin()][def.index]
		}
	case *ast.TypeAssertExpr:
		return def.index == 0 && w.isWriter(e.X)
	}
	return false
}

func (w *walk) isWriter(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	info := w.pass.TypesInfo
	if w.writerTyped(info.TypeOf(expr)) {
		return true
	}
	switch e := expr.(type) {
	case *ast.Ident:
		return w.writers[info.Uses[e]]
	case *ast.SelectorExpr:
		return w.writers[w.object(e)]
	case *ast.TypeAssertExpr:
		return w.isWriter(e.X)
	case *ast.UnaryExpr:
		return e.Op == token.AND && w.isWriter(e.X)
	case *ast.StarExpr:
		return w.isWriter(e.X)
	case *ast.CallExpr:
		if info.Types[e.Fun].IsType() && len(e.Args) == 1 {
			return w.isWriter(e.Args[0])
		}
		if fn, ok := callee(info, e.Fun).(*types.Func); ok && fn.Pkg() == w.pass.Pkg {
			return w.results[fn.Origin()][0]
		}
	}
	return false
}

func (w *walk) writerTyped(t types.Type) bool {
	switch t.(type) {
	case nil, *types.Tuple, *types.Basic:
		return false
	}
	if types.Implements(t, w.writer) {
		return true
	}
	if _, isPointer := t.Underlying().(*types.Pointer); isPointer || types.IsInterface(t) {
		return false
	}
	return types.Implements(types.NewPointer(t), w.writer)
}

func (w *walk) isHandler(t types.Type) bool {
	switch t.(type) {
	case nil, *types.Tuple, *types.Basic:
		return false
	}
	if sig, ok := t.Underlying().(*types.Signature); ok {
		params := sig.Params()
		return sig.Results().Len() == 0 && params.Len() == 2 && types.Identical(params.At(0).Type(), w.writerType) && w.isRequest(params.At(1).Type())
	}
	return types.Implements(t, w.handler) || (!types.IsInterface(t) && types.Implements(types.NewPointer(t), w.handler))
}

func (w *walk) isRequest(t types.Type) bool {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() == w.http && named.Obj().Name() == "Request"
}

func (w *walk) refusalWriter(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj() == w.refusals
}

func abstract(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	return recv != nil && types.IsInterface(recv.Type())
}

func (w *walk) reach(fn *types.Func, at token.Pos, handing bool) {
	fn = fn.Origin()
	if fn.Pkg() != w.pass.Pkg || w.refusalWriter(fn) || abstract(fn) {
		return
	}
	h := hop{fn: w.current, at: at, handing: handing}
	if w.hops[h][fn] {
		return
	}
	if w.hops[h] == nil {
		w.hops[h] = map[*types.Func]bool{}
	}
	w.hops[h][fn] = true
	w.callers[fn] = append(w.callers[fn], h)
	if _, seen := w.reached[fn]; seen {
		return
	}
	w.reached[fn] = h
	if w.decls[fn] != nil {
		w.queue = append(w.queue, fn)
	}
}

func (w *walk) serveHTTPOf(t types.Type, at token.Pos) {
	if t == nil || types.IsInterface(t) {
		return
	}
	found, _, _ := types.LookupFieldOrMethod(t, true, w.pass.Pkg, "ServeHTTP")
	if method, ok := found.(*types.Func); ok && method.Pkg() == w.pass.Pkg {
		w.reach(method, at, false)
	}
}

func (w *walk) walk(node ast.Node) {
	switch n := node.(type) {
	case *ast.BlockStmt:
		w.block(n.List)
		return
	case *ast.CaseClause:
		for _, expr := range n.List {
			w.walk(expr)
		}
		w.block(n.Body)
		return
	case *ast.CommClause:
		if n.Comm != nil {
			w.walk(n.Comm)
		}
		w.block(n.Body)
		return
	case *ast.IfStmt:
		if n.Init != nil {
			w.walk(n.Init)
		}
		if held, known := w.onRoute(n.Cond, nil, 0); !known || held {
			w.walk(n.Cond)
			w.walk(n.Body)
		}
		if n.Else != nil {
			w.walk(n.Else)
		}
		return
	case *ast.CallExpr:
		w.call(n)
		return
	case *ast.Ident:
		switch obj := w.pass.TypesInfo.Uses[n].(type) {
		case *types.Func:
			w.reach(obj, n.Pos(), false)
		case *types.Var:
			w.serveHTTPOf(obj.Type(), n.Pos())
		}
		return
	case *ast.SelectorExpr:
		if w.writerMethod(n) {
			w.wrote(n.Pos(), "%s (a method of the writer other than Header, taken as a method value)", types.ExprString(n))
		}
		w.walk(n.X)
		w.walk(n.Sel)
		return
	case *ast.CompositeLit:
		w.composite(n)
		return
	case *ast.AssignStmt:
		w.assignment(n)
	case *ast.SendStmt:
		if w.isWriter(n.Value) {
			w.wrote(n.Value.Pos(), "the writer sent on a channel (where the rule cannot follow it)")
		}
	}
	ast.Inspect(node, func(child ast.Node) bool {
		if child == node {
			return true
		}
		if child != nil {
			w.walk(child)
		}
		return false
	})
}

func (w *walk) composite(lit *ast.CompositeLit) {
	t := w.pass.TypesInfo.TypeOf(lit)
	w.serveHTTPOf(t, lit.Pos())
	container := ""
	if !w.writerTyped(t) {
		switch t.Underlying().(type) {
		case *types.Struct:
			container = "a struct field"
		case *types.Map:
			container = "a map"
		default:
			container = "a slice or array"
		}
	}
	_, isMap := t.Underlying().(*types.Map)
	for _, elt := range lit.Elts {
		values := []ast.Expr{elt}
		if pair, ok := elt.(*ast.KeyValueExpr); ok {
			values = []ast.Expr{pair.Value}
			if isMap {
				values = append(values, pair.Key)
			}
		}
		for _, value := range values {
			if container != "" && w.isWriter(value) {
				w.wrote(value.Pos(), "the writer stored into %s (where the rule cannot follow it)", container)
			}
			w.walk(value)
		}
	}
}

func (w *walk) assignment(n *ast.AssignStmt) {
	for i, lhs := range n.Lhs {
		def := definition{expr: n.Rhs[0], index: i}
		if len(n.Lhs) == len(n.Rhs) {
			def = definition{expr: n.Rhs[i], index: -1}
		}
		if !w.writerDefinition(def) {
			continue
		}
		var into string
		switch l := ast.Unparen(lhs).(type) {
		case *ast.Ident:
			if obj := w.object(l); obj != nil && obj.Parent() == w.pass.Pkg.Scope() {
				into = "a package variable"
			}
		case *ast.IndexExpr:
			into = "a slice or map"
			if _, isMap := w.pass.TypesInfo.TypeOf(l.X).Underlying().(*types.Map); isMap {
				into = "a map"
			}
		case *ast.SelectorExpr:
			into = "a struct field"
		default:
			into = "a value through a pointer"
		}
		if into != "" {
			w.wrote(lhs.Pos(), "the writer stored into %s (where the rule cannot follow it)", into)
		}
	}
}

func (w *walk) block(list []ast.Stmt) {
	for _, stmt := range list {
		w.walk(stmt)
		if w.counts(stmt) {
			return
		}
	}
}

func (w *walk) counts(stmt ast.Stmt) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := ast.Unparen(expr.X).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, ok := callee(w.pass.TypesInfo, call.Fun).(*types.Func)
	return ok && fn.Name() == "count" && w.refusalWriter(fn)
}

func callee(info *types.Info, fun ast.Expr) types.Object {
	if id := calleeIdent(fun); id != nil {
		return info.Uses[id]
	}
	return nil
}

func calleeIdent(fun ast.Expr) *ast.Ident {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return fun
	case *ast.SelectorExpr:
		return fun.Sel
	case *ast.IndexExpr:
		return calleeIdent(fun.X)
	case *ast.IndexListExpr:
		return calleeIdent(fun.X)
	}
	return nil
}

func (w *walk) call(call *ast.CallExpr) {
	info := w.pass.TypesInfo
	fun := ast.Unparen(call.Fun)
	if info.Types[fun].IsType() {
		for _, arg := range call.Args {
			w.walk(arg)
		}
		return
	}
	var recv ast.Expr
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodVal {
			recv = sel.X
		}
	}
	if recv != nil {
		w.walk(recv)
	}
	for _, arg := range call.Args {
		w.walk(arg)
	}
	obj := callee(info, fun)
	if builtin, ok := obj.(*types.Builtin); ok {
		if builtin.Name() == "append" && len(call.Args) > 1 {
			for _, arg := range call.Args[1:] {
				if w.isWriter(arg) {
					w.wrote(arg.Pos(), "the writer stored into a slice (where the rule cannot follow it)")
				}
			}
		}
		return
	}
	fn, isFunc := obj.(*types.Func)
	if isFunc && w.refusalWriter(fn) {
		w.counted++
		return
	}
	hands := slices.ContainsFunc(call.Args, w.isWriter)
	if hands && slices.ContainsFunc(call.Args, w.success) {
		return
	}
	hands = hands || (recv != nil && w.isWriter(recv))
	if !isFunc {
		w.walk(fun)
		if hands {
			w.funcValue(call, fun)
		}
		return
	}
	fn = fn.Origin()
	switch {
	case fn.Pkg() == w.pass.Pkg && !abstract(fn):
		w.reach(fn, call.Pos(), hands)
	case fn.Name() == "ServeHTTP" && recv != nil:
		if w.isMux(fn.Signature().Recv().Type()) {
			return
		}
		if at, why := w.resolve(recv, map[ast.Node]bool{}); why != "" {
			w.wrote(call.Pos(), "%s handed the writer (%s, at %s)", types.ExprString(fun), why, w.position(at))
		}
	case recv != nil && w.isWriter(recv):
		if fn.Name() != "Header" {
			w.wrote(call.Pos(), "%s (a method of the writer other than Header)", types.ExprString(fun))
		}
	default:
		if fn.Pkg() != w.pass.Pkg && !w.registration(fn) {
			for _, arg := range call.Args {
				if w.isHandler(info.TypeOf(arg)) {
					w.report(call.Pos(), "%s is handed %s, a handler of the registration route (POST %s), and code of another package can write an answer of its own there, around the registration refusal writer: serve the route through code of the package",
						types.ExprString(fun), types.ExprString(arg), w.route)
					break
				}
			}
		}
		if !hands || (fn.Pkg() == w.http && fn.Name() == "MaxBytesReader") {
			return
		}
		what := "code of another package"
		if abstract(fn) {
			what = "an interface method"
		}
		w.wrote(call.Pos(), "%s handed the writer (%s)", types.ExprString(fun), what)
	}
}

func (w *walk) success(arg ast.Expr) bool {
	sel, ok := ast.Unparen(arg).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	status, ok := w.pass.TypesInfo.Uses[sel.Sel].(*types.Const)
	if !ok || status.Pkg() != w.http {
		return false
	}
	code, exact := constant.Int64Val(status.Val())
	return exact && code >= 200 && code < 300
}

func (w *walk) writerMethod(sel *ast.SelectorExpr) bool {
	if sel.Sel.Name == "Header" || !w.isWriter(sel.X) {
		return false
	}
	method, ok := w.pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	return ok && (method.Pkg() != w.pass.Pkg || abstract(method))
}

type funcValue struct {
	fn   *types.Func
	typ  *ast.FuncType
	body *ast.BlockStmt
}

func (w *walk) funcValue(call *ast.CallExpr, fun ast.Expr) {
	held, followed := w.funcs(fun, map[ast.Expr]bool{})
	if !followed {
		w.wrote(call.Pos(), "%s handed the writer (a function value the rule cannot resolve to functions of the package)", types.ExprString(fun))
		return
	}
	for _, value := range held {
		w.hand(value.typ, call.Args)
		if value.fn != nil {
			w.reach(value.fn, call.Pos(), true)
		}
	}
}

func (w *walk) funcs(fun ast.Expr, seen map[ast.Expr]bool) ([]funcValue, bool) {
	fun = ast.Unparen(fun)
	if seen[fun] {
		return nil, true
	}
	seen[fun] = true
	info := w.pass.TypesInfo
	switch e := fun.(type) {
	case *ast.FuncLit:
		return []funcValue{{typ: e.Type, body: e.Body}}, true
	case *ast.CallExpr:
		if info.Types[e.Fun].IsType() && len(e.Args) == 1 {
			return w.funcs(e.Args[0], seen)
		}
		called, followed := w.funcs(e.Fun, seen)
		var held []funcValue
		for _, fn := range called {
			ast.Inspect(fn.body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					if len(n.Results) != 1 {
						followed = false
						return false
					}
					returned, ok := w.funcs(n.Results[0], seen)
					held, followed = append(held, returned...), followed && ok
				}
				return true
			})
		}
		return held, followed
	}
	switch obj := callee(info, fun).(type) {
	case *types.Func:
		obj = obj.Origin()
		decl := w.decls[obj]
		if obj.Pkg() != w.pass.Pkg || abstract(obj) || decl == nil {
			return nil, false
		}
		return []funcValue{{fn: obj, typ: decl.Type, body: decl.Body}}, true
	case *types.Var:
		if obj.Kind() != types.LocalVar || w.unread[obj] || len(w.defs[obj]) == 0 {
			return nil, false
		}
		var held []funcValue
		followed := true
		for _, def := range w.defs[obj] {
			if def.index != -1 {
				return nil, false
			}
			defined, ok := w.funcs(def.expr, seen)
			held, followed = append(held, defined...), followed && ok
		}
		return held, followed
	case *types.Nil:
		return nil, true
	}
	return nil, false
}

func (w *walk) hand(typ *ast.FuncType, args []ast.Expr) {
	var params []*ast.Ident
	for _, field := range typ.Params.List {
		if len(field.Names) == 0 {
			params = append(params, nil)
		}
		params = append(params, field.Names...)
	}
	for i, arg := range args {
		if i < len(params) && params[i] != nil && w.isWriter(arg) {
			if param := w.pass.TypesInfo.Defs[params[i]]; param != nil {
				w.writers[param] = true
			}
		}
	}
}

func (w *walk) resolve(expr ast.Expr, seen map[ast.Node]bool) (token.Pos, string) {
	expr = ast.Unparen(expr)
	if seen[expr] {
		return token.NoPos, ""
	}
	seen[expr] = true
	info := w.pass.TypesInfo
	t := info.TypeOf(expr)
	if id, ok := expr.(*ast.Ident); ok {
		if _, isNil := info.Uses[id].(*types.Nil); isNil {
			return token.NoPos, ""
		}
	}
	if t == nil {
		return expr.Pos(), fmt.Sprintf("%s, an expression with no type", types.ExprString(expr))
	}
	_, isFunc := t.Underlying().(*types.Signature)
	if !isFunc && !types.IsInterface(t) {
		found, _, _ := types.LookupFieldOrMethod(t, true, w.pass.Pkg, "ServeHTTP")
		method, _ := found.(*types.Func)
		switch {
		case method == nil:
			return expr.Pos(), fmt.Sprintf("%s, a value with no ServeHTTP", types.ExprString(expr))
		case w.isMux(t):
			return token.NoPos, ""
		case method.Pkg() == w.pass.Pkg && w.decls[method.Origin()] != nil:
			w.reach(method, expr.Pos(), false)
			return token.NoPos, ""
		}
		return expr.Pos(), fmt.Sprintf("%s, whose ServeHTTP (%s) is code of another package", types.ExprString(expr), method.FullName())
	}
	switch e := expr.(type) {
	case *ast.FuncLit:
		return token.NoPos, ""
	case *ast.Ident:
		if fn, ok := info.Uses[e].(*types.Func); ok {
			return w.resolveFunc(fn, expr)
		}
		return w.resolveObject(info.Uses[e], expr, seen)
	case *ast.SelectorExpr:
		switch obj := info.Uses[e.Sel].(type) {
		case *types.Func:
			return w.resolveFunc(obj, expr)
		case *types.Var:
			if !obj.IsField() {
				break
			}
			field := obj.Origin()
			if w.unread[field] {
				return expr.Pos(), fmt.Sprintf("%s, a field written where the rule cannot read it", types.ExprString(expr))
			}
			for _, written := range w.fields[field] {
				if written == nil {
					continue
				}
				w.pending = append(w.pending, written)
				if at, why := w.resolve(written, seen); why != "" {
					return at, why
				}
			}
			return token.NoPos, ""
		}
	case *ast.CallExpr:
		if info.Types[e.Fun].IsType() && len(e.Args) == 1 {
			return w.resolve(e.Args[0], seen)
		}
		fn, ok := callee(info, e.Fun).(*types.Func)
		if !ok {
			return expr.Pos(), fmt.Sprintf("%s, a handler made by a function value the rule cannot resolve", types.ExprString(expr))
		}
		fn = fn.Origin()
		if fn.Pkg() != w.pass.Pkg {
			return expr.Pos(), fmt.Sprintf("%s, a handler made by %s, code of another package, which can write an answer of its own", types.ExprString(expr), fn.FullName())
		}
		if abstract(fn) || w.decls[fn] == nil {
			return expr.Pos(), fmt.Sprintf("%s, a handler made by %s, whose code the rule cannot read", types.ExprString(expr), fn.Name())
		}
		w.reach(fn, expr.Pos(), false)
		return w.returned(fn, 0, expr, seen)
	}
	return expr.Pos(), fmt.Sprintf("%s, a handler the rule cannot resolve to code of the package", types.ExprString(expr))
}

func (w *walk) resolveFunc(fn *types.Func, at ast.Expr) (token.Pos, string) {
	fn = fn.Origin()
	if fn.Pkg() != w.pass.Pkg || abstract(fn) || w.decls[fn] == nil {
		return at.Pos(), fmt.Sprintf("%s, a function the rule cannot read as code of the package", types.ExprString(at))
	}
	w.reach(fn, at.Pos(), false)
	return token.NoPos, ""
}

func (w *walk) enclosing(expr ast.Expr) *types.Func {
	for fn, decl := range w.decls {
		if decl.Body.Pos() <= expr.Pos() && expr.End() <= decl.Body.End() {
			return fn
		}
	}
	return nil
}

func (w *walk) returned(fn *types.Func, index int, at ast.Expr, seen map[ast.Node]bool) (token.Pos, string) {
	results := fn.Signature().Results()
	pos, why := token.NoPos, ""
	returns(w.decls[fn].Body, func(ret *ast.ReturnStmt) {
		if why != "" {
			return
		}
		switch {
		case len(ret.Results) == results.Len():
			pos, why = w.resolve(ret.Results[index], seen)
		case len(ret.Results) == 0:
			pos, why = w.resolveObject(results.At(index), at, seen)
		default:
			call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr)
			var inner *types.Func
			if ok {
				inner, _ = callee(w.pass.TypesInfo, call.Fun).(*types.Func)
			}
			if inner == nil || inner.Pkg() != w.pass.Pkg || w.decls[inner.Origin()] == nil {
				pos, why = ret.Pos(), fmt.Sprintf("%s, a handler returned by %s through a call the rule cannot read", types.ExprString(at), fn.Name())
				return
			}
			if seen[call] {
				return
			}
			seen[call] = true
			pos, why = w.returned(inner.Origin(), index, at, seen)
		}
	})
	return pos, why
}

func (w *walk) resolveObject(obj types.Object, at ast.Expr, seen map[ast.Node]bool) (token.Pos, string) {
	v, ok := obj.(*types.Var)
	if !ok {
		return at.Pos(), fmt.Sprintf("%s, a handler the rule cannot resolve to code of the package", types.ExprString(at))
	}
	if w.unread[v] {
		return at.Pos(), fmt.Sprintf("%s, a value whose address is taken or that is written where the rule cannot read it", types.ExprString(at))
	}
	if param, ok := w.parameters[v]; ok {
		if w.values[param.fn] {
			return at.Pos(), fmt.Sprintf("%s, a parameter of %s, which the package uses as a function value, so the rule cannot read what is handed to it", types.ExprString(at), param.fn.Name())
		}
		if sig := param.fn.Signature(); sig.Variadic() && param.index == sig.Params().Len()-1 {
			return at.Pos(), fmt.Sprintf("%s, a variadic parameter of %s", types.ExprString(at), param.fn.Name())
		}
		for _, call := range w.calls[param.fn] {
			if param.index >= len(call.Args) {
				return call.Pos(), fmt.Sprintf("%s, a parameter of %s that the call at %s fills from a multi-value call", types.ExprString(at), param.fn.Name(), w.position(call.Pos()))
			}
			w.pending = append(w.pending, call.Args[param.index])
			if pos, why := w.resolve(call.Args[param.index], seen); why != "" {
				return pos, why
			}
		}
		return token.NoPos, ""
	}
	defs := w.defs[v]
	if len(defs) == 0 {
		return at.Pos(), fmt.Sprintf("%s, a value with no definition the rule reads", types.ExprString(at))
	}
	for _, def := range defs {
		switch def.index {
		case -1:
			w.pending = append(w.pending, def.expr)
			if pos, why := w.resolve(def.expr, seen); why != "" {
				return pos, why
			}
			continue
		case ranged:
			return def.expr.Pos(), fmt.Sprintf("%s, a value of a range over %s, which the rule cannot read", types.ExprString(at), types.ExprString(def.expr))
		}
		call, ok := ast.Unparen(def.expr).(*ast.CallExpr)
		if !ok {
			return def.expr.Pos(), fmt.Sprintf("%s, a value of %s, which the rule cannot read", types.ExprString(at), types.ExprString(def.expr))
		}
		fn, isFunc := callee(w.pass.TypesInfo, call.Fun).(*types.Func)
		if !isFunc || fn.Pkg() != w.pass.Pkg || w.decls[fn.Origin()] == nil {
			return def.expr.Pos(), fmt.Sprintf("%s, a result of %s, code the rule cannot read", types.ExprString(at), types.ExprString(call.Fun))
		}
		if pos, why := w.returned(fn.Origin(), def.index, at, seen); why != "" {
			return pos, why
		}
	}
	return token.NoPos, ""
}

type routeValue struct {
	path    bool
	request bool
}

func (w *walk) onRoute(cond ast.Expr, bound map[types.Object]routeValue, depth int) (held, known bool) {
	switch e := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			held, known = w.onRoute(e.X, bound, depth)
			return !held, known
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			x, xKnown := w.onRoute(e.X, bound, depth)
			y, yKnown := w.onRoute(e.Y, bound, depth)
			decides := e.Op == token.LOR
			if (xKnown && x == decides) || (yKnown && y == decides) {
				return decides, true
			}
			return x, xKnown && yKnown
		case token.EQL, token.NEQ:
			literal, isLiteral := w.constantString(e.Y)
			other := e.X
			if !isLiteral {
				literal, isLiteral = w.constantString(e.X)
				other = e.Y
			}
			if isLiteral && w.value(other, bound).path {
				return (literal == w.route) == (e.Op == token.EQL), true
			}
		}
	case *ast.CallExpr:
		fn, ok := callee(w.pass.TypesInfo, e.Fun).(*types.Func)
		if !ok || depth > 3 {
			return false, false
		}
		decl := w.decls[fn]
		if decl == nil || decl.Recv != nil || len(decl.Body.List) != 1 {
			return false, false
		}
		ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return false, false
		}
		params := map[types.Object]routeValue{}
		i := 0
		for _, field := range decl.Type.Params.List {
			for _, name := range field.Names {
				if i < len(e.Args) {
					params[w.pass.TypesInfo.Defs[name]] = w.value(e.Args[i], bound)
				}
				i++
			}
		}
		return w.onRoute(ret.Results[0], params, depth+1)
	}
	return false, false
}

func (w *walk) value(expr ast.Expr, bound map[types.Object]routeValue) routeValue {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		obj := w.pass.TypesInfo.Uses[e]
		if v, ok := bound[obj]; ok {
			return v
		}
		return routeValue{request: obj != nil && w.isRequest(obj.Type())}
	case *ast.SelectorExpr:
		if url, ok := ast.Unparen(e.X).(*ast.SelectorExpr); ok && e.Sel.Name == "Path" && url.Sel.Name == "URL" {
			return routeValue{path: w.value(url.X, bound).request}
		}
	}
	return routeValue{}
}

func (w *walk) position(at token.Pos) string {
	p := w.pass.Fset.Position(at)
	return filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
}

func (w *walk) name(fn *types.Func) string {
	return strings.ReplaceAll(fn.FullName(), w.pass.Pkg.Path()+".", "")
}

func (w *walk) chain(fn *types.Func) string {
	var hops []string
	for seen := map[*types.Func]bool{}; fn != nil && !seen[fn]; fn = w.reached[fn].fn {
		seen[fn] = true
		hops = append(hops, fmt.Sprintf("%s (%s)", w.name(fn), w.position(w.reached[fn].at)))
	}
	if len(hops) == 0 {
		return "the handler of its mount"
	}
	slices.Reverse(hops)
	return strings.Join(hops, " → ")
}

func (w *walk) entered(fn *types.Func) bool {
	return slices.ContainsFunc(w.callers[fn], func(h hop) bool { return !h.handing })
}

type site struct {
	hop
	enters *types.Func
}

func (w *walk) sites(in *types.Func) []site {
	if in == nil || w.entered(in) {
		return nil
	}
	var found []site
	seen := map[*types.Func]bool{in: true}
	for queue := []*types.Func{in}; len(queue) > 0; queue = queue[1:] {
		fn := queue[0]
		for _, h := range w.callers[fn] {
			if h.fn == nil || w.entered(h.fn) {
				found = append(found, site{hop: h, enters: fn})
				continue
			}
			if !seen[h.fn] {
				seen[h.fn] = true
				queue = append(queue, h.fn)
			}
		}
	}
	return found
}

func (w *walk) writeFindings() []finding {
	var findings []finding
	type handed struct {
		site
		writes []string
	}
	var order []token.Pos
	bySite := map[token.Pos]*handed{}
	for _, wr := range w.writes {
		sites := w.sites(wr.in)
		if len(sites) == 0 {
			findings = append(findings, finding{at: wr.at, message: fmt.Sprintf("%s can write an answer of the registration route (POST %s) around the registration refusal writer; the route reaches it through %s: %s",
				wr.what, w.route, w.chain(wr.in), remedy)})
			continue
		}
		for _, s := range sites {
			if bySite[s.at] == nil {
				bySite[s.at] = &handed{site: s}
				order = append(order, s.at)
			}
			if written := fmt.Sprintf("%s at %s", wr.what, w.position(wr.at)); !slices.Contains(bySite[s.at].writes, written) {
				bySite[s.at].writes = append(bySite[s.at].writes, written)
			}
		}
	}
	for _, at := range order {
		h := bySite[at]
		findings = append(findings, finding{at: at, message: fmt.Sprintf("%s is handed the writer here and can write an answer of the registration route (POST %s) around the registration refusal writer: %s; the route reaches this call through %s: %s",
			w.name(h.enters), w.route, strings.Join(h.writes, "; "), w.chain(h.fn), remedy)})
	}
	return findings
}
