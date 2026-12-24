package capabilitycensus

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const (
	allResults = ^uint64(0)
	wholeValue = "*"
)

var requestDerivations = []string{"net/http.Request.WithContext", "net/http.Request.Clone"}

type contextScan struct {
	r           *run
	table       Census
	routes      []routeHandler
	handlers    map[*node]bool
	rowLiterals [][]*node
	parents     map[*node]map[ast.Node]ast.Node
	met         map[SiteKey]bool
}

type routeHandler struct {
	name    string
	handler *node
}

type contextFollow struct {
	*contextScan
	subject, setter string
	allowed         map[*node]bool
	results         map[contextSeed]uint64
	running         map[contextSeed]bool
	faults          []finding
}

type contextSeed struct {
	fn      *node
	v       *types.Var
	fields  string
	expr    ast.Expr
	results uint64
	up      bool
}

type contextBody struct {
	f       *contextFollow
	root    *node
	info    *types.Info
	parents map[ast.Node]ast.Node
	vars    map[*types.Var]string
	done    map[ast.Expr]string
	queue   []contextUse
	results uint64
	returns []*ast.ReturnStmt
}

type contextUse struct {
	expr    ast.Expr
	results uint64
	fields  string
}

func (r *run) scopedSetterFaults(table Census) []finding {
	c := r.c
	stores := c.readParamStores()
	keys := slices.SortedFunc(maps.Keys(stores), func(x, y paramKey) int {
		return cmp.Or(strings.Compare(x.fn.name, y.fn.name), cmp.Compare(x.param, y.param))
	})
	scan := &contextScan{r: r, table: table, handlers: map[*node]bool{}, parents: map[*node]map[ast.Node]ast.Node{}, met: map[SiteKey]bool{}}
	declared := map[*routes.Declaration]*node{}
	for _, each := range c.read.Declared {
		if each.Handler != nil {
			declared[each.Declaration] = c.nodeOf(each.Handler)
		}
	}
	for _, route := range c.read.Table.Routes() {
		if handler := declared[route.Declaration]; handler != nil {
			scan.routes = append(scan.routes, routeHandler{name: route.Name(), handler: handler})
			scan.handlers[handler] = true
		}
	}
	var onPath map[*node]bool
	var admitting map[string]bool
	var faults []finding
	for _, key := range keys {
		at := slices.IndexFunc(stores[key], c.scopedContextKey)
		if at < 0 {
			continue
		}
		if onPath == nil {
			onPath, admitting = c.requestPath(), c.admittingRoutes()
		}
		entry := c.scopedOwner(stores[key][at])
		for _, each := range c.callersOf(key.fn) {
			fault := finding{check: checkStop, subject: entry}
			switch {
			case each.fn.api && each.call.expr != nil:
				fault.at = each.call.expr.Pos()
			case each.fn.fn != nil && each.call.site != nil:
				fault.site = each.fn.fn.Package.Site(each.call.site.Call.At)
			}
			outlives := "a context " + key.fn.function() + " stores a value under it on can outlive the run that makes it here, "
			switch {
			case !onPath[each.fn]:
				fault.message = "it stores a value under it in " + each.fn.function() + ", which no route's handler or route layer reaches on its " +
					"request path, so the value can reach requests whose own path never stores it, and Census.RequestScoped names it a key only a " +
					"request's own path stores under: store it on a route's request path, or take the entry off"
			case !each.fn.api || each.call.expr == nil || each.fn.body == nil:
				fault.message = outlives + "in " + each.fn.function() + ", whose code the census follows a context through only in package api"
			case !derivedContext(c.pass.TypesInfo.TypeOf(each.call.expr)):
				fault.message = outlives + "in " + each.fn.function() + ", which keeps no context of the call's result the census can follow"
			default:
				follow := &contextFollow{contextScan: scan, subject: entry, setter: key.fn.function(), allowed: scan.installingHandlers(each.fn, admitting),
					results: map[contextSeed]uint64{}, running: map[contextSeed]bool{}}
				follow.follow(contextSeed{fn: each.fn, expr: each.call.expr, results: allResults, up: true})
				faults = append(faults, follow.faults...)
				continue
			}
			faults = append(faults, fault)
		}
	}
	return append(faults, r.scopedContextEntryFaults(table.ScopedContexts, scan.met)...)
}

func (s *contextScan) installingHandlers(origin *node, admitting map[string]bool) map[*node]bool {
	layered := s.r.layers != nil && s.r.layers.visited[origin]
	allowed := map[*node]bool{}
	for _, each := range s.routes {
		if !layered || admitting[each.name] {
			allowed[each.handler] = true
		}
	}
	return allowed
}

func (s *contextScan) innerLayers(owner *node) []*node {
	rows := s.layerLiterals()
	outer := slices.IndexFunc(rows, func(literals []*node) bool { return slices.Contains(literals, owner) })
	var inner []*node
	for _, literals := range rows[outer+1:] {
		for _, literal := range literals {
			if !slices.Contains(inner, literal) {
				inner = append(inner, literal)
			}
		}
	}
	return inner
}

func (s *contextScan) layerLiterals() [][]*node {
	if s.rowLiterals != nil {
		return s.rowLiterals
	}
	s.rowLiterals = [][]*node{}
	for _, row := range s.r.c.layerTable.rows {
		var literals []*node
		seen := map[*node]bool{}
		queue := []*node{row.named["wrap"]}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			if n == nil || seen[n] || !n.api {
				continue
			}
			seen[n] = true
			if n.lit != nil && handlerShaped(s.r.c.pass.TypesInfo.TypeOf(n.lit)) {
				literals = append(literals, n)
			}
			for _, c := range n.calls {
				queue = append(queue, c.walk...)
			}
			queue = append(queue, n.literals...)
		}
		s.rowLiterals = append(s.rowLiterals, literals)
	}
	return s.rowLiterals
}

func (r *run) scopedContextEntryFaults(entries map[SiteKey]CarryEntry, met map[SiteKey]bool) []finding {
	c := r.c
	if c.code == nil {
		c.code = newBuiltCode(c.prog)
	}
	var faults []finding
	for _, key := range slices.SortedFunc(maps.Keys(entries), compareSites) {
		named := c.named[key.Function]
		site := fmt.Sprintf("ScopedContexts at its site %q #%d", key.Form, key.Ordinal)
		switch {
		case len(named) == 0:
			faults = append(faults, c.staleAt(key.Function, checkStop, "Census."+site+" names it, and the program holds no such function: point the "+
				"entry at the function whose own body holds the place, or take it out"))
		case !met[key]:
			faults = append(faults, c.findingAt(named[0], checkStop, "the entry of Census."+site+" names no place where a context a scoped setter "+
				"answers leaves its run as the census follows it: take the entry out"))
		default:
			if fault, stale := r.pinFault(c.code, checkStop, site, key.Function, named, entries[key].Code); stale {
				faults = append(faults, fault)
			}
		}
	}
	return faults
}

func (c *checker) requestPath() map[*node]bool {
	path := map[*node]bool{}
	var queue []*node
	visit := func(n *node) {
		if n != nil && !path[n] {
			path[n] = true
			queue = append(queue, n)
		}
	}
	for _, declared := range c.read.Declared {
		if declared.Handler != nil {
			visit(c.nodeOf(declared.Handler))
		}
	}
	visit(c.apiNode(routeLayersName))
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, each := range n.calls {
			if each.goes {
				continue
			}
			for _, fn := range each.walk {
				visit(fn)
			}
			for _, passed := range each.startup {
				for _, fn := range passed.fns {
					visit(fn)
				}
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	return path
}

func (f *contextFollow) follow(seed contextSeed) (uint64, bool) {
	if got, ok := f.results[seed]; ok {
		return got, true
	}
	if f.running[seed] {
		return 0, false
	}
	f.running[seed] = true
	b := &contextBody{f: f, root: seed.fn, info: f.r.c.pass.TypesInfo, parents: f.parentsOf(seed.fn), vars: map[*types.Var]string{},
		done: map[ast.Expr]string{}}
	if seed.v != nil {
		b.taint(seed.v, seed.fields)
	}
	if seed.expr != nil {
		b.push(seed.expr, seed.results, wholeValue)
	}
	for len(b.queue) > 0 {
		next := b.queue[0]
		b.queue = b.queue[1:]
		b.use(next)
	}
	results := b.results | b.namedResults()
	f.results[seed] = results
	delete(f.running, seed)
	if seed.up && results != 0 {
		b.returnUp(results)
	}
	return results, true
}

func (s *contextScan) parentsOf(n *node) map[ast.Node]ast.Node {
	if held, ok := s.parents[n]; ok {
		return held
	}
	held := program.ParentsIn(n.body)
	s.parents[n] = held
	return held
}

func (b *contextBody) push(e ast.Expr, results uint64, fields string) {
	had := b.done[e]
	if e == nil || results == 0 || fields == "" || had != "" && unionFields(had, fields) == had {
		return
	}
	b.done[e] = unionFields(had, fields)
	b.queue = append(b.queue, contextUse{expr: e, results: results, fields: b.done[e]})
}

func (b *contextBody) taint(v *types.Var, fields string) {
	had := b.vars[v]
	if v == nil || v.Name() == "_" || fields == "" || had != "" && unionFields(had, fields) == had {
		return
	}
	b.vars[v] = unionFields(had, fields)
	ast.Inspect(b.root.body, func(visited ast.Node) bool {
		ident, ok := visited.(*ast.Ident)
		if !ok || b.info.Uses[ident] != v {
			return true
		}
		b.push(ident, allResults, b.vars[v])
		for at := b.parents[ident]; at != nil; at = b.parents[at] {
			if lit, ok := at.(*ast.FuncLit); ok && (v.Pos() < lit.Pos() || v.Pos() >= lit.End()) {
				b.push(lit, allResults, wholeValue)
			}
		}
		return true
	})
}

func unionFields(had, more string) string {
	switch {
	case had == wholeValue || more == wholeValue:
		return wholeValue
	case had == "":
		return more
	case more == "":
		return had
	}
	return strings.Join(slices.Compact(slices.Sorted(slices.Values(append(strings.Split(had, ","), strings.Split(more, ",")...)))), ",")
}

func (b *contextBody) local(v *types.Var) bool {
	return v != nil && !packageLevel(v) && !v.IsField() && v.Pos() >= b.root.at && v.Pos() < b.root.body.End()
}

func (b *contextBody) use(item contextUse) {
	if goes := b.underGo(item.expr); goes != nil {
		b.leave(goes, "go "+b.f.callForm(goes.Call), "given to a go statement")
		return
	}
	var child ast.Expr = item.expr
	parent := b.parents[child]
	for {
		paren, ok := parent.(*ast.ParenExpr)
		if !ok {
			break
		}
		child, parent = paren, b.parents[paren]
	}
	switch p := parent.(type) {
	case *ast.SelectorExpr:
		b.selected(p, item.fields)
	case *ast.CallExpr:
		if child == p.Fun {
			b.push(p, b.resultsWhere(p, carriesContext), wholeValue)
			return
		}
		b.handoff(p, slices.Index(p.Args, child), item.fields)
	case *ast.KeyValueExpr:
		if literal, ok := b.parents[p].(*ast.CompositeLit); ok {
			b.push(literal, allResults, b.element(literal, p))
		}
	case *ast.CompositeLit:
		b.push(p, allResults, b.element(p, child))
	case *ast.StarExpr, *ast.TypeAssertExpr:
		b.push(parent.(ast.Expr), allResults, item.fields)
	case *ast.UnaryExpr:
		if p.Op == token.AND || p.Op == token.ARROW {
			b.push(p, allResults, item.fields)
		}
	case *ast.SliceExpr:
		if child == p.X {
			b.push(p, allResults, item.fields)
		}
	case *ast.IndexExpr:
		if child == p.X {
			if carriesContext(b.info.TypeOf(p)) {
				b.push(p, allResults, wholeValue)
			}
			return
		}
		if assign, ok := b.parents[p].(*ast.AssignStmt); ok && slices.Contains(assign.Lhs, ast.Expr(p)) && !b.keeps(p, wholeValue) {
			b.leave(assign, types.ExprString(p)+" =", "kept as a key of "+types.ExprString(p.X))
		}
	case *ast.AssignStmt:
		b.assigned(p, child, item)
	case *ast.ValueSpec:
		b.declared(p, child, item)
	case *ast.ReturnStmt:
		b.returned(p, child, item.results)
	case *ast.SendStmt:
		if child == p.Value {
			b.leave(p, types.ExprString(p.Chan)+" <-", "sent on "+types.ExprString(p.Chan))
		}
	case *ast.RangeStmt:
		if child == p.X {
			b.ranged(p)
		}
	case *ast.BinaryExpr, *ast.ExprStmt, *ast.DeferStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.IncDecStmt:
	default:
		form := b.f.placeForms(parent)[0]
		b.leave(parent, form, "kept in "+form+", which the census does not follow")
	}
}

func (b *contextBody) underGo(e ast.Node) *ast.GoStmt {
	for at := b.parents[e]; at != nil; at = b.parents[at] {
		if goes, ok := at.(*ast.GoStmt); ok {
			return goes
		}
	}
	return nil
}

func (b *contextBody) selected(p *ast.SelectorExpr, fields string) {
	selection := b.info.Selections[p]
	if selection == nil {
		return
	}
	switch selection.Kind() {
	case types.MethodVal:
		parent := b.parents[p]
		for {
			paren, ok := parent.(*ast.ParenExpr)
			if !ok {
				break
			}
			parent = b.parents[paren]
		}
		if call, ok := parent.(*ast.CallExpr); ok && ast.Unparen(call.Fun) == p {
			b.handoff(call, -1, fields)
			return
		}
		c := b.f.r.c
		if fn, ok := selection.Obj().(*types.Func); ok && !interfaceMethod(fn) && fn.Pkg() != nil && fn.Pkg().Path() == c.pass.Pkg.Path() {
			if method := c.nodeOf(fn); method != nil && method.api && method.body != nil && method.object != nil {
				b.f.follow(contextSeed{fn: method, v: method.object.Signature().Recv(), fields: fields})
				b.push(p, allResults, wholeValue)
				return
			}
		}
		b.leave(p, types.ExprString(p), "bound into the method value "+types.ExprString(p)+", which the census does not follow")
	case types.FieldVal:
		switch {
		case fields != wholeValue:
			if slices.Contains(strings.Split(fields, ","), topField(selection)) {
				b.push(p, allResults, wholeValue)
			}
		case namedKey(selection.Recv()) != "net/http.Request" && carriesContext(selection.Type()):
			b.push(p, allResults, wholeValue)
		}
	}
}

func topField(selection *types.Selection) string {
	receiver := selection.Recv()
	if pointer, ok := receiver.Underlying().(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	if structure, ok := receiver.Underlying().(*types.Struct); ok && len(selection.Index()) > 0 {
		return structure.Field(selection.Index()[0]).Name()
	}
	return selection.Obj().Name()
}

func (b *contextBody) element(literal *ast.CompositeLit, element ast.Expr) string {
	structure, ok := b.info.TypeOf(literal).Underlying().(*types.Struct)
	if !ok {
		return wholeValue
	}
	if pair, ok := element.(*ast.KeyValueExpr); ok {
		if key, ok := pair.Key.(*ast.Ident); ok {
			return key.Name
		}
		return wholeValue
	}
	if at := slices.Index(literal.Elts, element); at >= 0 && at < structure.NumFields() {
		return structure.Field(at).Name()
	}
	return wholeValue
}

func (b *contextBody) assigned(p *ast.AssignStmt, child ast.Expr, item contextUse) {
	if slices.Contains(p.Lhs, child) {
		return
	}
	if typeSwitch, ok := b.parents[p].(*ast.TypeSwitchStmt); ok && typeSwitch.Assign == p {
		for _, clause := range typeSwitch.Body.List {
			if variable, ok := b.info.Implicits[clause].(*types.Var); ok {
				b.taint(variable, item.fields)
			}
		}
		return
	}
	at := slices.Index(p.Rhs, child)
	if at < 0 {
		return
	}
	targets := []ast.Expr{p.Lhs[min(at, len(p.Lhs)-1)]}
	if len(p.Lhs) != len(p.Rhs) {
		targets = nil
		for index, lhs := range p.Lhs {
			if index < 64 && item.results&(1<<index) != 0 {
				targets = append(targets, lhs)
			}
		}
	}
	for _, target := range targets {
		if !b.keeps(target, item.fields) {
			b.leave(p, types.ExprString(target)+" =", "assigned to "+types.ExprString(target))
		}
	}
}

func (b *contextBody) keeps(target ast.Expr, fields string) bool {
	target = ast.Unparen(target)
	if ident, ok := target.(*ast.Ident); ok && ident.Name == "_" {
		return true
	}
	if root, step := b.localRoot(target); root != nil {
		if step == "" {
			step = fields
		}
		b.taint(root, step)
		return true
	}
	selector, ok := target.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	named := namedOf(b.info.TypeOf(selector.X))
	if named == nil || named.Obj().Pkg() == nil {
		return false
	}
	_, scoped := b.f.r.c.requestScopedTypes[named.Obj().Pkg().Name()+"."+named.Obj().Name()]
	return scoped
}

func (b *contextBody) localRoot(e ast.Expr) (*types.Var, string) {
	step := ""
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			variable, _ := b.info.ObjectOf(x).(*types.Var)
			if b.local(variable) {
				return variable, step
			}
			return nil, ""
		case *ast.SelectorExpr:
			selection := b.info.Selections[x]
			if selection == nil || selection.Kind() != types.FieldVal || selection.Indirect() {
				return nil, ""
			}
			step, e = topField(selection), x.X
		case *ast.IndexExpr:
			if _, array := b.info.TypeOf(x.X).Underlying().(*types.Array); !array {
				return nil, ""
			}
			step, e = wholeValue, x.X
		default:
			return nil, ""
		}
	}
}

func (b *contextBody) declared(p *ast.ValueSpec, child ast.Expr, item contextUse) {
	at := slices.Index(p.Values, child)
	if at < 0 {
		return
	}
	names := []*ast.Ident{p.Names[min(at, len(p.Names)-1)]}
	if len(p.Names) != len(p.Values) {
		names = nil
		for index, name := range p.Names {
			if index < 64 && item.results&(1<<index) != 0 {
				names = append(names, name)
			}
		}
	}
	for _, name := range names {
		if variable, ok := b.info.Defs[name].(*types.Var); ok {
			b.taint(variable, item.fields)
		}
	}
}

func (b *contextBody) ranged(p *ast.RangeStmt) {
	for _, each := range []ast.Expr{p.Key, p.Value} {
		if each == nil || !carriesContext(b.info.TypeOf(each)) {
			continue
		}
		if ident, ok := each.(*ast.Ident); ok && p.Tok == token.DEFINE {
			if variable, ok := b.info.Defs[ident].(*types.Var); ok {
				b.taint(variable, wholeValue)
			}
			continue
		}
		if !b.keeps(each, wholeValue) {
			b.leave(p, types.ExprString(each)+" =", "assigned to "+types.ExprString(each))
		}
	}
}

func (b *contextBody) returned(p *ast.ReturnStmt, child ast.Expr, results uint64) {
	if b.ownerOf(p) != b.root {
		return
	}
	if len(p.Results) == 1 && b.signature().Results().Len() > 1 {
		b.results |= results
	} else if at := slices.Index(p.Results, child); at >= 0 && at < 64 {
		b.results |= 1 << at
	}
	b.returns = append(b.returns, p)
}

func (b *contextBody) signature() *types.Signature {
	if b.root.object != nil {
		return b.root.object.Signature()
	}
	signature, _ := b.info.TypeOf(b.root.lit).(*types.Signature)
	return signature
}

func (b *contextBody) namedResults() uint64 {
	var results uint64
	signature := b.signature()
	for index := range min(signature.Results().Len(), 64) {
		if b.vars[signature.Results().At(index)] != "" {
			results |= 1 << index
		}
	}
	return results
}

func (b *contextBody) returnUp(results uint64) {
	var place ast.Node = b.root.body
	if len(b.returns) > 0 {
		place = b.returns[0]
	}
	c := b.f.r.c
	switch {
	case b.root.literal():
		b.leave(place, "return", "returned by a function literal, whose callers the census does not list")
		return
	case c.takenAsValue(b.root):
		b.leave(place, "return", "returned by "+b.root.name+", which the program takes as a value, so the census cannot list the calls that receive it")
		return
	}
	for _, each := range c.callersOf(b.root) {
		if !each.fn.api || each.fn.body == nil || each.call.expr == nil {
			b.leave(place, "return", "returned to "+each.fn.function()+", whose code the census follows a context through only in package api")
			continue
		}
		b.f.follow(contextSeed{fn: each.fn, expr: each.call.expr, results: results, up: true})
	}
}

func (b *contextBody) handoff(call *ast.CallExpr, index int, fields string) {
	c := b.f.r.c
	if value, ok := b.info.Types[call.Fun]; ok && value.IsType() {
		b.push(call, allResults, fields)
		return
	}
	if ident, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if builtin, ok := b.info.Uses[ident].(*types.Builtin); ok {
			b.builtin(call, builtin.Name(), index)
			return
		}
	}
	owner := b.ownerOf(call)
	form := b.f.callForm(call)
	fn := c.calledFunc(call)
	switch {
	case fn == nil:
		b.funcValue(owner, call, index, fields, form)
	case fn.FullName() == "context.WithoutCancel":
		b.leave(call, form, "copied by context.WithoutCancel, whose copy keeps its values past the run's end")
		b.push(call, b.resultsWhere(call, derivedContext), wholeValue)
	case interfaceMethod(fn):
		b.method(owner, call, fn, index, fields, form)
	case fn.Pkg().Path() == c.pass.Pkg.Path():
		b.into(call, []*node{c.nodeOf(fn)}, index, fields, form)
	case report.InModule(fn.Pkg().Path()):
		b.leave(call, form, "handed to "+funcName(fn)+", a function of package "+fn.Pkg().Name()+", whose code the census follows a context into only "+
			"in package api")
		b.push(call, b.resultsWhere(call, derivedContext), wholeValue)
	case slices.Contains(requestDerivations, outsideOf(fn).String()):
		b.push(call, b.resultsWhere(call, derivedContext), wholeValue)
	default:
		b.outside(call, outsideOf(fn).String(), form)
	}
}

func (b *contextBody) builtin(call *ast.CallExpr, name string, index int) {
	switch name {
	case "append":
		b.push(call, allResults, wholeValue)
	case "panic":
		b.leave(call, "panic", "panicked with")
	case "copy":
		if index == 1 && !b.keeps(call.Args[0], wholeValue) {
			b.leave(call, "copy", "copied into "+types.ExprString(call.Args[0]))
		}
	}
}

func (b *contextBody) outside(call *ast.CallExpr, name, form string) {
	if _, local := b.f.table.ContextLocal[name]; !local {
		b.leave(call, form, "handed to "+name+", outside the module, which Census.ContextLocal does not name as keeping it only for its call")
	}
	b.push(call, b.resultsWhere(call, derivedContext), wholeValue)
}

func (b *contextBody) method(owner *node, call *ast.CallExpr, fn *types.Func, index int, fields, form string) {
	site := owner.callAt(call)
	if !report.InModule(fn.Pkg().Path()) {
		b.outside(call, outsideOf(fn).String(), form)
		if site != nil {
			b.into(call, b.f.r.callees(site), index, fields, form)
		}
		return
	}
	if site == nil || site.site == nil {
		b.leave(call, form, "handed to "+funcName(fn)+", a method whose implementations the census cannot list here")
		b.push(call, b.resultsWhere(call, carriesContext), wholeValue)
		return
	}
	b.into(call, b.f.r.callees(site), index, fields, form)
}

func (b *contextBody) funcValue(owner *node, call *ast.CallExpr, index int, fields, form string) {
	c := b.f.r.c
	got := funcs{unread: true}
	if site := owner.callAt(call); site != nil {
		if through, ok := c.throughValue(owner, site); ok {
			got = c.funcsOf(owner, through, true, false, map[any]bool{})
		}
	}
	callees := got.fns
	switch {
	case b.f.r.layers != nil && b.f.r.layers.visited[owner] && handlerShaped(b.info.TypeOf(call.Fun)):
		callees = slices.DeleteFunc(slices.Clone(callees), func(fn *node) bool { return b.f.handlers[fn] && !b.f.allowed[fn] })
		inner := append(b.f.innerLayers(owner), slices.SortedFunc(maps.Keys(b.f.allowed), func(x, y *node) int { return strings.Compare(x.name, y.name) })...)
		for _, fn := range inner {
			if !slices.Contains(callees, fn) {
				callees = append(callees, fn)
			}
		}
	case got.unread || len(got.seams) > 0 || len(got.unkept) > 0:
		b.leave(call, form, "handed to "+types.ExprString(call.Fun)+", a func value the census cannot follow")
		b.push(call, b.resultsWhere(call, carriesContext), wholeValue)
	}
	b.into(call, callees, index, fields, form)
}

func (b *contextBody) into(call *ast.CallExpr, callees []*node, index int, fields, form string) {
	var results uint64
	for _, callee := range callees {
		if callee == nil {
			continue
		}
		if !callee.api || callee.body == nil {
			how := "handed to " + callee.name + ", whose code the census cannot read"
			if callee.fn != nil {
				how = "handed to " + callee.name + ", a function of package " + callee.fn.Package.Name + ", whose code the census follows a context into " +
					"only in package api"
			}
			b.leave(call, form, how)
			results |= b.resultsWhere(call, derivedContext)
			continue
		}
		param := b.paramOf(callee, call, index)
		if param == nil {
			b.leave(call, form, "handed to "+callee.name+" where the census cannot place it on a parameter")
			continue
		}
		got, ok := b.f.follow(contextSeed{fn: callee, v: param, fields: fields})
		if !ok {
			got = b.resultsWhere(call, carriesContext)
		}
		results |= got
	}
	b.push(call, results, wholeValue)
}

func (b *contextBody) paramOf(callee *node, call *ast.CallExpr, index int) *types.Var {
	var signature *types.Signature
	switch {
	case callee.object != nil:
		signature = callee.object.Signature()
	case callee.lit != nil:
		signature, _ = b.info.TypeOf(callee.lit).(*types.Signature)
	}
	if signature == nil {
		return nil
	}
	if index < 0 {
		return signature.Recv()
	}
	if called, ok := b.info.TypeOf(call.Fun).Underlying().(*types.Signature); ok && signature.Recv() != nil &&
		called.Params().Len() == signature.Params().Len()+1 {
		if index == 0 {
			return signature.Recv()
		}
		index--
	}
	params := signature.Params()
	if signature.Variadic() && index >= params.Len()-1 {
		index = params.Len() - 1
	}
	if index < 0 || index >= params.Len() {
		return nil
	}
	return params.At(index)
}

func (b *contextBody) resultsWhere(call *ast.CallExpr, holds func(types.Type) bool) uint64 {
	var results uint64
	switch t := b.info.TypeOf(call).(type) {
	case nil:
	case *types.Tuple:
		for index := range min(t.Len(), 64) {
			if holds(t.At(index).Type()) {
				results |= 1 << index
			}
		}
	default:
		if holds(t) {
			results = allResults
		}
	}
	return results
}

func (b *contextBody) ownerOf(x ast.Node) *node {
	for at := x; at != nil; at = b.parents[at] {
		if lit, ok := at.(*ast.FuncLit); ok {
			if n := b.f.r.c.byLit[lit]; n != nil {
				return n
			}
		}
	}
	return b.root
}

func (b *contextBody) leave(place ast.Node, form, how string) {
	owner := b.ownerOf(place)
	key := SiteKey{Function: owner.name, Form: form, Ordinal: b.f.ordinal(owner, place, form)}
	if _, held := b.f.table.ScopedContexts[key]; held {
		b.f.met[key] = true
		return
	}
	b.f.faults = append(b.f.faults, finding{at: place.Pos(), check: checkStop, subject: b.f.subject, message: fmt.Sprintf("a context %s stores a value "+
		"under it on can outlive the run that makes it here, %s, and Census.RequestScoped names it a key only that run's context holds: keep the "+
		"context in its run, or name the place in Census.ScopedContexts, at its site %q #%d in %s, with why the work it reaches there stays that "+
		"run's own", b.f.setter, how, form, key.Ordinal, owner.name)})
}

func (s *contextScan) ordinal(owner *node, place ast.Node, form string) int {
	kind := fmt.Sprintf("%T", place)
	ordinal := 0
	ast.Inspect(owner.body, func(visited ast.Node) bool {
		if _, literal := visited.(*ast.FuncLit); visited == nil || literal {
			return false
		}
		if visited.Pos() <= place.Pos() && fmt.Sprintf("%T", visited) == kind && slices.Contains(s.placeForms(visited), form) {
			ordinal++
		}
		return true
	})
	return ordinal
}

func (s *contextScan) placeForms(x ast.Node) []string {
	switch x := x.(type) {
	case *ast.CallExpr:
		return []string{s.callForm(x)}
	case *ast.AssignStmt:
		var forms []string
		for _, lhs := range x.Lhs {
			forms = append(forms, types.ExprString(lhs)+" =")
		}
		return forms
	case *ast.RangeStmt:
		var forms []string
		for _, each := range []ast.Expr{x.Key, x.Value} {
			if each != nil {
				forms = append(forms, types.ExprString(each)+" =")
			}
		}
		return forms
	case *ast.SendStmt:
		return []string{types.ExprString(x.Chan) + " <-"}
	case *ast.GoStmt:
		return []string{"go " + s.callForm(x.Call)}
	case *ast.ReturnStmt, *ast.BlockStmt:
		return []string{"return"}
	case ast.Expr:
		return []string{types.ExprString(x)}
	}
	return []string{fmt.Sprintf("%T", x)}
}

func (s *contextScan) callForm(call *ast.CallExpr) string {
	fn := s.r.c.calledFunc(call)
	switch {
	case fn == nil:
		return types.ExprString(call.Fun)
	case !report.InModule(fn.Pkg().Path()):
		return outsideOf(fn).String()
	}
	return funcName(fn)
}

func interfaceMethod(fn *types.Func) bool {
	receiver := fn.Signature().Recv()
	return receiver != nil && types.IsInterface(receiver.Type())
}

func handlerShaped(t types.Type) bool {
	if t == nil {
		return false
	}
	if handlerFunc(t) {
		return true
	}
	signature, ok := t.Underlying().(*types.Signature)
	return ok && signature.Results().Len() == 0 && signature.Params().Len() == 2 &&
		namedKey(signature.Params().At(0).Type()) == "net/http.ResponseWriter" && namedKey(signature.Params().At(1).Type()) == "net/http.Request"
}

func derivedContext(t types.Type) bool {
	key := namedKey(t)
	return key == "context.Context" || key == "net/http.Request"
}

func carriesContext(t types.Type) bool {
	return carriesIn(t, map[types.Type]bool{})
}

func carriesIn(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	if derivedContext(t) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return !types.Identical(u, errorInterface)
	case *types.Signature:
		return true
	case *types.Pointer:
		return carriesIn(u.Elem(), seen)
	case *types.Slice:
		return carriesIn(u.Elem(), seen)
	case *types.Array:
		return carriesIn(u.Elem(), seen)
	case *types.Chan:
		return carriesIn(u.Elem(), seen)
	case *types.Map:
		return carriesIn(u.Key(), seen) || carriesIn(u.Elem(), seen)
	case *types.Struct:
		for index := range u.NumFields() {
			if carriesIn(u.Field(index).Type(), seen) {
				return true
			}
		}
	}
	return false
}
