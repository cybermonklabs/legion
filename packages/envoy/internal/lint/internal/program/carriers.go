package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type parameterUse struct {
	param    int
	calls    []*call
	hands    []handOn
	followed bool
}

type handOn struct {
	call *call
	arg  int
}

var statementMethods = []string{"Exec", "Query", "QueryRow"}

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
	if index, ok := b.parameter(n, c.Args[1]); ok && !n.assigned[index] {
		statement.SQL = SQL{Param: index}
	}
	if index, ok := b.parameter(n, selector.X); ok && !n.assigned[index] {
		statement.Receiver = index
	}
	n.interfaceMethods = append(n.interfaceMethods, types.TypeString(selection.Recv(), nil)+"."+method.Name())
	return statement, true
}

func mayHoldPool(t types.Type) bool {
	return types.IsInterface(t) && !runsInside(t)
}

func runsInside(t types.Type) bool {
	commit, _, _ := types.LookupFieldOrMethod(t, true, nil, "Commit")
	return commit != nil
}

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

func (b *builder) parameters(n *node) *types.Tuple {
	if n.object != nil {
		return n.object.Signature().Params()
	}
	if n.literal != nil {
		if signature, ok := b.pass.TypesInfo.TypeOf(n.literal).(*types.Signature); ok {
			return signature.Params()
		}
	}
	return types.NewTuple()
}

func (b *builder) parameter(n *node, expression ast.Expr) (int, bool) {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return 0, false
	}
	parameters := b.parameters(n)
	for index := range parameters.Len() {
		if b.pass.TypesInfo.Uses[ident] == parameters.At(index) {
			return index, true
		}
	}
	if n.inline && n.declaring != nil {
		outer := b.parameters(n.declaring)
		for index := range outer.Len() {
			if b.pass.TypesInfo.Uses[ident] != outer.At(index) || n.declaring.assigned[index] {
				continue
			}
			for _, capture := range n.captures {
				if capture.Source == index {
					return capture.Param, true
				}
			}
			captured := parameters.Len() + len(n.captures)
			n.captures = append(n.captures, Capture{Param: captured, Source: index})
			return captured, true
		}
	}
	return 0, false
}

func (b *builder) assignedParameters(n *node) map[int]bool {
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

func (b *builder) parameterUses(n *node) []parameterUse {
	if n.object == nil {
		return nil
	}
	signature := n.object.Signature()
	var uses []parameterUse
	for index := range signature.Params().Len() {
		parameter := signature.Params().At(index)
		if _, isFunction := parameter.Type().Underlying().(*types.Signature); !isFunction ||
			signature.Variadic() && index == signature.Params().Len()-1 {
			continue
		}
		names := func(expression ast.Expr) bool {
			ident, ok := ast.Unparen(expression).(*ast.Ident)
			return ok && b.pass.TypesInfo.Uses[ident] == parameter
		}
		use := parameterUse{param: index}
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

func (b *builder) markCarriers() {
	for _, n := range b.nodes {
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
			for _, c := range n.calls {
				for at, argument := range c.expr.Args {
					index, ok := b.parameter(n, argument)
					if !ok || n.carries[index] || n.assigned[index] || !b.carriesArgument(c, at) {
						continue
					}
					n.carries[index], changed = true, true
				}
			}
			for _, capture := range n.captures {
				if n.carries[capture.Param] && !n.declaring.carries[capture.Source] {
					n.declaring.carries[capture.Source], changed = true, true
				}
			}
		}
	}
}

func (b *builder) carriesArgument(c *call, at int) bool {
	if c.variable != nil || b.moduleInterface(c.names) {
		return true
	}
	return slices.Contains(b.carried(c.names), at) || slices.ContainsFunc(c.passed, func(t target) bool { return slices.Contains(b.carried(t), at) })
}

func (b *builder) carried(t target) []int {
	switch {
	case t.node != nil:
		var carried []int
		for index := range t.node.carries {
			if t.node.object != nil || index < b.parameters(t.node).Len() {
				carried = append(carried, index)
			}
		}
		return carried
	case t.fn != nil && t.fn.Pkg() != nil:
		return b.carriers[Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}]
	}
	return nil
}

func (b *builder) moduleInterface(t target) bool {
	if t.iface == nil {
		return false
	}
	named, ok := t.iface.Signature().Recv().Type().(*types.Named)
	return !ok || (named.Obj().Pkg() != nil && report.InModule(named.Obj().Pkg().Path()))
}

func recordUses(uses []parameterUse) []ParameterUse {
	var recorded []ParameterUse
	for _, use := range uses {
		entry := ParameterUse{Param: use.param, Followed: use.followed}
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
