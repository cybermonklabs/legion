package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// readLoopForm holds n, routeLayers or judgeStep, to one loop over table that visits each row once,
// in the order a request meets them: judgeStep's `for _, layer := range routeLayerTable`, and
// routeLayers' `for i := len(routeLayerTable) - 1; i >= 0; i-- { layer := routeLayerTable[i] … }`,
// whose body writes i nowhere, each a statement of n's own body that no statement before it can
// branch past. Each other loop of loops, n's loops whose header names table, is a fault. The
// loop's body is held by readRowBody, and the arguments of its calls of the row's fields by
// readRowArguments.
func (r *reader) readLoopForm(n *node, table *types.Var, loops []ast.Node) {
	field, form := "judge", "`for _, layer := range routeLayerTable`"
	if n.name == routeLayersName {
		field, form = "wrap", "`for i := len(routeLayerTable) - 1; i >= 0; i-- { layer := routeLayerTable[i] … }`, whose body writes i nowhere"
	}
	var accepted ast.Node
	for index, statement := range n.body.List {
		if !slices.Contains(loops, ast.Node(statement)) {
			continue
		}
		row, body := r.rowLoop(statement, table, field)
		if row == nil {
			continue
		}
		accepted = statement
		for _, before := range n.body.List[:index] {
			if at := branchIn(before); at != nil && !slices.Contains(loops, ast.Node(before)) {
				r.layerFault(at.Pos(), n.name, "it branches here before routeLayerTable's loop, so a step can skip every row of the table: branch in the loop, at a row's applies guard alone")
			}
		}
		r.readRowBody(n, statement, row, field, body)
		r.readRowArguments(n, statement, row)
		break
	}
	for _, loop := range loops {
		if loop != accepted {
			r.layerFault(loop.Pos(), n.name, "it loops over routeLayerTable here in a form the census does not read as visiting each row once, in the order a request meets them: "+
				"write the loop as a statement of its own body, "+form)
		}
	}
}

// rowLoop is the row local of loop, and the statements of its body after the row's definition,
// where loop has the form readLoopForm holds the function that calls field to; nil otherwise.
func (r *reader) rowLoop(loop ast.Stmt, table *types.Var, field string) (types.Object, []ast.Stmt) {
	info := r.pass.TypesInfo
	names := func(expression ast.Expr, object types.Object) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && object != nil && info.Uses[ident] == object
	}
	if field == "judge" {
		x, ok := loop.(*ast.RangeStmt)
		if !ok || x.Tok != token.DEFINE || !names(x.X, table) {
			return nil, nil
		}
		key, _ := x.Key.(*ast.Ident)
		value, _ := x.Value.(*ast.Ident)
		if key == nil || key.Name != "_" || value == nil || info.Defs[value] == nil {
			return nil, nil
		}
		return info.Defs[value], x.Body.List
	}
	x, ok := loop.(*ast.ForStmt)
	if !ok || len(x.Body.List) == 0 {
		return nil, nil
	}
	init, _ := x.Init.(*ast.AssignStmt)
	if init == nil || init.Tok != token.DEFINE || len(init.Lhs) != 1 || len(init.Rhs) != 1 {
		return nil, nil
	}
	index, _ := init.Lhs[0].(*ast.Ident)
	start, _ := ast.Unparen(init.Rhs[0]).(*ast.BinaryExpr)
	condition, _ := ast.Unparen(x.Cond).(*ast.BinaryExpr)
	post, _ := x.Post.(*ast.IncDecStmt)
	define, _ := x.Body.List[0].(*ast.AssignStmt)
	if index == nil || start == nil || condition == nil || post == nil || define == nil || define.Tok != token.DEFINE || len(define.Lhs) != 1 || len(define.Rhs) != 1 {
		return nil, nil
	}
	counter := info.Defs[index]
	local, _ := define.Lhs[0].(*ast.Ident)
	element, _ := ast.Unparen(define.Rhs[0]).(*ast.IndexExpr)
	switch {
	case counter == nil || local == nil || info.Defs[local] == nil || element == nil,
		start.Op != token.SUB || !r.measures(start.X, table) || !intLiteral(start.Y, "1"),
		condition.Op != token.GEQ || !names(condition.X, counter) || !intLiteral(condition.Y, "0"),
		post.Tok != token.DEC || !names(post.X, counter),
		!names(element.X, table) || !names(element.Index, counter),
		writesVar(info, x.Body, counter, true):
		return nil, nil
	}
	return info.Defs[local], x.Body.List[1:]
}

// measures reports whether expression is len(table).
func (r *reader) measures(expression ast.Expr, table *types.Var) bool {
	measure, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok || len(measure.Args) != 1 {
		return false
	}
	builtin, ok := r.pass.TypesInfo.Uses[namingIdent(measure.Fun)].(*types.Builtin)
	operand, named := ast.Unparen(measure.Args[0]).(*ast.Ident)
	return ok && builtin.Name() == "len" && named && r.pass.TypesInfo.Uses[operand] == table
}

// intLiteral reports whether expression is the integer literal value.
func intLiteral(expression ast.Expr, value string) bool {
	literal, ok := ast.Unparen(expression).(*ast.BasicLit)
	return ok && literal.Kind == token.INT && literal.Value == value
}

// writesVar reports whether node assigns variable, steps it or ranges into it, its declaration
// aside, or, where address is set, takes its address.
func writesVar(info *types.Info, node ast.Node, variable types.Object, address bool) bool {
	names := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.Uses[ident] == variable
	}
	written := false
	ast.Inspect(node, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			written = written || slices.ContainsFunc(x.Lhs, names)
		case *ast.IncDecStmt:
			written = written || names(x.X)
		case *ast.RangeStmt:
			written = written || x.Key != nil && names(x.Key) || x.Value != nil && names(x.Value)
		case *ast.UnaryExpr:
			written = written || address && x.Op == token.AND && names(x.X)
		}
		return !written
	})
	return written
}

// readRowBody holds the body of n's table loop, statements after the row's definition, to meeting
// each row the call meets: before the row's call of field (judge or wrap), nothing branches but
// the row's own applies guard, `if !layer.applies(…) { continue }` before the call or
// `if layer.applies(…) { … }` around it, and the call is a statement of the loop's body
// (rowCall); after it, the loop is left only as readAfterRow allows.
func (r *reader) readRowBody(n *node, loop ast.Node, row types.Object, field string, statements []ast.Stmt) {
	guarded := false
	var trailing []ast.Stmt
	for index := 0; index < len(statements); index++ {
		statement := statements[index]
		if results, ok := r.rowCall(statement, row, field); ok {
			if !guarded {
				r.layerFault(statement.Pos(), n.name, "it calls the row's "+field+" outside the row's applies guard, so it meets rows the call does not: "+
					"guard the call with `if !layer.applies(…) { continue }`")
			}
			after := slices.Concat(statements[index+1:], trailing)
			if guard, isIf := statement.(*ast.IfStmt); isIf {
				after = slices.Concat([]ast.Stmt{guard}, after)
			}
			r.readAfterRow(n, field, results, after, false, false)
			return
		}
		if guard, around, ok := r.appliesGuard(statement, row); ok && !guarded {
			guarded = true
			if around {
				trailing = slices.Concat(statements[index+1:], trailing)
				statements, index = guard.Body.List, -1
			}
			continue
		}
		if at := branchIn(statement); at != nil {
			r.layerFault(at.Pos(), n.name, "it branches here before the row's "+field+", where only the row's own applies guard may, so the loop can skip a row the call meets: "+
				"branch before the "+field+" by `if !layer.applies(…) { continue }` alone")
		}
	}
	r.layerFault(loop.Pos(), n.name, "its loop over routeLayerTable calls the row's "+field+" in no statement of the loop's body the census can read the rows after it by: "+
		"call it as a statement of its own after the row's applies guard")
}

// rowCall reports whether statement calls row's field as a statement of its own: an assignment of
// the call's results, an if whose init is one, or the call alone; and answers each variable the
// call's results are assigned to.
func (r *reader) rowCall(statement ast.Stmt, row types.Object, field string) (map[types.Object]bool, bool) {
	info := r.pass.TypesInfo
	assign, _ := statement.(*ast.AssignStmt)
	switch x := statement.(type) {
	case *ast.ExprStmt:
		return nil, r.rowFieldCall(x.X, row, field)
	case *ast.IfStmt:
		assign, _ = x.Init.(*ast.AssignStmt)
	}
	if assign == nil || len(assign.Rhs) != 1 || !r.rowFieldCall(assign.Rhs[0], row, field) {
		return nil, false
	}
	results := map[types.Object]bool{}
	for _, target := range assign.Lhs {
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok && info.ObjectOf(ident) != nil {
			results[info.ObjectOf(ident)] = true
		}
	}
	return results, true
}

// rowFieldCall reports whether expression calls row's field.
func (r *reader) rowFieldCall(expression ast.Expr, row types.Object, field string) bool {
	c, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok {
		return false
	}
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != field {
		return false
	}
	local, ok := ast.Unparen(selector.X).(*ast.Ident)
	return ok && r.pass.TypesInfo.Uses[local] == row
}

// appliesGuard reports whether statement is row's applies guard: `if !row.applies(…) { continue }`,
// or `if row.applies(…) { … }` (around), with no init and no else.
func (r *reader) appliesGuard(statement ast.Stmt, row types.Object) (*ast.IfStmt, bool, bool) {
	guard, ok := statement.(*ast.IfStmt)
	if !ok || guard.Init != nil || guard.Else != nil {
		return nil, false, false
	}
	if r.rowFieldCall(guard.Cond, row, "applies") {
		return guard, true, true
	}
	negated, ok := ast.Unparen(guard.Cond).(*ast.UnaryExpr)
	if !ok || negated.Op != token.NOT || !r.rowFieldCall(negated.X, row, "applies") || len(guard.Body.List) != 1 {
		return nil, false, false
	}
	branch, ok := guard.Body.List[0].(*ast.BranchStmt)
	return guard, false, ok && branch.Tok == token.CONTINUE && branch.Label == nil
}

// readAfterRow holds statements, those after the row's call of field, to leaving the loop only by
// a return in a branch the judge's answer decides (answers, read off results), where answered
// marks statements inside such a branch: a goto, a labeled break or continue, a break of the
// loop itself, and a return anywhere else are faults, since each skips the rows after this one.
// A wrap answers nothing that decides a return, so the loop of routeLayers is left at its end
// alone. nested marks statements in an inner loop, switch or select, whose break leaves that
// statement alone.
func (r *reader) readAfterRow(n *node, field string, results map[types.Object]bool, statements []ast.Stmt, answered, nested bool) {
	for _, statement := range statements {
		leaves := false
		switch x := statement.(type) {
		case *ast.ReturnStmt:
			leaves = !answered
		case *ast.BranchStmt:
			leaves = x.Tok == token.GOTO || x.Label != nil || x.Tok == token.BREAK && !nested
		case *ast.LabeledStmt:
			r.readAfterRow(n, field, results, []ast.Stmt{x.Stmt}, answered, nested)
		case *ast.BlockStmt:
			r.readAfterRow(n, field, results, x.List, answered, nested)
		case *ast.IfStmt:
			r.readAfterRow(n, field, results, x.Body.List, answered || r.answers(x.Cond, results), nested)
			if x.Else != nil {
				r.readAfterRow(n, field, results, []ast.Stmt{x.Else}, answered, nested)
			}
		case *ast.SwitchStmt:
			for _, clause := range x.Body.List {
				clause := clause.(*ast.CaseClause)
				decided := x.Tag == nil && len(clause.List) > 0 && !slices.ContainsFunc(clause.List, func(condition ast.Expr) bool { return !r.answers(condition, results) })
				r.readAfterRow(n, field, results, clause.Body, answered || decided, true)
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range x.Body.List {
				r.readAfterRow(n, field, results, clause.(*ast.CaseClause).Body, answered, true)
			}
		case *ast.SelectStmt:
			for _, clause := range x.Body.List {
				r.readAfterRow(n, field, results, clause.(*ast.CommClause).Body, answered, true)
			}
		case *ast.ForStmt:
			r.readAfterRow(n, field, results, x.Body.List, answered, true)
		case *ast.RangeStmt:
			r.readAfterRow(n, field, results, x.Body.List, answered, true)
		}
		switch {
		case !leaves:
		case field == "wrap":
			r.layerFault(statement.Pos(), n.name, "it leaves routeLayerTable's loop here after the row's wrap, so the loop skips the rows after it though the request meets them: "+
				"let each row's wrap run to the loop's end")
		default:
			r.layerFault(statement.Pos(), n.name, "it leaves routeLayerTable's loop here after the row's judge other than by a return in a branch that judge's answer decides, "+
				"so the loop skips the rows after it though the call meets them: return after the judge only where its answer (a refusal, an error, a verdict) holds")
		}
	}
}

// answers reports whether condition holds only where the row's judge answered something, read off
// results, the variables its call's results are assigned to: one of them, or a field of one, that
// is not nil or that is true; errors.Is or errors.As of one against a target that is not nil; an
// && of which one side answers, or an || of which both do.
func (r *reader) answers(condition ast.Expr, results map[types.Object]bool) bool {
	info := r.pass.TypesInfo
	switch x := ast.Unparen(condition).(type) {
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			return r.answers(x.X, results) || r.answers(x.Y, results)
		case token.LOR:
			return r.answers(x.X, results) && r.answers(x.Y, results)
		case token.NEQ:
			return isNil(info, x.Y) && readsResult(info, x.X, results) || isNil(info, x.X) && readsResult(info, x.Y, results)
		}
	case *ast.CallExpr:
		fn := r.valueFunc(x.Fun)
		return fn != nil && (fn.FullName() == "errors.Is" || fn.FullName() == "errors.As") && len(x.Args) == 2 &&
			readsResult(info, x.Args[0], results) && !isNil(info, x.Args[1])
	case *ast.Ident, *ast.SelectorExpr:
		t := info.TypeOf(x)
		if t == nil {
			return false
		}
		basic, ok := t.Underlying().(*types.Basic)
		return ok && basic.Info()&types.IsBoolean != 0 && readsResult(info, x, results)
	}
	return false
}

// readsResult reports whether expression is one of results, or a field of one.
func readsResult(info *types.Info, expression ast.Expr, results map[types.Object]bool) bool {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.Ident:
			return results[info.Uses[x]]
		case *ast.SelectorExpr:
			if selection, ok := info.Selections[x]; !ok || selection.Kind() != types.FieldVal {
				return false
			}
			expression = x.X
		default:
			return false
		}
	}
}

// isNil reports whether expression is nil.
func isNil(info *types.Info, expression ast.Expr) bool {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := info.Uses[ident].(*types.Nil)
	return isNil
}

// branchIn is the first statement of node, its function literals' aside, that can skip the
// statements after it: a branch, a loop, a return, a jump or a label a jump can name; nil where
// there is none.
func branchIn(node ast.Node) ast.Node {
	var found ast.Node
	ast.Inspect(node, func(visited ast.Node) bool {
		switch visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt, *ast.ReturnStmt, *ast.BranchStmt, *ast.LabeledStmt:
			if found == nil {
				found = visited
			}
		}
		return found == nil
	})
	return found
}
