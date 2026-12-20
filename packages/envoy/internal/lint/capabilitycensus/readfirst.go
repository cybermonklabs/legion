package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// The READ-FIRST rule: on each route of rowsHiddenByHandler, on both versions, the read check runs
// before every statement that reads the route's row or refuses by it, on every path. The rule
// proves it by order: in the handler, in each function the handler calls before its check whose
// own check comes first (a worker), and in answerHeldKey, the read check is a top-level statement
// `if … { …; return }` whose condition calls requireCallerReads or a helper whose body calls it,
// and everything before it - each statement, the if's own statement, each operand of the
// condition before the check - calls only builtins, conversions, functions outside the module that
// run no statement, and the functions Census.RowIndependent names. A helper's body is read so up
// to its call of requireCallerReads, which must be a condition of its own, or a conjunct of the
// && it returns; a condition `f != nil && !f(…)` calls the check where f is a func value whose
// functions are helpers, and a check may be guarded by a flag the table names, whose reason says
// why a request it lets skip the check reads no row. Such a statement holds on every path where
// the function holds no goto, since every statement after it runs only once the check let the
// request on.
const (
	hiddenRowsName = "rowsHiddenByHandler"
	readCheckName  = "api.server.requireCallerReads"
	heldKeyName    = "api.server.answerHeldKey"
	readFirstKey   = "readfirst "
)

// readOrder reads functions by the READ-FIRST rule, once each.
type readOrder struct {
	c           *checker
	independent map[string]string
	read        map[*node]readFirstOf
	helpers     map[*node]readFirstOf
}

// readFirstOf is what the rule finds in one function: the read checks that come first on its
// paths ("<function> <check>", the function whose own body holds the check), none where none does,
// and the faults of what comes before.
type readFirstOf struct {
	found  []string
	faults []finding
}

// readFirst is the READ-FIRST rule over each route rowsHiddenByHandler names and over the keyed
// layer's answer from a held key (heldKeyName): the read checks it finds first on each, by the
// route (and heldKeyName), " or " between two, and the faults.
func (c *checker) readFirst(independent map[string]string) (map[string]string, []finding) {
	value := astread.Value(c.files, hiddenRowsName)
	literal, ok := ast.Unparen(value).(*ast.CompositeLit)
	if value == nil || !ok {
		return nil, []finding{{check: checkInput, subject: hiddenRowsName, message: "the census finds no rowsHiddenByHandler literal, " +
			"whose routes the READ-FIRST rule reads: point it at the routes whose handler hides a row its caller may not read"}}
	}
	order := &readOrder{c: c, independent: independent, read: map[*node]readFirstOf{}, helpers: map[*node]readFirstOf{}}
	var findings []finding
	listed := map[string]token.Pos{}
	for _, element := range literal.Elts {
		route, ok := routeKey(element)
		if !ok {
			findings = append(findings, finding{at: element.Pos(), check: checkInput, subject: hiddenRowsName,
				message: "the READ-FIRST rule cannot read this route: write it as a string literal \"<METHOD> <pattern>\""})
			continue
		}
		listed[route] = element.Pos()
	}
	byRoute := map[string]*node{}
	declared := map[*routes.Declaration]*node{}
	for _, each := range c.read.Declared {
		if each.Handler != nil {
			declared[each.Declaration] = c.nodeOf(each.Handler)
		}
	}
	for _, route := range c.read.Table.Routes() {
		if _, held := listed[route.Name()]; held {
			byRoute[route.Name()] = declared[route.Declaration]
		}
	}
	found := map[string]string{}
	for _, route := range slices.Sorted(maps.Keys(listed)) {
		handler, mounted := byRoute[route]
		if !mounted || handler == nil {
			findings = append(findings, finding{at: listed[route], check: checkRule, subject: hiddenRowsName,
				message: route + ": the READ-FIRST rule finds no handler the route table mounts at it, so it cannot read its read check"})
			continue
		}
		read := order.function(handler)
		findings = append(findings, read.faults...)
		if len(read.found) == 0 {
			findings = append(findings, order.c.findingAt(handler, checkRule, route+": no read check ("+readCheckName+
				") comes first in its handler, nor in a worker it calls, on every path: call it, or a helper that calls it, before the route reads its row or refuses by it"))
			continue
		}
		found[route] = strings.Join(read.found, " or ")
	}
	if held := c.apiNode(heldKeyName); held == nil {
		findings = append(findings, finding{check: checkInput, subject: heldKeyName,
			message: "the census finds no answerHeldKey, the keyed layer's answer from a held key, whose read check the READ-FIRST rule reads"})
	} else {
		read := order.function(held)
		findings = append(findings, read.faults...)
		if len(read.found) == 0 {
			findings = append(findings, c.findingAt(held, checkRule, "no read check comes first in the keyed layer's answer from a held key, on every "+
				"path: run the route's readsRow before any answer it gives, for every state of the key"))
		} else {
			found[heldKeyName] = strings.Join(read.found, " or ")
		}
	}
	helpers := slices.SortedFunc(maps.Keys(order.helpers), func(x, y *node) int { return strings.Compare(x.name, y.name) })
	for _, helper := range helpers {
		findings = append(findings, order.helpers[helper].faults...)
	}
	return found, findings
}

// routeKey is the route element, an element of rowsHiddenByHandler, keys.
func routeKey(element ast.Expr) (string, bool) {
	pair, ok := element.(*ast.KeyValueExpr)
	if !ok {
		return "", false
	}
	key, ok := ast.Unparen(pair.Key).(*ast.BasicLit)
	if !ok {
		return "", false
	}
	route, err := strconv.Unquote(key.Value)
	return route, err == nil
}

// function reads n by the rule: the read checks that come first on its paths, its own or a
// worker's, with the faults of what comes before them.
func (o *readOrder) function(n *node) readFirstOf {
	if read, ok := o.read[n]; ok {
		return read
	}
	o.read[n] = readFirstOf{}
	var read readFirstOf
	switch {
	case !n.api || n.body == nil:
		return read
	case holdsGoto(n.body):
		read.faults = append(read.faults, o.c.findingAt(n, checkRule, "it holds a goto, so the READ-FIRST rule cannot read the order of its read check"))
		o.read[n] = read
		return read
	}
	for _, statement := range n.body.List {
		check, before, ok := o.checkStatement(n, statement)
		read.faults = append(read.faults, o.before(n, before)...)
		if ok {
			read.found = []string{n.name + " " + check}
			o.read[n] = read
			return read
		}
		for _, c := range callsIn(statement) {
			found, faults := o.call(n, c)
			read.faults = append(read.faults, faults...)
			for _, each := range found {
				if !slices.Contains(read.found, each) {
					read.found = append(read.found, each)
				}
			}
		}
	}
	o.read[n] = read
	return read
}

// call reads c, a call of n before n's read check: a builtin, a conversion, a function outside
// the module that sends no statement, or a function Census.RowIndependent names comes first with
// nothing found; a function of package api whose own read check comes first (a worker) answers
// that check; any other call is a fault.
func (o *readOrder) call(n *node, c *ast.CallExpr) ([]string, []finding) {
	info := o.c.pass.TypesInfo
	if value, ok := info.Types[c.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return nil, nil
	}
	fn := o.c.calledFunc(c)
	what := "a call of " + types.ExprString(c.Fun)
	switch {
	case fn == nil:
		what = "a call through a value, " + types.ExprString(c.Fun)
	case fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()):
		if !sendsStatement(fn) {
			return nil, nil
		}
		what = "a statement " + funcName(fn) + " sends"
	default:
		name := funcName(fn)
		if _, independent := o.independent[name]; independent {
			return nil, nil
		}
		what = "a call of " + name
		callee := o.c.nodeOf(fn)
		if name == readCheckName || callee != nil && o.helper(callee) {
			return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: "it calls its read check " + name +
				" outside a top-level `if …; return` of its own, so the READ-FIRST rule cannot tell that the check runs first on every path"}}
		}
		if callee != nil {
			if read := o.function(callee); len(read.found) > 0 {
				return read.found, read.faults
			}
		}
	}
	return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: what + " comes before its read check (" + readCheckName +
		"): only the request's shape and the caller's class and scopes may come first (Census.RowIndependent), so move it after the check"}}
}

// before is the faults of exprs, the statements and operands of n that run before its read check.
func (o *readOrder) before(n *node, exprs []ast.Node) []finding {
	var faults []finding
	for _, each := range exprs {
		for _, c := range callsIn(each) {
			if found, more := o.call(n, c); len(found) > 0 {
				faults = append(faults, o.c.findingAt(n, checkRule, "a worker's read check runs inside a condition of its own before its read check, "+
					"which the READ-FIRST rule cannot order: call the worker after the check"))
			} else {
				faults = append(faults, more...)
			}
		}
	}
	return faults
}

// checkStatement reports whether statement, of n's own body, is its read check: an if whose body
// ends with a return and one of whose condition's || operands is a check (checkTerm), with check
// the check it calls, and before the if's own statement and the operands before that one.
func (o *readOrder) checkStatement(n *node, statement ast.Stmt) (check string, before []ast.Node, ok bool) {
	branch, isIf := statement.(*ast.IfStmt)
	if !isIf || len(branch.Body.List) == 0 {
		return "", nil, false
	}
	if _, returns := branch.Body.List[len(branch.Body.List)-1].(*ast.ReturnStmt); !returns {
		return "", nil, false
	}
	if branch.Init != nil {
		before = append(before, branch.Init)
	}
	for _, term := range disjuncts(branch.Cond) {
		if check := o.checkTerm(n, term); check != "" {
			return check, before, true
		}
		before = append(before, term)
	}
	return "", nil, false
}

// checkTerm is the check term calls where it is an && whose last operand is `!check(…)` and
// whose operands before it each guard that call: `f != nil` for the func value f it calls, or a
// flag (flag); check is a read check (readCheck). "" for any other term.
func (o *readOrder) checkTerm(n *node, term ast.Expr) string {
	terms := conjuncts(term)
	negated, isNot := ast.Unparen(terms[len(terms)-1]).(*ast.UnaryExpr)
	if !isNot || negated.Op != token.NOT {
		return ""
	}
	c, isCall := ast.Unparen(negated.X).(*ast.CallExpr)
	if !isCall {
		return ""
	}
	for _, guard := range terms[:len(terms)-1] {
		if !nilGuard(guard, c) && !o.flag(guard) {
			return ""
		}
	}
	return o.readCheck(n, c)
}

// nilGuard reports whether guard is `f != nil` for f, the func value c calls.
func nilGuard(guard ast.Expr, c *ast.CallExpr) bool {
	compared, ok := ast.Unparen(guard).(*ast.BinaryExpr)
	if !ok || compared.Op != token.NEQ {
		return false
	}
	nilIdent, isNil := ast.Unparen(compared.Y).(*ast.Ident)
	return isNil && nilIdent.Name == "nil" && types.ExprString(compared.X) == types.ExprString(c.Fun)
}

// flag reports whether guard, or its negation, is a read of a field or a call of a function that
// Census.RowIndependent names ("<package>.<type>.<field>" for a field), each of whose own calls
// it names too: a read that tells, from what the request or the program kept, that the
// statement may skip the read check, as its reason says.
func (o *readOrder) flag(guard ast.Expr) bool {
	guard = ast.Unparen(guard)
	if negated, ok := guard.(*ast.UnaryExpr); ok && negated.Op == token.NOT {
		guard = ast.Unparen(negated.X)
	}
	named := ""
	switch x := guard.(type) {
	case *ast.SelectorExpr:
		selection, ok := o.c.pass.TypesInfo.Selections[x]
		if !ok || selection.Kind() != types.FieldVal {
			return false
		}
		recv := namedOf(selection.Recv())
		if recv == nil || recv.Obj().Pkg() == nil {
			return false
		}
		named = recv.Obj().Pkg().Name() + "." + recv.Obj().Name() + "." + x.Sel.Name
	case *ast.CallExpr:
		if fn := o.c.calledFunc(x); fn != nil {
			named = funcName(fn)
		}
	}
	if _, independent := o.independent[named]; named == "" || !independent {
		return false
	}
	return !slices.ContainsFunc(callsIn(guard), func(c *ast.CallExpr) bool {
		fn := o.c.calledFunc(c)
		if fn == nil {
			return true
		}
		_, independent := o.independent[funcName(fn)]
		return !independent
	})
}

// readCheck is the read check c, a call of n's, calls: requireCallerReads; a helper of package
// api whose own body calls it (helperFirst); or a func value each of whose functions is such a
// helper; "" for any other call.
func (o *readOrder) readCheck(n *node, c *ast.CallExpr) string {
	if fn := o.c.calledFunc(c); fn != nil {
		name := funcName(fn)
		if name == readCheckName {
			return name
		}
		if helper := o.c.nodeOf(fn); helper != nil && o.helper(helper) {
			return name
		}
		return ""
	}
	at := n.callAt(c)
	if at == nil || len(at.callees) == 0 {
		return ""
	}
	for _, callee := range at.callees {
		if !o.helper(callee) {
			return ""
		}
	}
	return types.ExprString(c.Fun)
}

// helper reports whether h, a function of package api, calls requireCallerReads in its own body,
// with the faults of what comes before that call recorded (helperFirst).
func (o *readOrder) helper(h *node) bool {
	if read, ok := o.helpers[h]; ok {
		return len(read.found) > 0
	}
	o.helpers[h] = readFirstOf{}
	read := o.helperFirst(h)
	o.helpers[h] = read
	return len(read.found) > 0
}

// helperFirst reads h, whose body calls requireCallerReads: each statement before the one that
// calls it, and each conjunct before the call where it returns `a && requireCallerReads(…) && …`,
// or each operand before it where it is an if's check, comes first as before its read check.
func (o *readOrder) helperFirst(h *node) readFirstOf {
	var read readFirstOf
	if !h.api || h.body == nil {
		return read
	}
	calls := func(node ast.Node) bool {
		return slices.ContainsFunc(callsIn(node), func(c *ast.CallExpr) bool {
			fn := o.c.calledFunc(c)
			return fn != nil && funcName(fn) == readCheckName
		})
	}
	if !calls(h.body) {
		return read
	}
	for _, statement := range h.body.List {
		if !calls(statement) {
			read.faults = append(read.faults, o.before(h, []ast.Node{statement})...)
			continue
		}
		if check, before, ok := o.checkStatement(h, statement); ok && check == readCheckName {
			read.faults = append(read.faults, o.before(h, before)...)
			read.found = []string{h.name + " " + readCheckName}
			return read
		}
		returned, isReturn := statement.(*ast.ReturnStmt)
		if isReturn && len(returned.Results) == 1 {
			var before []ast.Node
			for _, term := range conjuncts(returned.Results[0]) {
				if c, isCall := ast.Unparen(term).(*ast.CallExpr); isCall {
					if fn := o.c.calledFunc(c); fn != nil && funcName(fn) == readCheckName {
						read.faults = append(read.faults, o.before(h, before)...)
						read.found = []string{h.name + " " + readCheckName}
						return read
					}
				}
				before = append(before, term)
			}
		}
		read.faults = append(read.faults, o.c.findingAt(h, checkRule, "its call of "+readCheckName+" is no condition of its own nor a conjunct of the && it "+
			"returns, so the READ-FIRST rule cannot tell it runs on every path"))
		return read
	}
	return read
}

// disjuncts is each operand of expression's || chain, in order.
func disjuncts(expression ast.Expr) []ast.Expr {
	if either, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && either.Op == token.LOR {
		return append(disjuncts(either.X), disjuncts(either.Y)...)
	}
	return []ast.Expr{expression}
}

// conjuncts is each operand of expression's && chain, in order.
func conjuncts(expression ast.Expr) []ast.Expr {
	if both, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && both.Op == token.LAND {
		return append(conjuncts(both.X), conjuncts(both.Y)...)
	}
	return []ast.Expr{expression}
}

// callsIn is each call under root, in the source's order, but those of a function literal's body.
func callsIn(root ast.Node) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			calls = append(calls, x)
		}
		return true
	})
	return calls
}

// holdsGoto reports whether body holds a goto.
func holdsGoto(body *ast.BlockStmt) bool {
	held := false
	ast.Inspect(body, func(visited ast.Node) bool {
		if branch, ok := visited.(*ast.BranchStmt); ok && branch.Tok == token.GOTO {
			held = true
		}
		return !held
	})
	return held
}

// sendsStatement reports whether fn, a function outside the module, sends a statement: a method
// of a type program.DatabaseReceivers names, or a function of pgx's packages.
func sendsStatement(fn *types.Func) bool {
	path := fn.Pkg().Path()
	if path == pgxPath || strings.HasPrefix(path, pgxPath+"/") {
		return true
	}
	if recv := fn.Signature().Recv(); recv != nil {
		if named := namedOf(recv.Type()); named != nil && named.Obj().Pkg() != nil {
			return slices.Contains(program.DatabaseReceivers, named.Obj().Pkg().Path()+"."+named.Obj().Name())
		}
	}
	return false
}
