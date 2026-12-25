package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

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
				if Runner(calledFunc(b.pass.TypesInfo, x)) == GoRunner {
					c.flags |= InGo
				}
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

func (b *builder) callsExit(c *ast.CallExpr) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := b.pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "os" && fn.Name() == "Exit"
}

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

func (b *builder) calledName(c *ast.CallExpr) string {
	if fn := b.calledFunction(c); fn != nil && fn.Pkg() != nil {
		return guardName(fn)
	}
	return ""
}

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
	b.readWorks(n)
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

func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	text, known := b.fold.Text(expression)
	texts, vars := b.constantTexts(n, expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known, Texts: texts, TextVars: vars}
}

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
