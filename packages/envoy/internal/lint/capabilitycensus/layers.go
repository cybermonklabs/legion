package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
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
	// routeJudgeType is package api's type of a route's judge, the judge judgeStep runs after the
	// table's.
	routeJudgeType = "capabilityJudge"
	// apiRouteName and routeHandlerField are package api's type of a route and its field that holds
	// the route's own handler, which routeLayers wraps.
	apiRouteName      = apiPath + ".apiRoute"
	routeHandlerField = "Handler"
)

// JudgeStepCalls is each declared function or method judgeStep may call besides its table loop's
// calls of a row's applies and judge and its call of the route's judge, by the full name the type
// checker gives it (types.Func.FullName, of the generic function where it is an instance), with
// why it judges no layer.
var JudgeStepCalls = map[string]string{
	"(*" + apiPath + ".server).handlerRefusalOf": "the read of the status, the code and the words the call answers a refusal with: a refusal is the step's denial, or from 500 up the check's own failure",
	apiPath + ".deniedStep":                      "the verdict of a step a layer or the judge refuses",
	apiPath + ".inputRefusedStep":                "the verdict of a step whose body the decoder refuses",
	apiPath + ".unreadableTargetStep":            "the verdict of a step whose target is missing or one the caller cannot read",
	apiPath + ".atCallStep":                      "the verdict of a step that meets a rule the check cannot judge",
	apiPath + ".allowedStep":                     "the verdict of a step that no layer and not the judge refuses",
	"errors.As":                                  "the read of the body member a refusal of the body names",
	"errors.Is":                                  "the read of the judge's answer that a target is missing or unreadable (errStepTargetUnreadable)",
	"fmt.Errorf":                                 "the check's own failure, where a judge answers both a rule at call and an error",
}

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
// functions to those loops (readLayersHandler, readStepCalls); and reads each call of a next-layer
// parameter as no call (readNextLayers). A package with no routeLayerTable has none of these.
func (r *reader) readLayers(files []*ast.File) {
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
				r.readStepCalls(n)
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
// a local but to make such a call is a fault, since the census could not tell what it runs.
// defined takes each use of table that defines such a local.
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
	if len(held) == 0 {
		return
	}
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
// JudgeStepCalls names. A call of a local n binds to function literals alone is the calls of their
// bodies, read where they are written; a call of any other func value names no function the list
// could hold.
func (r *reader) readStepCalls(n *node) {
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
	judgeType, _ := r.pass.Pkg.Scope().Lookup(routeJudgeType).(*types.TypeName)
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
			if name := fn.Origin().FullName(); JudgeStepCalls[name] == "" {
				r.layerFault(x.Pos(), n.name, "it calls "+name+" outside routeLayerTable's loop, which capabilitycensus.JudgeStepCalls does not name: "+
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
		r.layerFault(x.Pos(), n.name, "it calls "+types.ExprString(x.Fun)+", a func value that names no declared function capabilitycensus.JudgeStepCalls could hold, outside routeLayerTable's loop: "+
			"call a declared function the list names, or a function literal it binds to a local alone")
		return true
	})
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
