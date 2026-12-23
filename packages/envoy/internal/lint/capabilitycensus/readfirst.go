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
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// The READ-FIRST rule: on each route that sets HidesRow, on both versions, the read check runs
// before every statement that reads the route's row or refuses by it, on every path, and nothing
// before it answers but a refusal. The rule proves it by order in the handler, in every reachable
// worker, and in answerHeldKey. A worker carries a read check or handles the HTTP request and
// response rather than accepting an already-read row. Its read check is a top-level statement
// `if … { …; return }` whose condition calls requireCallerReads or a helper whose body calls it,
// and everything before it - each statement,
// the if's own statement, each operand of the condition before the check - calls only builtins,
// conversions, functions outside the module that run no statement and write nothing to the
// http.ResponseWriter, and the functions Census.RowIndependent names, some of them only in a
// branch whose condition reads a flag the table names ("<function> under <flag>"). Each operand
// of the check's condition before it, and each return before the check, comes only of a refusal
// (refusingOperand, statements). A helper's body is read so up to its call of requireCallerReads,
// which must be a condition of its own, or a conjunct of the && it returns; a condition
// `f != nil && !f(…)` calls the check where f is a func value whose functions are helpers, the
// one operand that may skip the check, since a nil f is a route with no check. Such a statement
// holds on every path where the function holds no goto, since every statement after it runs only
// once the check let the request on.
const (
	hidesRowField = "HidesRow"
	readCheckName = "api.server.requireCallerReads"
	heldKeyName   = "api.server.answerHeldKey"
	readFirstKey  = "readfirst "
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

// readFirst is the READ-FIRST rule over each route that sets HidesRow and over the keyed
// layer's answer from a held key (heldKeyName): the read checks it finds first on each, by the
// route (and heldKeyName), " or " between two, and the faults.
func (c *checker) readFirst(independent map[string]string) (map[string]string, []finding) {
	hiding := map[*routes.Declaration]*routes.Declared{}
	for index := range c.read.Declared {
		if each := &c.read.Declared[index]; each.Fields[hidesRowField] != nil {
			hiding[each.Declaration] = each
		}
	}
	if len(hiding) == 0 {
		return nil, []finding{{check: checkInput, subject: hidesRowField, message: "the census finds no route whose declaration sets HidesRow, " +
			"whose routes the READ-FIRST rule reads: set it on each route whose handler hides a row its caller may not read"}}
	}
	order := &readOrder{c: c, independent: independent, read: map[*node]readFirstOf{}, helpers: map[*node]readFirstOf{}}
	var findings []finding
	byRoute := map[string]*routes.Declared{}
	for _, route := range c.read.Table.Routes() {
		if each, sets := hiding[route.Declaration]; sets {
			byRoute[route.Name()] = each
		}
	}
	found := map[string]string{}
	for _, route := range slices.Sorted(maps.Keys(byRoute)) {
		each := byRoute[route]
		var handler *node
		if each.Handler != nil {
			handler = c.nodeOf(each.Handler)
		}
		if handler == nil {
			findings = append(findings, finding{at: each.Fields[hidesRowField].Pos(), check: checkRule, subject: hidesRowField,
				message: route + ": the READ-FIRST rule cannot read the handler that serves it, so it cannot read its read check"})
			continue
		}
		read := order.function(handler)
		for _, fault := range order.routeFaults(handler) {
			fault.message = route + ": " + fault.message
			findings = append(findings, fault)
		}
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
		findings = append(findings, order.routeFaults(held)...)
		if len(read.found) == 0 {
			findings = append(findings, c.findingAt(held, checkRule, "no read check comes first in the keyed layer's answer from a held key, on every "+
				"path: run the route's readsRow before any answer it gives, for every state of the key"))
		} else {
			found[heldKeyName] = strings.Join(read.found, " or ")
		}
	}
	return found, findings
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
	var in branch
	for _, statement := range n.body.List {
		check, before, faults, ok := o.checkStatement(n, statement)
		read.faults = append(read.faults, faults...)
		read.faults = append(read.faults, o.before(n, before)...)
		if ok {
			read.found = []string{n.name + " " + check}
			o.read[n] = read
			return read
		}
		worker := slices.ContainsFunc(callsIn(statement), func(c *ast.CallExpr) bool { return o.worker(c) && everyPath(statement, c) })
		if !worker {
			in = o.statements(n, []ast.Stmt{statement}, in, &read)
			continue
		}
		head := []ast.Node{statement}
		if branch, isIf := statement.(*ast.IfStmt); isIf {
			head = []ast.Node{branch.Cond}
			if branch.Init != nil {
				head = append(head, branch.Init)
			}
		}
		for _, each := range head {
			o.calls(n, each, in, &read)
		}
		break
	}
	o.read[n] = read
	return read
}

// worker reports whether c calls a function of package api whose own read check comes first.
func (o *readOrder) worker(c *ast.CallExpr) bool {
	fn := o.c.calledFunc(c)
	if fn == nil {
		return false
	}
	callee := o.c.nodeOf(fn)
	return callee != nil && funcName(fn) != readCheckName && len(o.function(callee).found) > 0
}

func (o *readOrder) routeFaults(handler *node) []finding {
	var faults []finding
	seen := map[*node]bool{}
	var visit func(*node)
	visit = func(n *node) {
		if n == nil || !n.api || n.body == nil || n.name == readCheckName || seen[n] {
			return
		}
		seen[n] = true
		o.helper(n)
		faults = append(faults, o.helpers[n].faults...)
		read := o.function(n)
		if n == handler || len(read.found) > 0 || handler.name != heldKeyName && o.httpWorker(n, handler) {
			faults = append(faults, read.faults...)
			if n != handler && len(read.found) == 0 {
				faults = append(faults, o.c.findingAt(n, checkRule, "no read check ("+readCheckName+
					") comes first in its worker, on every path: call it, or a helper that calls it, before the worker reads its row or refuses by it"))
			}
		}
		for _, c := range n.calls {
			if c.atCall {
				continue
			}
			for _, callee := range c.callees {
				if callee != nil && !o.admitted(callee.name, nil) {
					visit(callee)
				}
			}
		}
	}
	visit(handler)
	return faults
}

func (o *readOrder) httpWorker(n, handler *node) bool {
	if !n.takesWriter || n.takesRow || n.takesStore || n.inherits || n.object == nil || slices.Contains(o.c.errorWriters, n.name) ||
		!slices.ContainsFunc(n.paramTypes, func(t types.Type) bool { return namedKey(t) == "net/http.Request" }) {
		return false
	}
	signature := n.object.Signature()
	if recv := signature.Recv(); recv != nil &&
		(handler.object == nil || handler.object.Signature().Recv() == nil ||
			!types.Identical(recv.Type(), handler.object.Signature().Recv().Type())) {
		return false
	}
	results := signature.Results()
	if results.Len() == 0 {
		return true
	}
	for result := range results.Variables() {
		if isRowType(result.Type()) {
			return true
		}
	}
	return false
}

// branch is what holds where a statement before a read check runs: the flags the conditions of
// the branches it runs in read as a conjunct (flags), whether a refusal, or a worker's read check,
// came first on its path (refused), and the statement just before it in its block (previous).
type branch struct {
	flags    []string
	refused  bool
	previous ast.Stmt
}

// earlyReturn is the fault of a return before the read check that no refusal comes before.
const earlyReturn = "it returns before its read check (" + readCheckName + ") where no refusal came first, so a request the check would refuse " +
	"is answered: return before the check only after a refusal, a call handed the http.ResponseWriter of a function Census.RowIndependent " +
	"names, or in an if whose every || operand is one negated (`if !requireX(w, …) { return }`)"

// statements reads list, statements of n's own body that run before its read check in branch in,
// and is what holds after them: each call they make (call), with the flags in force, and each
// return, which must come after a refusal or a worker on its path (refuser, refusingCondition,
// everyPath). In
// answerHeldKey, whose result says whether it answered, `return false` answers nothing: the
// request runs on to its route, whose own check comes first. A return inside a statement other
// than an if, a switch or a block needs a refusal before that statement.
func (o *readOrder) statements(n *node, list []ast.Stmt, in branch, read *readFirstOf) branch {
	for _, statement := range list {
		checked := slices.ContainsFunc(callsIn(statement), func(c *ast.CallExpr) bool { return o.worker(c) && everyPath(statement, c) })
		switch x := statement.(type) {
		case *ast.ReturnStmt:
			o.calls(n, x, in, read)
			if !in.refused && !(n.name == heldKeyName && returnsFalse(x)) {
				read.faults = append(read.faults, finding{at: x.Pos(), check: checkRule, subject: n.function(), message: earlyReturn})
			}
		case *ast.IfStmt:
			head := in
			if x.Init != nil {
				head = o.statements(n, []ast.Stmt{x.Init}, branch{flags: in.flags, refused: in.refused}, read)
			}
			o.calls(n, x.Cond, head, read)
			body := branch{flags: append(slices.Clone(head.flags), o.flags(x.Cond)...), refused: head.refused || checked || o.refusingCondition(x, in.previous, head)}
			o.statements(n, x.Body.List, body, read)
			if x.Else != nil {
				o.statements(n, []ast.Stmt{x.Else}, branch{flags: head.flags, refused: head.refused}, read)
			}
		case *ast.SwitchStmt:
			head := in
			if x.Init != nil {
				head = o.statements(n, []ast.Stmt{x.Init}, in, read)
			}
			if x.Tag != nil {
				o.calls(n, x.Tag, head, read)
			}
			for _, each := range x.Body.List {
				clause := each.(*ast.CaseClause)
				for _, expression := range clause.List {
					o.calls(n, expression, head, read)
				}
				body := branch{flags: slices.Clone(head.flags), refused: head.refused}
				if x.Tag == nil && len(clause.List) == 1 {
					body.flags = append(body.flags, o.flags(clause.List[0])...)
				}
				o.statements(n, clause.Body, body, read)
			}
		case *ast.BlockStmt:
			in = o.statements(n, x.List, in, read)
		default:
			o.calls(n, statement, in, read)
			if !in.refused {
				ast.Inspect(statement, func(visited ast.Node) bool {
					switch y := visited.(type) {
					case *ast.FuncLit:
						return false
					case *ast.ReturnStmt:
						read.faults = append(read.faults, finding{at: y.Pos(), check: checkRule, subject: n.function(), message: earlyReturn})
					}
					return true
				})
			}
			if expression, ok := statement.(*ast.ExprStmt); ok && !in.refused {
				c, isCall := ast.Unparen(expression.X).(*ast.CallExpr)
				in.refused = isCall && o.refuser(c, in.flags)
			}
		}
		in.refused = in.refused || checked
		in.previous = statement
	}
	return in
}

// calls reads each call under node, which runs before n's read check in branch in (call).
func (o *readOrder) calls(n *node, node ast.Node, in branch, read *readFirstOf) {
	for _, c := range callsIn(node) {
		found, faults := o.call(n, c, in.flags)
		read.faults = append(read.faults, faults...)
		for _, each := range found {
			if !slices.Contains(read.found, each) {
				read.found = append(read.found, each)
			}
		}
	}
}

// returnsFalse reports whether returned returns the constant false alone.
func returnsFalse(returned *ast.ReturnStmt) bool {
	if len(returned.Results) != 1 {
		return false
	}
	ident, ok := ast.Unparen(returned.Results[0]).(*ast.Ident)
	return ok && ident.Name == "false"
}

// refusingCondition reports whether every || operand of the condition of statement, an if after
// previous in its block, comes only of a refusal (refusingOperand), so its body runs only after
// one.
func (o *readOrder) refusingCondition(statement *ast.IfStmt, previous ast.Stmt, in branch) bool {
	assigned := previous
	if statement.Init != nil {
		assigned = statement.Init
	}
	return !slices.ContainsFunc(disjuncts(statement.Cond), func(operand ast.Expr) bool { return !o.refusingOperand(operand, assigned, in) })
}

// refusingOperand reports whether operand is true only where a refusal was written: `!f(…)` for a
// function f Census.RowIndependent names that is handed the http.ResponseWriter (refuser), or `!ok`
// for a bool ok that assigned, the statement before it, takes from such a call (refusalAssigns).
func (o *readOrder) refusingOperand(operand ast.Expr, assigned ast.Stmt, in branch) bool {
	negated, ok := ast.Unparen(operand).(*ast.UnaryExpr)
	if !ok || negated.Op != token.NOT {
		return false
	}
	switch x := ast.Unparen(negated.X).(type) {
	case *ast.CallExpr:
		return o.refuser(x, in.flags)
	case *ast.Ident:
		variable := o.c.pass.TypesInfo.Uses[x]
		return variable != nil && assigned != nil && o.refusalAssigns(assigned, variable, in)
	}
	return false
}

// refusalAssigns reports whether statement assigns variable, on every path through it, the result
// of a call of a refuser: an assignment of one such call, or an if with an else each of whose
// branches ends so.
func (o *readOrder) refusalAssigns(statement ast.Stmt, variable types.Object, in branch) bool {
	switch x := statement.(type) {
	case *ast.AssignStmt:
		if len(x.Rhs) != 1 {
			return false
		}
		c, isCall := ast.Unparen(x.Rhs[0]).(*ast.CallExpr)
		return isCall && o.refuser(c, in.flags) && slices.ContainsFunc(x.Lhs, func(target ast.Expr) bool {
			ident, ok := target.(*ast.Ident)
			return ok && o.c.pass.TypesInfo.ObjectOf(ident) == variable
		})
	case *ast.IfStmt:
		if x.Else == nil || len(x.Body.List) == 0 || !o.refusalAssigns(x.Body.List[len(x.Body.List)-1], variable, in) {
			return false
		}
		return o.refusalAssigns(x.Else, variable, in)
	case *ast.BlockStmt:
		return len(x.List) > 0 && o.refusalAssigns(x.List[len(x.List)-1], variable, in)
	}
	return false
}

// refuser reports whether c calls a function Census.RowIndependent names, under one of flags where
// the table names it so, and hands it the http.ResponseWriter: a function that answers only a
// refusal, as its reason says.
func (o *readOrder) refuser(c *ast.CallExpr, flags []string) bool {
	fn := o.c.calledFunc(c)
	return fn != nil && o.admitted(funcName(fn), flags) && slices.ContainsFunc(c.Args, func(argument ast.Expr) bool {
		return namedKey(o.c.pass.TypesInfo.TypeOf(argument)) == "net/http.ResponseWriter"
	})
}

// admitted reports whether Census.RowIndependent names name, or names it under one of flags.
func (o *readOrder) admitted(name string, flags []string) bool {
	if _, independent := o.independent[name]; independent {
		return true
	}
	return slices.ContainsFunc(flags, func(flag string) bool {
		_, under := o.independent[name+" under "+flag]
		return under
	})
}

// flags is each conjunct of condition that reads a field Census.RowIndependent names
// ("<package>.<type>.<field>").
func (o *readOrder) flags(condition ast.Expr) []string {
	var flags []string
	for _, term := range conjuncts(condition) {
		selector, ok := ast.Unparen(term).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		selection, ok := o.c.pass.TypesInfo.Selections[selector]
		if !ok || selection.Kind() != types.FieldVal {
			continue
		}
		recv := namedOf(selection.Recv())
		if recv == nil || recv.Obj().Pkg() == nil {
			continue
		}
		name := recv.Obj().Pkg().Name() + "." + recv.Obj().Name() + "." + selector.Sel.Name
		if _, named := o.independent[name]; named {
			flags = append(flags, name)
		}
	}
	return flags
}

// everyPath reports whether c, a call under statement, runs on every path through it: under an
// expression statement, an assignment, a declaration, or an if's own statement or condition, and
// under no block, no function literal and no operand of && or || but the first. A worker called
// so has run its read check before any statement after this one.
func everyPath(statement ast.Stmt, c *ast.CallExpr) bool {
	var roots []ast.Node
	switch s := statement.(type) {
	case *ast.ExprStmt, *ast.AssignStmt, *ast.DeclStmt:
		roots = []ast.Node{s}
	case *ast.IfStmt:
		if s.Init != nil {
			roots = append(roots, s.Init)
		}
		roots = append(roots, s.Cond)
	}
	found := false
	var visit func(ast.Node) bool
	visit = func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if x.Op == token.LAND || x.Op == token.LOR {
				ast.Inspect(x.X, visit)
				return false
			}
		case *ast.CallExpr:
			found = found || x == c
		}
		return !found
	}
	for _, root := range roots {
		ast.Inspect(root, visit)
	}
	return found
}

// call reads c, a call of n before n's read check in a branch whose conditions read flags: a
// builtin, a conversion, a function outside the module that sends no statement and writes nothing
// to the http.ResponseWriter, or a function Census.RowIndependent names (admitted) comes first
// with nothing found; a function of package api whose own read check comes first (a worker)
// answers that check; any other call is a fault.
func (o *readOrder) call(n *node, c *ast.CallExpr, flags []string) ([]string, []finding) {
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
		if writes := o.writesAnswer(c, fn); writes {
			what = "a write to the http.ResponseWriter, " + types.ExprString(c.Fun) + ","
			break
		}
		if !sendsStatement(fn) {
			return nil, nil
		}
		what = "a statement " + funcName(fn) + " sends"
	default:
		name := funcName(fn)
		if o.admitted(name, flags) {
			return nil, nil
		}
		what = "a call of " + name
		callee := o.c.nodeOf(fn)
		if callee != nil && name != readCheckName {
			if read := o.function(callee); len(read.found) > 0 {
				return read.found, read.faults
			}
		}
		if name == readCheckName || callee != nil && o.helper(callee) {
			return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: "it calls its read check " + name +
				" outside a top-level `if …; return` of its own, so the READ-FIRST rule cannot tell that the check runs first on every path"}}
		}
	}
	return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: what + " comes before its read check (" + readCheckName +
		"): only the request's shape and the caller's class and scopes may come first (Census.RowIndependent), so move it after the check"}}
}

// writesAnswer reports whether c, a call of fn, a function outside the module, can write the answer:
// a method of the http.ResponseWriter but Header, or a function handed it.
func (o *readOrder) writesAnswer(c *ast.CallExpr, fn *types.Func) bool {
	info := o.c.pass.TypesInfo
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && fn.Name() != "Header" && namedKey(info.TypeOf(selector.X)) == "net/http.ResponseWriter" {
		return true
	}
	return slices.ContainsFunc(c.Args, func(argument ast.Expr) bool { return namedKey(info.TypeOf(argument)) == "net/http.ResponseWriter" })
}

// before is the faults of exprs, the statements and operands of n that run before its read check.
func (o *readOrder) before(n *node, exprs []ast.Node) []finding {
	var faults []finding
	for _, each := range exprs {
		for _, c := range callsIn(each) {
			if found, more := o.call(n, c, nil); len(found) > 0 {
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
// the check it calls, before the if's own statement and the operands before that one, and the
// faults of the operands that do not come only of a refusal: one before the check that is no
// refusingOperand, which takes the branch with no refusal, and a conjunct of the check's term
// but a nil guard, which skips the check where it is false.
func (o *readOrder) checkStatement(n *node, statement ast.Stmt) (check string, before []ast.Node, faults []finding, ok bool) {
	ifStmt, isIf := statement.(*ast.IfStmt)
	if !isIf || len(ifStmt.Body.List) == 0 {
		return "", nil, nil, false
	}
	if _, returns := ifStmt.Body.List[len(ifStmt.Body.List)-1].(*ast.ReturnStmt); !returns {
		return "", nil, nil, false
	}
	if ifStmt.Init != nil {
		before = append(before, ifStmt.Init)
	}
	fault := func(at ast.Expr, message string) {
		faults = append(faults, finding{at: at.Pos(), check: checkRule, subject: n.function(), message: "an operand of the condition of its read check, " +
			types.ExprString(at) + ", " + message + ": only a refusal may come of an operand of the check's condition, as of a return before it"})
	}
	var operands []ast.Expr
	for _, term := range disjuncts(ifStmt.Cond) {
		if check, skips := o.checkTerm(n, term); check != "" {
			for _, guard := range skips {
				fault(guard, "skips the check where it is false")
			}
			for _, operand := range operands {
				if !o.refusingOperand(operand, ifStmt.Init, branch{}) {
					fault(operand, "takes the branch with no refusal of its own")
				}
			}
			return check, before, faults, true
		}
		before = append(before, term)
		operands = append(operands, term)
	}
	return "", nil, nil, false
}

// checkTerm is the check term calls where it is an && whose last operand is `!check(…)`, with check
// a read check (readCheck), and each conjunct before that one but a nil guard (`f != nil` for the
// func value f it calls), each of which skips the check; "" for any other term.
func (o *readOrder) checkTerm(n *node, term ast.Expr) (check string, skips []ast.Expr) {
	terms := conjuncts(term)
	negated, isNot := ast.Unparen(terms[len(terms)-1]).(*ast.UnaryExpr)
	if !isNot || negated.Op != token.NOT {
		return "", nil
	}
	c, isCall := ast.Unparen(negated.X).(*ast.CallExpr)
	if !isCall {
		return "", nil
	}
	check = o.readCheck(n, c)
	if check == "" {
		return "", nil
	}
	for _, guard := range terms[:len(terms)-1] {
		if !nilGuard(guard, c) {
			skips = append(skips, guard)
		}
	}
	return check, skips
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
	var in branch
	for _, statement := range h.body.List {
		if !calls(statement) {
			in = o.statements(h, []ast.Stmt{statement}, in, &read)
			continue
		}
		if check, before, faults, ok := o.checkStatement(h, statement); ok && check == readCheckName {
			read.faults = append(read.faults, faults...)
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
