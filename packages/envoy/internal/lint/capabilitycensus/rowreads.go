package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var rowReadMethods = []string{"Row.Scan", "CollectableRow.Scan", "BatchResults.Exec", "BatchResults.Query", "BatchResults.QueryRow", "BatchResults.Close"}

var rowStatementMethods = []string{"QueryRow", "Query", "SendBatch"}

func rowReadCall(site *program.CallSite) bool {
	return site != nil && site.Callee.Path == pgxPath && slices.Contains(rowReadMethods, site.Callee.Name)
}

type sentOn struct {
	fn    *node
	param int
}

type rowFacts struct {
	tx           *types.Var
	begin        *node
	outsideBegin bool
	made         map[string]bool
	substitutes  map[string]*types.Named
	types        map[string]bool
	typesRead    bool
	answers      map[string]map[string]bool
	origins      map[sentOn]bool
}

func (r *run) rowFacts() *rowFacts {
	if r.rows != nil {
		return r.rows
	}
	facts := &rowFacts{answers: map[string]map[string]bool{}, origins: map[sentOn]bool{}}
	r.rows = facts
	handler, _ := r.c.capabilityHandler()
	if handler == nil {
		return facts
	}
	tx, begin := r.c.routeTransaction(handler)
	if tx == nil {
		return facts
	}
	facts.tx = tx
	if fn := r.c.calledFunc(begin); fn != nil {
		facts.outsideBegin = fn.Pkg() == nil || !report.InModule(fn.Pkg().Path())
		if n := r.c.nodeOf(fn); !facts.outsideBegin && n != nil && (n.api || n.fn != nil) {
			facts.begin = n
		}
	}
	r.readSubstitutes(facts)
	r.readOriginsOnTx(facts)
	return facts
}

func (r *run) readSubstitutes(facts *rowFacts) {
	facts.substitutes = map[string]*types.Named{}
	add := func(n *node) {
		if n.body == nil {
			return
		}
		for _, param := range n.params {
			if stored, ok := substitutes(r.c.pass.TypesInfo, n.body, param); ok {
				for _, named := range stored {
					facts.substitutes[typeKey(named)] = named
				}
			}
		}
	}
	for _, n := range r.c.byObject {
		add(n)
	}
	for _, n := range r.c.byLit {
		add(n)
	}
}

func substitutes(info *types.Info, body *ast.BlockStmt, variable *types.Var) ([]*types.Named, bool) {
	is := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	var stored []*types.Named
	ok := true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, left := range x.Lhs {
				if !is(left) {
					continue
				}
				var named *types.Named
				if len(x.Rhs) == len(x.Lhs) {
					named = moduleLiteral(info, x.Rhs[index])
				}
				ok = ok && named != nil
				stored = append(stored, named)
			}
		case *ast.IncDecStmt:
			ok = ok && !is(x.X)
		case *ast.UnaryExpr:
			ok = ok && !(x.Op == token.AND && is(x.X))
		case *ast.RangeStmt:
			ok = ok && !(x.Tok == token.ASSIGN && (x.Key != nil && is(x.Key) || x.Value != nil && is(x.Value)))
		}
		return ok
	})
	return stored, ok
}

func moduleLiteral(info *types.Info, expression ast.Expr) *types.Named {
	expression = ast.Unparen(expression)
	if unary, ok := expression.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		expression = ast.Unparen(unary.X)
	}
	if _, ok := expression.(*ast.CompositeLit); !ok {
		return nil
	}
	named, ok := types.Unalias(info.TypeOf(expression)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return nil
	}
	return named
}

func typeKey(named *types.Named) string {
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func hasMethod(named *types.Named, name string) bool {
	held, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), true, named.Obj().Pkg(), name)
	_, method := held.(*types.Func)
	return method
}

func heldParam(info *types.Info, body *ast.BlockStmt, variable *types.Var) bool {
	_, ok := substitutes(info, body, variable)
	return ok
}

func (r *run) readOriginsOnTx(facts *rowFacts) {
	step := r.c.apiNode(judgeStepName)
	if step == nil {
		return
	}
	for index := range step.params {
		if r.handsTx(step, index, facts.tx) {
			facts.origins[sentOn{step, index}] = true
		}
	}
	info := r.c.pass.TypesInfo
	judges, _ := r.c.judges()
	var judged []*node
	for _, each := range judges {
		judged = append(judged, each.node)
	}
	reads := r.c.bodyReads()
	judgeType, readType := r.c.apiType(judgeFuncType), r.c.apiType(bodyReadType)
	for _, c := range step.calls {
		if c.expr == nil {
			continue
		}
		var runs []*node
		switch value := info.TypeOf(c.expr.Fun); {
		case value == nil:
		case judgeType != nil && types.Identical(value, judgeType):
			runs = judged
		case readType != nil && types.Identical(value, readType):
			runs = reads
		}
		for index, argument := range c.expr.Args {
			sent := r.c.sentValue(step, argument, nil)
			if sent.fn != step || !facts.origins[sent] {
				continue
			}
			for _, fn := range runs {
				facts.origins[sentOn{fn, index - argumentShift(fn, len(c.expr.Args))}] = true
			}
		}
	}
}

func (r *run) handsTx(fn *node, param int, tx *types.Var) bool {
	callers := r.c.callersOf(fn)
	if len(callers) == 0 {
		return false
	}
	for _, each := range callers {
		if sent, ok := r.c.sentAt(edge{caller: each.fn, call: each.call, callee: fn}, param, tx); !ok || sent.param != onTx {
			return false
		}
	}
	return true
}

func argumentShift(fn *node, arity int) int {
	if fn.object != nil && fn.object.Signature().Recv() != nil && len(fn.params) == arity-1 {
		return 1
	}
	return 0
}

func (c *checker) sentValue(n *node, expression ast.Expr, tx *types.Var) sentOn {
	if ident, ok := ast.Unparen(expression).(*ast.Ident); ok {
		if variable, ok := c.pass.TypesInfo.Uses[ident].(*types.Var); ok {
			if tx != nil && variable == tx {
				return sentOn{n, onTx}
			}
			for _, owner := range []*node{n, n.declaring} {
				if owner == nil || owner.body == nil {
					continue
				}
				if index := slices.Index(owner.params, variable); index >= 0 && heldParam(c.pass.TypesInfo, owner.body, variable) {
					return sentOn{owner, index}
				}
			}
		}
	}
	return sentOn{n, onOther}
}

func (c *checker) sentAt(e edge, index int, tx *types.Var) (sentOn, bool) {
	arity := 0
	switch {
	case e.call.expr != nil:
		arity = len(e.call.expr.Args)
	case e.call.site != nil:
		arity = e.call.site.Call.Arity
	}
	at := index + argumentShift(e.callee, arity)
	if e.caller.api && e.call.expr != nil {
		args := e.call.expr.Args
		if at >= len(args) || e.call.expr.Ellipsis.IsValid() && at == len(args)-1 {
			return sentOn{}, false
		}
		return c.sentValue(e.caller, args[at], tx), true
	}
	if e.call.site == nil || at >= arity {
		return sentOn{}, false
	}
	for _, held := range e.call.site.Call.Holds {
		if held.Arg == at {
			return sentOn{e.caller, held.Param}, true
		}
	}
	return sentOn{e.caller, onOther}, true
}

func (c *checker) rowOrigin(n *node, x *ast.CallExpr, site *program.CallSite, tx *types.Var) (string, sentOn, bool) {
	if n.api && x != nil {
		origin := program.ResultOrigin(c.pass.TypesInfo, n.body, x)
		if origin == nil {
			return "", sentOn{}, false
		}
		fn := c.calledFunc(origin)
		selector, isSelector := ast.Unparen(origin.Fun).(*ast.SelectorExpr)
		if fn == nil || !isSelector || !slices.Contains(rowStatementMethods, fn.Name()) {
			return "", sentOn{}, false
		}
		if _, _, statement := statementCall(fn, origin); !statement {
			return "", sentOn{}, false
		}
		return fn.Name(), c.sentValue(n, selector.X, tx), true
	}
	if n.fn == nil || site == nil || !site.Call.Reads {
		return "", sentOn{}, false
	}
	from, pkg := site.Call.From, n.fn.Package
	for _, sent := range n.fn.Function.Interfaces {
		method := pkg.Strings[sent.Method]
		method = method[strings.LastIndex(method, ".")+1:]
		if sent.At == from && slices.Contains(rowStatementMethods, method) {
			return method, sentOn{n, max(sent.Receiver, onOther)}, true
		}
	}
	for _, outside := range n.fn.Function.Outside {
		called := outsideIn(pkg, outside)
		if _, _, statement := outsideStatement(called); outside.At == from && statement && slices.Contains(rowStatementMethods, called.name) {
			return called.name, sentOn{n, max(outside.Receiver, onOther)}, true
		}
	}
	for _, pool := range n.fn.Function.Pools {
		if pool.At == from && slices.Contains(rowStatementMethods, pool.Method) {
			return pool.Method, sentOn{n, onOther}, true
		}
	}
	return "", sentOn{}, false
}

func (r *run) txAnswered(method string) map[string]bool {
	facts := r.rowFacts()
	if facts.tx == nil || r.startupTypes == nil {
		return nil
	}
	if answered, ok := facts.answers[method]; ok {
		return answered
	}
	facts.answers[method] = nil
	answered := r.readTxAnswers(facts, method)
	facts.answers[method] = answered
	return answered
}

func (r *run) txTypes() map[string]bool {
	facts := r.rowFacts()
	if facts.tx == nil || r.startupTypes == nil {
		return nil
	}
	if !facts.typesRead {
		facts.typesRead = true
		if facts.made = r.readTxMade(facts); facts.made != nil {
			facts.types = r.declaredTypes()
			maps.Copy(facts.types, facts.made)
			for key := range facts.substitutes {
				facts.types[key] = true
			}
		}
	}
	return facts.types
}

func (r *run) readTxMade(facts *rowFacts) map[string]bool {
	iface, ok := facts.tx.Type().Underlying().(*types.Interface)
	if !ok || !facts.outsideBegin && facts.begin == nil {
		return nil
	}
	made := map[string]bool{}
	if facts.begin == nil {
		return made
	}
	var names []string
	for each := range iface.Methods() {
		if !each.Exported() {
			return nil
		}
		names = append(names, each.Name())
	}
	for key := range r.walkFrom("", facts.begin).converted {
		if typ, _ := r.programType(key); typ != nil && !slices.ContainsFunc(names, func(name string) bool { return methodOf(typ, name) < 0 }) {
			made[key] = true
		}
	}
	return made
}

func (r *run) declaredTypes() map[string]bool {
	declared := map[string]bool{}
	for path, keys := range r.c.declared {
		if r.c.productionPath(path) {
			for _, key := range keys {
				declared[key] = true
			}
		}
	}
	return declared
}

func (r *run) programType(key string) (*program.Type, *program.Package) {
	dot := strings.LastIndex(key, ".")
	pkg := r.c.prog.Package(key[:dot])
	if pkg == nil {
		return nil, nil
	}
	for index := range pkg.Types {
		if pkg.Types[index].Name == key[dot+1:] {
			return &pkg.Types[index], pkg
		}
	}
	return nil, nil
}

func methodOf(typ *program.Type, name string) int {
	return slices.IndexFunc(typ.Methods, func(each program.Method) bool { return each.ID == name })
}

func (r *run) readTxAnswers(facts *rowFacts, method string) map[string]bool {
	if r.txTypes() == nil {
		return nil
	}
	key := types.TypeString(facts.tx.Type(), nil)
	answered := r.declaredTypes()
	for each := range r.txTypes() {
		substitute := facts.substitutes[each]
		if !facts.made[each] && substitute == nil {
			continue
		}
		typ, pkg := r.programType(each)
		if typ == nil {
			if substitute != nil && !hasMethod(substitute, method) {
				continue
			}
			return nil
		}
		index := methodOf(typ, method)
		if index < 0 {
			continue
		}
		switch held := typ.Methods[index]; {
		case held.Promoted == key:
		case held.Promoted != "":
			return nil
		case held.Func == 0:
		default:
			node := r.c.nodes[r.c.prog.Function(pkg, held.Func)]
			if node == nil {
				return nil
			}
			maps.Copy(answered, r.walkFrom("", node).converted)
		}
	}
	return answered
}

func statementSite(site *program.CallSite) bool {
	if site == nil || site.Call.Names.Interface == 0 {
		return false
	}
	name := site.Callee.Name
	dot := strings.LastIndex(name, ".")
	return dot >= 0 && slices.Contains(statementMethods, name[dot+1:]) && slices.Contains(program.DatabaseReceivers, site.Callee.Path+"."+name[:dot])
}

func (c *checker) statementReceiver(n *node, x *ast.CallExpr, site *program.CallSite, tx *types.Var) (sentOn, bool) {
	if n.api && x != nil {
		selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
		if !ok {
			return sentOn{}, false
		}
		return c.sentValue(n, selector.X, tx), true
	}
	if n.fn == nil {
		return sentOn{}, false
	}
	for _, sent := range n.fn.Function.Interfaces {
		if sent.At == site.Call.At {
			return sentOn{n, max(sent.Receiver, onOther)}, true
		}
	}
	for _, outside := range n.fn.Function.Outside {
		if outside.At == site.Call.At && outside.Via == 0 {
			return sentOn{n, max(outside.Receiver, onOther)}, true
		}
	}
	return sentOn{}, false
}

type rowHold struct {
	n        *node
	c        *call
	rest     []*node
	released bool
}

type rowWatch struct {
	param int
	hold  *rowHold
}

func (w *walk) txCallees(n *node, c *call, callees []*node) []*node {
	facts := w.run.rowFacts()
	var allowed map[string]bool
	recv := sentOn{n, onOther}
	switch {
	case rowReadCall(c.site):
		method, from, ok := w.run.c.rowOrigin(n, c.expr, c.site, facts.tx)
		if !ok {
			return callees
		}
		recv, allowed = from, w.run.txAnswered(method)
	case statementSite(c.site):
		from, ok := w.run.c.statementReceiver(n, c.expr, c.site, facts.tx)
		if !ok {
			return callees
		}
		recv, allowed = from, w.run.txTypes()
	}
	if recv.param == onOther || allowed == nil {
		return callees
	}
	var now, rest []*node
	for _, callee := range callees {
		types, typed := c.implements[callee]
		if !typed && callee.fn != nil {
			types, typed = w.run.c.implementing(c.site, callee.fn)
		}
		if typed && !slices.ContainsFunc(types, func(key string) bool { return allowed[key] }) {
			rest = append(rest, callee)
			continue
		}
		now = append(now, callee)
	}
	if len(rest) > 0 && recv.param >= 0 {
		w.watch(recv.fn, recv.param, &rowHold{n: n, c: c, rest: rest})
	}
	return now
}

func (w *walk) watch(fn *node, param int, hold *rowHold) {
	watched := rowWatch{param: param, hold: hold}
	if hold.released || slices.Contains(w.rowWatches[fn], watched) {
		return
	}
	if w.rowWatches == nil {
		w.rowWatches = map[*node][]rowWatch{}
	}
	w.rowWatches[fn] = append(w.rowWatches[fn], watched)
	calls := w.callsInto(fn)
	if len(calls) == 0 {
		if !slices.Contains(w.origins, fn) || !w.run.rowFacts().origins[sentOn{fn, param}] {
			w.releaseRows(hold)
		}
		return
	}
	for _, e := range calls {
		w.readIncoming(e, watched)
	}
}

func (w *walk) callsInto(fn *node) []edge {
	calls := slices.Clone(w.arguments().incoming[fn])
	for _, e := range w.edges {
		if e.callee == fn && w.valueCall(e) && !slices.Contains(calls, e) {
			calls = append(calls, e)
		}
	}
	return calls
}

func (w *walk) valueCall(e edge) bool {
	if w.run.runs(e.caller, e.call, e.callee) {
		return false
	}
	if _, through := w.run.c.throughValue(e.caller, e.call); !through {
		return false
	}
	return !w.run.runsOf(e.caller, e.call).argued[e.callee]
}

func (w *walk) watchIncoming(e edge) {
	for _, watched := range slices.Clone(w.rowWatches[e.callee]) {
		w.readIncoming(e, watched)
	}
}

func (w *walk) readIncoming(e edge, watched rowWatch) {
	switch sent, ok := w.run.c.sentAt(e, watched.param, w.run.rowFacts().tx); {
	case !ok || sent.param == onOther:
		w.releaseRows(watched.hold)
	case sent.param == onTx:
	default:
		w.watch(sent.fn, sent.param, watched.hold)
	}
}

func (w *walk) releaseRows(hold *rowHold) {
	if hold.released {
		return
	}
	hold.released = true
	for _, callee := range hold.rest {
		w.enterEdge(hold.n, hold.c, callee)
	}
}

func (w *writesWalk) passedOnTx(fn *node, recv int, site writeSite, seen map[sentOn]bool) bool {
	c := writeCall(site)
	if c == nil {
		return false
	}
	found := false
	for _, index := range w.c.funcArguments(site.caller, c) {
		got := w.c.funcsOf(site.caller, w.c.funcArgument(site.caller, c, index), false, false, map[any]bool{})
		if got.unread || len(got.params) > 0 || len(got.seams) > 0 {
			return false
		}
		if !slices.Contains(got.fns, fn) {
			continue
		}
		callees := w.c.runs(c)
		if len(callees) == 0 {
			return false
		}
		for _, callee := range callees {
			e := edge{caller: site.caller, call: c, callee: callee}
			param := index - w.c.receiverShift(e)
			if !w.callbackOnTx(fn, recv, callee, param, seen, map[paramKey]bool{}) {
				return false
			}
		}
		found = true
	}
	return found
}

func writeCall(site writeSite) *call {
	if site.expr != nil {
		return site.caller.callAt(site.expr)
	}
	if site.site != nil {
		for _, c := range site.caller.calls {
			if c.site == site.site {
				return c
			}
		}
	}
	return nil
}

func (w *writesWalk) callbackOnTx(fn *node, recv int, holder *node, param int, seen map[sentOn]bool, following map[paramKey]bool) bool {
	key := paramKey{holder, param}
	if holder.fn == nil || following[key] {
		return false
	}
	following[key] = true
	defer delete(following, key)
	for _, use := range holder.fn.Function.Uses {
		if use.Param != param {
			continue
		}
		if !use.Followed {
			return false
		}
		for _, index := range use.Calls {
			c := callbackCall(holder, index)
			if c == nil {
				return false
			}
			arity := c.site.Call.Arity
			invoke := writeSite{caller: holder, expr: c.expr, site: c.site, shift: argumentShift(fn, arity)}
			sent, ok := w.sentArg(invoke, recv)
			if !ok || !w.onTxAlone(sent.fn, sent.param, seen) {
				return false
			}
		}
		for _, hand := range use.Hands {
			c := callbackCall(holder, hand.Call)
			if c == nil {
				return false
			}
			callees := w.c.runs(c)
			if len(callees) == 0 {
				return false
			}
			for _, callee := range callees {
				e := edge{caller: holder, call: c, callee: callee}
				if !w.callbackOnTx(fn, recv, callee, hand.Arg-w.c.receiverShift(e), seen, following) {
					return false
				}
			}
		}
		return true
	}
	return false
}

func callbackCall(holder *node, index int) *call {
	if holder.fn == nil || index < 0 || index >= len(holder.fn.Calls) {
		return nil
	}
	site := holder.fn.Calls[index]
	for _, c := range holder.calls {
		if c.site == site {
			return c
		}
	}
	return nil
}
