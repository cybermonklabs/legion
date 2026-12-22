package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	// checkLayers is the check of the layer table, routeLayerTable: a row or a use of it the census
	// cannot read, a rule a row's wrap reaches that the row's judge does not, a call of a next-layer
	// parameter its function assigns a value the census cannot name, and a layer routeLayers wraps
	// the route's handler in, or a call judgeStep makes, outside the table's loop.
	checkLayers    = "layers"
	layerTableVar  = "routeLayerTable"
	layerTableName = "api." + layerTableVar
	// nextLayerCall is what a call of a next-layer parameter runs, in layerTable.calls: nothing.
	nextLayerCall = "next layer"
	rowAdvice     = "Name in the row the judge that calls the predicate its wrap decides by, so judgeStep judges the rule at the row routeLayers applies it from; " +
		"a stop the walk shows goes into capabilitycensus.Stops with its reason"
	// apiRouteName and routeHandlerField are package api's type of a route and its field that holds
	// the route's own handler, which routeLayers wraps.
	apiRouteName      = apiPath + ".apiRoute"
	routeHandlerField = "Handler"
)

// layerFields are the fields of a row of routeLayerTable, each naming a declared function: the
// condition under which a route runs the layer, the wrapper routeLayers puts around the route's
// handler, and the judge judgeStep runs in its place.
var layerFields = []string{"applies", "wrap", "judge"}

// layerRow is one row of routeLayerTable: where it is, and the function it names in each field.
type layerRow struct {
	at    token.Pos
	named map[string]*node
}

// layerTable is routeLayerTable read row by row (readLayers). calls is each call the table
// settles: a call through a row's field in the loops of routeLayers and judgeStep, which runs the
// functions the rows name in that field, and a call of a next-layer parameter, which runs nothing.
// handlers is the local each wrap call of routeLayers' loop is passed and assigns, the handler the
// loop wraps from row to row. owners is the declared function of package api each parameter is a
// parameter of; taken each such function a non-test file names but to call it or as a row's wrap;
// next what nextLayer read of each parameter.
type layerTable struct {
	rows     []layerRow
	calls    map[*call]layerCall
	handlers map[*call]*types.Var
	owners   map[*types.Var]*node
	taken    map[*types.Func]bool
	next     map[*types.Var]layerState
}

// layerCall is a call the layer table settles: the field of the rows whose functions it runs, or
// nextLayerCall; and the function whose body makes it.
type layerCall struct {
	runs string
	in   *node
}

type layerState uint8

const (
	layerUnread layerState = iota
	layerReading
	layerNext
	layerNotNext
)

// readLayers reads routeLayerTable's literal row by row, as rows reads the route table and
// bindings the going catalogue; reads each call through a row's applies, wrap or judge in the loops
// of routeLayers and judgeStep as a call of the functions the rows name there, and holds both
// functions to those loops (readLayerLoop, readLayersHandler, readStepCalls with stepCalls,
// Census.JudgeStepCalls, and readJudgeArguments); and reads each call of a next-layer parameter as
// no call (readNextLayers). A package with no routeLayerTable has none of these.
func (r *reader) readLayers(files []*ast.File, stepCalls map[string]string) {
	r.layerTable = layerTable{
		calls: map[*call]layerCall{}, handlers: map[*call]*types.Var{}, owners: map[*types.Var]*node{},
		taken: map[*types.Func]bool{}, next: map[*types.Var]layerState{},
	}
	table, _ := r.pass.Pkg.Scope().Lookup(layerTableVar).(*types.Var)
	if table == nil {
		return
	}
	wraps := r.readLayerRows(files, table)
	defined := map[*ast.Ident]bool{}
	for _, name := range []string{routeLayersName, judgeStepName} {
		for _, n := range r.named[name] {
			if !n.api {
				continue
			}
			r.readLayerLoop(n, table, defined)
			if name == routeLayersName {
				r.readLayersHandler(n)
			} else {
				r.readStepCalls(n, stepCalls)
				r.readJudgeArguments(n)
			}
		}
	}
	r.readLayerUses(files, table, defined, wraps)
	for _, n := range r.all {
		if n.api && n.object != nil {
			for _, param := range n.params {
				r.layerTable.owners[param] = n
			}
		}
	}
	r.readNextLayers()
}

// readLayerRows reads routeLayerTable's literal into r.layerTable.rows, with the fault of each row
// the census cannot read: one not keyed, since the census reads a row's functions by their keys,
// and one that names no field's function, or names it by a literal rather than a declared function.
// It answers the identifier each row's wrap names its function by.
func (r *reader) readLayerRows(files []*ast.File, table *types.Var) map[*ast.Ident]bool {
	wraps := map[*ast.Ident]bool{}
	value := astread.Value(files, layerTableVar)
	literal, ok := ast.Unparen(value).(*ast.CompositeLit)
	if !ok {
		at := table.Pos()
		if value != nil {
			at = value.Pos()
		}
		r.layerFault(at, layerTableName, "routeLayerTable is no composite literal, so the census cannot read the layers routeLayers applies and judgeStep judges: write it as a []routeLayer literal")
		return wraps
	}
	for _, element := range literal.Elts {
		fields, ok := ast.Unparen(element).(*ast.CompositeLit)
		if !ok {
			r.layerFault(element.Pos(), layerTableName, "the census cannot read this row of routeLayerTable: write it as a keyed routeLayer literal")
			continue
		}
		row := layerRow{at: element.Pos(), named: map[string]*node{}}
		keyed, read := true, map[string]bool{}
		for _, field := range fields.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				keyed = false
				break
			}
			key, _ := pair.Key.(*ast.Ident)
			if key == nil || !slices.Contains(layerFields, key.Name) {
				continue
			}
			read[key.Name] = true
			n := r.functionValue(pair.Value)
			switch {
			case n == nil:
				r.layerFault(pair.Value.Pos(), layerTableName, "this row's "+key.Name+" names no function the census can read: name the declared function its layer runs")
				continue
			case n.lit != nil:
				r.layerFault(pair.Value.Pos(), layerTableName, "this row's "+key.Name+" is a function literal, which the census cannot hold to its row as it does a declared function: name a declared function")
			}
			row.named[key.Name] = n
			if ident := namingIdent(pair.Value); key.Name == "wrap" && ident != nil {
				wraps[ident] = true
			}
		}
		if !keyed {
			r.layerFault(element.Pos(), layerTableName, "this row of routeLayerTable is not keyed, and the census reads a row's functions by their keys: key each of its fields")
			continue
		}
		for _, name := range layerFields {
			if !read[name] {
				r.layerFault(element.Pos(), layerTableName, "this row of routeLayerTable names no "+name+": name the declared function its layer runs there")
			}
		}
		r.layerTable.rows = append(r.layerTable.rows, row)
	}
	return wraps
}

// namingIdent is the identifier expression names a function by in place: f, p.f, x.m or (*T).m.
func namingIdent(expression ast.Expr) *ast.Ident {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

// readLayerLoop reads n, routeLayers or judgeStep: each call through a row's field of a local that
// holds a row of table (a range's value over it, or a local defined as one of its elements inside
// a loop whose header names table) runs the function each row names in that field; a use of such
// a local but to make such a call is a fault, since the census could not tell what it runs. Each
// call is credited to every row, so n is held to the one loop whose rows are the rows a request
// meets (readLoopForm). defined takes each use of table that defines such a local.
func (r *reader) readLayerLoop(n *node, table *types.Var, defined map[*ast.Ident]bool) {
	info := r.pass.TypesInfo
	var loops []ast.Node
	ast.Inspect(n.body, func(visited ast.Node) bool {
		var header []ast.Node
		switch x := visited.(type) {
		case *ast.RangeStmt:
			header = []ast.Node{x.X}
		case *ast.ForStmt:
			header = []ast.Node{x.Init, x.Cond, x.Post}
		}
		if slices.ContainsFunc(header, func(part ast.Node) bool { return part != nil && namesVar(info, part, table) }) {
			loops = append(loops, visited)
		}
		return true
	})
	held := map[types.Object]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		var operand, local ast.Expr
		switch x := visited.(type) {
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				operand, local = x.X, x.Value
			}
		case *ast.AssignStmt:
			inLoop := slices.ContainsFunc(loops, func(loop ast.Node) bool { return loop.Pos() <= x.Pos() && x.End() <= loop.End() })
			if inLoop && x.Tok == token.DEFINE && len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if index, ok := ast.Unparen(x.Rhs[0]).(*ast.IndexExpr); ok {
					operand, local = index.X, x.Lhs[0]
				}
			}
		}
		tableIdent, ok := ast.Unparen(operand).(*ast.Ident)
		localIdent, isIdent := local.(*ast.Ident)
		if ok && isIdent && info.Uses[tableIdent] == table && info.Defs[localIdent] != nil {
			held[info.Defs[localIdent]] = true
			defined[tableIdent] = true
		}
		return true
	})
	called := map[*ast.Ident]bool{}
	for _, c := range n.calls {
		selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
		if !ok || !slices.Contains(layerFields, selector.Sel.Name) {
			continue
		}
		local, ok := ast.Unparen(selector.X).(*ast.Ident)
		if !ok || !held[info.Uses[local]] {
			continue
		}
		called[local] = true
		field := selector.Sel.Name
		r.layerTable.calls[c] = layerCall{runs: field, in: n}
		c.callees = r.rowCallees(field, c)
		if field != "wrap" {
			continue
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			assign, ok := visited.(*ast.AssignStmt)
			if ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 && ast.Unparen(assign.Rhs[0]) == c.expr {
				if handler, isIdent := assign.Lhs[0].(*ast.Ident); isIdent {
					r.layerTable.handlers[c], _ = info.ObjectOf(handler).(*types.Var)
				}
			}
			return true
		})
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && held[info.Uses[ident]] && !called[ident] {
			r.layerFault(ident.Pos(), n.name, ident.Name+" holds a row of routeLayerTable, and is used here but to call the row's applies, wrap or judge, "+
				"so the census cannot tell what runs: call the row's fields alone")
		}
		return true
	})
	r.readLoopForm(n, table, loops)
}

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

// callValues is what readArguments holds the arguments of n's calls of its rows' fields and of its
// route's judge to: n's receiver, and the route n judges or wraps (routeOf) with its words, or
// unheld, the fault of a function that names no one route the census can hold.
type callValues struct {
	n                      *node
	receiver, param, field *types.Var
	verb, route, unheld    string
}

func (r *reader) callValuesOf(n *node) callValues {
	values := callValues{n: n, verb: "judges"}
	if n.object != nil {
		values.receiver = n.object.Signature().Recv()
	}
	if n.name == routeLayersName {
		values.verb = "wraps"
	}
	values.param, values.field = r.routeOf(n)
	switch {
	case values.param == nil:
		values.unheld = "it takes no one route the census can hold its calls to: take as one parameter the route, or a step that names it"
	case writesVar(r.pass.TypesInfo, n.body, values.param, false):
		values.unheld = "it assigns " + values.param.Name() + ", which names the route it " + values.verb + ", so the census cannot tell which route its calls meet: assign it nothing"
	case values.field != nil:
		values.route = "the route it " + values.verb + " (" + values.param.Name() + "." + values.field.Name() + ")"
	default:
		values.route = "the route it " + values.verb + " (" + values.param.Name() + ")"
	}
	return values
}

// readRowArguments holds each call through row's fields in loop, n's table loop, to the values of
// the one call n judges or wraps (readArguments), the same for every row, and a wrap's handler to
// the local the wrap's result replaces. So a row's guard, judge or wrap handed another receiver,
// route, step or handler is a fault.
func (r *reader) readRowArguments(n *node, loop ast.Node, row types.Object) {
	values := r.callValuesOf(n)
	calls := map[*ast.CallExpr]*call{}
	for _, c := range n.calls {
		calls[c.expr] = c
	}
	ast.Inspect(loop, func(visited ast.Node) bool {
		x, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		for _, name := range layerFields {
			if r.rowFieldCall(x, row, name) {
				r.readArguments(values, x, "the row's "+name, name == "wrap", r.layerTable.handlers[calls[x]])
			}
		}
		return true
	})
}

// readJudgeArguments holds each call judgeStep, n, makes of its route's judge (a parameter of n of
// package api's capabilityJudge type) to the values of the one call n judges (readArguments), the
// step its rows' judges are handed among them.
func (r *reader) readJudgeArguments(n *node) {
	info := r.pass.TypesInfo
	judgeType, _ := r.pass.Pkg.Scope().Lookup(judgeFuncType).(*types.TypeName)
	if judgeType == nil {
		return
	}
	values := r.callValuesOf(n)
	ast.Inspect(n.body, func(visited ast.Node) bool {
		x, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, _ := ast.Unparen(x.Fun).(*ast.Ident)
		if variable, isVar := info.Uses[ident].(*types.Var); isVar && slices.Contains(n.params, variable) && types.Identical(variable.Type(), judgeType.Type()) {
			r.readArguments(values, x, "the route's judge", false, nil)
		}
		return true
	})
}

// readArguments holds each argument of x, n's call of callee, to the values of the one call n
// judges or wraps, by the type of the parameter that takes it: an argument of the type of n's
// receiver is the receiver; one of package api's apiRoute type, or a pointer to it, the route n
// judges or wraps (routeExpr); one of a step type, a struct of package api that names its route
// (stepRoute), the one step n judges (stepExpr); and, where x calls a row's wrap, its handler is
// handler, the local the wrap's result replaces. Each other argument is not held.
func (r *reader) readArguments(values callValues, x *ast.CallExpr, callee string, wrap bool, handler *types.Var) {
	info := r.pass.TypesInfo
	n := values.n
	t := info.TypeOf(x.Fun)
	if t == nil {
		return
	}
	signature, ok := t.Underlying().(*types.Signature)
	if !ok {
		return
	}
	for index, argument := range x.Args {
		if index >= signature.Params().Len() {
			break
		}
		want := signature.Params().At(index).Type()
		ident, _ := ast.Unparen(argument).(*ast.Ident)
		var held bool
		var what string
		switch {
		case values.receiver != nil && types.Identical(want, values.receiver.Type()):
			held, what = ident != nil && info.Uses[ident] == values.receiver, "its own receiver "+values.receiver.Name()
		case (namedKey(want) == apiRouteName || r.stepRoute(want) != nil) && values.unheld != "":
			r.layerFault(argument.Pos(), n.name, values.unheld)
			continue
		case namedKey(want) == apiRouteName:
			held, what = r.routeExpr(n, argument, values.param, values.field, map[*types.Var]bool{}), values.route
		case r.stepRoute(want) != nil:
			held = r.stepExpr(n, argument, values.param, values.field)
			what = "the one " + namedOf(want).Obj().Name() + " it judges, declared once from " + values.route + " and assigned nothing after"
		case wrap && handlerFunc(want):
			held, what = ident != nil && handler != nil && info.Uses[ident] == handler, "the handler the wrap's result replaces"
		default:
			continue
		}
		if !held {
			r.layerFault(argument.Pos(), n.name, "it hands "+callee+" "+types.ExprString(argument)+", not "+what+
				", so "+callee+" can meet another call than the one it "+values.verb+": hand "+callee+" the call's own")
		}
	}
}

// routeOf is the route n judges or wraps: its one parameter of package api's apiRoute type or a
// pointer to it (field nil), or the route field of its one parameter of a step type (stepRoute),
// as judgeStep's planned step; nil where n has no one such parameter.
func (r *reader) routeOf(n *node) (param, field *types.Var) {
	found := 0
	for _, each := range n.params {
		switch {
		case namedKey(each.Type()) == apiRouteName:
			param, field = each, nil
		case r.stepRoute(each.Type()) != nil:
			param, field = each, r.stepRoute(each.Type())
		default:
			continue
		}
		found++
	}
	if found != 1 {
		return nil, nil
	}
	return param, field
}

// stepRoute is the one field of package api's apiRoute type, or a pointer to it, of t, or of what
// t points to, where that is a struct of package api: a step, which names its route. It is nil
// for any other type.
func (r *reader) stepRoute(t types.Type) *types.Var {
	named := namedOf(t)
	if named == nil || named.Obj().Pkg() != r.pass.Pkg {
		return nil
	}
	structure, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var route *types.Var
	for each := range structure.Fields() {
		if namedKey(each.Type()) == apiRouteName {
			if route != nil {
				return nil
			}
			route = each
		}
	}
	return route
}

// routeExpr reports whether expression reads the route n judges or wraps, by value, by its address
// or through its pointer: param, the parameter that names it, which n never assigns; param's field
// where the parameter is a step; or a local of n whose one write is its declaration from such an
// expression. seen holds the locals being read.
func (r *reader) routeExpr(n *node, expression ast.Expr, param, field *types.Var, seen map[*types.Var]bool) bool {
	info := r.pass.TypesInfo
	value := ast.Unparen(expression)
	switch x := value.(type) {
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			value = ast.Unparen(x.X)
		}
	case *ast.StarExpr:
		value = ast.Unparen(x.X)
	}
	switch x := value.(type) {
	case *ast.Ident:
		variable, _ := info.Uses[x].(*types.Var)
		if variable == param {
			return field == nil
		}
		if variable == nil || seen[variable] || !localOf(n, variable) {
			return false
		}
		seen[variable] = true
		writes := r.varWrites(n, variable)
		return len(writes) == 1 && writes[0].defines && writes[0].value != nil && r.routeExpr(n, writes[0].value, param, field, seen)
	case *ast.SelectorExpr:
		selection, ok := info.Selections[x]
		owner, _ := ast.Unparen(x.X).(*ast.Ident)
		return ok && field != nil && selection.Obj() == field && owner != nil && info.Uses[owner] == param
	}
	return false
}

// stepExpr reports whether expression is the one step n judges, by value or by its address: the
// one variable of n of its type, which n assigns nothing but its declaration, and which is param,
// the parameter that names the route n judges, or a local declared from a keyed composite literal
// whose route field (stepRoute) is that route (routeExpr).
func (r *reader) stepExpr(n *node, expression ast.Expr, param, field *types.Var) bool {
	info := r.pass.TypesInfo
	value := ast.Unparen(expression)
	if address, ok := value.(*ast.UnaryExpr); ok && address.Op == token.AND {
		value = ast.Unparen(address.X)
	}
	ident, _ := value.(*ast.Ident)
	if ident == nil {
		return false
	}
	variable, _ := info.Uses[ident].(*types.Var)
	if variable == nil || writesVar(info, n.body, variable, false) {
		return false
	}
	step := namedOf(variable.Type())
	same := func(t types.Type) bool { return step != nil && namedOf(t) != nil && types.Identical(namedOf(t), step) }
	count := 0
	for _, each := range n.params {
		if same(each.Type()) {
			count++
		}
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if declared, ok := visited.(*ast.Ident); ok {
			if local, isVar := info.Defs[declared].(*types.Var); isVar && same(local.Type()) {
				count++
			}
		}
		return true
	})
	route := r.stepRoute(variable.Type())
	switch {
	case count != 1 || route == nil:
		return false
	case variable == param:
		return true
	case !localOf(n, variable):
		return false
	}
	for _, write := range r.varWrites(n, variable) {
		if !write.defines {
			continue
		}
		literal := ast.Unparen(write.value)
		if address, ok := literal.(*ast.UnaryExpr); ok && address.Op == token.AND {
			literal = ast.Unparen(address.X)
		}
		composite, ok := literal.(*ast.CompositeLit)
		if !ok {
			return false
		}
		for _, element := range composite.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return false
			}
			if key, _ := pair.Key.(*ast.Ident); key != nil && key.Name == route.Name() {
				return r.routeExpr(n, pair.Value, param, field, map[*types.Var]bool{})
			}
		}
		return false
	}
	return false
}

// localOf reports whether variable is declared in n's body.
func localOf(n *node, variable *types.Var) bool {
	return n.body.Pos() <= variable.Pos() && variable.Pos() < n.body.End()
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

// readLayersHandler holds routeLayers, n, to its table loop: the handler each wrap call of the
// loop assigns (layerTable.handlers) is declared from the route's Handler, written by nothing but
// those calls, and returned as it is, so each layer a route's handler meets is a row of the table.
func (r *reader) readLayersHandler(n *node) {
	info := r.pass.TypesInfo
	wrapped := map[ast.Expr]*types.Var{}
	var handlers []*types.Var
	for _, c := range n.calls {
		handler := r.layerTable.handlers[c]
		if r.layerTable.calls[c].runs != "wrap" || handler == nil {
			continue
		}
		wrapped[c.expr] = handler
		if !slices.Contains(handlers, handler) {
			handlers = append(handlers, handler)
		}
	}
	if len(handlers) == 0 {
		r.layerFault(n.at, n.name, "it wraps the route's handler in no row's wrap from a loop over routeLayerTable, so the census cannot hold the layers a request meets to the table's: "+
			"wrap the handler in each row that applies to the route, from the last row out")
		return
	}
	for _, handler := range handlers {
		declared := false
		for _, write := range r.varWrites(n, handler) {
			declared = declared || write.defines
			switch {
			case write.value != nil && wrapped[ast.Unparen(write.value)] == handler:
			case write.defines && r.routeHandler(write.value):
			case write.value != nil:
				r.layerFault(write.value.Pos(), n.name, "it assigns "+handler.Name()+" from "+types.ExprString(write.value)+
					", which is no row's wrap in routeLayerTable's loop: make the layer a row of routeLayerTable")
			default:
				r.layerFault(write.at, n.name, "it writes "+handler.Name()+" here, not from a row's wrap in routeLayerTable's loop: make the layer a row of routeLayerTable")
			}
		}
		if !declared {
			r.layerFault(n.at, n.name, "routeLayerTable's loop wraps "+handler.Name()+", which it does not declare from the route's Handler: "+
				"declare the handler from the route's Handler, and wrap it in the table's rows alone")
		}
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returned := "its named result"
			if len(x.Results) == 1 {
				ident, _ := ast.Unparen(x.Results[0]).(*ast.Ident)
				if handler, _ := info.Uses[ident].(*types.Var); slices.Contains(handlers, handler) {
					return true
				}
				returned = types.ExprString(x.Results[0])
			}
			r.layerFault(x.Pos(), n.name, "it returns "+returned+", not the handler routeLayerTable's loop wraps: make the layer a row of routeLayerTable")
		}
		return true
	})
}

// routeHandler reports whether expression reads a route's own handler, apiRoute's Handler.
func (r *reader) routeHandler(expression ast.Expr) bool {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection, ok := r.pass.TypesInfo.Selections[selector]
	return ok && selection.Kind() == types.FieldVal && selection.Obj().Name() == routeHandlerField && namedKey(selection.Recv()) == apiRouteName
}

// readStepCalls holds judgeStep, n, to its table loop: each call its body makes, its literals'
// among them, but the loop's calls of a row's applies and judge and a call of the route's judge (a
// parameter of n of package api's capabilityJudge type), runs a declared function or method
// stepCalls, Census.JudgeStepCalls, names; an entry n does not call is a fault. A call of a local
// n binds to function literals alone is the calls of their bodies, read where they are written; a
// call of any other func value names no function the list could hold.
func (r *reader) readStepCalls(n *node, stepCalls map[string]string) {
	info := r.pass.TypesInfo
	inLoop := map[*ast.CallExpr]bool{}
	judges := false
	for _, c := range n.calls {
		switch r.layerTable.calls[c].runs {
		case "judge":
			judges = true
			inLoop[c.expr] = true
		case "applies":
			inLoop[c.expr] = true
		}
	}
	if !judges {
		r.layerFault(n.at, n.name, "it runs no row's judge from a loop over routeLayerTable, so the census cannot hold the layers it judges a step by to the table's: "+
			"run the judge of each row that applies to the route, in the table's order")
		return
	}
	judgeType, _ := r.pass.Pkg.Scope().Lookup(judgeFuncType).(*types.TypeName)
	called := map[string]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		x, ok := visited.(*ast.CallExpr)
		if !ok || inLoop[x] {
			return true
		}
		fun := ast.Unparen(x.Fun)
		if _, literal := fun.(*ast.FuncLit); literal || info.Types[fun].IsType() {
			return true
		}
		if _, builtin := info.Uses[namingIdent(fun)].(*types.Builtin); builtin {
			return true
		}
		if fn := r.valueFunc(fun); fn != nil {
			name := fn.Origin().FullName()
			called[name] = true
			if stepCalls[name] == "" {
				r.layerFault(x.Pos(), n.name, "it calls "+name+" outside routeLayerTable's loop, which Census.JudgeStepCalls does not name: "+
					"judge a layer's rule in its row's judge, or name the call in JudgeStepCalls with why it judges no layer")
			}
			return true
		}
		ident, _ := fun.(*ast.Ident)
		variable, _ := info.Uses[ident].(*types.Var)
		switch {
		case variable == nil:
		case slices.Contains(n.params, variable) && judgeType != nil && types.Identical(variable.Type(), judgeType.Type()):
			return true
		case r.literalLocal(n, variable):
			return true
		}
		r.layerFault(x.Pos(), n.name, "it calls "+types.ExprString(x.Fun)+", a func value that names no declared function Census.JudgeStepCalls could hold, outside routeLayerTable's loop: "+
			"call a declared function the list names, or a function literal it binds to a local alone")
		return true
	})
	for _, name := range slices.Sorted(maps.Keys(stepCalls)) {
		if !called[name] {
			r.layerFault(n.at, n.name, "Census.JudgeStepCalls names "+name+", which it does not call outside routeLayerTable's loop: take the entry out")
		}
	}
}

// literalLocal reports whether variable is a local n binds to function literals alone: it declares
// the local with one, and assigns it nothing else.
func (r *reader) literalLocal(n *node, variable *types.Var) bool {
	declared := false
	for _, write := range r.varWrites(n, variable) {
		if _, literal := ast.Unparen(write.value).(*ast.FuncLit); !literal {
			return false
		}
		declared = declared || write.defines
	}
	return declared
}

// namesVar reports whether node names variable.
func namesVar(info *types.Info, node ast.Node, variable *types.Var) bool {
	named := false
	ast.Inspect(node, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && info.Uses[ident] == variable {
			named = true
		}
		return !named
	})
	return named
}

// rowCallees is what a call through a row's field runs: the function each row names in field, and
// each function c is passed, as callOf reads a call.
func (r *reader) rowCallees(field string, c *call) []*node {
	var callees []*node
	for _, row := range r.layerTable.rows {
		if n := row.named[field]; n != nil && !slices.Contains(callees, n) {
			callees = append(callees, n)
		}
	}
	if c.site != nil {
		for _, fn := range c.site.Passed {
			if n := r.nodes[fn]; n != nil && !n.renders && !slices.Contains(callees, n) {
				callees = append(callees, n)
			}
		}
	}
	return callees
}

// readLayerUses reads each use of table and of a row's field in the non-test files: the table is
// read only where readLayerLoop's loops define a row from it (defined) or measured by len, and a
// row's field only called, so that what those loops run is the table's literal; each other use is a
// fault. It takes each function of package api a file names but to call it or as a row's wrap
// (wraps): one whose calls the census cannot list (passesLayer).
func (r *reader) readLayerUses(files []*ast.File, table *types.Var, defined, wraps map[*ast.Ident]bool) {
	info := r.pass.TypesInfo
	fields := map[types.Object]string{}
	if slice, ok := table.Type().Underlying().(*types.Slice); ok {
		if structure, ok := slice.Elem().Underlying().(*types.Struct); ok {
			for field := range structure.Fields() {
				if slices.Contains(layerFields, field.Name()) {
					fields[field] = field.Name()
				}
			}
		}
	}
	for _, file := range files {
		called, measured := map[*ast.Ident]bool{}, map[*ast.Ident]bool{}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.CallExpr:
				fun := ast.Unparen(x.Fun)
				switch generic := fun.(type) {
				case *ast.IndexExpr:
					fun = ast.Unparen(generic.X)
				case *ast.IndexListExpr:
					fun = ast.Unparen(generic.X)
				}
				if ident := namingIdent(fun); ident != nil {
					called[ident] = true
				}
				if builtin, ok := info.Uses[namingIdent(fun)].(*types.Builtin); ok && builtin.Name() == "len" && len(x.Args) == 1 {
					if operand, ok := ast.Unparen(x.Args[0]).(*ast.Ident); ok {
						measured[operand] = true
					}
				}
			case *ast.SelectorExpr:
				if selection, ok := info.Selections[x]; ok && selection.Kind() == types.FieldVal && fields[selection.Obj()] != "" && !called[x.Sel] {
					r.layerFault(x.Pos(), layerTableName, "a row's "+fields[selection.Obj()]+" is read here but to call it, so the census cannot tell where its functions run: call a row's fields in place")
				}
			case *ast.Ident:
				switch object := info.Uses[x].(type) {
				case *types.Var:
					if object == table && !defined[x] && !measured[x] {
						r.layerFault(x.Pos(), layerTableName, "routeLayerTable is used here, outside the loops of routeLayers and judgeStep, so the census cannot hold what those loops run to its literal: read the table only in those loops")
					}
				case *types.Func:
					if object.Pkg() == r.pass.Pkg && !called[x] && !wraps[x] {
						r.layerTable.taken[object.Origin()] = true
					}
				}
			}
			return true
		})
	}
}

// readNextLayers reads each call package api makes of its own function's next-layer parameter
// (nextLayer) as no call: the census walks the route's handler from the route table, and each layer
// from routeLayerTable's rows. Where a function assigns a parameter each of its callers passes the
// next layer in (passesLayer), each function the summary stores there stays a callee of the call,
// and a value the census cannot name (namesLayer) makes the call a fault.
func (r *reader) readNextLayers() {
	for _, n := range r.all {
		if !n.api {
			continue
		}
		for _, c := range n.calls {
			ident, ok := ast.Unparen(c.expr.Fun).(*ast.Ident)
			if !ok {
				continue
			}
			param, _ := r.pass.TypesInfo.Uses[ident].(*types.Var)
			owner := r.layerTable.owners[param]
			if owner == nil || !handlerFunc(param.Type()) {
				continue
			}
			if r.nextLayer(param) {
				c.callees = nil
				r.layerTable.calls[c] = layerCall{runs: nextLayerCall, in: n}
				continue
			}
			writes := r.varWrites(owner, param)
			if len(writes) == 0 || !r.passesLayer(owner, param) {
				continue
			}
			for _, write := range writes {
				if !r.namesLayer(owner, write.value) {
					r.layerFault(c.expr.Pos(), owner.name, "it calls "+param.Name()+", the parameter each of its callers passes the next layer in, which it assigns at "+r.place(write.at)+
						" a value the census cannot name, so the census cannot tell what the call runs: call the next layer it is passed, or assign it a declared function")
					break
				}
			}
		}
	}
}

// nextLayer reports whether param is a next-layer parameter: an http.HandlerFunc parameter of a
// declared function of package api that the function never assigns, and that each call of the
// function passes the next layer in (passesLayer). A parameter met again while it is read is none,
// so functions that pass each other's parameters in a cycle pass no next layer.
func (r *reader) nextLayer(param *types.Var) bool {
	if state := r.layerTable.next[param]; state != layerUnread {
		return state == layerNext
	}
	r.layerTable.next[param] = layerReading
	owner := r.layerTable.owners[param]
	next := owner != nil && handlerFunc(param.Type()) && len(r.varWrites(owner, param)) == 0 && r.passesLayer(owner, param)
	r.layerTable.next[param] = layerNotNext
	if next {
		r.layerTable.next[param] = layerNext
	}
	return next
}

// passesLayer reports whether each call of fn passes in its parameter param routeLayers' loop
// handler, or the caller's own next-layer parameter. fn's calls are listed only where no package
// but api names fn and api's non-test files name it but to call it only as a row's wrap: then each
// call is one the program lists (callersOf), or routeLayers' loop's call of a row's wrap.
func (r *reader) passesLayer(fn *node, param *types.Var) bool {
	index := slices.Index(fn.params, param)
	if index < 0 || fn.object == nil || fn.exported() || r.layerTable.taken[fn.object] {
		return false
	}
	callers := slices.Clone(r.callersOf(fn))
	var loops []caller
	for c, settled := range r.layerTable.calls {
		if settled.runs == "wrap" && slices.Contains(c.callees, fn) && !slices.ContainsFunc(callers, func(held caller) bool { return held.call == c }) {
			loops = append(loops, caller{fn: settled.in, call: c})
		}
	}
	slices.SortFunc(loops, func(x, y caller) int { return int(x.call.expr.Pos() - y.call.expr.Pos()) })
	callers = append(callers, loops...)
	if len(callers) == 0 {
		return false
	}
	for _, each := range callers {
		if !each.fn.api || each.call.expr == nil {
			return false
		}
		argument, ok := ast.Unparen(r.layerArgument(fn, each.call, index)).(*ast.Ident)
		if !ok {
			return false
		}
		passed, _ := r.pass.TypesInfo.Uses[argument].(*types.Var)
		owner := r.layerTable.owners[passed]
		switch {
		case passed != nil && passed == r.layerTable.handlers[each.call]:
		case owner != nil && (owner == each.fn || each.fn.declaring == owner) && r.nextLayer(passed):
		default:
			return false
		}
	}
	return true
}

// layerArgument is the argument of c, a call that runs fn, that fn's parameter index takes: c's
// argument index, or the one after it where c passes fn's receiver first, as a call through a func
// value or of a method expression does; nil where a variadic tail passes it.
func (r *reader) layerArgument(fn *node, c *call, index int) ast.Expr {
	if fn.object.Signature().Recv() != nil && r.passesReceiver(fn, c) {
		index++
	}
	if index >= len(c.expr.Args) || c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1 {
		return nil
	}
	return c.expr.Args[index]
}

// passesReceiver reports whether c passes fn's receiver as its first argument.
func (r *reader) passesReceiver(fn *node, c *call) bool {
	if r.calledFunc(c.expr) != nil {
		selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		selection, ok := r.pass.TypesInfo.Selections[selector]
		return ok && selection.Kind() == types.MethodExpr
	}
	t := r.pass.TypesInfo.TypeOf(c.expr.Fun)
	if t == nil {
		return false
	}
	signature, ok := t.Underlying().(*types.Signature)
	return ok && signature.Params().Len() == fn.object.Signature().Params().Len()+1
}

// varWrite is a place that writes a variable, and the value it assigns: nil where the place assigns
// no one value of its own (an assignment through the variable's address, a range's, one of several
// results, a declaration with no value). defines marks the variable's declaration.
type varWrite struct {
	at      token.Pos
	value   ast.Expr
	defines bool
}

// varWrites is each place fn's body, its literals' among them, writes variable, a parameter or a
// local of fn.
func (r *reader) varWrites(fn *node, variable *types.Var) []varWrite {
	info := r.pass.TypesInfo
	names := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	var writes []varWrite
	ast.Inspect(fn.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if !names(target) {
					continue
				}
				write := varWrite{at: x.Pos(), defines: info.Defs[ast.Unparen(target).(*ast.Ident)] == variable}
				if len(x.Lhs) == len(x.Rhs) && (x.Tok == token.ASSIGN || x.Tok == token.DEFINE) {
					write.value = x.Rhs[index]
				}
				writes = append(writes, write)
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable {
					continue
				}
				write := varWrite{at: name.Pos(), defines: true}
				if len(x.Names) == len(x.Values) {
					write.value = x.Values[index]
				}
				writes = append(writes, write)
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && names(x.X) {
				writes = append(writes, varWrite{at: x.Pos()})
			}
		case *ast.RangeStmt:
			if x.Key != nil && names(x.Key) || x.Value != nil && names(x.Value) {
				writes = append(writes, varWrite{at: x.Pos(), defines: x.Tok == token.DEFINE})
			}
		}
		return true
	})
	return writes
}

// namesLayer reports whether value, a value fn assigns a parameter each of its callers passes the
// next layer in, is one the census can name, as the summary names a store (storeFunc): nil, a
// function named in place, or another next-layer parameter of fn.
func (r *reader) namesLayer(fn *node, value ast.Expr) bool {
	if value == nil {
		return false
	}
	if ident, ok := ast.Unparen(value).(*ast.Ident); ok {
		switch object := r.pass.TypesInfo.Uses[ident].(type) {
		case *types.Nil:
			return true
		case *types.Var:
			if r.layerTable.owners[object] == fn && r.nextLayer(object) {
				return true
			}
		}
	}
	return r.functionValue(value) != nil
}

// handlerFunc reports whether t is net/http's HandlerFunc.
func handlerFunc(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && objectKey(named.Obj()) == "net/http.HandlerFunc"
}

func (r *reader) layerFault(at token.Pos, subject, message string) {
	r.problems = append(r.problems, finding{at: at, check: checkLayers, subject: subject, message: message})
}

// place is where at is, "<path>:<line>".
func (r *reader) place(at token.Pos) string {
	site, _ := report.SiteOf(r.pass, at)
	return site.Path + ":" + strconv.Itoa(site.Line)
}

// layerFaults is, for each row of routeLayerTable, each rule its wrap reaches that its own judge
// does not, where judgeStep reaches it elsewhere (stepReach); census reports a rule judgeStep
// reaches nowhere. So two rows whose judges are swapped report at each wrap, though judgeStep
// still reaches each refusal through the other row.
func (r *run) layerFaults(stepReach map[string]bool) []finding {
	var faults []finding
	for _, row := range r.c.layerTable.rows {
		wrap, judge := row.named["wrap"], row.named["judge"]
		if wrap == nil || judge == nil {
			continue
		}
		w := r.walkFrom("", wrap)
		w.answers = true
		var judged map[string]bool
		for _, found := range w.rules(fromLayers, nil) {
			if !stepReach[found.node.name] {
				continue
			}
			if judged == nil {
				judged = r.judgeWalkFrom(judge).reached()
			}
			if !judged[found.node.name] {
				faults = append(faults, r.c.findingAt(wrap, checkLayers, fmt.Sprintf("%s, from its row of routeLayerTable (%s), is not reached from that row's judge %s, though judgeStep reaches it elsewhere. %s",
					found.String(r.c), r.c.place(row.at), judge.name, rowAdvice)))
			}
		}
	}
	return faults
}
