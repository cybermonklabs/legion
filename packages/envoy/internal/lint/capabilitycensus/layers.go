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
// next what nextLayer read of each parameter. verdicts is Census.LayerVerdicts.
type layerTable struct {
	rows     []layerRow
	calls    map[*call]layerCall
	handlers map[*call]*types.Var
	owners   map[*types.Var]*node
	taken    map[*types.Func]bool
	next     map[*types.Var]layerState
	verdicts map[string]string
}

// loopRow is a local of routeLayers or judgeStep that holds a row of routeLayerTable
// (readLayerLoop), and the index it reads the row at, nil for a range's value.
type loopRow struct {
	object types.Object
	index  ast.Expr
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
// functions to those loops (readLayerLoop, readLayerExits, readLayersHandler, readStepCalls with
// census.JudgeStepCalls, readJudgeArguments, and readVerdicts with census.LayerVerdicts); and
// reads each call of a next-layer parameter as no call (readNextLayers). A package with no
// routeLayerTable has none of these.
func (r *reader) readLayers(files []*ast.File, census Census) {
	r.layerTable = layerTable{
		calls: map[*call]layerCall{}, handlers: map[*call]*types.Var{}, owners: map[*types.Var]*node{},
		taken: map[*types.Func]bool{}, next: map[*types.Var]layerState{}, verdicts: census.LayerVerdicts,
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
			r.readLayerExits(n)
			if name == routeLayersName {
				r.readLayersHandler(n)
			} else {
				r.readStepCalls(n, census.JudgeStepCalls)
				r.readJudgeArguments(n)
				r.readVerdicts(n)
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
// meets (readLoopForm), which reads each such local where this reads it, by the statement that
// defines it. defined takes each use of table that defines such a local.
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
	rows := map[ast.Node]loopRow{}
	held := map[types.Object]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		var operand, local, index ast.Expr
		switch x := visited.(type) {
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				operand, local = x.X, x.Value
			}
		case *ast.AssignStmt:
			inLoop := slices.ContainsFunc(loops, func(loop ast.Node) bool { return loop.Pos() <= x.Pos() && x.End() <= loop.End() })
			if inLoop && x.Tok == token.DEFINE && len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if element, ok := ast.Unparen(x.Rhs[0]).(*ast.IndexExpr); ok {
					operand, local, index = element.X, x.Lhs[0], element.Index
				}
			}
		}
		tableIdent, ok := ast.Unparen(operand).(*ast.Ident)
		localIdent, isIdent := local.(*ast.Ident)
		if ok && isIdent && info.Uses[tableIdent] == table && info.Defs[localIdent] != nil {
			rows[visited] = loopRow{object: info.Defs[localIdent], index: index}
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
	r.readLoopForm(n, table, loops, rows)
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
