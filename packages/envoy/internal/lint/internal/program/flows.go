package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// SharedPool is the shared pool's type: its transactions take the steps a request's context
// carries (the Legion fence's, store.WithFenceStep, and the keyed layer's commit mark,
// store.WithBeforeCommit), and its bare statements take none.
const SharedPool = storePackage + ".Pool"

const (
	storePackage   = report.ModulePath + "/internal/dispatch/store"
	clockPackage   = report.ModulePath + "/clock"
	legionPackage  = report.ModulePath + "/internal/dispatch/legion"
	pgxPackage     = "github.com/jackc/pgx/v5"
	requestContext = "(*net/http.Request).Context"
)

type paramOf struct {
	node  *node
	index int
}

type def struct {
	node  *node
	value ast.Expr
}

type fieldWrite struct {
	field *types.Var
	value ast.Expr
}

type fillOf struct {
	param int
	field *types.Var
}

type argCall struct {
	arg  int
	call *call
}

type origin struct {
	kind   OriginKind
	at     token.Pos
	in     *node
	what   string
	param  paramOf
	field  *types.Var
	callee target
	args   []contextArg
	of     []*origin
}

type contextArg struct {
	index   int
	origins []*origin
}

type beginOf struct {
	at      token.Pos
	origins []*origin
}

type contextFieldOf struct {
	field   *types.Var
	origins []*origin
}

func (b *builder) indexFlows() {
	info := b.pass.TypesInfo
	for _, n := range b.nodes {
		if n.params == nil {
			continue
		}
		index := 0
		for _, field := range n.params.List {
			if len(field.Names) == 0 {
				index++
				continue
			}
			for _, name := range field.Names {
				if v, ok := info.Defs[name].(*types.Var); ok {
					b.params[v] = paramOf{node: n, index: index}
				}
				index++
			}
		}
	}
	for _, n := range b.nodes {
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				b.assign(n, x.Lhs, x.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(x.Names))
				for index, name := range x.Names {
					names[index] = name
				}
				b.assign(n, names, x.Values)
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok {
					if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() {
						b.writeField(n, field, x.Value)
					}
				}
			}
			return true
		})
		for _, c := range n.calls {
			for at, argument := range c.args.all(info) {
				expression := argument.expr
				if expression == nil && isFunction(argument.typ) {
					expression = c.expr.Args[0]
				}
				inner, ok := ast.Unparen(expression).(*ast.CallExpr)
				if !ok || !isFunction(argument.typ) {
					continue
				}
				if held := b.callOf[inner]; held != nil {
					c.returning = append(c.returning, argCall{arg: at, call: held})
				}
			}
		}
	}
}

func (b *builder) assign(n *node, lhs, rhs []ast.Expr) {
	info := b.pass.TypesInfo
	for index, target := range lhs {
		var value ast.Expr
		switch {
		case len(rhs) == len(lhs):
			value = rhs[index]
		case len(rhs) == 1:
			value = rhs[0]
		default:
			continue
		}
		switch t := ast.Unparen(target).(type) {
		case *ast.Ident:
			object := info.Defs[t]
			if object == nil {
				object = info.Uses[t]
			}
			if v, ok := object.(*types.Var); ok {
				b.defs[v.Origin()] = append(b.defs[v.Origin()], def{node: n, value: value})
			}
		case *ast.SelectorExpr:
			if selection, ok := info.Selections[t]; ok && selection.Kind() == types.FieldVal {
				if field, ok := selection.Obj().(*types.Var); ok {
					b.writeField(n, field, value)
				}
			}
		}
	}
}

func (b *builder) writeField(n *node, field *types.Var, value ast.Expr) {
	field = field.Origin()
	switch {
	case isContext(field.Type()):
		n.fieldWrites = append(n.fieldWrites, fieldWrite{field: field, value: value})
	case isFunction(field.Type()):
		ident, ok := ast.Unparen(value).(*ast.Ident)
		if !ok {
			return
		}
		v, ok := b.pass.TypesInfo.Uses[ident].(*types.Var)
		if !ok {
			return
		}
		if param, ok := b.params[v.Origin()]; ok && param.node.object != nil {
			param.node.fills = append(param.node.fills, fillOf{param: param.index, field: field})
		}
	}
}

func (b *builder) readFlows(n *node) {
	for _, written := range n.fieldWrites {
		n.contextFields = append(n.contextFields, contextFieldOf{field: written.field, origins: b.contextOrigins(n, written.value, map[*types.Var]bool{})})
	}
	var places []int
	results := 0
	if n.object != nil {
		signature := n.object.Signature().Results()
		results = signature.Len()
		for index := range results {
			if isContext(signature.At(index).Type()) {
				places = append(places, index)
			}
		}
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, result := range x.Results {
				if values := b.functionValue(result); len(values) > 0 {
					n.returns = append(n.returns, values...)
				} else if inner, ok := ast.Unparen(result).(*ast.CallExpr); ok && isFunction(b.pass.TypesInfo.TypeOf(inner)) {
					if held := b.callOf[inner]; held != nil {
						n.returnCalls = append(n.returnCalls, held)
					}
				} else if param, ok := b.returnedParam(n, result); ok && !slices.Contains(n.returnParams, param) {
					n.returnParams = append(n.returnParams, param)
				}
			}
			switch {
			case len(places) == 0:
			case len(x.Results) == results:
				for _, place := range places {
					n.contextResults = append(n.contextResults, b.contextOrigins(n, x.Results[place], map[*types.Var]bool{})...)
				}
			case len(x.Results) == 1:
				n.contextResults = append(n.contextResults, b.contextOrigins(n, x.Results[0], map[*types.Var]bool{})...)
			}
		}
		return true
	})
	for _, c := range n.calls {
		if context, ok := b.beginsOnSharedPool(c.expr); ok {
			n.begins = append(n.begins, beginOf{at: c.expr.Pos(), origins: b.contextArgumentOrigins(n, c.expr, context, map[*types.Var]bool{})})
		}
	}
}

func (n *node) flows() bool {
	return len(n.fills) > 0 || len(n.returnParams) > 0 || len(n.contextResults) > 0 || len(n.begins) > 0 || len(n.contextFields) > 0
}

func (b *builder) returnedParam(n *node, result ast.Expr) (int, bool) {
	ident, ok := ast.Unparen(result).(*ast.Ident)
	if !ok {
		return 0, false
	}
	v, ok := b.pass.TypesInfo.Uses[ident].(*types.Var)
	if !ok || !isFunction(v.Type()) {
		return 0, false
	}
	param, ok := b.params[v.Origin()]
	return param.index, ok && param.node == n
}

func (b *builder) beginsOnSharedPool(c *ast.CallExpr) (ast.Expr, bool) {
	called := b.calledFunction(c)
	if called == nil || called.Pkg() == nil || called.Pkg().Path() != pgxPackage || (called.Name() != "BeginFunc" && called.Name() != "BeginTxFunc") {
		return nil, false
	}
	method := "Begin"
	if called.Name() == "BeginTxFunc" {
		method = "BeginTx"
	}
	_, poolType := b.invocationArgument(c, 1)
	if poolType == nil || !poolBegin(poolType, method) {
		return nil, false
	}
	context, _ := b.invocationArgument(c, 0)
	return context, true
}

func (b *builder) contextArgumentOrigins(n *node, c *ast.CallExpr, context ast.Expr, visiting map[*types.Var]bool) []*origin {
	if context != nil {
		return b.contextOrigins(n, context, visiting)
	}
	return []*origin{{kind: FromNothing, at: c.Pos(), in: n.declared(), what: "a call's context argument the summary cannot read"}}
}

func poolBegin(receiver types.Type, name string) bool {
	if name != "Begin" && name != "BeginTx" {
		return false
	}
	method, _, _ := types.LookupFieldOrMethod(receiver, true, nil, name)
	fn, ok := method.(*types.Func)
	if !ok {
		return false
	}
	signature := fn.Signature()
	if namedPath(signature.Recv().Type()) == SharedPool {
		return true
	}
	if !types.IsInterface(signature.Recv().Type()) || runsInside(receiver) {
		return false
	}
	parameters, results := signature.Params(), signature.Results()
	count := 1
	if name == "BeginTx" {
		count = 2
	}
	return !signature.Variadic() && parameters.Len() == count && exactNamedPath(parameters.At(0).Type()) == "context.Context" &&
		(count == 1 || exactNamedPath(parameters.At(1).Type()) == pgxPackage+".TxOptions") &&
		results.Len() == 2 && exactNamedPath(results.At(0).Type()) == pgxPackage+".Tx" &&
		types.Identical(results.At(1).Type(), types.Universe.Lookup("error").Type())
}

func exactNamedPath(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func namedPath(t types.Type) string {
	t = types.Unalias(t)
	if pointer, ok := t.(*types.Pointer); ok {
		t = types.Unalias(pointer.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return ""
	}
	return exactNamedPath(named)
}

func (b *builder) readCallContexts() {
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		for _, c := range n.calls {
			if !c.live {
				continue
			}
			c.contexts = b.callContextArguments(n, c.expr, map[*types.Var]bool{})
		}
	}
	keep := func(n *node) {
		n.recorded = true
		if n.declaring != nil {
			n.declaring.recorded = true
		}
	}
	var visit func(origins []*origin)
	visit = func(origins []*origin) {
		for _, o := range origins {
			if o.kind == FromParam {
				keep(o.param.node)
			}
			for _, argument := range o.args {
				visit(argument.origins)
			}
			visit(o.of)
		}
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		visit(n.contextResults)
		for _, begin := range n.begins {
			visit(begin.origins)
		}
		for _, written := range n.contextFields {
			visit(written.origins)
		}
		for _, c := range n.calls {
			for _, argument := range c.contexts {
				visit(argument.origins)
			}
		}
	}
}

func (b *builder) callContextArguments(n *node, c *ast.CallExpr, visiting map[*types.Var]bool) []contextArg {
	signature := b.callSignature(c)
	offset := b.receiverArgument(c)
	var contexts []contextArg
	for index, argument := range b.arguments(c).all(b.pass.TypesInfo) {
		context := isContext(argument.typ)
		if !context && signature != nil {
			parameters := signature.Params()
			at := index + offset
			switch {
			case signature.Variadic() && at >= parameters.Len()-1 && !c.Ellipsis.IsValid():
				variadic := parameters.At(parameters.Len() - 1).Type().Underlying().(*types.Slice)
				context = isContext(variadic.Elem())
			case at < parameters.Len():
				context = isContext(parameters.At(at).Type())
			}
		}
		if context {
			contexts = append(contexts, contextArg{index: index, origins: b.contextArgumentOrigins(n, c, argument.expr, visiting)})
		}
	}
	return contexts
}

func (n *node) declared() *node {
	if n.object != nil {
		return n
	}
	return n.declaring
}

func (b *builder) contextOrigins(n *node, expression ast.Expr, visiting map[*types.Var]bool) []*origin {
	made := func(what string) []*origin {
		return []*origin{{kind: FromNothing, at: expression.Pos(), in: n.declared(), what: what}}
	}
	info := b.pass.TypesInfo
	switch e := ast.Unparen(expression).(type) {
	case *ast.CallExpr:
		return b.callOrigins(n, e, visiting)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			if literal, ok := ast.Unparen(e.X).(*ast.CompositeLit); ok {
				return b.embeddedOrigins(n, literal, visiting)
			}
		}
	case *ast.CompositeLit:
		return b.embeddedOrigins(n, e, visiting)
	case *ast.SelectorExpr:
		selection, ok := info.Selections[e]
		if !ok || selection.Kind() != types.FieldVal {
			return made("the package-level " + e.Sel.Name)
		}
		field, _ := selection.Obj().(*types.Var)
		return []*origin{{kind: FromField, at: e.Pos(), in: n.declared(), what: field.Name(), field: field.Origin()}}
	case *ast.Ident:
		if _, none := info.Uses[e].(*types.Nil); none {
			return []*origin{{kind: FromRequest, at: e.Pos()}}
		}
		v, ok := info.Uses[e].(*types.Var)
		if !ok {
			return made("an expression the summary does not follow")
		}
		v = v.Origin()
		if visiting[v] {
			return nil
		}
		visiting[v] = true
		defer delete(visiting, v)
		var origins []*origin
		if param, ok := b.params[v]; ok {
			origins = append(origins, &origin{kind: FromParam, at: e.Pos(), in: n.declared(), what: v.Name(), param: param})
		} else if v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
			return made("the package variable " + v.Name())
		} else if len(b.defs[v]) == 0 {
			return made("the variable " + v.Name() + ", which no assignment fills")
		}
		for _, written := range b.defs[v] {
			origins = append(origins, b.contextOrigins(written.node, written.value, visiting)...)
		}
		return origins
	}
	return made("an expression the summary does not follow")
}

func (b *builder) embeddedOrigins(n *node, literal *ast.CompositeLit, visiting map[*types.Var]bool) []*origin {
	made := []*origin{{kind: FromNothing, at: literal.Pos(), in: n.declared(), what: "a struct literal that sets no embedded context"}}
	structure, ok := b.pass.TypesInfo.TypeOf(literal).Underlying().(*types.Struct)
	if !ok {
		return made
	}
	for index := range structure.NumFields() {
		field := structure.Field(index)
		if !field.Embedded() || !isContext(field.Type()) {
			continue
		}
		for at, element := range literal.Elts {
			pair, keyed := element.(*ast.KeyValueExpr)
			switch {
			case keyed:
				if key, ok := pair.Key.(*ast.Ident); ok && b.pass.TypesInfo.Uses[key] == field {
					return b.contextOrigins(n, pair.Value, visiting)
				}
			case at == index:
				return b.contextOrigins(n, element, visiting)
			}
		}
	}
	return made
}

func (b *builder) callOrigins(n *node, c *ast.CallExpr, visiting map[*types.Var]bool) []*origin {
	at := func(kind OriginKind, what string) *origin {
		return &origin{kind: kind, at: c.Pos(), in: n.declared(), what: what}
	}
	called := b.calledFunction(c)
	if called != nil {
		called = called.Origin()
	}
	switch {
	case called != nil && called.FullName() == requestContext:
		return []*origin{at(FromRequest, "")}
	case called != nil && called.FullName() == storePackage+".WithFenceStep":
		return []*origin{b.stepOrigin(n, c, visiting)}
	}
	contexts := b.callContextArguments(n, c, visiting)
	if called != nil && called.Pkg() != nil && report.InModule(called.Pkg().Path()) && !clockDerives(called) {
		o := at(FromCall, "")
		o.callee, o.args = b.targetOf(called), contexts
		return []*origin{o}
	}
	if len(contexts) > 0 {
		return contexts[0].origins
	}
	name := "a call"
	if called != nil && called.Pkg() != nil {
		name = guardName(called) + "()"
	}
	return []*origin{at(FromNothing, name+", which takes no context")}
}

func clockDerives(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	if recv == nil || !types.IsInterface(recv.Type()) || fn.Pkg() == nil || fn.Pkg().Path() != clockPackage {
		return false
	}
	declared, _ := fn.Pkg().Scope().Lookup("Clock").(*types.TypeName)
	if declared == nil {
		return false
	}
	iface, ok := declared.Type().Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for method := range iface.Methods() {
		if method.Name() == fn.Name() && types.Identical(method.Type(), fn.Type()) && returnsContext(method.Signature()) {
			return true
		}
	}
	return false
}

func returnsContext(sig *types.Signature) bool {
	for result := range sig.Results().Variables() {
		if isContext(result.Type()) {
			return true
		}
	}
	return false
}

func (b *builder) stepOrigin(n *node, c *ast.CallExpr, visiting map[*types.Var]bool) *origin {
	foreign := &origin{kind: FromNothing, at: c.Pos(), in: n.declared(), what: "store.WithFenceStep with a step that is not the request's"}
	if len(c.Args) != 2 {
		return foreign
	}
	step, ok := ast.Unparen(c.Args[1]).(*ast.CallExpr)
	if !ok {
		return foreign
	}
	called := b.calledFunction(step)
	switch {
	case called == nil:
		return foreign
	case called.FullName() == legionPackage+".TransactionStep":
		return &origin{kind: FromRequest, at: c.Pos()}
	case called.FullName() == storePackage+".FenceStepOf" && len(step.Args) == 1:
		return &origin{kind: FromStep, at: c.Pos(), in: n.declared(), of: b.contextOrigins(n, step.Args[0], visiting)}
	}
	return foreign
}

func (b *builder) recordOrigins(origins []*origin) []Origin {
	if len(origins) == 0 {
		return nil
	}
	recorded := make([]Origin, 0, len(origins))
	for _, o := range origins {
		entry := Origin{Kind: o.kind, At: b.pos(o.at), What: o.what}
		if o.in != nil && o.in.recorded {
			entry.In = o.in.index + 1
		}
		switch o.kind {
		case FromParam:
			if o.param.node.recorded {
				entry.Param = ParamRef{Func: o.param.node.index + 1, Index: o.param.index}
			}
		case FromField:
			entry.Var = b.str(b.varKey(o.field))
		case FromCall:
			entry.Callee, _ = b.value(o.callee)
			for _, argument := range o.args {
				entry.Args = append(entry.Args, ContextArg{Index: argument.index, Origins: b.recordOrigins(argument.origins)})
			}
		case FromStep:
			entry.Of = b.recordOrigins(o.of)
		}
		recorded = append(recorded, entry)
	}
	return recorded
}

func (b *builder) recordFlows(n *node, fn *Function) {
	for _, t := range n.returns {
		if b.targetLive(t) {
			if value, ok := b.value(t); ok {
				fn.Returns = append(fn.Returns, value)
			}
		}
	}
	for _, c := range n.returnCalls {
		if c.index >= 0 {
			fn.ReturnCalls = append(fn.ReturnCalls, c.index)
		}
	}
	fn.ReturnParams = n.returnParams
	for _, fill := range n.fills {
		fn.Fills = append(fn.Fills, Fill{Param: fill.param, Var: b.str(b.varKey(fill.field))})
	}
	fn.ContextResults = b.recordOrigins(n.contextResults)
	for _, begin := range n.begins {
		fn.Begins = append(fn.Begins, Begin{At: b.pos(begin.at), Origins: b.recordOrigins(begin.origins)})
	}
	for _, written := range n.contextFields {
		fn.ContextFields = append(fn.ContextFields, ContextField{Var: b.str(b.varKey(written.field)), Origins: b.recordOrigins(written.origins)})
	}
}

func (b *builder) recordCallFlows(c *call, record *Call) {
	if param, ok := b.params[c.variable]; ok && c.variable != nil && param.node.recorded {
		record.Through = ParamRef{Func: param.node.index + 1, Index: param.index}
	}
	for _, argument := range c.returning {
		if argument.call.index >= 0 {
			record.Returning = append(record.Returning, ArgCall{Arg: argument.arg, Call: argument.call.index})
		}
	}
	for _, argument := range c.contexts {
		record.Contexts = append(record.Contexts, ContextArg{Index: argument.index, Origins: b.recordOrigins(argument.origins)})
	}
}

func isContext(t types.Type) bool {
	return t != nil && exactNamedPath(t) == "context.Context"
}

func isFunction(t types.Type) bool {
	if t == nil {
		return false
	}
	if tuple, ok := t.(*types.Tuple); ok {
		for v := range tuple.Variables() {
			if isFunction(v.Type()) {
				return true
			}
		}
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}
