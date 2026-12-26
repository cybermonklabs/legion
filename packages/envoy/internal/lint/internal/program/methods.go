package program

import (
	"go/ast"
	"go/types"
	"slices"
)

type databaseTarget struct {
	method   DatabaseMethod
	receiver ast.Expr
}

func (b *builder) databaseTarget(selector *ast.SelectorExpr) *databaseTarget {
	if held, ok := b.databaseTargets[selector]; ok {
		return held
	}
	b.databaseTargets[selector] = nil
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() == types.FieldVal {
		return nil
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !slices.Contains(poolStatementMethods, method.Name()) {
		return nil
	}
	parameters := method.Signature().Params()
	if parameters.Len() == 0 || !isContext(parameters.At(0).Type()) {
		return nil
	}
	database := DatabaseMethod{Name: method.Name(), Unbound: selection.Kind() == types.MethodExpr}
	database.Begin = poolBegin(selection.Recv(), method.Name())
	receiver := method.Signature().Recv().Type()
	if !types.IsInterface(receiver) {
		database.Pool = namedPath(receiver)
	}
	if mayHoldPool(selection.Recv()) && slices.Contains(statementMethods, method.Name()) && parameters.Len() > 1 &&
		types.Identical(parameters.At(1).Type(), types.Typ[types.String]) {
		database.Interface = types.TypeString(selection.Recv(), nil) + "." + method.Name()
	}
	if !database.Begin && database.Pool == "" && database.Interface == "" {
		return nil
	}
	target := &databaseTarget{method: database}
	if !database.Unbound {
		target.receiver = selector.X
	}
	b.databaseTargets[selector] = target
	return target
}

func (b *builder) databaseValue(target *databaseTarget) int {
	if index, held := b.databaseIDs[target]; held {
		return index + 1
	}
	method := target.method
	if target.receiver != nil {
		if ident, ok := ast.Unparen(target.receiver).(*ast.Ident); ok {
			if variable, ok := b.pass.TypesInfo.Uses[ident].(*types.Var); ok {
				if parameter, ok := b.params[variable.Origin()]; ok && parameter.node.object != nil && parameter.node.recorded && !parameter.node.assigned[parameter.index] {
					method.Captured = ParamRef{Func: parameter.node.index + 1, Index: parameter.index}
				}
			}
		}
	}
	index := len(b.pkg.DatabaseMethods)
	b.databaseIDs[target] = index
	b.pkg.DatabaseMethods = append(b.pkg.DatabaseMethods, method)
	return index + 1
}

func (b *builder) expressionReceiver(c *call) *Receiver {
	selector, ok := withoutInstance(c.expr.Fun).(*ast.SelectorExpr)
	if !ok || c.names.database == nil || len(c.expr.Args) == 0 {
		return nil
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.MethodExpr {
		return nil
	}
	receiver := &Receiver{Param: -1}
	argument := c.expr.Args[0]
	if typ := b.staticType(argument); typ != nil {
		receiver.Inside = runsInside(typ)
	}
	if index, ok := b.parameter(c.node, argument); ok && !c.node.assigned[index] {
		receiver.Param = index
	}
	return receiver
}

func (b *builder) contextArgument(c *call, index int, argument ast.Expr) bool {
	if isContext(b.pass.TypesInfo.TypeOf(argument)) {
		return true
	}
	if !c.dynamic && c.variable == nil && c.names.database == nil {
		return false
	}
	typ := b.pass.TypesInfo.TypeOf(c.expr.Fun)
	if typ == nil {
		return false
	}
	signature, ok := typ.Underlying().(*types.Signature)
	if !ok {
		return false
	}
	if selector, ok := withoutInstance(c.expr.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := b.pass.TypesInfo.Selections[selector]; ok && selection.Kind() == types.MethodExpr {
			index++
		}
	}
	return index < signature.Params().Len() && isContext(signature.Params().At(index).Type())
}

type resolvedDatabaseMethod struct {
	pkg    *Package
	method *DatabaseMethod
}

func (p *Program) applyDatabaseMethods() {
	for _, fn := range p.Functions {
		var copy *Function
		writable := func() *Function {
			if copy == nil {
				value := *fn.Function
				value.Pools = slices.Clone(value.Pools)
				value.Interfaces = slices.Clone(value.Interfaces)
				value.Begins = slices.Clone(value.Begins)
				copy = &value
				fn.Function = copy
			}
			return copy
		}
		for _, site := range fn.Calls {
			values := appendCallables(nil, site.namedValues...)
			values = appendCallables(values, site.storedValues...)
			if through := site.Call.Through; through.Func > 0 {
				if owner := p.At(fn.Package, through.Func); owner != nil {
					values = appendCallables(values, p.params[funcParam{owner, through.Index}]...)
				}
			}
			var seen []DatabaseMethod
			var begun []int
			for _, value := range values {
				if value.database == nil {
					continue
				}
				database := value.database
				method := *database.method
				if database.pkg != fn.Package {
					method.Captured = ParamRef{}
				}
				if slices.Contains(seen, method) {
					continue
				}
				seen = append(seen, method)
				call := site.Call
				offset := 0
				if method.Unbound && call.Receiver == nil {
					offset = 1
				}
				if method.Begin && !slices.Contains(begun, offset) {
					var origins []Origin
					for _, context := range call.Contexts {
						if context.Index == offset {
							origins = context.Origins
							break
						}
					}
					if len(origins) == 0 {
						origins = []Origin{{Kind: FromNothing, At: call.At, What: "a database method's context the summary does not retain"}}
					}
					writable().Begins = append(writable().Begins, Begin{At: call.At, Origins: origins})
					begun = append(begun, offset)
				}
				if method.Pool != "" {
					pool := Pool{At: call.At, Receiver: method.Pool, Method: method.Name, ReadOnly: call.ReadOnly}
					if slices.Contains(statementMethods, method.Name) {
						sql := invocationSQL(call, offset+1)
						pool.SQL = &sql
					}
					writable().Pools = append(writable().Pools, pool)
				}
				if method.Interface != "" {
					receiver := -1
					if method.Unbound {
						if call.Receiver != nil {
							if call.Receiver.Inside {
								continue
							}
							receiver = call.Receiver.Param
						} else {
							if slices.Contains(call.Inside, 0) {
								continue
							}
							for _, held := range call.Holds {
								if held.Arg == 0 {
									receiver = held.Param
									break
								}
							}
						}
					} else if method.Captured.Func > 0 && database.pkg == fn.Package && p.At(database.pkg, method.Captured.Func) == fn {
						receiver = method.Captured.Index
					}
					statement := InterfaceStatement{At: call.At, Method: p.methodString(fn.Package, method.Interface), Receiver: receiver, SQL: invocationSQL(call, offset+1)}
					writable().Interfaces = append(writable().Interfaces, statement)
				}
			}
		}
		for _, transfer := range fn.Function.Transfers {
			if transfer.IfUnfollowed && !p.sourceUnfollowed(fn.Package, transfer.Value, nil) {
				continue
			}
			p.applyTransfer(fn, transfer.At, p.resolveValues(fn.Package, transfer.Value), writable)
		}
		for _, site := range fn.Calls {
			if site.Call.Conversion || site.Call.Builtin {
				continue
			}
			if site.Call.Bound != (Value{}) && (p.sourceUnfollowed(fn.Package, site.Call.Bound, nil) || !p.argumentFollowed(site, -1, p.resolveValues(fn.Package, site.Call.Bound))) {
				p.applyTransfer(fn, site.Call.At, p.resolveValues(fn.Package, site.Call.Bound), writable)
			}
			for _, operand := range site.Call.Operands {
				values := p.resolveValues(fn.Package, operand.Value)
				if p.sourceUnfollowed(fn.Package, operand.Value, nil) || !p.argumentFollowed(site, operand.Index, values) {
					p.applyTransfer(fn, operand.At, values, writable)
				}
			}
		}
	}
}

func invocationSQL(call *Call, index int) SQL {
	for _, argument := range call.Args {
		if argument.Index == index {
			return SQL{Param: argument.Param, Text: argument.Text, Known: argument.Known}
		}
	}
	return SQL{Param: -1}
}

func (p *Program) methodString(pkg *Package, value string) int {
	if index := slices.Index(pkg.Strings, value); index >= 0 {
		return index
	}
	index := len(pkg.Strings)
	pkg.Strings = append(pkg.Strings, value)
	return index
}

func (p *Program) applyTransfer(fn *Func, at Pos, values []callable, writable func() *Function) {
	var seen []DatabaseMethod
	begun := false
	for _, value := range values {
		if value.database == nil {
			continue
		}
		method := *value.database.method
		method.Captured = ParamRef{}
		if slices.Contains(seen, method) {
			continue
		}
		seen = append(seen, method)
		if method.Begin && !begun {
			origin := Origin{Kind: FromNothing, At: at, What: "a database method handed where the summary cannot follow its invocation"}
			writable().Begins = append(writable().Begins, Begin{At: at, Origins: []Origin{origin}})
			begun = true
		}
		if method.Pool != "" {
			pool := Pool{At: at, Receiver: method.Pool, Method: method.Name}
			if slices.Contains(statementMethods, method.Name) {
				pool.SQL = &SQL{Param: -1}
			}
			writable().Pools = append(writable().Pools, pool)
		}
		if method.Interface != "" {
			statement := InterfaceStatement{At: at, Method: p.methodString(fn.Package, method.Interface), Receiver: -1, SQL: SQL{Param: -1}}
			writable().Interfaces = append(writable().Interfaces, statement)
		}
	}
}

func (p *Program) argumentFollowed(site *CallSite, index int, values []callable) bool {
	callees := p.databaseCallees(site)
	if len(callees) == 0 {
		return false
	}
	for _, callee := range callees {
		propagated := p.params[funcParam{callee, index}]
		for _, value := range values {
			if value.database != nil && !slices.Contains(propagated, value) {
				return false
			}
		}
	}
	return true
}
