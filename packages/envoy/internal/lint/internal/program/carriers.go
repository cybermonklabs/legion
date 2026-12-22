package program

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// parameterUse is ParameterUse before the summary numbers the calls it names.
type parameterUse struct {
	param    int
	calls    []*call
	hands    []handOn
	followed bool
	answers  bool
}

// handOn is a call handed a parameter, and the argument that hands it.
type handOn struct {
	call *call
	arg  int
}

// statementMethods are the methods of an interface that send one statement whose SQL is their
// second argument.
var statementMethods = []string{"Exec", "Query", "QueryRow"}

// interfaceStatement reads a call of a statement method of an interface that may hold a bare
// pool (mayHoldPool) whose second parameter is a string: the value it is sent on, by the
// parameter of n it is where n never assigns it, and its SQL. A pool's own statements are
// poolCall's, and a transaction's run inside it.
func (b *builder) interfaceStatement(n *node, c *ast.CallExpr) (InterfaceStatement, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || len(c.Args) < 2 {
		return InterfaceStatement{}, false
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal || !mayHoldPool(selection.Recv()) {
		return InterfaceStatement{}, false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !slices.Contains(statementMethods, method.Name()) {
		return InterfaceStatement{}, false
	}
	parameters := method.Signature().Params()
	if parameters.Len() < 2 || !types.Identical(parameters.At(1).Type(), types.Typ[types.String]) {
		return InterfaceStatement{}, false
	}
	statement := InterfaceStatement{
		At:       b.pos(c.Pos()),
		Receiver: -1,
		SQL:      *b.sql(n, c.Args[1]),
	}
	if index, ok := b.parameter(n, selector.X); ok && !n.assigned[index] {
		statement.Receiver = index
	}
	n.interfaceMethods = append(n.interfaceMethods, types.TypeString(selection.Recv(), nil)+"."+method.Name())
	return statement, true
}

// mayHoldPool is whether a value of type t may hold a bare pool: t is an interface, and runs no
// statement inside a transaction (runsInside).
func mayHoldPool(t types.Type) bool {
	return types.IsInterface(t) && !runsInside(t)
}

// runsInside is whether a value of type t, handed down as the receiver of a statement, runs the
// statement inside a transaction: t holds Commit, as pgx.Tx does and neither a pool nor a type
// that wraps one does.
func runsInside(t types.Type) bool {
	commit, _, _ := types.LookupFieldOrMethod(t, true, nil, "Commit")
	return commit != nil
}

// staticType is the type of the variable or field expression names, nil for an expression of any
// other shape (a call, a method value, a literal).
func (b *builder) staticType(expression ast.Expr) types.Type {
	info := b.pass.TypesInfo
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if variable, ok := info.Uses[e].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[e]; ok {
			if selection.Kind() == types.FieldVal {
				return selection.Type()
			}
			return nil
		}
		if variable, ok := info.Uses[e.Sel].(*types.Var); ok {
			return variable.Type()
		}
	}
	return nil
}

// parameter is the index of the parameter of n, a declared function, that expression names.
func (b *builder) parameter(n *node, expression ast.Expr) (int, bool) {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok || n.object == nil {
		return 0, false
	}
	parameters := n.object.Signature().Params()
	for index := range parameters.Len() {
		if b.pass.TypesInfo.Uses[ident] == parameters.At(index) {
			return index, true
		}
	}
	return 0, false
}

// assignedParameters is each parameter of n, a declared function, its body assigns, ranges into
// with =, or takes the address of, anywhere in it.
func (b *builder) assignedParameters(n *node) map[int]bool {
	if n.object == nil {
		return nil
	}
	assigned := map[int]bool{}
	mark := func(expression ast.Expr) {
		if index, ok := b.parameter(n, expression); ok {
			assigned[index] = true
		}
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for _, target := range x.Lhs {
				mark(target)
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						mark(target)
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				mark(x.X)
			}
		}
		return true
	})
	return assigned
}

// parameterUses reads, for each parameter of n, a declared function, of a function type but a
// variadic one, the calls of it and the calls it is handed on to as an argument in n's own body,
// and whether those are its every use, a use in a function literal counted as none of them.
func (b *builder) parameterUses(n *node) []parameterUse {
	if n.object == nil {
		return nil
	}
	signature := n.object.Signature()
	var uses []parameterUse
	for index := range signature.Params().Len() {
		parameter := signature.Params().At(index)
		function, isFunction := parameter.Type().Underlying().(*types.Signature)
		if !isFunction || signature.Variadic() && index == signature.Params().Len()-1 {
			continue
		}
		names := func(expression ast.Expr) bool {
			ident, ok := ast.Unparen(expression).(*ast.Ident)
			return ok && b.pass.TypesInfo.Uses[ident] == parameter
		}
		use := parameterUse{param: index, answers: slices.ContainsFunc(slices.Collect(function.Results().Variables()), func(result *types.Var) bool { return HoldsError(result.Type()) })}
		all := 0
		ast.Inspect(n.body, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok && b.pass.TypesInfo.Uses[ident] == parameter {
				all++
			}
			return true
		})
		followed := 0
		for _, c := range n.calls {
			if names(c.expr.Fun) {
				use.calls = append(use.calls, c)
				followed++
			}
			for at, argument := range c.expr.Args {
				if names(argument) {
					use.hands = append(use.hands, handOn{call: c, arg: at})
					followed++
				}
			}
		}
		use.followed = followed == all
		uses = append(uses, use)
	}
	return uses
}

// markCarriers marks each parameter of the package's declared functions whose value may be the
// SQL of a statement the function sends (Function.Carries): the SQL of a pool's or an interface's
// statement, and, until nothing changes, an argument of a call whose callee carries that argument,
// or of a call of an interface method of the module or through a variable or field.
func (b *builder) markCarriers() {
	for _, n := range b.nodes {
		if n.object == nil {
			continue
		}
		n.carries = map[int]bool{}
		for _, pool := range n.function.Pools {
			if pool.SQL != nil && pool.SQL.Param >= 0 {
				n.carries[pool.SQL.Param] = true
			}
		}
		for _, statement := range n.function.Interfaces {
			if statement.SQL.Param >= 0 {
				n.carries[statement.SQL.Param] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range b.nodes {
			if n.object == nil {
				continue
			}
			for _, c := range n.calls {
				for at, argument := range c.expr.Args {
					index, ok := b.parameter(n, argument)
					if !ok || n.carries[index] || n.assigned[index] || !b.carriesArgument(c, at) {
						continue
					}
					n.carries[index], changed = true, true
				}
			}
		}
	}
}

// carriesArgument is whether what c runs may send its argument at as a statement's SQL: its
// callee, or a function it is passed, carries that argument, or it calls an interface method of
// the module or through a variable or field, whose callees only a root knows.
func (b *builder) carriesArgument(c *call, at int) bool {
	if c.variable != nil || b.moduleInterface(c.names) {
		return true
	}
	return slices.Contains(b.carried(c.names), at) || slices.ContainsFunc(c.passed, func(t target) bool { return slices.Contains(b.carried(t), at) })
}

// carried is each parameter t carries (Function.Carries).
func (b *builder) carried(t target) []int {
	switch {
	case t.node != nil:
		var carried []int
		for index := range t.node.carries {
			carried = append(carried, index)
		}
		return carried
	case t.fn != nil && t.fn.Pkg() != nil:
		return b.carriers[Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}]
	}
	return nil
}

// moduleInterface is whether t is a method of an interface of the module, or of an interface
// literal, whose implementations a root resolves.
func (b *builder) moduleInterface(t target) bool {
	if t.iface == nil {
		return false
	}
	named, ok := t.iface.Signature().Recv().Type().(*types.Named)
	return !ok || (named.Obj().Pkg() != nil && report.InModule(named.Obj().Pkg().Path()))
}

// recordUses writes uses with the calls they name by their places in the recorded Calls; a use
// whose call the summary does not keep is no followed one.
func recordUses(uses []parameterUse) []ParameterUse {
	var recorded []ParameterUse
	for _, use := range uses {
		entry := ParameterUse{Param: use.param, Followed: use.followed, Answers: use.answers}
		for _, c := range use.calls {
			if c.index < 0 {
				entry.Followed = false
				continue
			}
			entry.Calls = append(entry.Calls, c.index)
		}
		for _, hand := range use.hands {
			if hand.call.index < 0 {
				entry.Followed = false
				continue
			}
			entry.Hands = append(entry.Hands, Hand{Call: hand.call.index, Arg: hand.arg})
		}
		recorded = append(recorded, entry)
	}
	return recorded
}

// valueUse is ValueUse before the summary numbers the calls it names.
type valueUse struct {
	calls    []*call
	hands    []handOn
	returns  []int
	followed bool
}

// valueUses reads how holder's own body uses result of made, a function literal it holds or a
// call of its own (ValueUse): made itself where it is one value, and each local of the body an
// assignment or a declaration gives it, each use of such a local being one of made's. A call's
// result its body discards is used nowhere.
func (b *builder) valueUses(holder *node, made ast.Expr, result int) valueUse {
	info := b.pass.TypesInfo
	parents := b.parentsOf(holder)
	use := valueUse{followed: true}
	tracked := map[*types.Var]bool{}
	var occurs func(e ast.Expr)
	track := func(target ast.Expr) {
		ident, ok := ast.Unparen(target).(*ast.Ident)
		if ok && ident.Name == "_" {
			return
		}
		var variable *types.Var
		if ok {
			variable, _ = info.ObjectOf(ident).(*types.Var)
		}
		if variable == nil || variable.Pos() < holder.body.Pos() || variable.Pos() >= holder.body.End() {
			use.followed = false
			return
		}
		if tracked[variable] {
			return
		}
		tracked[variable] = true
		ast.Inspect(holder.body, func(visited ast.Node) bool {
			ident, ok := visited.(*ast.Ident)
			if !ok || info.Uses[ident] != variable {
				return true
			}
			switch parent := parents[ident].(type) {
			case *ast.AssignStmt:
				if slices.Contains(parent.Lhs, ast.Expr(ident)) {
					return true
				}
			case *ast.UnaryExpr:
				if parent.Op == token.AND {
					use.followed = false
					return true
				}
			}
			occurs(ident)
			return true
		})
	}
	occurs = func(e ast.Expr) {
		for at := parents[e]; at != nil; at = parents[at] {
			if _, ok := at.(*ast.FuncLit); ok {
				use.followed = false
				return
			}
		}
		switch parent := parents[e].(type) {
		case *ast.ParenExpr:
			occurs(parent)
		case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
		case *ast.CallExpr:
			if value, ok := info.Types[parent.Fun]; ok && value.IsType() {
				occurs(parent)
				return
			}
			at := slices.Index(parent.Args, e)
			c := holder.callOf(parent)
			switch {
			case c == nil:
				use.followed = false
			case parent.Fun == e:
				use.calls = append(use.calls, c)
			case at >= 0 && !(parent.Ellipsis.IsValid() && at == len(parent.Args)-1):
				use.hands = append(use.hands, handOn{call: c, arg: at})
			default:
				use.followed = false
			}
		case *ast.RangeStmt:
			c := holder.rangeCallOf(parent)
			if c == nil || parent.X != e {
				use.followed = false
				return
			}
			use.calls = append(use.calls, c)
		case *ast.ReturnStmt:
			if holder.sig == nil || len(parent.Results) != holder.sig.Results().Len() {
				use.followed = false
				return
			}
			use.returns = append(use.returns, slices.Index(parent.Results, e))
		case *ast.AssignStmt:
			index := slices.Index(parent.Rhs, e)
			if index < 0 || len(parent.Lhs) != len(parent.Rhs) || parent.Tok != token.ASSIGN && parent.Tok != token.DEFINE {
				use.followed = false
				return
			}
			track(parent.Lhs[index])
		case *ast.ValueSpec:
			index := slices.Index(parent.Values, e)
			if index < 0 || len(parent.Names) != len(parent.Values) {
				use.followed = false
				return
			}
			track(parent.Names[index])
		default:
			use.followed = false
		}
	}
	tuple, many := info.TypeOf(made).(*types.Tuple)
	if !many {
		occurs(made)
		return use
	}
	switch parent := parents[made].(type) {
	case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
	case *ast.AssignStmt:
		if len(parent.Rhs) != 1 || len(parent.Lhs) != tuple.Len() || parent.Tok != token.ASSIGN && parent.Tok != token.DEFINE {
			use.followed = false
			break
		}
		track(parent.Lhs[result])
	case *ast.ValueSpec:
		if len(parent.Values) != 1 || len(parent.Names) != tuple.Len() {
			use.followed = false
			break
		}
		track(parent.Names[result])
	case *ast.ReturnStmt:
		if len(parent.Results) != 1 || holder.sig == nil || holder.sig.Results().Len() != tuple.Len() {
			use.followed = false
			break
		}
		use.returns = append(use.returns, result)
	default:
		use.followed = false
	}
	return use
}

// recordValue writes use with the calls it names by their places in the recorded Calls
// (recordUses).
func recordValue(use valueUse) ValueUse {
	held := recordUses([]parameterUse{{calls: use.calls, hands: use.hands, followed: use.followed}})[0]
	returns := slices.Compact(slices.Sorted(slices.Values(use.returns)))
	return ValueUse{Calls: held.Calls, Hands: held.Hands, Returns: returns, Followed: held.Followed}
}

// rangeCallOf is the call x, a range statement of n's own body, makes of the func value it ranges
// over (RangeCall); nil where it ranges over any other value.
func (n *node) rangeCallOf(x *ast.RangeStmt) *call {
	for _, c := range n.calls {
		if c.ranges == x {
			return c
		}
	}
	return nil
}

// recordResults is Function.Results: how n's body uses each func result of each call it keeps,
// but a call of a function outside the module (valueUses). The package's initialization keeps
// none, since its body holds the calls of package-level declarations alone, whose results the
// declarations store (Store).
func (b *builder) recordResults(n *node) []ResultUse {
	if n == b.initial {
		return nil
	}
	var results []ResultUse
	for _, c := range n.calls {
		if c.index < 0 || c.names.fn != nil && c.names.fn.Pkg() != nil && !report.InModule(c.names.fn.Pkg().Path()) {
			continue
		}
		signature, ok := callSignature(b.pass.TypesInfo, c.expr)
		if !ok {
			continue
		}
		for index := range signature.Results().Len() {
			if _, isFunc := signature.Results().At(index).Type().Underlying().(*types.Signature); isFunc {
				results = append(results, ResultUse{Call: c.index, Result: index, Use: recordValue(b.valueUses(n, c.expr, index))})
			}
		}
	}
	slices.SortFunc(results, func(x, y ResultUse) int { return cmp.Or(x.Call-y.Call, x.Result-y.Result) })
	return results
}

// callOf is n's call of expression, nil where expression is no call of n's own body.
func (n *node) callOf(expression *ast.CallExpr) *call {
	for _, c := range n.calls {
		if c.expr == expression {
			return c
		}
	}
	return nil
}

// parentsOf is the parent of each syntax node of n's body, its literals' included, read once.
func (b *builder) parentsOf(n *node) map[ast.Node]ast.Node {
	if n.parents == nil {
		n.parents = parentsIn(n.body)
	}
	return n.parents
}

// parentsIn is the parent of each syntax node under root, function literals' included.
func parentsIn(root ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(root, func(visited ast.Node) bool {
		if visited == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[visited] = stack[len(stack)-1]
		}
		stack = append(stack, visited)
		return true
	})
	return parents
}
