package program

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type registryProof struct {
	keys     []Text
	proof    []string
	complete bool
}

func (c *initializationCollector) registryValue(sink *Sink, expression ast.Expr, active map[*types.Func]bool) (Text, bool, bool) {
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok {
		return Text{}, false, false
	}
	fn := calledFunc(c.b.pass.TypesInfo, call)
	if fn == nil || fn.Pkg() == nil {
		return Text{}, false, false
	}
	if fn.Pkg().Path() == "slices" && fn.Name() == "Sorted" && len(call.Args) == 1 {
		keys, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr)
		if !ok {
			return initializationUnknown("key iterator"), true, false
		}
		enumerator := calledFunc(c.b.pass.TypesInfo, keys)
		if enumerator == nil || enumerator.Pkg() == nil || enumerator.Pkg().Path() != "maps" || enumerator.Name() != "Keys" || len(keys.Args) != 1 {
			return initializationUnknown("key iterator implementation"), true, false
		}
		variable := c.registryVariable(keys.Args[0])
		if variable == nil {
			return initializationUnknown("registry declaration"), true, false
		}
		held, mapType := variable.Type().Underlying().(*types.Map)
		if !mapType || !types.Identical(types.Unalias(held.Key()), types.Typ[types.String]) || !c.checkedKeyOperations() {
			return initializationUnknown("registry string-key/toolchain certificate"), true, false
		}
		registry := c.registry(variable)
		for _, line := range registry.proof {
			c.proof[line] = true
		}
		if !registry.complete {
			return initializationUnknown("registry mutation or escape proof"), true, false
		}
		return Text{Kind: TextDeps, Name: "fresh ordered registry keys", Of: slices.Clone(registry.keys)}, true, true
	}
	declaration := c.functions[fn]
	if declaration == nil || declaration.Body == nil {
		return Text{}, false, false
	}
	resultType := c.b.pass.TypesInfo.TypeOf(call)
	if resultType == nil || !stringCollection(resultType) {
		return Text{}, false, false
	}
	if active[fn] {
		return initializationUnknown("executed initialization cycle at " + TextName(fn)), true, false
	}
	active[fn] = true
	defer delete(active, fn)
	inner := NewSink(c.b.pass.TypesInfo, declaration.Body, fn.Signature())
	inner.ReadBodies(c.b.bodyOf)
	c.proof["init helper "+TextName(fn)+" "+codeHash(c.b.pass.Fset, &ast.FuncDecl{Recv: declaration.Recv, Name: declaration.Name, Type: declaration.Type, Body: declaration.Body})] = true
	locals := map[*types.Var]ast.Expr{}
	for _, statement := range declaration.Body.List {
		switch x := statement.(type) {
		case *ast.AssignStmt:
			if x.Tok != token.DEFINE || len(x.Lhs) != 1 || len(x.Rhs) != 1 {
				continue
			}
			if ident, ok := x.Lhs[0].(*ast.Ident); ok {
				variable, _ := c.b.pass.TypesInfo.Defs[ident].(*types.Var)
				locals[variable] = x.Rhs[0]
			}
		case *ast.ReturnStmt:
			if len(x.Results) != 1 {
				continue
			}
			value := x.Results[0]
			if ident, ok := value.(*ast.Ident); ok {
				if variable, ok := c.b.pass.TypesInfo.Uses[ident].(*types.Var); ok && locals[variable] != nil {
					value = locals[variable]
				}
			}
			if text, recognized, valid := c.registryValue(inner, value, active); recognized {
				if !c.registryWrapper(declaration.Body, value, locals) {
					return initializationUnknown("initialization helper side effect"), true, false
				}
				return text, true, valid
			}
		}
	}
	if text, recognized, valid := c.filteredRegistry(inner, call, declaration, active); recognized {
		return text, true, valid
	}
	return Text{}, false, false
}

func (c *initializationCollector) registryWrapper(body *ast.BlockStmt, value ast.Expr, locals map[*types.Var]ast.Expr) bool {
	for _, statement := range body.List {
		switch x := statement.(type) {
		case *ast.ReturnStmt:
			if len(x.Results) != 1 {
				return false
			}
		case *ast.AssignStmt:
			if x.Tok != token.DEFINE || len(x.Lhs) != 1 || len(x.Rhs) != 1 || x.Rhs[0] != value {
				return false
			}
		default:
			return false
		}
	}
	return len(locals) <= 1
}

func (c *initializationCollector) registry(variable *types.Var) *registryProof {
	if c.registryActive[variable] {
		return &registryProof{}
	}
	if held := c.registries[variable]; held != nil {
		return held
	}
	c.registryActive[variable] = true
	defer delete(c.registryActive, variable)
	held := &registryProof{complete: true}
	c.registries[variable] = held
	declared := c.declarations[variable]
	if declared == nil || variable.Exported() {
		held.complete = false
		return held
	}
	held.proof = append(held.proof, "registry "+objectName(variable)+" "+codeHash(c.b.pass.Fset, &ast.ValueSpec{Names: declared.Names, Type: declared.Type, Values: declared.Values}))
	construction := false
	if len(declared.Values) == 1 {
		switch value := ast.Unparen(declared.Values[0]).(type) {
		case *ast.CompositeLit:
			construction = true
			for _, element := range value.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok || !c.registryKey(held, pair.Key) {
					held.complete = false
					continue
				}
				if !c.registryElement(pair.Value, map[*types.Func]bool{}, held) {
					held.complete = false
				}
			}
		case *ast.CallExpr:
			if fun, ok := value.Fun.(*ast.Ident); ok {
				if builtin, ok := c.b.pass.TypesInfo.Uses[fun].(*types.Builtin); ok && builtin.Name() == "make" && len(value.Args) == 1 {
					construction = true
				}
			}
		}
	}
	for node, source := range c.sources {
		if assignment, ok := node.(*ast.AssignStmt); ok {
			for index, target := range assignment.Lhs {
				if collectionAlias(c.b.pass.TypesInfo, target) != variable {
					continue
				}
				if indexed, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
					if !c.registrationStore(held, variable, indexed, assignment, source) {
						held.complete = false
					}
					continue
				}
				ident, direct := ast.Unparen(target).(*ast.Ident)
				if !direct || c.b.pass.TypesInfo.ObjectOf(ident) != variable || len(assignment.Lhs) != len(assignment.Rhs) || !c.initial[source.function] || c.ordinary[source.function] {
					held.complete = false
					continue
				}
				other := c.registryVariable(assignment.Rhs[index])
				if other == nil || other == variable {
					held.complete = false
					continue
				}
				parent := c.registry(other)
				held.keys = append(held.keys, parent.keys...)
				held.proof = append(held.proof, parent.proof...)
				held.proof = append(held.proof, "registry alias "+source.file+" "+source.path+" "+source.body+" "+codeHash(c.b.pass.Fset, assignment))
				held.complete = held.complete && parent.complete
				construction = true
			}
		}
	}
	held.complete = held.complete && construction && c.registryUses(variable, held)
	slices.SortFunc(held.keys, func(x, y Text) int { return strings.Compare(x.Name, y.Name) })
	held.keys = slices.CompactFunc(held.keys, func(x, y Text) bool { return x.Kind == y.Kind && x.Name == y.Name })
	slices.Sort(held.proof)
	held.proof = slices.Compact(held.proof)
	return held
}

func (c *initializationCollector) registryKey(held *registryProof, expression ast.Expr) bool {
	value := c.b.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.String {
		return false
	}
	held.keys = append(held.keys, constText(value))
	held.proof = append(held.proof, "registry key "+codeHash(c.b.pass.Fset, expression)+" "+value.ExactString())
	ast.Inspect(expression, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok {
			if object, ok := c.b.pass.TypesInfo.Uses[ident].(*types.Const); ok {
				name := object.Name()
				if object.Pkg() != nil {
					name = objectName(object)
				}
				held.proof = append(held.proof, "key constant "+name+" "+object.Val().ExactString())
			}
		}
		return true
	})
	return true
}

func (c *initializationCollector) registrationStore(held *registryProof, variable *types.Var, indexed *ast.IndexExpr, assignment *ast.AssignStmt, source initializationSource) bool {
	if source.function == nil || c.ordinary[source.function] || assignment.Tok != token.ASSIGN || c.registryVariable(indexed.X) != variable || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
		return false
	}
	fn := c.functions[source.function]
	if fn == nil || fn.Body == nil || source.function.Signature().Params().Len() != 2 {
		return false
	}
	key, keyOK := indexed.Index.(*ast.Ident)
	value, valueOK := assignment.Rhs[0].(*ast.Ident)
	if !keyOK || !valueOK || c.b.pass.TypesInfo.Uses[key] != source.function.Signature().Params().At(0) || c.b.pass.TypesInfo.Uses[value] != source.function.Signature().Params().At(1) {
		return false
	}
	calls := 0
	for node, at := range c.sources {
		call, ok := node.(*ast.CallExpr)
		if !ok || calledFunc(c.b.pass.TypesInfo, call) != source.function {
			continue
		}
		if at.function != nil || len(call.Args) != 2 || !c.registryKey(held, call.Args[0]) {
			return false
		}
		calls++
		held.proof = append(held.proof, "registry registration "+at.file+" "+at.path+" "+codeHash(c.b.pass.Fset, call))
		if !c.registryElement(call.Args[1], map[*types.Func]bool{}, held) {
			return false
		}
		order := -1
		for index, initialization := range c.b.pass.TypesInfo.InitOrder {
			if call.Pos() >= initialization.Rhs.Pos() && call.End() <= initialization.Rhs.End() {
				order = index
				break
			}
		}
		if order < 0 {
			return false
		}
		held.proof = append(held.proof, fmt.Sprintf("registry init-order %s %d", at.file, order))
	}
	if calls == 0 {
		return false
	}
	held.proof = append(held.proof, "registry constructor "+TextName(source.function)+" "+source.body)
	return c.registrationBody(fn.Body, assignment)
}

func (c *initializationCollector) registrationBody(body *ast.BlockStmt, store *ast.AssignStmt) bool {
	for _, statement := range body.List {
		if statement == store {
			continue
		}
		switch x := statement.(type) {
		case *ast.ReturnStmt:
			if len(x.Results) != 1 || c.b.pass.TypesInfo.Types[x.Results[0]].Value == nil {
				return false
			}
		case *ast.IfStmt:
			if x.Else != nil || len(x.Body.List) != 1 {
				return false
			}
			if !c.registrationGuard(x) {
				return false
			}
			panicStatement, ok := x.Body.List[0].(*ast.ExprStmt)
			if !ok {
				return false
			}
			panicCall, ok := panicStatement.X.(*ast.CallExpr)
			if !ok {
				return false
			}
			ident, ok := panicCall.Fun.(*ast.Ident)
			if !ok || c.b.pass.TypesInfo.Uses[ident] != types.Universe.Lookup("panic") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (c *initializationCollector) registryElement(expression ast.Expr, active map[*types.Func]bool, held *registryProof) bool {
	c.left--
	if c.left < 0 {
		return false
	}
	held.proof = append(held.proof, "registry element "+codeHash(c.b.pass.Fset, expression))
	switch x := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		return true
	case *ast.Ident:
		if _, ok := c.b.pass.TypesInfo.Uses[x].(*types.Func); ok {
			return true
		}
		if _, ok := c.b.pass.TypesInfo.Uses[x].(*types.Const); ok {
			return true
		}
		_, parameter := c.b.pass.TypesInfo.Uses[x].(*types.Var)
		return x.Name == "nil" || parameter && !packageLevel(c.b.pass.TypesInfo.Uses[x].(*types.Var))
	case *ast.SelectorExpr:
		if _, ok := c.b.pass.TypesInfo.Uses[x.Sel].(*types.Func); ok {
			return true
		}
		if _, ok := c.b.pass.TypesInfo.Uses[x.Sel].(*types.Const); ok {
			return true
		}
		return c.registryElement(x.X, active, held)
	case *ast.BasicLit:
		return true
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if !c.registryElement(element, active, held) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		fn := calledFunc(c.b.pass.TypesInfo, x)
		declared := c.functions[fn]
		if fn == nil || declared == nil || declared.Body == nil || active[fn] {
			return false
		}
		if receiver := fn.Signature().Recv(); receiver != nil {
			if _, pointer := types.Unalias(receiver.Type()).(*types.Pointer); pointer {
				return false
			}
		}
		active[fn] = true
		defer delete(active, fn)
		held.proof = append(held.proof, "registry element helper "+TextName(fn)+" "+codeHash(c.b.pass.Fset, &ast.FuncDecl{Recv: declared.Recv, Name: declared.Name, Type: declared.Type, Body: declared.Body}))
		for _, argument := range x.Args {
			if !c.registryElement(argument, active, held) {
				return false
			}
		}
		if selector, ok := x.Fun.(*ast.SelectorExpr); ok && c.b.pass.TypesInfo.Selections[selector] != nil {
			if !c.registryElement(selector.X, active, held) {
				return false
			}
		}
		for _, statement := range declared.Body.List {
			switch statement := statement.(type) {
			case *ast.ReturnStmt:
				for _, value := range statement.Results {
					if !c.registryElement(value, active, held) {
						return false
					}
				}
			case *ast.AssignStmt:
				if len(statement.Lhs) != 1 || len(statement.Rhs) != 1 {
					return false
				}
				root := collectionAlias(c.b.pass.TypesInfo, statement.Lhs[0])
				if fn.Signature().Recv() == nil || root != fn.Signature().Recv() || !c.registryElement(statement.Rhs[0], active, held) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	return false
}

func (c *initializationCollector) registryUses(variable *types.Var, held *registryProof) bool {
	if c.parents == nil {
		c.parents = map[ast.Node]ast.Node{}
		for _, file := range c.b.sources {
			var stack []ast.Node
			ast.Inspect(file, func(node ast.Node) bool {
				if node == nil {
					stack = stack[:len(stack)-1]
					return false
				}
				if len(stack) > 0 {
					c.parents[node] = stack[len(stack)-1]
				}
				stack = append(stack, node)
				return true
			})
		}
	}
	info := c.b.pass.TypesInfo
	for node := range c.sources {
		if ident, ok := node.(*ast.Ident); ok {
			used, _ := info.Uses[ident].(*types.Var)
			if c.reaches(used, variable, map[*types.Var]bool{}) && !c.registryUse(ident, true) {
				return false
			}
		}
	}
	return c.registryWritesAndEscapes(variable, held)
}

func (c *initializationCollector) registryVariable(expression ast.Expr) *types.Var {
	var variable *types.Var
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ = c.b.pass.TypesInfo.ObjectOf(x).(*types.Var)
	case *ast.SelectorExpr:
		if c.b.pass.TypesInfo.Selections[x] == nil {
			variable, _ = c.b.pass.TypesInfo.Uses[x.Sel].(*types.Var)
		}
	}
	if variable == nil {
		return nil
	}
	if _, ok := variable.Type().Underlying().(*types.Map); !ok {
		return nil
	}
	return variable
}

func (c *initializationCollector) registryUse(expression ast.Expr, packageBinding bool) bool {
	info := c.b.pass.TypesInfo
	for {
		c.left--
		if c.left < 0 {
			return false
		}
		parent := c.parents[expression]
		switch x := parent.(type) {
		case *ast.ParenExpr:
			expression = x
			continue
		case *ast.CallExpr:
			if info.Types[x.Fun].IsType() {
				if len(x.Args) != 1 || info.TypeOf(x) == nil {
					return false
				}
				if _, mapValue := info.TypeOf(x).Underlying().(*types.Map); !mapValue {
					return false
				}
				expression = x
				continue
			}
			return slices.Contains(x.Args, expression)
		case *ast.IndexExpr:
			return x.X == expression
		case *ast.RangeStmt:
			return x.X == expression
		case *ast.BinaryExpr:
			var other ast.Expr
			if x.X == expression {
				other = x.Y
			} else {
				other = x.X
			}
			return (x.Op == token.EQL || x.Op == token.NEQ) && info.Types[other].IsNil()
		case *ast.AssignStmt:
			for _, target := range x.Lhs {
				if target == expression {
					return true
				}
			}
			if !packageBinding || len(x.Lhs) != len(x.Rhs) {
				return false
			}
			for index, value := range x.Rhs {
				if value == expression {
					target := c.registryVariable(x.Lhs[index])
					return target != nil && packageLevel(target) && !target.Exported()
				}
			}
		case *ast.ValueSpec:
			if !packageBinding || len(x.Names) != len(x.Values) {
				return false
			}
			for index, value := range x.Values {
				if value == expression {
					target, _ := info.Defs[x.Names[index]].(*types.Var)
					if target == nil || !packageLevel(target) || target.Exported() {
						return false
					}
					_, mapValue := target.Type().Underlying().(*types.Map)
					return mapValue
				}
			}
		}
		return false
	}
}

func (c *initializationCollector) registryWritesAndEscapes(variable *types.Var, held *registryProof) bool {
	info := c.b.pass.TypesInfo
	for node := range c.sources {
		switch x := node.(type) {
		case *ast.IncDecStmt:
			if c.reaches(collectionAlias(info, x.X), variable, map[*types.Var]bool{}) {
				return false
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil && c.reaches(collectionAlias(info, target), variable, map[*types.Var]bool{}) {
						return false
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && c.reaches(collectionAlias(info, x.X), variable, map[*types.Var]bool{}) {
				return false
			}
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if c.reaches(collectionAlias(info, target), variable, map[*types.Var]bool{}) && collectionAlias(info, target) != variable {
					if _, local := target.(*ast.Ident); !local {
						return false
					}
				}
				if len(x.Rhs) == len(x.Lhs) && c.reaches(collectionAlias(info, x.Rhs[index]), variable, map[*types.Var]bool{}) {
					typeOf := info.TypeOf(x.Rhs[index])
					if typeOf == nil {
						return false
					}
					if _, mapValue := typeOf.Underlying().(*types.Map); mapValue {
						if targetVar := collectionAlias(info, target); targetVar == nil || !packageLevel(targetVar) || targetVar.Exported() {
							return false
						}
					}
				}
			}
		case *ast.ValueSpec:
			for index, value := range x.Values {
				if !c.reaches(collectionAlias(info, value), variable, map[*types.Var]bool{}) {
					continue
				}
				if typ := info.TypeOf(value); typ != nil {
					if _, isMap := typ.Underlying().(*types.Map); isMap {
						if index >= len(x.Names) {
							return false
						}
						target, _ := info.Defs[x.Names[index]].(*types.Var)
						if target == nil || !packageLevel(target) || target.Exported() {
							return false
						}
					}
				}
			}
		case *ast.SendStmt:
			if c.reaches(collectionAlias(info, x.Value), variable, map[*types.Var]bool{}) {
				return false
			}
		case *ast.CompositeLit:
			for _, element := range x.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					element = pair.Value
				}
				if typ := info.TypeOf(element); typ != nil {
					if _, isMap := typ.Underlying().(*types.Map); isMap && c.reaches(collectionAlias(info, element), variable, map[*types.Var]bool{}) {
						return false
					}
				}
			}
		case *ast.CallExpr:
			for _, argument := range x.Args {
				if !c.reaches(collectionAlias(info, argument), variable, map[*types.Var]bool{}) {
					continue
				}
				typeOf := info.TypeOf(argument)
				if typeOf == nil {
					return false
				}
				if _, mapValue := typeOf.Underlying().(*types.Map); !mapValue {
					continue
				}
				fn := calledFunc(info, x)
				if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "maps" && fn.Name() == "Keys" && c.checkedKeyOperations() {
					continue
				}
				if ident, ok := x.Fun.(*ast.Ident); ok && info.Uses[ident] == types.Universe.Lookup("len") {
					continue
				}
				if fn == nil || !c.registryReadCall(x, argument, map[*types.Func]bool{}, held) {
					return false
				}
			}
		case *ast.ReturnStmt:
			for _, expression := range x.Results {
				if c.reaches(collectionAlias(info, expression), variable, map[*types.Var]bool{}) {
					if typ := info.TypeOf(expression); typ != nil {
						if _, ok := typ.Underlying().(*types.Map); ok {
							return false
						}
					}
				}
			}
		}
	}
	return true
}

func (c *initializationCollector) registryReadCall(call *ast.CallExpr, actual ast.Expr, active map[*types.Func]bool, held *registryProof) bool {
	fn := calledFunc(c.b.pass.TypesInfo, call)
	if fn == nil || active[fn] || len(active) >= 16 {
		return false
	}
	declaration := c.functions[fn]
	if declaration == nil || declaration.Body == nil {
		return false
	}
	if selector, ok := withoutInstance(call.Fun).(*ast.SelectorExpr); ok {
		if selection := c.b.pass.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			return false
		}
	}
	index := slices.Index(call.Args, actual)
	if index < 0 || index >= fn.Signature().Params().Len() {
		return false
	}
	active[fn] = true
	defer delete(active, fn)
	parameter := fn.Signature().Params().At(index)
	if _, mapParameter := parameter.Type().Underlying().(*types.Map); !mapParameter {
		return false
	}
	info := c.b.pass.TypesInfo
	shares := func(expression ast.Expr) bool {
		return expression != nil && collectionAlias(info, expression) == parameter
	}
	mapValue := func(expression ast.Expr) bool {
		if !shares(expression) || info.TypeOf(expression) == nil {
			return false
		}
		_, ok := info.TypeOf(expression).Underlying().(*types.Map)
		return ok
	}
	valid := true
	ast.Inspect(declaration.Body, func(node ast.Node) bool {
		c.left--
		if c.left < 0 {
			valid = false
		}
		if !valid {
			return false
		}
		switch x := node.(type) {
		case *ast.Ident:
			if info.Uses[x] == parameter && !c.registryUse(x, false) {
				valid = false
			}
		case *ast.IncDecStmt:
			if shares(x.X) {
				valid = false
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN && (shares(x.Key) || shares(x.Value)) {
				valid = false
			}
		case *ast.AssignStmt:
			for _, target := range x.Lhs {
				if shares(target) {
					valid = false
				}
			}
			for _, value := range x.Rhs {
				if mapValue(value) {
					valid = false
				}
			}
		case *ast.ValueSpec:
			for _, value := range x.Values {
				if mapValue(value) {
					valid = false
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && shares(x.X) {
				valid = false
			}
		case *ast.ReturnStmt:
			for _, value := range x.Results {
				if mapValue(value) {
					valid = false
				}
			}
		case *ast.SendStmt:
			if mapValue(x.Value) {
				valid = false
			}
		case *ast.CompositeLit:
			for _, element := range x.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					element = pair.Value
				}
				if mapValue(element) {
					valid = false
				}
			}
		case *ast.CallExpr:
			for _, argument := range x.Args {
				if !mapValue(argument) {
					continue
				}
				if ident, ok := x.Fun.(*ast.Ident); ok && info.Uses[ident] == types.Universe.Lookup("len") {
					continue
				}
				target := calledFunc(info, x)
				if target != nil && target.Pkg() != nil && target.Pkg().Path() == "maps" && target.Name() == "Keys" && c.checkedKeyOperations() {
					continue
				}
				if !c.registryReadCall(x, argument, active, held) {
					valid = false
				}
			}
		}
		return valid
	})
	if valid {
		held.proof = append(held.proof, "registry reader "+TextName(fn)+" "+initializationDeclarationCode(c.b.pass.Fset, declaration))
	}
	return valid
}

func (c *initializationCollector) filteredRegistry(sink *Sink, call *ast.CallExpr, declaration *ast.FuncDecl, active map[*types.Func]bool) (Text, bool, bool) {
	var loop *ast.RangeStmt
	var returned *ast.Ident
	var accumulator *types.Var
	for _, statement := range declaration.Body.List {
		switch x := statement.(type) {
		case *ast.DeclStmt:
			general, ok := x.Decl.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR || len(general.Specs) != 1 {
				return Text{}, false, false
			}
			value := general.Specs[0].(*ast.ValueSpec)
			if accumulator != nil || loop != nil || returned != nil || len(value.Names) != 1 || len(value.Values) != 0 {
				return Text{}, false, false
			}
			accumulator, _ = c.b.pass.TypesInfo.Defs[value.Names[0]].(*types.Var)
		case *ast.RangeStmt:
			if loop != nil || returned != nil {
				return Text{}, false, false
			}
			loop = x
		case *ast.ReturnStmt:
			if loop == nil || returned != nil || len(x.Results) != 1 {
				return Text{}, false, false
			}
			returned, _ = x.Results[0].(*ast.Ident)
			if returned == nil {
				return Text{}, false, false
			}
		default:
			return Text{}, false, false
		}
	}
	if loop == nil || returned == nil || len(loop.Body.List) != 1 {
		return Text{}, false, false
	}
	branch, ok := loop.Body.List[0].(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || len(branch.Body.List) != 1 {
		return Text{}, false, false
	}
	predicate, ok := branch.Cond.(*ast.CallExpr)
	if !ok || len(predicate.Args) != 1 {
		return Text{}, false, false
	}
	selected, ok := predicate.Args[0].(*ast.IndexExpr)
	if !ok {
		return Text{}, false, false
	}
	variable := c.registryVariable(selected.X)
	if variable == nil {
		return initializationUnknown("registry filter map storage"), true, false
	}
	appendStore, ok := branch.Body.List[0].(*ast.AssignStmt)
	if !ok || len(appendStore.Lhs) != 1 || len(appendStore.Rhs) != 1 {
		return Text{}, false, false
	}
	appendCall, ok := appendStore.Rhs[0].(*ast.CallExpr)
	if !ok || len(appendCall.Args) != 2 {
		return Text{}, false, false
	}
	appendName, ok := appendCall.Fun.(*ast.Ident)
	if !ok || c.b.pass.TypesInfo.Uses[appendName] != types.Universe.Lookup("append") {
		return Text{}, false, false
	}
	root := collectionAlias(c.b.pass.TypesInfo, returned)
	if root == nil || root != accumulator || appendStore.Tok != token.ASSIGN || collectionAlias(c.b.pass.TypesInfo, appendStore.Lhs[0]) != root || collectionAlias(c.b.pass.TypesInfo, appendCall.Args[0]) != root {
		return initializationUnknown("registry filter accumulator"), true, false
	}
	key, ok := loop.Value.(*ast.Ident)
	selectedKey, selectedOK := selected.Index.(*ast.Ident)
	appendedKey, appendedOK := appendCall.Args[1].(*ast.Ident)
	if !ok || !selectedOK || !appendedOK || c.b.pass.TypesInfo.ObjectOf(key) != c.b.pass.TypesInfo.ObjectOf(selectedKey) || c.b.pass.TypesInfo.ObjectOf(key) != c.b.pass.TypesInfo.ObjectOf(appendedKey) {
		return initializationUnknown("registry filter key"), true, false
	}
	predicateName, ok := predicate.Fun.(*ast.Ident)
	if !ok {
		return initializationUnknown("registry filter callback"), true, false
	}
	fn := calledFunc(c.b.pass.TypesInfo, call)
	parameter, _ := c.b.pass.TypesInfo.Uses[predicateName].(*types.Var)
	slot := -1
	for index := range fn.Signature().Params().Len() {
		if fn.Signature().Params().At(index) == parameter {
			slot = index
		}
	}
	if slot < 0 || slot >= len(call.Args) || !c.registryPredicate(call.Args[slot]) {
		return initializationUnknown("registry filter predicate"), true, false
	}
	keys, recognized, valid := c.registryValue(sink, loop.X, active)
	if !recognized || !valid {
		return initializationUnknown("registry filter key enumeration"), true, false
	}
	registry := c.registry(variable)
	for _, line := range registry.proof {
		c.proof[line] = true
	}
	if !registry.complete {
		return initializationUnknown("registry filter storage"), true, false
	}
	c.proof["registry filter predicate "+codeHash(c.b.pass.Fset, call.Args[slot])] = true
	return Text{Kind: TextDeps, Name: "finite registry key subset", Of: keys.Of}, true, true
}

func (c *initializationCollector) registryPredicate(expression ast.Expr) bool {
	literal, ok := ast.Unparen(expression).(*ast.FuncLit)
	if !ok || len(literal.Body.List) != 1 {
		return false
	}
	returned, ok := literal.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return false
	}
	valid := true
	ast.Inspect(returned.Results[0], func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.CallExpr, *ast.FuncLit, *ast.IndexExpr, *ast.StarExpr:
			valid = false
		case *ast.UnaryExpr:
			if x.Op != token.NOT {
				valid = false
			}
		case *ast.Ident:
			if variable, ok := c.b.pass.TypesInfo.Uses[x].(*types.Var); ok && packageLevel(variable) {
				valid = false
			}
		}
		return valid
	})
	return valid
}

func (c *initializationCollector) checkedKeyOperations() bool {
	if c.toolchainChecked {
		for _, line := range c.toolchain {
			c.proof[line] = true
		}
		return len(c.toolchain) != 0
	}
	c.toolchainChecked = true
	for _, source := range []struct{ path, digest string }{
		{"VERSION", "49b1651ee92b70282766993b556905e9464050a811572e047a74f95534ee9ce6"},
		{"src/maps/iter.go", "a803b5b1b09aa2dcedf90db32270f9cec310bc7cf8f141f87c2e6567db0c4208"},
		{"src/slices/iter.go", "986cce7d58c65e6f87987544908ec138ae664c4bf5c8868d2177a425f6fa2bbc"},
		{"src/slices/sort.go", "e6cd273b637e7dd2f547596c22e6236b92ae9b376f31ceb7b3c3269dd60a38df"},
		{"src/slices/zsortordered.go", "f6d8d5df558075ca8299a89f9b5beda3ca7d1ddc7858dc2e52eee44e4dfdd7a9"},
		{"src/cmp/cmp.go", "9d8e18366a1a20d2a1981b7f6a0fe53362e801d9ca20eeee56d65536124dd91b"},
		{"src/math/bits/bits.go", "694e0114bda396589e8c993a3d7880a0b461da23ee64c272929a3a5b69c2acf2"},
	} {
		contents, err := os.ReadFile(filepath.Join(runtime.GOROOT(), filepath.FromSlash(source.path)))
		if err != nil {
			c.toolchain = nil
			return false
		}
		digest := sha256.Sum256(contents)
		if hex.EncodeToString(digest[:]) != source.digest {
			c.toolchain = nil
			return false
		}
		c.toolchain = append(c.toolchain, "toolchain "+source.path+" "+source.digest)
	}
	if !strings.HasPrefix(runtime.Version(), "go1.27.3") {
		c.toolchain = nil
		return false
	}
	for _, line := range c.toolchain {
		c.proof[line] = true
	}
	return true
}

func (c *initializationCollector) registrationGuard(branch *ast.IfStmt) bool {
	valid := true
	ast.Inspect(branch, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.CallExpr:
			ident, ok := x.Fun.(*ast.Ident)
			if !ok || c.b.pass.TypesInfo.Uses[ident] != types.Universe.Lookup("panic") {
				valid = false
			}
		case *ast.FuncLit, *ast.UnaryExpr, *ast.IncDecStmt, *ast.GoStmt, *ast.DeferStmt, *ast.SendStmt:
			valid = false
		case *ast.AssignStmt:
			if x != branch.Init || x.Tok != token.DEFINE || len(x.Lhs) != 2 || len(x.Rhs) != 1 {
				valid = false
			} else if _, indexed := x.Rhs[0].(*ast.IndexExpr); !indexed {
				valid = false
			}
		}
		return valid
	})
	return valid
}
