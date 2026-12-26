package program

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type returnedSource struct {
	expression ast.Expr
	variable   *types.Var
	result     int
	index      int
}

type sourceTransfer struct {
	at           token.Pos
	expression   ast.Expr
	index        int
	ifUnfollowed bool
}

func (b *builder) carriesCallable(t types.Type) bool {
	if t == nil {
		return false
	}
	if held, ok := b.shapes[t]; ok {
		return held
	}
	held := callableShape(t, map[types.Type]bool{})
	b.shapes[t] = held
	return held
}

func callableShape(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t := t.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Interface:
		return t.NumMethods() == 0
	case *types.Pointer:
		return callableShape(t.Elem(), seen)
	case *types.Slice:
		return callableShape(t.Elem(), seen)
	case *types.Array:
		return callableShape(t.Elem(), seen)
	case *types.Chan:
		return callableShape(t.Elem(), seen)
	case *types.Map:
		return callableShape(t.Elem(), seen)
	case *types.Struct:
		for field := range t.Fields() {
			if (field.Exported() || field.Pkg() != nil && report.InModule(field.Pkg().Path())) && callableShape(field.Type(), seen) {
				return true
			}
		}
	case *types.Tuple:
		for variable := range t.Variables() {
			if callableShape(variable.Type(), seen) {
				return true
			}
		}
	}
	return false
}

func functionMethod(selection *types.Selection) bool {
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return false
	}
	receiver := method.Signature().Recv()
	return receiver != nil && functionReceiver(receiver.Type())
}

func functionReceiver(t types.Type) bool {
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	return isFunction(t)
}

func (b *builder) boundCallable(selector *ast.SelectorExpr) (ast.Expr, bool) {
	selection := b.pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() != types.MethodVal || !functionMethod(selection) {
		return nil, false
	}
	return selector.X, true
}

func (b *builder) callReceiver(c *ast.CallExpr) (ast.Expr, bool) {
	selector, ok := b.callFunction(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	selection := b.pass.TypesInfo.Selections[selector]
	if selection == nil || !functionMethod(selection) {
		return nil, false
	}
	switch {
	case selection.Kind() == types.MethodVal:
		return selector.X, true
	case selection.Kind() == types.MethodExpr && len(c.Args) > 0:
		return c.Args[0], true
	}
	return nil, false
}

func (b *builder) callFunction(expression ast.Expr) ast.Expr {
	expression = ast.Unparen(expression)
	if index, ok := expression.(*ast.IndexExpr); ok {
		if !b.pass.TypesInfo.Types[index.Index].IsType() {
			return expression
		}
	}
	return withoutInstance(expression)
}

func (b *builder) conversion(c *ast.CallExpr) bool {
	return b.pass.TypesInfo.Types[c.Fun].IsType()
}

func (b *builder) mayCarryDatabase(expression ast.Expr) bool {
	info := b.pass.TypesInfo
	switch e := ast.Unparen(expression).(type) {
	case *ast.TypeAssertExpr:
		return b.mayCarryDatabase(e.X)
	case *ast.CallExpr:
		if b.conversion(e) && len(e.Args) == 1 {
			return b.mayCarryDatabase(e.Args[0])
		}
		return true
	case *ast.FuncLit, *ast.BasicLit, *ast.BinaryExpr:
		return false
	case *ast.CompositeLit:
		for _, element := range e.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if b.mayCarryDatabase(element) {
				return true
			}
		}
		return false
	case *ast.UnaryExpr:
		return e.Op == token.AND && b.mayCarryDatabase(e.X) || e.Op == token.ARROW
	case *ast.Ident:
		switch info.Uses[e].(type) {
		case *types.Func, *types.Nil, *types.Const:
			return false
		}
		return true
	case *ast.SelectorExpr:
		if selection := info.Selections[e]; selection != nil {
			if receiver, ok := b.boundCallable(e); ok {
				return b.mayCarryDatabase(receiver)
			}
			if selection.Kind() != types.FieldVal {
				return b.databaseTarget(e) != nil
			}
			return true
		}
		switch info.Uses[e.Sel].(type) {
		case *types.Func, *types.Const:
			return false
		}
		return true
	}
	return true
}

func (b *builder) callableVariable(expression ast.Expr) *types.Var {
	var object types.Object
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object = b.pass.TypesInfo.Uses[expression]
	case *ast.SelectorExpr:
		if selection := b.pass.TypesInfo.Selections[expression]; selection != nil {
			object = selection.Obj()
		} else {
			object = b.pass.TypesInfo.Uses[expression.Sel]
		}
	}
	variable, ok := object.(*types.Var)
	if !ok || !b.carriesCallable(variable.Type()) {
		return nil
	}
	return variable.Origin()
}

func (b *builder) sourceValue(expression ast.Expr, result int) Value {
	expression = ast.Unparen(expression)
	switch value := expression.(type) {
	case *ast.TypeAssertExpr:
		return b.sourceValue(value.X, result)
	case *ast.UnaryExpr:
		if value.Op == token.AND {
			return b.sourceValue(value.X, result)
		}
	case *ast.StarExpr:
		return b.sourceValue(value.X, result)
	case *ast.IndexExpr:
		if !b.pass.TypesInfo.Types[value.Index].IsType() {
			return b.sourceValue(value.X, result)
		}
	case *ast.CompositeLit:
		return b.sourceSet(value, value.Elts)
	case *ast.SelectorExpr:
		if receiver, ok := b.boundCallable(value); ok {
			return b.sourceValue(receiver, result)
		}
	case *ast.CallExpr:
		if b.conversion(value) && len(value.Args) == 1 {
			return b.sourceValue(value.Args[0], result)
		}
		if ident, ok := ast.Unparen(value.Fun).(*ast.Ident); ok {
			if builtin, ok := b.pass.TypesInfo.Uses[ident].(*types.Builtin); ok && builtin.Name() == "append" {
				return b.sourceSet(value, value.Args)
			}
		}
		if c := b.callOf[value]; c != nil && c.node.recorded && c.index >= 0 {
			return Value{Result: &CallResult{CallRef: CallRef{Func: c.node.index + 1, Call: c.index}, Index: result}}
		}
		return b.unfollowedSource(expression)
	}
	if targets := b.functionValue(expression); len(targets) > 0 {
		value, _ := b.value(targets[0])
		return value
	}
	if variable := b.callableVariable(expression); variable != nil {
		value := Value{Var: b.str(b.varKey(variable)) + 1}
		if parameter, ok := b.params[variable]; ok && parameter.node.recorded {
			value.Param = ParamRef{Func: parameter.node.index + 1, Index: parameter.index}
		}
		return value
	}
	return b.unfollowedSource(expression)
}

func (b *builder) sourceSet(expression ast.Expr, elements []ast.Expr) Value {
	if set, ok := b.sets[expression]; ok {
		return Value{Set: set}
	}
	var values []Value
	for _, element := range elements {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			element = pair.Value
		}
		if !b.carriesCallable(b.pass.TypesInfo.TypeOf(element)) || !b.mayCarryDatabase(element) {
			continue
		}
		if source := b.sourceValue(element, 0); source != (Value{}) {
			values = append(values, source)
		}
	}
	if len(values) == 0 {
		return Value{}
	}
	b.pkg.SourceSets = append(b.pkg.SourceSets, values)
	b.sets[expression] = len(b.pkg.SourceSets)
	return Value{Set: len(b.pkg.SourceSets)}
}

func (b *builder) unfollowedSource(expression ast.Expr) Value {
	var values []Value
	root := true
	ast.Inspect(expression, func(node ast.Node) bool {
		if root {
			root = false
			return true
		}
		if _, literal := node.(*ast.FuncLit); literal {
			return false
		}
		value, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		if !b.carriesCallable(b.pass.TypesInfo.TypeOf(value)) || !b.mayCarryDatabase(value) {
			return true
		}
		if source := b.sourceValue(value, 0); source != (Value{}) {
			values = append(values, source)
			return false
		}
		return true
	})
	if len(values) == 0 {
		return Value{}
	}
	b.pkg.SourceSets = append(b.pkg.SourceSets, values)
	return Value{Set: len(b.pkg.SourceSets), Unfollowed: true}
}

func (b *builder) collectSources(n *node) {
	info := b.pass.TypesInfo
	transfer := func(expression ast.Expr, index int) {
		if b.carriesCallable(info.TypeOf(expression)) && b.mayCarryDatabase(expression) {
			n.transfers = append(n.transfers, sourceTransfer{at: expression.Pos(), expression: expression, index: index})
		}
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) == 0 && n.results != nil {
				index := 0
				for _, field := range n.results.List {
					if len(field.Names) == 0 {
						index++
						continue
					}
					for _, name := range field.Names {
						if variable, ok := info.Defs[name].(*types.Var); ok && b.carriesCallable(variable.Type()) {
							n.returnSources = append(n.returnSources, returnedSource{variable: variable.Origin(), result: index})
						}
						index++
					}
				}
				break
			}
			for index, expression := range x.Results {
				if !b.mayCarryDatabase(expression) {
					continue
				}
				if tuple, ok := info.TypeOf(expression).(*types.Tuple); ok && len(x.Results) == 1 {
					for at := range tuple.Len() {
						if b.carriesCallable(tuple.At(at).Type()) {
							n.returnSources = append(n.returnSources, returnedSource{expression: expression, result: at, index: at})
						}
					}
				} else if b.carriesCallable(info.TypeOf(expression)) {
					n.returnSources = append(n.returnSources, returnedSource{expression: expression, result: index})
				}
			}
		case *ast.SendStmt:
			transfer(x.Value, 0)
		case *ast.AssignStmt:
			for index, lhs := range x.Lhs {
				var rhs ast.Expr
				result := 0
				if len(x.Lhs) == len(x.Rhs) {
					rhs = x.Rhs[index]
				} else if len(x.Rhs) == 1 {
					rhs, result = x.Rhs[0], index
				} else {
					continue
				}
				switch lhs := ast.Unparen(lhs).(type) {
				case *ast.Ident:
				case *ast.SelectorExpr:
					if field := info.Selections[lhs]; field != nil && field.Kind() == types.FieldVal && !isFunction(info.TypeOf(lhs)) {
						transfer(rhs, result)
					}
				default:
					transfer(rhs, result)
				}
			}
		case *ast.CompositeLit:
			typ := info.TypeOf(x)
			if typ == nil {
				break
			}
			_, structured := typ.Underlying().(*types.Struct)
			for _, element := range x.Elts {
				if pair, keyed := element.(*ast.KeyValueExpr); keyed {
					if structured {
						if name, ok := pair.Key.(*ast.Ident); ok {
							if field, ok := info.Uses[name].(*types.Var); ok && isFunction(field.Type()) {
								continue
							}
						}
					}
					transfer(pair.Value, 0)
				} else {
					transfer(element, 0)
				}
			}
		case *ast.CallExpr:
			if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
				if builtin, ok := info.Uses[ident].(*types.Builtin); ok && builtin.Name() == "append" {
					for _, argument := range x.Args[1:] {
						transfer(argument, 0)
					}
				}
			}
		}
		return true
	})
	b.collectUnsupportedUses(n)
}

func (b *builder) recordSources(n *node, fn *Function) {
	for _, source := range n.returnSources {
		var value Value
		if source.variable != nil {
			value = Value{Var: b.str(b.varKey(source.variable)) + 1}
		} else {
			value = b.sourceValue(source.expression, source.index)
		}
		if value != (Value{}) {
			fn.ReturnSources = append(fn.ReturnSources, ReturnedValue{Index: source.result, Value: value})
		}
	}
	for _, transfer := range n.transfers {
		value := b.sourceValue(transfer.expression, transfer.index)
		if value != (Value{}) {
			fn.Transfers = append(fn.Transfers, Transfer{At: b.pos(transfer.at), Value: value, IfUnfollowed: transfer.ifUnfollowed})
		}
	}
}

func (b *builder) recordCallSources(c *call, record *Call) {
	if c.dynamic {
		record.Source = b.sourceValue(c.expr.Fun, 0)
	}
	record.Conversion = b.conversion(c.expr)
	if ident, ok := ast.Unparen(c.expr.Fun).(*ast.Ident); ok {
		_, record.Builtin = b.pass.TypesInfo.Uses[ident].(*types.Builtin)
	}
	if receiver, ok := b.callReceiver(c.expr); ok {
		record.Bound = b.sourceValue(receiver, 0)
	}
	for index, expression := range c.args {
		if !b.mayCarryDatabase(expression) {
			continue
		}
		if tuple, ok := b.pass.TypesInfo.TypeOf(expression).(*types.Tuple); ok && len(c.args) == 1 {
			for at := range tuple.Len() {
				if !b.carriesCallable(tuple.At(at).Type()) {
					continue
				}
				if value := b.sourceValue(expression, at); value != (Value{}) {
					record.Operands = append(record.Operands, SourceArgument{Index: at, At: b.pos(expression.Pos()), Value: value})
				}
			}
		} else if b.carriesCallable(b.pass.TypesInfo.TypeOf(expression)) {
			if value := b.sourceValue(expression, 0); value != (Value{}) {
				record.Operands = append(record.Operands, SourceArgument{Index: index, At: b.pos(expression.Pos()), Value: value})
			}
		}
	}
}

type sourceVisit struct {
	pkg   *Package
	value Value
}

func databaseValues(values []callable) []callable {
	var found []callable
	for _, value := range values {
		if value.database != nil {
			found = appendCallables(found, value)
		}
	}
	return found
}

func (p *Program) sourceUnfollowed(pkg *Package, value Value, seen map[sourceVisit]bool) bool {
	if value.Unfollowed {
		return true
	}
	if value.Set == 0 || value.Set > len(pkg.SourceSets) {
		return false
	}
	if seen == nil {
		seen = map[sourceVisit]bool{}
	}
	at := sourceVisit{pkg: pkg, value: value}
	if seen[at] {
		return false
	}
	seen[at] = true
	defer delete(seen, at)
	for _, part := range pkg.SourceSets[value.Set-1] {
		if p.sourceUnfollowed(pkg, part, seen) {
			return true
		}
	}
	return false
}

func (p *Program) resolveSource(pkg *Package, value Value, seen map[sourceVisit]bool) []callable {
	if value.Var == 0 && value.Param.Func == 0 && value.Result == nil && value.Set == 0 {
		return nil
	}
	if seen == nil {
		seen = map[sourceVisit]bool{}
	}
	visit := sourceVisit{pkg: pkg, value: value}
	if seen[visit] {
		return nil
	}
	seen[visit] = true
	defer delete(seen, visit)
	var values []callable
	if value.Var > 0 {
		values = appendCallables(values, p.stored[pkg.Strings[value.Var-1]]...)
	}
	if value.Param.Func > 0 {
		if owner := p.At(pkg, value.Param.Func); owner != nil {
			values = appendCallables(values, p.params[funcParam{owner, value.Param.Index}]...)
		}
	}
	if value.Result != nil {
		if site := p.site(pkg, value.Result.CallRef); site != nil {
			values = appendCallables(values, p.returnedSources(site, value.Result.Index, seen)...)
		}
	}
	if value.Set > 0 && value.Set <= len(pkg.SourceSets) {
		for _, source := range pkg.SourceSets[value.Set-1] {
			values = appendCallables(values, p.resolveValuesSeen(pkg, source, seen)...)
		}
	}
	return values
}

func (p *Program) returnedSources(site *CallSite, index int, seen map[sourceVisit]bool) []callable {
	var values []callable
	for _, body := range p.databaseCallees(site) {
		for _, source := range body.Function.ReturnSources {
			if index >= 0 && source.Index != index {
				continue
			}
			if source.Value.Param.Func > 0 && source.Value.Param.Index >= 0 && p.At(body.Package, source.Value.Param.Func) == body {
				values = appendCallables(values, p.argumentSources(site, source.Value.Param.Index)...)
				if source.Value.Var > 0 {
					values = appendCallables(values, p.stored[body.Package.Strings[source.Value.Var-1]]...)
				}
			} else {
				values = appendCallables(values, p.resolveValuesSeen(body.Package, source.Value, seen)...)
			}
		}
	}
	return databaseValues(values)
}

func (p *Program) databaseCallees(site *CallSite) []*Func {
	found := functions(site.namedValues)
	found = appendNew(found, functions(site.storedValues)...)
	if through := site.Call.Through; through.Func > 0 {
		if owner := p.At(site.Func.Package, through.Func); owner != nil {
			found = appendNew(found, functions(p.params[funcParam{owner, through.Index}])...)
		}
	}
	return found
}

func (p *Program) propagateSources() bool {
	grew := false
	for _, fn := range p.Functions {
		for _, site := range fn.Calls {
			for _, callee := range p.databaseCallees(site) {
				if site.Call.Bound != (Value{}) {
					key := funcParam{callee, -1}
					before := len(p.params[key])
					p.params[key] = appendCallables(p.params[key], databaseValues(p.resolveValues(fn.Package, site.Call.Bound))...)
					grew = len(p.params[key]) > before || grew
				}
				for _, argument := range site.argumentValues {
					key := funcParam{callee, argument.index}
					before := len(p.params[key])
					p.params[key] = appendCallables(p.params[key], argument.values...)
					grew = len(p.params[key]) > before || grew
				}
			}
		}
	}
	for _, pkg := range p.Packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			before := len(p.stored[key])
			for _, source := range store.Sources {
				p.stored[key] = appendCallables(p.stored[key], databaseValues(p.resolveValues(pkg, source))...)
			}
			grew = len(p.stored[key]) > before || grew
		}
	}
	return grew
}

func (p *Program) argumentSources(site *CallSite, index int) []callable {
	var values []callable
	for _, argument := range site.argumentValues {
		if argument.index == index {
			values = appendCallables(values, databaseValues(argument.values)...)
		}
	}
	return values
}

func (b *builder) collectUnsupportedUses(n *node) {
	var parents []ast.Node
	ast.Inspect(n.body, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return false
		}
		if _, literal := node.(*ast.FuncLit); literal {
			return false
		}
		if expression, ok := node.(ast.Expr); ok && b.pass.TypesInfo.Types[expression].IsType() {
			return false
		}
		if ident, ok := node.(*ast.Ident); ok {
			if len(parents) > 0 {
				if selector, ok := parents[len(parents)-1].(*ast.SelectorExpr); ok && selector.Sel == ident {
					return false
				}
			}
			if b.pass.TypesInfo.Defs[ident] != nil {
				return false
			}
		}
		if expression, ok := node.(ast.Expr); ok && len(parents) > 0 &&
			b.carriesCallable(b.pass.TypesInfo.TypeOf(expression)) && b.mayCarryDatabase(expression) {
			supported, conditional := b.supportedUse(n, parents[len(parents)-1], expression)
			if !supported || conditional {
				n.transfers = append(n.transfers, sourceTransfer{
					at: expression.Pos(), expression: expression, ifUnfollowed: conditional,
				})
			}
		}
		parents = append(parents, node)
		return true
	})
}

func (b *builder) supportedUse(n *node, parent ast.Node, expression ast.Expr) (bool, bool) {
	switch parent := parent.(type) {
	case *ast.ParenExpr, *ast.TypeAssertExpr:
		return true, false
	case *ast.ReturnStmt:
		index := 0
		for _, result := range parent.Results {
			if result != expression {
				index++
				continue
			}
			if n.results == nil {
				return false, false
			}
			for _, field := range n.results.List {
				count := max(1, len(field.Names))
				if index < count {
					return b.carriesCallable(b.pass.TypesInfo.TypeOf(field.Type)), true
				}
				index -= count
			}
		}
		return false, false
	case *ast.UnaryExpr:
		return parent.Op == token.AND, false
	case *ast.StarExpr:
		return true, false
	case *ast.IndexExpr:
		return parent.X == expression, false
	case *ast.SelectorExpr:
		if parent.X != expression {
			return false, false
		}
		if selection := b.pass.TypesInfo.Selections[parent]; selection != nil &&
			(selection.Kind() == types.FieldVal || functionMethod(selection)) {
			return true, false
		}
		return false, false
	case *ast.CallExpr:
		if parent.Fun == expression {
			return true, true
		}
		if b.conversion(parent) {
			return b.carriesCallable(b.pass.TypesInfo.TypeOf(parent)), false
		}
		if ident, ok := ast.Unparen(parent.Fun).(*ast.Ident); ok {
			if builtin, ok := b.pass.TypesInfo.Uses[ident].(*types.Builtin); ok {
				switch builtin.Name() {
				case "append", "cap", "clear", "close", "delete", "len":
					return true, false
				default:
					return false, false
				}
			}
		}
		return true, false
	case *ast.AssignStmt:
		if len(parent.Lhs) != len(parent.Rhs) && len(parent.Rhs) != 1 {
			return false, false
		}
		for index, value := range parent.Rhs {
			if value == expression {
				if len(parent.Lhs) == len(parent.Rhs) {
					if name, ok := ast.Unparen(parent.Lhs[index]).(*ast.Ident); ok && name.Name == "_" {
						return true, false
					}
					return b.carriesCallable(b.pass.TypesInfo.TypeOf(parent.Lhs[index])), true
				}
				for _, target := range parent.Lhs {
					if name, ok := ast.Unparen(target).(*ast.Ident); ok && name.Name == "_" {
						continue
					}
					if !b.carriesCallable(b.pass.TypesInfo.TypeOf(target)) {
						return false, false
					}
				}
				return true, true
			}
		}
		return true, false
	case *ast.ValueSpec:
		for index, value := range parent.Values {
			if value == expression && len(parent.Names) == len(parent.Values) {
				variable := b.pass.TypesInfo.Defs[parent.Names[index]]
				if parent.Names[index].Name == "_" {
					return true, false
				}
				return variable != nil && b.carriesCallable(variable.Type()), true
			}
		}
		return true, true
	case *ast.KeyValueExpr, *ast.CompositeLit, *ast.SendStmt:
		return true, false
	case *ast.ExprStmt:
		return true, false
	case *ast.BinaryExpr:
		return parent.Op == token.EQL || parent.Op == token.NEQ, false
	}
	return false, false
}
