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

const (
	hidesRowField = "HidesRow"
	readCheckName = "api.server.requireCallerReads"
	heldKeyName   = "api.server.answerHeldKey"
	readFirstKey  = "readfirst "
)

func isReadCheck(name string) bool {
	return name == readCheckName || name == "api.server.requireHandOnReadsV1"
}

type readOrder struct {
	c           *checker
	independent map[string]string
	read        map[*node]readFirstOf
	helpers     map[*node]readFirstOf
}

type readFirstOf struct {
	found  []string
	faults []finding
}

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

func (o *readOrder) worker(c *ast.CallExpr) bool {
	fn := o.c.calledFunc(c)
	if fn == nil {
		return false
	}
	callee := o.c.nodeOf(fn)
	return callee != nil && !isReadCheck(funcName(fn)) && len(o.function(callee).found) > 0
}

func (o *readOrder) routeFaults(handler *node) []finding {
	var faults []finding
	seen := map[*node]bool{}
	var visit func(*node)
	visit = func(n *node) {
		if n == nil || !n.api || n.body == nil || isReadCheck(n.name) || seen[n] {
			return
		}
		seen[n] = true
		o.c.meet(n, readOrderWalk)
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
			for _, callee := range o.c.callEdges(c, everyView) {
				if !o.admitted(callee.name, nil) {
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

type branch struct {
	flags    []string
	refused  bool
	previous ast.Stmt
}

const earlyReturn = "it returns before its read check (" + readCheckName + ") where no refusal came first, so a request the check would refuse " +
	"is answered: return before the check only after a refusal, a call handed the http.ResponseWriter of a function Census.RowIndependent " +
	"names, or in an if whose every || operand is one negated (`if !requireX(w, …) { return }`)"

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

func returnsFalse(returned *ast.ReturnStmt) bool {
	if len(returned.Results) != 1 {
		return false
	}
	ident, ok := ast.Unparen(returned.Results[0]).(*ast.Ident)
	return ok && ident.Name == "false"
}

func (o *readOrder) refusingCondition(statement *ast.IfStmt, previous ast.Stmt, in branch) bool {
	assigned := previous
	if statement.Init != nil {
		assigned = statement.Init
	}
	return !slices.ContainsFunc(disjuncts(statement.Cond), func(operand ast.Expr) bool { return !o.refusingOperand(operand, assigned, in) })
}

func (o *readOrder) refusingOperand(operand ast.Expr, assigned ast.Stmt, in branch) bool {
	negated, ok := ast.Unparen(operand).(*ast.UnaryExpr)
	return ok && negated.Op == token.NOT && o.refusedWhereFalse(negated.X, assigned, in)
}

func (o *readOrder) refusedWhereFalse(value ast.Expr, assigned ast.Stmt, in branch) bool {
	switch x := ast.Unparen(value).(type) {
	case *ast.CallExpr:
		return o.refuser(x, in.flags)
	case *ast.Ident:
		variable := o.c.pass.TypesInfo.Uses[x]
		return variable != nil && assigned != nil && o.refusalAssigns(assigned, variable, in)
	}
	return false
}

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

func (o *readOrder) refuser(c *ast.CallExpr, flags []string) bool {
	fn := o.c.calledFunc(c)
	return fn != nil && o.admitted(funcName(fn), flags) && slices.ContainsFunc(c.Args, func(argument ast.Expr) bool {
		return namedKey(o.c.pass.TypesInfo.TypeOf(argument)) == "net/http.ResponseWriter"
	})
}

func (o *readOrder) admitted(name string, flags []string) bool {
	if _, independent := o.independent[name]; independent {
		return true
	}
	return slices.ContainsFunc(flags, func(flag string) bool {
		_, under := o.independent[name+" under "+flag]
		return under
	})
}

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
		if rendered := o.renderedBy(n, c, flags); rendered != "" {
			what = "a call of " + types.ExprString(c.Fun) + ", which runs " + rendered + " on a value it is handed,"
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
		if callee != nil && !isReadCheck(name) {
			if read := o.function(callee); len(read.found) > 0 {
				return read.found, read.faults
			}
		}
		if isReadCheck(name) || callee != nil && o.helper(callee) {
			return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: "it calls its read check " + name +
				" outside a top-level `if …; return` of its own, so the READ-FIRST rule cannot tell that the check runs first on every path"}}
		}
	}
	return nil, []finding{{at: c.Pos(), check: checkRule, subject: n.function(), message: what + " comes before its read check (" + readCheckName +
		"): only the request's shape and the caller's class and scopes may come first (Census.RowIndependent), so move it after the check"}}
}

func (o *readOrder) renderedBy(n *node, c *ast.CallExpr, flags []string) string {
	for _, each := range n.calls {
		if each.expr != c {
			continue
		}
		for _, rendered := range each.renders {
			if !o.admitted(rendered.name, flags) {
				return rendered.name
			}
		}
	}
	return ""
}

func (o *readOrder) writesAnswer(c *ast.CallExpr, fn *types.Func) bool {
	info := o.c.pass.TypesInfo
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && fn.Name() != "Header" && namedKey(info.TypeOf(selector.X)) == "net/http.ResponseWriter" {
		return true
	}
	return slices.ContainsFunc(c.Args, func(argument ast.Expr) bool { return namedKey(info.TypeOf(argument)) == "net/http.ResponseWriter" })
}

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
	var operands []ast.Expr
	for _, term := range disjuncts(ifStmt.Cond) {
		if check, c, skips := o.checkTerm(n, term); check != "" {
			for _, guard := range skips {
				faults = append(faults, conditionFault(n, guard, "skips the check where it is false"))
			}
			for _, operand := range operands {
				if !o.refusingOperand(operand, ifStmt.Init, branch{}) {
					faults = append(faults, conditionFault(n, operand, "takes the branch with no refusal of its own"))
				}
			}
			return check, before, append(faults, o.operandFaults(n, c)...), true
		}
		before = append(before, term)
		operands = append(operands, term)
	}
	return "", nil, nil, false
}

func conditionFault(n *node, operand ast.Expr, message string) finding {
	return finding{at: operand.Pos(), check: checkRule, subject: n.function(), message: "an operand of the condition of its read check, " +
		types.ExprString(operand) + ", " + message + ": only a refusal may come of an operand of the check's condition, as of a return before it"}
}

func (o *readOrder) checkTerm(n *node, term ast.Expr) (check string, c *ast.CallExpr, skips []ast.Expr) {
	terms := conjuncts(term)
	negated, isNot := ast.Unparen(terms[len(terms)-1]).(*ast.UnaryExpr)
	if !isNot || negated.Op != token.NOT {
		return "", nil, nil
	}
	c, isCall := ast.Unparen(negated.X).(*ast.CallExpr)
	if !isCall {
		return "", nil, nil
	}
	check = o.readCheck(n, c)
	if check == "" {
		return "", nil, nil
	}
	for _, guard := range terms[:len(terms)-1] {
		if !nilGuard(guard, c) {
			skips = append(skips, guard)
		}
	}
	return check, c, skips
}

func (o *readOrder) operandFaults(n *node, check *ast.CallExpr) []finding {
	var faults []finding
	for _, operand := range append([]ast.Expr{check.Fun}, check.Args...) {
		for _, c := range callsIn(operand) {
			for _, each := range n.calls {
				if each.expr != c {
					continue
				}
				name := types.ExprString(c.Fun)
				switch {
				case each.called != nil:
					name = funcName(each.called)
				case isFuncLit(c.Fun):
					name = "a function literal"
				}
				what := "a call of " + name + ", which reads rows,"
				switch {
				case each.throughUnread:
					what = "a call through a value, " + name + ", which the census cannot follow,"
				case !o.c.reaches(each):
					continue
				}
				faults = append(faults, finding{at: c.Pos(), check: checkRule, subject: n.function(), message: what + " comes before its read check (" +
					readCheckName + ") in an argument of the check: only the request's shape and the caller's class and scopes may come first, so move it " +
					"after the check"})
			}
		}
	}
	return faults
}

func isFuncLit(expression ast.Expr) bool {
	_, ok := ast.Unparen(expression).(*ast.FuncLit)
	return ok
}

func nilGuard(guard ast.Expr, c *ast.CallExpr) bool {
	compared, ok := ast.Unparen(guard).(*ast.BinaryExpr)
	if !ok || compared.Op != token.NEQ {
		return false
	}
	nilIdent, isNil := ast.Unparen(compared.Y).(*ast.Ident)
	return isNil && nilIdent.Name == "nil" && types.ExprString(compared.X) == types.ExprString(c.Fun)
}

func (o *readOrder) readCheck(n *node, c *ast.CallExpr) string {
	if fn := o.c.calledFunc(c); fn != nil {
		name := funcName(fn)
		if isReadCheck(name) {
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

func (o *readOrder) helper(h *node) bool {
	if read, ok := o.helpers[h]; ok {
		return len(read.found) > 0
	}
	o.helpers[h] = readFirstOf{}
	read := o.helperFirst(h)
	o.helpers[h] = read
	return len(read.found) > 0
}

func (o *readOrder) helperFirst(h *node) readFirstOf {
	var read readFirstOf
	if !h.api || h.body == nil {
		return read
	}
	calls := func(node ast.Node) bool {
		return slices.ContainsFunc(callsIn(node), func(c *ast.CallExpr) bool {
			fn := o.c.calledFunc(c)
			return fn != nil && isReadCheck(funcName(fn))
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
		if check, before, faults, ok := o.checkStatement(h, statement); ok && isReadCheck(check) {
			read.faults = append(read.faults, faults...)
			read.faults = append(read.faults, o.before(h, before)...)
			read.found = []string{h.name + " " + check}
			return read
		}
		returned, isReturn := statement.(*ast.ReturnStmt)
		if isReturn && len(returned.Results) == 1 {
			var before []ast.Expr
			for _, term := range conjuncts(returned.Results[0]) {
				if c, isCall := ast.Unparen(term).(*ast.CallExpr); isCall {
					if fn := o.c.calledFunc(c); fn != nil && isReadCheck(funcName(fn)) {
						for _, operand := range before {
							faults := o.before(h, []ast.Node{operand})
							if len(faults) == 0 && !o.refusedWhereFalse(operand, in.previous, in) {
								faults = []finding{conditionFault(h, operand, "skips the check where it is false")}
							}
							read.faults = append(read.faults, faults...)
						}
						read.faults = append(read.faults, o.operandFaults(h, c)...)
						read.found = []string{h.name + " " + funcName(fn)}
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

func disjuncts(expression ast.Expr) []ast.Expr {
	if either, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && either.Op == token.LOR {
		return append(disjuncts(either.X), disjuncts(either.Y)...)
	}
	return []ast.Expr{expression}
}

func conjuncts(expression ast.Expr) []ast.Expr {
	if both, ok := ast.Unparen(expression).(*ast.BinaryExpr); ok && both.Op == token.LAND {
		return append(conjuncts(both.X), conjuncts(both.Y)...)
	}
	return []ast.Expr{expression}
}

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
