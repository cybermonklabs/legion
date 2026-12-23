package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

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
	case r.assigned(n, values.param):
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
		writes := slices.DeleteFunc(r.varWrites(n, variable), func(write varWrite) bool { return write.through })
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
	if variable == nil || r.assigned(n, variable) {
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
