package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What the summary reads of where a function's functions and contexts flow: the functions a
// return gives (Function.Returns) and the parameters it gives (Function.ReturnParams), a parameter
// stored in a field (Function.Fills), a call's result stored in a variable or field (Store.Calls),
// and where each context a call is handed, a return gives, a field is written or a transaction of
// the shared pool is begun on comes from (Origin).

// SharedPool is the shared pool's type: its transactions take the steps a request's context
// carries (the Legion fence's, store.WithFenceStep, and the keyed layer's commit mark,
// store.WithBeforeCommit), and its bare statements take none.
const SharedPool = storePackage + ".Pool"

const (
	storePackage  = report.ModulePath + "/internal/dispatch/store"
	legionPackage = report.ModulePath + "/internal/dispatch/legion"
	pgxPackage    = "github.com/jackc/pgx/v5"
	// requestContext is the method that answers a request's own context.
	requestContext = "(*net/http.Request).Context"
)

// paramOf is a parameter of a body, by its place among the body's parameters.
type paramOf struct {
	node  *node
	index int
}

// def is a value an assignment or a declaration in node writes to a variable.
type def struct {
	node  *node
	value ast.Expr
}

// fieldWrite is a value a body writes to a struct field.
type fieldWrite struct {
	field *types.Var
	value ast.Expr
}

// fillOf is a struct field a declared function writes from its parameter param.
type fillOf struct {
	param int
	field *types.Var
}

// argCall is an argument of a function type that is a call.
type argCall struct {
	arg  int
	call *call
}

// origin is an Origin before the summary numbers the bodies, fields and functions it names.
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

// contextArg is a ContextArg before the summary numbers what its origins name.
type contextArg struct {
	index   int
	origins []*origin
}

// beginOf is a Begin before the summary numbers what its origins name.
type beginOf struct {
	at      token.Pos
	origins []*origin
}

// contextFieldOf is a ContextField before the summary numbers what its origins name.
type contextFieldOf struct {
	field   *types.Var
	origins []*origin
}

// indexFlows reads, across every body of the package, each body's parameters, each value written
// to a variable or a struct field, the parameters declared functions store in fields of a
// function type (Fills), and each argument of a function type that is a call.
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
			for at, argument := range c.expr.Args {
				inner, ok := ast.Unparen(argument).(*ast.CallExpr)
				if !ok || !isFunction(info.TypeOf(argument)) {
					continue
				}
				if held := b.callOf[inner]; held != nil {
					c.returning = append(c.returning, argCall{arg: at, call: held})
				}
			}
		}
	}
}

// assign records what an assignment or a declaration in n writes to each variable and struct
// field: one value to each target, or one call's results to them all.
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

// writeField records value written to field in n: a context, whose origin n's summary holds, and
// a parameter of a declared function stored in a field of a function type, which that function
// fills.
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

// readFlows reads n's own flows: the functions, the calls of a function type and the parameters
// of a function type that its returns give; where the contexts its field writes hold and its
// shared-pool transactions begin on come from; and, for a declared function only, whose signature
// says which results are contexts, where the contexts its returns give come from.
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
			n.begins = append(n.begins, beginOf{at: c.expr.Pos(), origins: b.contextOrigins(n, context, map[*types.Var]bool{})})
		}
	}
}

// flows is whether n holds a flow a rule follows: a parameter it stores in a field or returns, a
// context it returns or writes to a field, or a transaction of the shared pool it begins.
func (n *node) flows() bool {
	return len(n.fills) > 0 || len(n.returnParams) > 0 || len(n.contextResults) > 0 || len(n.begins) > 0 || len(n.contextFields) > 0
}

// returnedParam is the index of n's parameter of a function type that result, a value one of its
// returns gives, is.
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

// beginsOnSharedPool is the context of a call that begins a transaction of the shared pool: its
// Begin or BeginTx, called on the pool or as a method expression handed the pool first, or pgx's
// BeginFunc or BeginTxFunc handed it.
func (b *builder) beginsOnSharedPool(c *ast.CallExpr) (ast.Expr, bool) {
	if len(c.Args) == 0 {
		return nil, false
	}
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := b.pass.TypesInfo.Selections[selector]; ok && (selection.Kind() == types.MethodVal || selection.Kind() == types.MethodExpr) {
			if method, ok := selection.Obj().(*types.Func); ok && (method.Name() == "Begin" || method.Name() == "BeginTx") &&
				namedPath(method.Signature().Recv().Type()) == SharedPool {
				if selection.Kind() == types.MethodExpr {
					return c.Args[1], true
				}
				return c.Args[0], true
			}
		}
	}
	called := b.calledFunction(c)
	if called == nil || called.Pkg() == nil || called.Pkg().Path() != pgxPackage || (called.Name() != "BeginFunc" && called.Name() != "BeginTxFunc") {
		return nil, false
	}
	if len(c.Args) > 1 && namedPath(b.pass.TypesInfo.TypeOf(c.Args[1])) == SharedPool {
		return c.Args[0], true
	}
	return nil, false
}

// namedPath is the named type t is, through a pointer, as "<package path>.<name>"; empty for any
// other type.
func namedPath(t types.Type) string {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// readCallContexts reads where each context argument of each call the summary keeps comes from,
// and keeps each body whose parameter an origin names, so the origin can name it.
func (b *builder) readCallContexts() {
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		for _, c := range n.calls {
			if !c.live {
				continue
			}
			for at, argument := range c.expr.Args {
				if isContext(b.pass.TypesInfo.TypeOf(argument)) {
					c.contexts = append(c.contexts, contextArg{index: at, origins: b.contextOrigins(n, argument, map[*types.Var]bool{})})
				}
			}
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

// declared is the declared function whose body holds n's, n itself for a declared function; nil
// for a literal of a package-level declaration.
func (n *node) declared() *node {
	if n.object != nil {
		return n
	}
	return n.declaring
}

// contextOrigins is every place the context expression, read in n's body, may come from:
// visiting holds each variable whose values are being read, so one written from itself
// (ctx = context.WithValue(ctx, …)) ends the read.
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

// embeddedOrigins is where a struct literal used as a context comes from: the context its embedded
// context.Context field is set to, which answers every value the struct does not; made from
// nothing where the literal sets none.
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

// callOrigins is where the context call returns comes from: the request's own for
// http.Request.Context; for store.WithFenceStep, the request's where its step is the one the
// fence's check makes (legion.TransactionStep), the step store.FenceStepOf reads off a context
// (FromStep), and no request's for any other; the context a function of the module returns
// (FromCall); and, for a call of a function of no body in the module, its first context argument's,
// or none where it takes none.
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
	var contexts []contextArg
	for index, argument := range c.Args {
		if isContext(b.pass.TypesInfo.TypeOf(argument)) {
			contexts = append(contexts, contextArg{index: index, origins: b.contextOrigins(n, argument, visiting)})
		}
	}
	if called != nil && called.Pkg() != nil && report.InModule(called.Pkg().Path()) {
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

// stepOrigin is where the context store.WithFenceStep returns at c comes from, by the step it
// puts on it.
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

// recordOrigins writes origins as the summary holds them.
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

// recordFlows writes n's flows into fn, once every call of n is numbered.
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

// recordCallFlows writes what record's Call holds of c's flows: the parameter it runs through,
// the calls its arguments of a function type are, and where its contexts come from.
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

// isContext is whether t is context.Context.
func isContext(t types.Type) bool {
	return t != nil && types.TypeString(t, nil) == "context.Context"
}

// isFunction is whether t is of a function type, or a tuple that holds one.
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
