package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// What a body's own calls name and are passed, as the type checker says (collectCalls,
// resolveCall), and the effects of its own a rule reads (readEffects): its statements' SQL, its
// pool calls, its reads of the raw query, the types it builds, its writes of a projected table, and
// its calls of graphstore's writers and of the checks.

// collectCalls reads every call of n's own body, a go or a defer statement's marked and each call
// in os.Exit's arguments, and what each names and is passed.
func (b *builder) collectCalls(n *node) {
	var visit func(root ast.Node, flags Flags)
	visit = func(root ast.Node, flags Flags) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				visit(x.Call, flags|InGo)
				return false
			case *ast.DeferStmt:
				visit(x.Call, flags|InDefer)
				return false
			case *ast.CallExpr:
				c := &call{expr: x, flags: flags, first: -1}
				b.resolveCall(n, c)
				n.calls = append(n.calls, c)
				if b.callsExit(x) {
					for _, argument := range x.Args {
						visit(argument, flags|InExit)
					}
					return false
				}
			case *ast.RangeStmt:
				if made := RangeCall(b.pass.TypesInfo, x); made != nil {
					c := &call{expr: made, flags: flags, first: -1, ranges: x}
					b.resolveCall(n, c)
					n.calls = append(n.calls, c)
				}
			}
			return true
		})
	}
	visit(n.body, 0)
}

// RangeCall is the call a range statement over a func value makes of that value, as a call
// through it with the loop body as its yield, which runs only what the body's own function runs:
// one argument, which its syntax holds none of, and its place the range keyword (Call.At); nil
// where the statement ranges over any other value.
func RangeCall(info *types.Info, x *ast.RangeStmt) *ast.CallExpr {
	if !isFuncType(info.TypeOf(x.X)) {
		return nil
	}
	return &ast.CallExpr{Fun: x.X, Lparen: x.X.End(), Rparen: x.X.End()}
}

// callsExit reports whether c calls os.Exit.
func (b *builder) callsExit(c *ast.CallExpr) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := b.pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "os" && fn.Name() == "Exit"
}

// resolveCall reads what c, a call of n's, names, as the type checker says: a function or method,
// a variable or field it runs, the variable or field of a sync/atomic.Pointer whose pointee it
// runs (Sink.pointees), or a literal it calls in place; each function passed to it, and each
// variable or field of a function type it is handed; and the struct field a method call's receiver
// is.
func (b *builder) resolveCall(n *node, c *call) {
	info := b.pass.TypesInfo
	fun := withoutInstance(c.expr.Fun)
	var object types.Object
	var operand types.Type
	switch f := fun.(type) {
	case *ast.FuncLit:
		if lit := b.literals[f]; lit != nil {
			c.names = target{node: lit}
		}
	case *ast.Ident:
		object = info.Uses[f]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[f]; ok {
			object = selection.Obj()
			if selection.Kind() == types.MethodVal {
				c.field = b.fieldOf(f.X)
				operand = selection.Recv()
			}
		} else {
			object = info.Uses[f.Sel]
		}
	case *ast.StarExpr:
		if origins := NewSink(info, n.body, n.sig).pointees(f.X, map[*types.Var]bool{}); len(origins) == 1 && origins[0].Kind == ReadStored {
			object = origins[0].Var
		}
	}
	switch object := object.(type) {
	case *types.Func:
		c.names = b.targetOf(object).through(operand)
	case *types.Var:
		c.variable = object.Origin()
	case nil:
		if value, ok := info.Types[c.expr.Fun]; ok && value.IsValue() && c.names == (target{}) {
			c.throughValue = true
		}
	}
	for at, argument := range c.expr.Args {
		for _, passed := range b.functionValue(argument) {
			c.passed = append(c.passed, passed)
			c.passedAt = append(c.passedAt, at)
		}
		if variable := b.functionVariable(argument); variable != nil {
			c.handed = append(c.handed, variable)
			c.handedAt = append(c.handedAt, at)
		}
	}
}

// withoutInstance is expression without the type arguments it is instantiated with
// (send[T], send[A, B]): the function it names.
func withoutInstance(expression ast.Expr) ast.Expr {
	expression = ast.Unparen(expression)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		return ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		return ast.Unparen(generic.X)
	}
	return expression
}

// fieldOf is the struct field expression selects, nil where it selects none.
func (b *builder) fieldOf(expression ast.Expr) *types.Var {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return nil
	}
	field, _ := selection.Obj().(*types.Var)
	return field
}

// functionVariable is the variable or field of a function type value names, nil where it names
// none: a call it is passed to is handed every function the closure stores in it.
func (b *builder) functionVariable(value ast.Expr) *types.Var {
	info := b.pass.TypesInfo
	var object types.Object
	switch v := withoutInstance(value).(type) {
	case *ast.Ident:
		object = info.Uses[v]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[v.Sel]
		}
	}
	variable, ok := object.(*types.Var)
	if !ok {
		return nil
	}
	if _, isFunction := variable.Type().Underlying().(*types.Signature); !isFunction {
		return nil
	}
	return variable.Origin()
}

// targetOf is what a call of fn runs: an interface method, one of the package's bodies, or a
// function of another package.
func (b *builder) targetOf(fn *types.Func) target {
	fn = fn.Origin()
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return target{iface: fn}
	}
	if n := b.declared[fn]; n != nil {
		return target{node: n}
	}
	return target{fn: fn}
}

// through is t with the interface operand, a selected method's receiver, has: an interface method
// read where operand is a named interface other than the one that declares it, or an instance of
// it.
func (t target) through(operand types.Type) target {
	if t.iface == nil || operand == nil {
		return t
	}
	named, ok := types.Unalias(operand).(*types.Named)
	if !ok || !types.IsInterface(named) || types.Identical(named.Origin(), t.iface.Signature().Recv().Type()) {
		return t
	}
	t.within = named
	return t
}

// functionValue is what calling value would run: a function literal, or a function or method
// named as a value, instantiated or not.
func (b *builder) functionValue(value ast.Expr) []target {
	info := b.pass.TypesInfo
	switch v := withoutInstance(value).(type) {
	case *ast.FuncLit:
		if lit := b.literals[v]; lit != nil {
			return []target{{node: lit}}
		}
	case *ast.Ident:
		if fn, ok := info.Uses[v].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() != types.FieldVal {
				return []target{b.targetOf(fn).through(selection.Recv())}
			}
		} else if fn, ok := info.Uses[v.Sel].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	}
	return nil
}

// calledFunction is the function or method call names, as the type information resolves its
// function expression, instantiated or not; nil for a call through a value, a conversion or a
// builtin.
func (b *builder) calledFunction(c *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := withoutInstance(c.Fun).(type) {
	case *ast.Ident:
		object = b.pass.TypesInfo.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := b.pass.TypesInfo.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = b.pass.TypesInfo.Uses[fun.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

// onceRuns is f where value is a call of sync.OnceFunc, sync.OnceValue or sync.OnceValues of f,
// whose result runs f; nil for any other value.
func (b *builder) onceRuns(value ast.Expr) ast.Expr {
	call, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	fn := b.calledFunction(call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "sync" {
		return nil
	}
	switch fn.Name() {
	case "OnceFunc", "OnceValue", "OnceValues":
		return call.Args[0]
	}
	return nil
}

// calledName is the name of the function call names, as guardName gives it (calledFunctionName):
// empty for none, or for one of no package.
func (b *builder) calledName(c *ast.CallExpr) string {
	if fn := b.calledFunction(c); fn != nil && fn.Pkg() != nil {
		return guardName(fn)
	}
	return ""
}

// readEffects reads what n's own body does that a rule reads: the statements of its SQL, its
// pool calls, its reads of the raw query, the types it builds, its writes of a projected table,
// its calls of graphstore's writers, and the checks it calls.
func (b *builder) readEffects(n *node) {
	fn := &n.function
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if _, ok := visited.(*ast.FuncLit); ok {
			return false
		}
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := b.fold.Text(expression)
		if !ok {
			return true
		}
		statement := sqltext.Collapse(text)
		var kinds StatementKind
		held := ""
		if strings.Contains(statement, AdvisoryLockWord) {
			kinds |= AdvisoryLock
			held = statement
		}
		if pendingRowWrite.MatchString(statement) {
			kinds |= PendingRow
		}
		if EventInsertStatement.MatchString(statement) {
			kinds |= EventInsert
		}
		if kinds != 0 {
			fn.Statements = append(fn.Statements, Statement{At: b.pos(expression.Pos()), Kinds: kinds, Text: held})
		}
		return false
	})
	// The scan of projected-table writes read the bodies of declared functions, a literal's
	// with them, and no package-level declaration.
	projections := n.object != nil || n.declaring != nil
	inner := map[*ast.BinaryExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			if selection, ok := b.pass.TypesInfo.Selections[x]; ok && selection.Obj().Pkg() != nil &&
				slices.Contains(rawQueryReads, selection.Obj().Pkg().Path()+"."+selection.Obj().Name()) {
				fn.RawQueries = append(fn.RawQueries, Selector{At: b.pos(x.Pos()), Name: x.Sel.Name})
			}
		case *ast.CompositeLit:
			if name, ok := x.Type.(*ast.Ident); ok {
				if typeName, ok := b.pass.TypesInfo.Uses[name].(*types.TypeName); ok && typeName.Pkg() == b.pass.Pkg &&
					b.writer(typeName) {
					fn.Builds = append(fn.Builds, Selector{At: b.pos(x.Pos()), Name: typeName.Name()})
				}
			}
		case *ast.BasicLit:
			if projections {
				if _, text, ok := stringLiteral(x); ok && ProjectionWriteHead.MatchString(text) {
					fn.Projections = append(fn.Projections, Literal{At: b.pos(x.Pos()), Text: text, Raw: strings.HasPrefix(x.Value, "`")})
				}
			}
		case *ast.BinaryExpr:
			if projections && x.Op == token.ADD && !inner[x] {
				fn.RuntimeWrites = append(fn.RuntimeWrites, b.concatenatedTableWrites(concatenation(x, inner))...)
			}
		}
		return true
	})
	for _, c := range n.calls {
		b.readCall(n, c, projections)
	}
	b.readCensus(n)
	b.readLeaves(n)
	b.readStatus(n)
	// An error read off a field is followed too: the capability census reads package api's fields.
	followed := func(each Returns) bool {
		return slices.ContainsFunc(each.From, func(origin Origin) bool {
			return origin.Kind != ReadNil && (origin.Kind != ReadUnread || origin.Var != nil)
		})
	}
	n.effects = Holds(fn) || len(n.census) > 0 || len(n.leaves) > 0 || len(n.statuses) > 0 || len(n.assigns) > 0 ||
		slices.ContainsFunc(n.returns, followed) || slices.ContainsFunc(n.funcReturns, followed)
	if n.object != nil {
		switch guardName(n.object) {
		case DecisionBlockRefusal, DecisionBlockCheck:
			n.check = true
		}
	}
}

// readCall reads the effects of one call: a pool statement, a statement sent through an
// interface that may hold a pool, a call of a store writer, of a check, or of fmt.Sprintf with a
// write whose table a verb names.
func (b *builder) readCall(n *node, c *call, projections bool) {
	fn := &n.function
	if pool, ok := b.poolCall(n, c.expr); ok {
		fn.Pools = append(fn.Pools, pool)
	}
	if statement, ok := b.interfaceStatement(n, c.expr); ok {
		fn.Interfaces = append(fn.Interfaces, statement)
	}
	called := b.calledFunction(c.expr)
	if called == nil || called.Pkg() == nil {
		return
	}
	if called.Signature().Recv() == nil {
		switch {
		case called.Pkg().Path() == graphstorePackage && slices.Contains(storeWriters, called.Name()):
			fn.StoreWrites = append(fn.StoreWrites, Selector{At: b.pos(c.expr.Pos()), Name: called.Name()})
		case projections && called.Pkg().Path() == "fmt" && called.Name() == "Sprintf":
			fn.RuntimeWrites = append(fn.RuntimeWrites, b.formattedTableWrites(c.expr)...)
		}
	}
	if guardName(called) == DecisionBlockRefusal {
		checked := false
		for _, argument := range c.expr.Args {
			ast.Inspect(argument, func(visited ast.Node) bool {
				inner, ok := visited.(*ast.CallExpr)
				if !ok || b.calledName(inner) != DecisionBlockCheck {
					return !checked
				}
				checked = true
				return false
			})
		}
		if checked {
			fn.DecisionChecks = append(fn.DecisionChecks, b.pos(c.expr.Pos()))
		}
	}
}

// poolCall reads a call of a statement method on a named type that is no interface, a method
// that takes a context.Context first as each method of a pool and a connection does (a URL's
// Query method is none).
func (b *builder) poolCall(n *node, c *ast.CallExpr) (Pool, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return Pool{}, false
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok {
		return Pool{}, false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Signature().Recv() == nil || !slices.Contains(poolStatementMethods, method.Name()) {
		return Pool{}, false
	}
	if params := method.Signature().Params(); params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return Pool{}, false
	}
	recv := method.Signature().Recv().Type()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || types.IsInterface(named) {
		return Pool{}, false
	}
	pool := Pool{At: b.pos(c.Pos()), Receiver: named.Obj().Pkg().Path() + "." + named.Obj().Name(), Method: method.Name()}
	switch method.Name() {
	case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
		pool.ReadOnly = readOnly(c)
	case "Exec", "Query", "QueryRow":
		if len(c.Args) >= 2 {
			pool.SQL = b.sql(n, c.Args[1])
		}
	}
	return pool, true
}

// sql is the statement expression names: one of n's parameters, where n is a declared function
// whose body never assigns it, or its folded text, with the constants it may hold where the fold
// cannot read it.
func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	text, known := b.fold.Text(expression)
	texts, vars := b.constantTexts(n, expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known, Texts: texts, TextVars: vars}
}

// readOnly reports whether a BeginTx call opens a read-only transaction: an argument names
// ReadOnly.
func readOnly(c *ast.CallExpr) bool {
	read := false
	for _, argument := range c.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}
