//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

const readOnlyCommand = "read-only command"

func (s *writeGuardGraph) plainVariable(expr ast.Expr) *types.Var {
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		return s.variable(id)
	}
	return nil
}

func blankName(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "_"
}

func (s *writeGuardGraph) isUnmodified(v *types.Var) bool {
	return v != nil && len(s.values[v]) == 0 && len(s.results[v]) == 0 && !s.takeOpaque[v]
}

func (s *writeGuardGraph) isErrNotNilCheck(cond ast.Expr, errVar *types.Var) bool {
	binary, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || binary.Op != token.NEQ || errVar == nil {
		return false
	}
	return s.plainVariable(binary.X) == errVar && s.info.Types[binary.Y].IsNil() ||
		s.plainVariable(binary.Y) == errVar && s.info.Types[binary.X].IsNil()
}

func (s *writeGuardGraph) isNonNilError(expr ast.Expr, checkedErr *types.Var) bool {
	if checkedErr != nil && s.plainVariable(expr) == checkedErr {
		return true
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch rawFunctionSite(s.called(call.Fun)) {
	case "errors.New", "fmt.Errorf", guardModule + "pgdsn.ConnectError":
		return true
	}
	return false
}

func (s *writeGuardGraph) returnsNil(stmt ast.Stmt) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	return ok && len(ret.Results) == 1 && s.info.Types[ret.Results[0]].IsNil()
}

func (s *writeGuardGraph) refuses(block *ast.BlockStmt, results int, checkedErr *types.Var) bool {
	if len(block.List) != 1 {
		return false
	}
	ret, ok := block.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != results || !s.isNonNilError(ret.Results[results-1], checkedErr) {
		return false
	}
	return !slices.ContainsFunc(ret.Results[:results-1], func(value ast.Expr) bool { return !s.info.Types[value].IsNil() })
}

func (s *writeGuardGraph) checkedCall(stmt ast.Stmt, results int) *ast.CallExpr {
	branch, ok := stmt.(*ast.IfStmt)
	if !ok || branch.Else != nil {
		return nil
	}
	assign, ok := branch.Init.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
		return nil
	}
	last := len(assign.Lhs) - 1
	if slices.ContainsFunc(assign.Lhs[:last], func(left ast.Expr) bool { return !blankName(left) }) {
		return nil
	}
	call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
	err := s.plainVariable(assign.Lhs[last])
	if !ok || !s.isErrNotNilCheck(branch.Cond, err) || !s.refuses(branch.Body, results, err) {
		return nil
	}
	return call
}

func (s *writeGuardGraph) checkedAcquisition(statements []ast.Stmt) (*ast.CallExpr, *types.Var) {
	if len(statements) < 2 {
		return nil, nil
	}
	assign, ok := statements[0].(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
		return nil, nil
	}
	call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
	branch, checked := statements[1].(*ast.IfStmt)
	if !ok || !checked || branch.Init != nil || branch.Else != nil {
		return nil, nil
	}
	acquired, err := s.plainVariable(assign.Lhs[0]), s.plainVariable(assign.Lhs[1])
	if !s.isErrNotNilCheck(branch.Cond, err) || !s.refuses(branch.Body, 1, err) || !s.onlyRawResult(acquired, call, 0) {
		return nil, nil
	}
	return call, acquired
}

func (s *writeGuardGraph) usedOnlyAt(body *ast.BlockStmt, v *types.Var, permitted ...ast.Expr) bool {
	only := true
	ast.Inspect(body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if ok && s.info.Uses[id] == v && !slices.ContainsFunc(permitted, func(expr ast.Expr) bool { return ast.Unparen(expr) == id }) {
			only = false
		}
		return only
	})
	return only
}

func (s *writeGuardGraph) deferred(stmt ast.Stmt, receiver *types.Var, typ, name string) *ast.CallExpr {
	node, ok := stmt.(*ast.DeferStmt)
	if !ok || !guardMethod(s.called(node.Call.Fun), typ, name) || s.plainVariable(s.callReceiver(node.Call)) != receiver {
		return nil
	}
	return node.Call
}

func unnamedError(sig *types.Signature) bool {
	return sig != nil && sig.Results().Len() == 1 && sig.Results().At(0).Name() == ""
}

func definedCall(stmt ast.Stmt) *ast.CallExpr {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
		return nil
	}
	call, _ := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
	return call
}

func plainArguments(call *ast.CallExpr, others ...ast.Expr) bool {
	plain := true
	for _, arg := range call.Args {
		if slices.Contains(others, arg) {
			continue
		}
		ast.Inspect(arg, func(n ast.Node) bool {
			switch n.(type) {
			case nil, *ast.Ident, *ast.SelectorExpr, *ast.BasicLit, *ast.ParenExpr, *ast.CompositeLit, *ast.KeyValueExpr:
			default:
				plain = false
			}
			return plain
		})
	}
	return plain
}

func (s *writeGuardGraph) sameParameterField(a, b ast.Expr) bool {
	left, ok := ast.Unparen(a).(*ast.SelectorExpr)
	right, second := ast.Unparen(b).(*ast.SelectorExpr)
	if !ok || !second {
		return false
	}
	owner, field := s.plainVariable(left.X), s.info.Selections[left]
	return owner != nil && owner.Kind() == types.ParamVar && owner == s.plainVariable(right.X) &&
		field != nil && field.Kind() == types.FieldVal && !field.Indirect() && s.variable(left) == s.variable(right)
}

func (s *writeGuardGraph) auditReadOnlyCommand(use rawUse) bool {
	send, ok := use.at.(*ast.CallExpr)
	runner := s.rawUseOwner(use)
	if !ok || runner.object == nil || runner.body == nil || runner.sig == nil || runner.sig.Params().Len() < 3 || len(runner.body.List) < 2 ||
		rawFunctionSite(runner.object) != guardDispatch+"deliveryaudit.runStatement" ||
		!guardMethod(s.called(send.Fun), guardPGX+"/pgconn.PgConn", "ExecParams") || len(send.Args) < 2 {
		return false
	}
	check := s.checkedCall(runner.body.List[0], 1)
	if check == nil || len(check.Args) != 1 || definedCall(runner.body.List[1]) != send || !plainArguments(send) || !s.sameParameterField(check.Args[0], send.Args[1]) {
		return false
	}
	conn, receiver := runner.sig.Params().At(1), s.callReceiver(send)
	if s.plainVariable(receiver) != conn || !s.usedOnlyAt(runner.body, conn, receiver) {
		return false
	}
	checker := s.called(check.Fun)
	if rawFunctionSite(checker) != guardDispatch+"deliveryaudit.checkStatement" || !s.refusesTransactionText(s.declared[checker.Origin()]) {
		return false
	}
	uses := s.sourceUses[runner.object.Origin()]
	if len(uses) != 1 {
		return false
	}
	run := s.sourceInvocations[uses[0]]
	return run != nil && s.holdsReadOnlyTransaction(s.enclosingAt(run.Pos()), run)
}

func (s *writeGuardGraph) holdsReadOnlyTransaction(command *lockFunction, run *ast.CallExpr) bool {
	if command == nil || command.object == nil || command.body == nil || !unnamedError(command.sig) ||
		rawFunctionSite(command.object) != guardDispatch+"deliveryaudit.Run" || len(run.Args) < 2 {
		return false
	}
	rest := command.body.List
	var prepared, url *types.Var
	for prepared == nil || url == nil {
		if len(rest) == 0 {
			return false
		}
		if call := s.checkedCall(rest[0], 1); url == nil && call != nil && rawFunctionSite(s.called(call.Fun)) == guardModule+"pgdsn.Refusal" && len(call.Args) == 2 {
			if url = s.plainVariable(call.Args[1]); !s.isUnmodified(url) {
				return false
			}
			rest = rest[1:]
			continue
		}
		call, statements := s.checkedAcquisition(rest)
		if prepared != nil || call == nil || rawFunctionSite(s.called(call.Fun)) != guardDispatch+"deliveryaudit.prepare" {
			return false
		}
		prepared, rest = statements, rest[2:]
	}
	if len(rest) != 8 || !s.returnsNil(rest[7]) {
		return false
	}
	connect, conn := s.checkedAcquisition(rest)
	begin, tx := s.checkedAcquisition(rest[3:])
	if connect == nil || rawFunctionSite(s.called(connect.Fun)) != guardStore+".Connect" || len(connect.Args) != 3 || s.plainVariable(connect.Args[1]) != url ||
		begin == nil || !guardMethod(s.called(begin.Fun), guardPGX+".Conn", "BeginTx") || !s.readOnlyOptions(begin) {
		return false
	}
	closed, rolledBack := s.deferred(rest[2], conn, guardPGX+".Conn", "Close"), s.deferred(rest[5], tx, guardPGX+".Tx", "Rollback")
	lowered, ok := ast.Unparen(run.Args[1]).(*ast.CallExpr)
	if closed == nil || rolledBack == nil || !ok || !guardMethod(s.called(lowered.Fun), guardPGX+".Conn", "PgConn") ||
		!plainArguments(connect) || !plainArguments(closed) || !plainArguments(begin) || !plainArguments(rolledBack) || !plainArguments(run, run.Args[1]) {
		return false
	}
	loop, ok := rest[6].(*ast.RangeStmt)
	if !ok || loop.Tok != token.DEFINE || s.plainVariable(loop.X) != prepared || len(loop.Body.List) != 1 || s.checkedCall(loop.Body.List[0], 1) != run {
		return false
	}
	began, sent := s.callReceiver(begin), s.callReceiver(lowered)
	return s.plainVariable(began) == conn && s.plainVariable(sent) == conn &&
		s.usedOnlyAt(command.body, conn, s.callReceiver(closed), began, sent) && s.usedOnlyAt(command.body, tx, s.callReceiver(rolledBack))
}

func (s *writeGuardGraph) refusesTransactionText(check *lockFunction) bool {
	if check == nil || check.body == nil || !unnamedError(check.sig) || check.sig.Params().Len() != 1 ||
		len(check.body.List) != 6 || !s.returnsNil(check.body.List[5]) {
		return false
	}
	sql := check.sig.Params().At(0)
	var scan *types.Var
	var drained, complete, control, mode bool
	for _, stmt := range check.body.List[:5] {
		switch {
		case scan == nil && s.tokenScan(stmt, sql) != nil:
			scan = s.tokenScan(stmt, sql)
		case scan != nil && !drained && s.drainsTokenScanner(stmt, scan):
			drained = true
		case drained && !complete && s.refusesIncompleteScan(stmt, scan):
			complete = true
		case !control && s.refusesTransactionControl(stmt, sql):
			control = true
		case !mode && s.refusesReadOnlyMode(stmt, sql):
			mode = true
		default:
			return false
		}
	}
	return true
}

func (s *writeGuardGraph) callsOnText(expr ast.Expr, site string, sql *types.Var) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	return ok && rawFunctionSite(s.called(call.Fun)) == site && len(call.Args) == 1 && s.plainVariable(call.Args[0]) == sql
}

func (s *writeGuardGraph) callsOnScan(expr ast.Expr, scan *types.Var, name string) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	return ok && len(call.Args) == 0 && guardMethod(s.called(call.Fun), guardDispatch+"asof.TokenIterator", name) && s.plainVariable(s.callReceiver(call)) == scan
}

func (s *writeGuardGraph) tokenScan(stmt ast.Stmt, sql *types.Var) *types.Var {
	call := definedCall(stmt)
	if call == nil || !s.callsOnText(call, guardDispatch+"asof.Tokens", sql) {
		return nil
	}
	return s.plainVariable(stmt.(*ast.AssignStmt).Lhs[0])
}

func (s *writeGuardGraph) drainsTokenScanner(stmt ast.Stmt, scan *types.Var) bool {
	loop, ok := stmt.(*ast.ForStmt)
	if !ok || len(loop.Body.List) != 0 {
		return false
	}
	next := func(stmt ast.Stmt, tok token.Token) *types.Var {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || assign.Tok != tok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !s.callsOnScan(assign.Rhs[0], scan, "Next") {
			return nil
		}
		return s.plainVariable(assign.Lhs[0])
	}
	read := next(loop.Init, token.DEFINE)
	if read == nil || next(loop.Post, token.ASSIGN) != read {
		return false
	}
	kind := func(expr ast.Expr) bool {
		field, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		return ok && field.Sel.Name == "Kind" && s.plainVariable(field.X) == read
	}
	end := func(expr ast.Expr) bool {
		value, ok := s.object(expr).(*types.Const)
		return ok && value.Pkg() != nil && value.Pkg().Path() == guardDispatch+"asof" && value.Name() == "End"
	}
	cond, ok := ast.Unparen(loop.Cond).(*ast.BinaryExpr)
	return ok && cond.Op == token.NEQ && (kind(cond.X) && end(cond.Y) || end(cond.X) && kind(cond.Y))
}

func (s *writeGuardGraph) refusesIncompleteScan(stmt ast.Stmt, scan *types.Var) bool {
	branch, ok := stmt.(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || !s.refuses(branch.Body, 1, nil) {
		return false
	}
	incomplete, ok := ast.Unparen(branch.Cond).(*ast.UnaryExpr)
	return ok && incomplete.Op == token.NOT && s.callsOnScan(incomplete.X, scan, "Complete")
}

func (s *writeGuardGraph) refusesTransactionControl(stmt ast.Stmt, sql *types.Var) bool {
	call := s.checkedCall(stmt, 1)
	return call != nil && s.callsOnText(call, guardStore+".CheckTransactionControl", sql)
}

func (s *writeGuardGraph) refusesReadOnlyMode(stmt ast.Stmt, sql *types.Var) bool {
	branch, ok := stmt.(*ast.IfStmt)
	if !ok || branch.Else != nil || !s.refuses(branch.Body, 1, nil) {
		return false
	}
	leaves := func(expr ast.Expr) bool { return s.callsOnText(expr, guardDispatch+"asof.LeavesReadOnly", sql) }
	if branch.Init != nil {
		call := definedCall(branch.Init)
		if call == nil || !leaves(call) {
			return false
		}
		mode := s.plainVariable(branch.Init.(*ast.AssignStmt).Lhs[0])
		leaves = func(expr ast.Expr) bool { return mode != nil && s.plainVariable(expr) == mode }
	}
	empty := func(expr ast.Expr) bool {
		text, ok := s.text(expr)
		return ok && text == ""
	}
	cond, ok := ast.Unparen(branch.Cond).(*ast.BinaryExpr)
	return ok && cond.Op == token.NEQ && (leaves(cond.X) && empty(cond.Y) || empty(cond.X) && leaves(cond.Y))
}
