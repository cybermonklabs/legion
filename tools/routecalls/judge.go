package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

type kind string

const (
	setup    kind = "setup"
	tests    kind = "tests"
	unjudged kind = "unjudged"
	named    kind = "named"
	held     kind = "helper"
)

type site struct {
	file    *testFile
	pos     token.Pos
	route   string
	version string
	kind    kind
	reason  string
	helper  string
	about   *ast.FuncDecl

	request *request
	outer   ast.Expr
	result  *value
	partial bool
	whole   ast.Stmt
	holder  *ast.Ident
	checks  []ast.Stmt
	decodes []ast.Expr
	change  *change
}

func (s *site) leave(k kind, reason string) { s.kind, s.reason = k, reason }

type walk struct {
	r       *reader
	file    *testFile
	info    *types.Info
	parents map[ast.Node]ast.Node
	sites   []*site
}

func (r *reader) judge() []*site {
	var sites []*site
	for _, file := range r.prog.files {
		w := &walk{r: r, file: file, info: file.pkg.TypesInfo, parents: map[ast.Node]ast.Node{}}
		var stack []ast.Node
		ast.Inspect(file.ast, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if len(stack) > 0 {
				w.parents[n] = stack[len(stack)-1]
			}
			stack = append(stack, n)
			return true
		})
		w.find(file.ast)
		for _, s := range w.sites {
			if s.about != nil && r.isHelper(s.about) {
				s.leave(held, "")
			}
		}
		sites = append(sites, w.sites...)
	}
	r.settle(sites)
	return sites
}

func (r *reader) isHelper(decl *ast.FuncDecl) bool {
	at := r.prog.fset.Position(decl.Pos())
	return slices.ContainsFunc(r.helpers, func(h *helper) bool { return r.prog.fset.Position(h.f.decl.Pos()) == at })
}

func (r *reader) settle(sites []*site) {
	type subject struct {
		decl  *ast.FuncDecl
		route string
	}
	tested := map[subject]bool{}
	for _, s := range sites {
		if s.kind == tests {
			tested[subject{s.about, s.route}] = true
		}
	}
	for _, s := range sites {
		if s.kind == setup && tested[subject{s.about, s.route}] {
			s.leave(tests, "the test is about this route: another request of it is a test")
		}
	}
}

func (w *walk) find(n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ImportSpec); ok && spec != nil {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok || !isString(w.info.TypeOf(expr)) {
			return true
		}
		if _, ok := expr.(*ast.ParenExpr); ok {
			return true
		}
		if name, ok := expr.(*ast.Ident); ok && w.info.Uses[name] == nil {
			return false
		}
		root := &value{expr: expr, frame: &frame{pkg: w.file.pkg}}
		parts := w.r.pieces(root)
		places := w.r.placesOf(parts)
		end := ""
		if len(places) == 0 {
			end = w.r.endOf(parts)
		}
		if len(places) == 0 && end == "" {
			return true
		}
		if !w.setsOnce(expr) {
			w.look(expr, places, end)
		}
		for _, part := range parts {
			if part.value != nil && part.value.expr != expr {
				if _, ok := part.value.expr.(*ast.Ident); !ok {
					w.find(part.value.expr)
				}
			}
		}
		return false
	})
}

func (w *walk) up(n ast.Expr) (parent ast.Node, child ast.Expr) {
	for {
		parent := w.parents[n]
		outer, ok := parent.(*ast.ParenExpr)
		if !ok {
			return parent, n
		}
		n = outer
	}
}

func (w *walk) setsOnce(expr ast.Expr) bool {
	parent, child := w.up(expr)
	var target *ast.Ident
	switch p := parent.(type) {
	case *ast.AssignStmt:
		if len(p.Lhs) == len(p.Rhs) {
			target, _ = p.Lhs[slices.Index(p.Rhs, child)].(*ast.Ident)
		}
	case *ast.ValueSpec:
		if len(p.Names) == len(p.Values) {
			target = p.Names[slices.Index(p.Values, child)]
		}
	}
	if target == nil {
		return false
	}
	object := w.info.ObjectOf(target)
	if _, ok := object.(*types.Const); ok {
		return true
	}
	return object != nil && w.r.setOnce(object, w.info) == child
}

func (w *walk) look(expr ast.Expr, places []place, end string) {
	s := &site{file: w.file, pos: expr.Pos()}
	for n := ast.Node(expr); n != nil; n = w.parents[n] {
		if decl, ok := n.(*ast.FuncDecl); ok {
			s.about = decl
		}
	}
	unsure := end != "" || slices.ContainsFunc(places, func(p place) bool { return p.unsure })
	s.version, s.route = "either", "ANY "+end
	if len(places) > 0 {
		s.route = "ANY " + places[0].route.path
		if !unsure {
			s.version = places[0].route.version()
		}
	}
	w.sites = append(w.sites, s)
	parent, child := w.up(expr)
	switch p := parent.(type) {
	case *ast.CallExpr:
		if child == p.Fun {
			break
		}
		w.request(s, expr, p, places, unsure)
		return
	case *ast.CompositeLit, *ast.KeyValueExpr:
		s.leave(unjudged, "the address stands in a table")
		return
	case *ast.ReturnStmt:
		s.leave(unjudged, "a function gives the address to its callers")
		return
	case *ast.AssignStmt, *ast.ValueSpec:
		s.leave(unjudged, "a variable that changes holds the address")
		return
	}
	s.leave(named, "")
}

func (w *walk) request(s *site, target ast.Expr, call *ast.CallExpr, places []place, unsure bool) {
	r := w.r
	got := &state{frame: &frame{pkg: w.file.pkg}}
	result, err := r.eval(call, got)
	sent := w.sentTo(got.requests, target)
	if len(sent) == 0 {
		callee := calleeOf(w.info, call)
		switch {
		case callee == nil && w.info.Types[call.Fun].IsType():
			s.leave(unjudged, "the code converts the address")
		case callee == nil || callee.Pkg() == nil:
			s.leave(unjudged, "the address goes to "+r.calledName(w.info, call))
		case !strings.Contains(callee.Pkg().Path(), ".") && !strings.HasPrefix(callee.Pkg().Path(), "net/http"):
			s.leave(named, "")
		case strings.HasPrefix(callee.Pkg().Path(), "net/http") && strings.HasPrefix(callee.Name(), "Handle"):
			s.leave(named, "")
		default:
			reason := "the address goes to " + r.calledName(w.info, call)
			if err != nil && r.sending[callee.FullName()] {
				reason += ": " + err.Error()
			}
			s.leave(unjudged, reason)
		}
		return
	}
	s.request = sent[0]
	method := s.request.method
	if method == "" {
		method = "ANY"
	}
	s.route = method + strings.TrimPrefix(s.route, "ANY")
	if at := slices.IndexFunc(places, func(p place) bool { return p.route.method == method }); at >= 0 {
		s.route = places[at].route.String()
	}
	switch {
	case unsure:
		s.leave(unjudged, "a part of the address is decided elsewhere")
		return
	case method == "ANY":
		s.leave(unjudged, "the method is decided elsewhere")
		return
	case !slices.ContainsFunc(places, func(p place) bool { return p.route.method == method }):
		w.sites = w.sites[:len(w.sites)-1]
		return
	case len(sent) > 1 || len(w.deeper(got.requests, call)) > 1:
		s.leave(unjudged, r.calledName(w.info, call)+" sends more than this request")
		return
	}
	w.climb(s, call, result, got)
}

func (w *walk) sentTo(requests []*request, target ast.Expr) []*request {
	var sent []*request
	for _, q := range requests {
		if slices.ContainsFunc(w.r.origins(q.target), func(e ast.Expr) bool { return e == target }) {
			sent = append(sent, q)
		}
	}
	return sent
}

func (r *reader) origins(v *value) []ast.Expr {
	if v == nil || v.expr == nil {
		return nil
	}
	found := []ast.Expr{ast.Unparen(v.expr)}
	if v.frame.depth == 0 {
		return found
	}
	info := v.frame.pkg.TypesInfo
	ast.Inspect(v.expr, func(n ast.Node) bool {
		if name, ok := n.(*ast.Ident); ok {
			if bound := v.frame.lookup(info.ObjectOf(name)); bound != nil && bound != v {
				found = append(found, r.origins(bound)...)
			}
		}
		return true
	})
	return found
}

func (w *walk) deeper(requests []*request, call *ast.CallExpr) []*request {
	var sent []*request
	for _, q := range requests {
		if q.call == call || q.frame.depth > 0 {
			sent = append(sent, q)
		}
	}
	return sent
}

func (w *walk) climb(s *site, call *ast.CallExpr, result *value, got *state) {
	r := w.r
	if name := s.request.sender.Header; name != "" {
		if own := r.term(s.request.args[name]); own.op != "nil" && own.name != `""` {
			s.leave(tests, "the request carries a header of the test's own: "+name)
			return
		}
	}
	s.outer, s.result, s.partial = call, result, got.partial
	for {
		parent, child := w.up(s.outer)
		above, ok := parent.(*ast.CallExpr)
		if !ok || child == above.Fun || result == nil || result.answer == nil || result.answer.decoded != nil {
			break
		}
		next := &state{frame: &frame{pkg: w.file.pkg}}
		taken, err := r.eval(above, next)
		if err != nil {
			s.leave(unjudged, err.Error())
			return
		}
		at := slices.IndexFunc(next.requests, func(q *request) bool { return q.call == s.request.call })
		if at < 0 {
			s.leave(unjudged, "the answer goes to "+r.calledName(w.info, above))
			return
		}
		s.request = next.requests[at]
		s.outer, s.result, s.partial, result = above, taken, next.partial, taken
	}
	if why := w.handedOn(s.outer); why != "" {
		s.leave(unjudged, why)
		return
	}
	s.kind = setup
	w.follow(s)
	if s.kind != setup {
		return
	}
	switch required := s.request.required; {
	case required == 0:
		s.leave(unjudged, "nothing requires its success")
	case !success(required):
		s.leave(tests, "the test requires status "+strconv.Itoa(required))
	}
}

func (w *walk) handedOn(n ast.Node) string {
	for ; n != nil; n = w.parents[n] {
		if _, ok := n.(*ast.GoStmt); ok {
			return "the request runs beside the test"
		}
		literal, ok := n.(*ast.FuncLit)
		if !ok {
			continue
		}
		parent, child := w.up(literal)
		switch p := parent.(type) {
		case *ast.CallExpr:
			if child == p.Fun || testMethod(w.info, p) == "Run" {
				continue
			}
			return "the request runs in a function that is handed to " + w.r.calledName(w.info, p)
		case *ast.AssignStmt, *ast.ValueSpec:
			if name := w.onlyCalled(p, child); name == "" {
				continue
			} else {
				return "the request runs in a function that is handed on: " + name
			}
		}
		return "the request runs in a function that is handed on"
	}
	return ""
}

func (w *walk) onlyCalled(parent ast.Node, literal ast.Expr) string {
	var target *ast.Ident
	switch p := parent.(type) {
	case *ast.AssignStmt:
		if len(p.Lhs) == len(p.Rhs) {
			target, _ = p.Lhs[slices.Index(p.Rhs, literal)].(*ast.Ident)
		}
	case *ast.ValueSpec:
		if len(p.Names) == len(p.Values) {
			target = p.Names[slices.Index(p.Values, literal)]
		}
	}
	if target == nil {
		return types.ExprString(literal.(*ast.FuncLit).Type)
	}
	for _, use := range w.r.uses[w.info.ObjectOf(target)] {
		call, ok := w.parents[use].(*ast.CallExpr)
		if !ok || call.Fun != use {
			return target.Name
		}
		if _, ok := w.parents[call].(*ast.GoStmt); ok {
			return target.Name
		}
	}
	return ""
}

func (w *walk) follow(s *site) {
	parent, child := w.up(s.outer)
	raw := s.result != nil && s.result.answer != nil && s.result.answer.decoded == nil
	decoded := s.result != nil && s.result.answer != nil && s.result.answer.decoded != nil
	if decoded {
		s.decodes = append(s.decodes, s.outer)
	}
	switch p := parent.(type) {
	case *ast.ExprStmt:
		s.whole, s.decodes = p, nil
		return
	case *ast.AssignStmt:
		if len(p.Lhs) != 1 || len(p.Rhs) != 1 {
			break
		}
		name, ok := p.Lhs[0].(*ast.Ident)
		if !ok {
			break
		}
		if name.Name == "_" {
			s.whole, s.decodes = p, nil
			return
		}
		if raw && len(w.r.sets[w.info.ObjectOf(name)]) > 1 {
			s.leave(unjudged, name.Name+" holds more than one answer")
			return
		}
		if raw {
			w.followHolder(s, name, p)
			return
		}
	case *ast.SelectorExpr:
		if raw {
			if check := w.checkOver(s, p); check != nil {
				s.whole = check
				return
			}
			s.leave(tests, looksAt(p.Sel.Name))
			return
		}
	case *ast.ReturnStmt:
		if raw {
			s.leave(unjudged, "a function gives the answer to its callers")
			return
		}
	}
	switch {
	case raw:
		s.leave(unjudged, "the answer goes into a value of the test's own")
	case decoded:
		if w.checksAnswer(s, child) {
			s.leave(tests, "the test checks what the route answered")
		}
	}
}

func (w *walk) checkOver(s *site, chosen *ast.SelectorExpr) ast.Stmt {
	n := ast.Node(chosen)
	for {
		parent := w.parents[n]
		check, ok := parent.(*ast.IfStmt)
		if ok && check.Cond == n && check.Init == nil && check.Else == nil && stops(w.info, check.Body) {
			held, status := w.r.statusCheck(check.Cond, &state{frame: &frame{pkg: w.file.pkg}})
			if held == nil {
				return nil
			}
			s.request.required = status
			return check
		}
		if _, ok := parent.(ast.Expr); !ok {
			return nil
		}
		n = parent
	}
}

func looksAt(member string) string {
	switch member {
	case "Code":
		return "the test looks at the status"
	case "Header", "HeaderMap", "Result":
		return "the test looks at the headers"
	}
	return "the test looks at the raw answer"
}

func (w *walk) followHolder(s *site, name *ast.Ident, set *ast.AssignStmt) {
	r, object := w.r, w.info.ObjectOf(name)
	s.holder = name
	holding := func() *state {
		return &state{frame: &frame{pkg: w.file.pkg, vars: map[types.Object]*value{object: {answer: &answer{request: s.request}}}}}
	}
	inside := func(n ast.Node) bool {
		return slices.ContainsFunc(s.checks, func(check ast.Stmt) bool { return check.Pos() <= n.Pos() && n.End() <= check.End() })
	}
	outer, scoped := w.parents[set].(*ast.IfStmt)
	if scoped && outer.Else != nil {
		s.leave(unjudged, "the test goes on in an else")
		return
	}
	for _, use := range r.uses[object] {
		if inside(use) {
			continue
		}
		parent, _ := w.up(use)
		switch p := parent.(type) {
		case *ast.SelectorExpr:
			check := w.conditionOf(p)
			if check == nil {
				s.leave(tests, looksAt(p.Sel.Name))
				return
			}
			held, status := r.statusCheck(check.Cond, holding())
			if held == nil {
				s.leave(tests, looksAt(p.Sel.Name))
				return
			}
			if !stops(w.info, check.Body) || check.Else != nil {
				if !success(status) {
					s.leave(tests, "the test requires status "+strconv.Itoa(status))
				} else {
					s.leave(unjudged, "the test goes on after another status")
				}
				return
			}
			if check.Init != nil && check != outer {
				s.leave(unjudged, "the check of the status does more")
				return
			}
			s.request.required = status
			s.checks = append(s.checks, check)
		case *ast.CallExpr:
			var around ast.Expr = p
			for {
				got := holding()
				result, err := r.eval(around, got)
				if err != nil {
					s.leave(unjudged, err.Error())
					return
				}
				if result.expr != nil {
					s.leave(unjudged, "the answer goes to "+r.calledName(w.info, p))
					return
				}
				above, _ := w.up(around)
				if result.answer != nil && result.answer.decoded != nil {
					s.decodes = append(s.decodes, around)
					break
				}
				if stmt, ok := above.(*ast.ExprStmt); ok {
					s.checks = append(s.checks, stmt)
					break
				}
				next, ok := above.(*ast.CallExpr)
				if !ok || result.answer == nil {
					s.leave(unjudged, "the answer goes to "+r.calledName(w.info, p))
					return
				}
				around = next
			}
		case *ast.ReturnStmt:
			s.leave(unjudged, "a function gives the answer to its callers")
			return
		default:
			s.leave(unjudged, "the answer goes into a value of the test's own")
			return
		}
	}
	if scoped {
		if len(s.checks) != 1 || s.checks[0] != ast.Stmt(outer) || len(s.decodes) > 0 {
			s.leave(unjudged, "the answer is used inside one statement")
			return
		}
		s.whole, s.holder, s.checks = outer, nil, nil
		return
	}
	s.whole = set
	for _, decode := range s.decodes {
		if success(s.request.required) && w.checksAnswer(s, decode) {
			s.leave(tests, "the test checks what the route answered")
			return
		}
	}
}

func (w *walk) conditionOf(n ast.Node) *ast.IfStmt {
	for {
		parent := w.parents[n]
		if check, ok := parent.(*ast.IfStmt); ok && check.Cond == n {
			return check
		}
		if _, ok := parent.(ast.Expr); !ok {
			return nil
		}
		n = parent
	}
}

func (w *walk) checksAnswer(s *site, decoded ast.Expr) bool {
	if s.about == nil {
		return false
	}
	of := map[types.Object]bool{}
	direct := ast.Node(decoded)
	var ours func(ast.Node) (holds, alone bool)
	ours = func(part ast.Node) (holds, alone bool) {
		alone = true
		ast.Inspect(part, func(n ast.Node) bool {
			if n == direct {
				holds = true
				return false
			}
			switch n := n.(type) {
			case *ast.Ident:
				object, ok := w.info.Uses[n].(*types.Var)
				switch {
				case !ok || object.IsField():
				case of[object]:
					holds = true
				case object.Pos() <= s.pos || part.Pos() <= object.Pos() && object.Pos() <= part.End():
				default:
					set := w.r.setOnce(object, w.info)
					if set == nil {
						alone = false
						break
					}
					_, stated := ours(set)
					alone = alone && stated
				}
			case *ast.CallExpr:
				for _, arg := range n.Args {
					alone = alone && !asksElsewhere(w.info.TypeOf(arg))
				}
			}
			return true
		})
		return holds, alone
	}
	add := func(target ast.Expr) bool {
		name, ok := target.(*ast.Ident)
		if !ok || name.Name == "_" {
			return false
		}
		object := w.info.ObjectOf(name)
		if object == nil || of[object] {
			return false
		}
		of[object] = true
		return true
	}
	for grown := true; grown; {
		grown = false
		ast.Inspect(s.about, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, by := range n.Rhs {
					if holds, alone := ours(by); holds && alone && len(n.Lhs) == len(n.Rhs) {
						grown = add(n.Lhs[i]) || grown
					}
				}
			case *ast.RangeStmt:
				if holds, alone := ours(n.X); holds && alone {
					for _, target := range []ast.Expr{n.Key, n.Value} {
						if target != nil {
							grown = add(target) || grown
						}
					}
				}
			}
			return true
		})
	}
	checked := false
	ast.Inspect(s.about, func(n ast.Node) bool {
		check, ok := n.(*ast.IfStmt)
		if !ok || checked {
			return !checked
		}
		if holds, alone := ours(check.Cond); holds && alone && fails(w.info, check.Body) {
			checked = true
		}
		return !checked
	})
	return checked
}
