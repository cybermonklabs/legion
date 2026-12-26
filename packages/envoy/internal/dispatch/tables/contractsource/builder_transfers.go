package contractsource

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

func (e *builderEvaluator) expression(pkg *packages.Package, env *builderEnvironment, expression ast.Expr) (result builderValue) {
	if expression == nil {
		return e.refuse(token.NoPos, "missing builder expression")
	}
	if exhausted := e.tick(expression.Pos()); len(exhausted.unknown) != 0 {
		return exhausted
	}
	if e.expressionDepth >= 128 {
		return e.refuse(expression.Pos(), "builder expression depth bound exceeded")
	}
	e.expressionDepth++
	defer func() {
		e.expressionDepth--
		if typ := pkg.TypesInfo.TypeOf(expression); result.pointer != nil && typ != nil {
			if _, pointer := typ.Underlying().(*types.Pointer); pointer {
				result.typ = typ
			}
		}
	}()
	if value := pkg.TypesInfo.Types[expression].Value; value != nil {
		return builderValue{literal: value, typ: pkg.TypesInfo.TypeOf(expression), source: expression.Pos()}
	}
	switch expression := expression.(type) {
	case *ast.ParenExpr:
		return e.expression(pkg, env, expression.X)
	case *ast.Ident:
		object := pkg.TypesInfo.Uses[expression]
		if object == nil {
			object = pkg.TypesInfo.Defs[expression]
		}
		if cell := env.lookup(object); cell != nil {
			return e.copyValue(e.readCell(cell))
		}
		switch object := object.(type) {
		case *types.Const:
			return builderValue{literal: object.Val(), typ: object.Type()}
		case *types.Var:
			return e.copyValue(e.global(object, expression.Pos()))
		case *types.Func:
			if function := e.functions[object]; function != nil {
				return builderValue{function: function, typ: object.Type()}
			}
		}
		return e.refuse(expression.Pos(), "identifier has no bound builder value: "+expression.Name)
	case *ast.BinaryExpr:
		left := e.expression(pkg, env, expression.X)
		if truth, known := builderBool(left); known {
			if expression.Op == token.LAND && !truth || expression.Op == token.LOR && truth {
				return left
			}
		}
		if expression.Op == token.LAND || expression.Op == token.LOR {
			if _, known := builderBool(left); !known && !builderPassiveExpression(pkg, expression.Y, false) {
				return e.refuseEffect(expression.Pos(), "unknown short-circuit operand has unsupported effects")
			}
		}
		return e.binary(expression.Op, left, e.expression(pkg, env, expression.Y), expression.Pos())
	case *ast.UnaryExpr:
		if expression.Op == token.ARROW {
			return e.refuseEffect(expression.Pos(), "channel receive has unsupported builder effects")
		}
		if expression.Op == token.AND {
			switch expression.X.(type) {
			case *ast.Ident:
				identifier := expression.X.(*ast.Ident)
				if cell := env.lookup(pkg.TypesInfo.Uses[identifier]); cell != nil {
					return builderValue{pointer: cell, typ: pkg.TypesInfo.TypeOf(expression)}
				}
				return e.refuseEffect(expression.Pos(), "address requires a tracked local identifier")
			case *ast.CompositeLit:
				return e.address(pkg, env, expression.X)
			default:
				return e.refuseEffect(expression.Pos(), "address requires a local identifier or composite literal")
			}
		}
		value := e.expression(pkg, env, expression.X)
		if len(value.unknown) != 0 || value.literal == nil {
			return e.refuse(expression.Pos(), "unary builder operand is unresolved")
		}
		switch expression.Op {
		case token.NOT, token.ADD, token.SUB, token.XOR:
			return builderValue{literal: constant.UnaryOp(expression.Op, value.literal, 0), typ: pkg.TypesInfo.TypeOf(expression)}
		}
		return e.refuse(expression.Pos(), "unsupported unary builder operation")
	case *ast.StarExpr:
		value := e.expression(pkg, env, expression.X)
		if value.pointer == nil {
			return e.refuse(expression.Pos(), "builder pointer is unresolved")
		}
		return e.copyValue(e.readCell(value.pointer))
	case *ast.SelectorExpr:
		if object, ok := pkg.TypesInfo.Uses[expression.Sel].(*types.Const); ok {
			return builderValue{literal: object.Val(), typ: object.Type()}
		}
		if selection := pkg.TypesInfo.Selections[expression]; selection != nil && selection.Kind() == types.FieldVal {
			value := e.expression(pkg, env, expression.X)
			if value.pointer != nil {
				value = e.readCell(value.pointer)
			}
			if len(value.unknown) != 0 {
				return value
			}
			for _, index := range selection.Index() {
				typ := value.typ
				if typ == nil {
					return e.refuse(expression.Pos(), "field selection has no aggregate type")
				}
				if pointer, ok := typ.Underlying().(*types.Pointer); ok {
					typ = pointer.Elem()
				}
				record, ok := typ.Underlying().(*types.Struct)
				if !ok || value.record == nil || index >= record.NumFields() {
					return e.refuse(expression.Pos(), "field selection has unresolved aggregate")
				}
				field, exists := value.record[record.Field(index).Name()]
				if !exists {
					return e.refuse(expression.Pos(), "field selection has no stored field")
				}
				value = field
			}
			return e.copyValue(value)
		}
		if object, ok := pkg.TypesInfo.Uses[expression.Sel].(*types.Var); ok {
			return e.global(object, expression.Pos())
		}
		return e.refuse(expression.Pos(), "unsupported builder selector")
	case *ast.TypeAssertExpr:
		value, present := e.assertion(pkg, env, expression)
		if matches, known := builderBool(present); !known || !matches {
			refusal := e.refuseEffect(expression.Pos(), "single-value type assertion may fail")
			value.unknown = sortedUnique(append(value.unknown, refusal.unknown...))
		}
		return value
	case *ast.CompositeLit:
		return e.composite(pkg, env, expression)
	case *ast.IndexExpr:
		if typ := pkg.TypesInfo.TypeOf(expression.X); typ != nil {
			if _, mapping := typ.Underlying().(*types.Map); mapping {
				value, _ := e.mapEntry(pkg, env, expression)
				return value
			}
		}
		base := e.expression(pkg, env, expression.X)
		index := e.expression(pkg, env, expression.Index)
		if len(base.unknown) != 0 {
			return base
		}
		if base.object == nil || base.object.entries != nil || len(base.object.unknown) != 0 {
			return builderValue{unknown: append(builderObjectUnknown(base), e.refuse(expression.Pos(), "index has unresolved builder object").unknown...)}
		}
		i, known := builderInt(index)
		if !known || i < 0 || i >= int64(len(base.object.elements)) {
			return e.refuse(expression.Pos(), "sequence read has unresolved or invalid index")
		}
		return e.copyValue(base.object.elements[i])
	case *ast.SliceExpr:
		if typ := pkg.TypesInfo.TypeOf(expression.X); typ != nil {
			if _, array := typ.Underlying().(*types.Array); array {
				if identifier, ok := expression.X.(*ast.Ident); !ok || env.lookup(pkg.TypesInfo.Uses[identifier]) != nil {
					return e.refuseEffect(expression.Pos(), "local array slicing has unsupported aliasing")
				} else if global, ok := pkg.TypesInfo.Uses[identifier].(*types.Var); !ok || e.declarations[global].ssa == nil {
					return e.refuseEffect(expression.Pos(), "array slicing requires a stable source global")
				}
			}
		}
		base := e.expression(pkg, env, expression.X)
		if base.object == nil || len(base.unknown) != 0 || len(base.object.unknown) != 0 || base.object.entries != nil {
			return e.refuse(expression.Pos(), "slice has unresolved sequence")
		}
		low, high := int64(0), int64(len(base.object.elements))
		if expression.Low != nil {
			var known bool
			low, known = builderInt(e.expression(pkg, env, expression.Low))
			if !known {
				return e.refuse(expression.Pos(), "slice lower bound is unresolved")
			}
		}
		if expression.High != nil {
			var known bool
			high, known = builderInt(e.expression(pkg, env, expression.High))
			if !known {
				return e.refuse(expression.Pos(), "slice upper bound is unresolved")
			}
		}
		if expression.Slice3 || low < 0 || high < low || high > int64(len(base.object.elements)) {
			return e.refuse(expression.Pos(), "unsupported or invalid builder slice bounds")
		}
		if low == 0 && high == int64(len(base.object.elements)) {
			base.typ = pkg.TypesInfo.TypeOf(expression)
			return base
		}
		return e.refuse(expression.Pos(), "partial slice aliases are unsupported")
	case *ast.FuncLit:
		return builderValue{function: &builderFunction{pkg: pkg, typ: expression.Type, body: expression.Body, closure: env}, typ: pkg.TypesInfo.TypeOf(expression)}
	case *ast.CallExpr:
		if expression == e.target {
			if e.loopDepth != 0 {
				return e.refuseEffect(expression.Pos(), "target execution inside a builder loop is unsupported")
			}
			if !builderPassiveExpression(pkg, expression.Fun, false) {
				return e.refuseEffect(expression.Pos(), "target receiver has unsupported effects")
			}
			for index, argument := range expression.Args {
				if index != e.argument && !builderPassiveExpression(pkg, argument, true) {
					return e.refuseEffect(argument.Pos(), "non-SQL execution argument has unsupported effects")
				}
			}
			if e.argument < 0 || e.argument >= len(expression.Args) {
				return e.refuse(expression.Pos(), "execution argument has no source mapping")
			}
			e.result = e.expression(pkg, env, expression.Args[e.argument])
			e.stopped = true
			return e.result
		}
		return e.call(pkg, env, expression)
	}
	return e.refuseEffect(expression.Pos(), "unsupported builder expression")
}

func (e *builderEvaluator) binary(operation token.Token, left, right builderValue, pos token.Pos) builderValue {
	if operation == token.ADD {
		if _, text := builderString(left); text || left.fragment != nil || right.fragment != nil {
			return e.concat(left, right, pos)
		}
	}
	if len(left.unknown) != 0 || len(right.unknown) != 0 {
		return builderValue{unknown: sortedUnique(append(append([]string(nil), left.unknown...), right.unknown...))}
	}
	if left.literal == nil || right.literal == nil {
		return e.refuse(pos, "binary builder operands are unresolved")
	}
	switch operation {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		if left.literal.Kind() != right.literal.Kind() {
			return e.refuse(pos, "binary builder scalar kinds differ")
		}
		return builderValue{literal: constant.MakeBool(constant.Compare(left.literal, operation, right.literal)), typ: types.Typ[types.Bool]}
	case token.LAND, token.LOR:
		a, aKnown := builderBool(left)
		b, bKnown := builderBool(right)
		if !aKnown || !bKnown {
			return e.refuse(pos, "boolean builder operands are unresolved")
		}
		return builderValue{literal: constant.MakeBool(operation == token.LAND && a && b || operation == token.LOR && (a || b)), typ: types.Typ[types.Bool]}
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM, token.AND, token.OR, token.XOR, token.AND_NOT:
		if left.literal.Kind() != constant.Int || right.literal.Kind() != constant.Int {
			return e.refuse(pos, "unsupported builder arithmetic types")
		}
		if operation == token.QUO || operation == token.REM {
			if constant.Sign(right.literal) == 0 {
				return e.refuse(pos, "builder divides by zero")
			}
		}
		if operation == token.QUO {
			operation = token.QUO_ASSIGN
		}
		result := constant.BinaryOp(left.literal, operation, right.literal)
		if result.Kind() != constant.Int {
			return e.refuse(pos, "builder integer arithmetic is unresolved")
		}
		if _, valid := constant.Int64Val(result); !valid {
			return e.refuse(pos, "builder integer arithmetic bound exceeded")
		}
		value := builderValue{literal: result, typ: left.typ}
		if left.typ != nil {
			if basic, ok := left.typ.Underlying().(*types.Basic); ok && basic.Kind() >= types.Int && basic.Kind() <= types.Uintptr {
				return e.convert(value, left.typ, pos)
			}
		}
		return value
	}
	return e.refuse(pos, "unsupported binary builder operation")
}

func (e *builderEvaluator) composite(pkg *packages.Package, env *builderEnvironment, expression *ast.CompositeLit) builderValue {
	typ := pkg.TypesInfo.TypeOf(expression)
	if typ == nil {
		return e.refuse(expression.Pos(), "composite builder value has no compiler type")
	}
	result := builderValue{typ: typ}
	switch underlying := typ.Underlying().(type) {
	case *types.Struct:
		result = e.zero(typ, expression.Pos())
		for index, item := range expression.Elts {
			name := ""
			valueExpression := item
			if keyed, ok := item.(*ast.KeyValueExpr); ok {
				identifier, ok := keyed.Key.(*ast.Ident)
				if !ok {
					return e.refuse(item.Pos(), "record literal key is unresolved")
				}
				name, valueExpression = identifier.Name, keyed.Value
			} else if index < underlying.NumFields() {
				name = underlying.Field(index).Name()
			}
			if _, exists := result.record[name]; !exists {
				return e.refuse(item.Pos(), "record literal field is unresolved")
			}
			result.record[name] = e.copyValue(e.expression(pkg, env, valueExpression))
		}
	case *types.Array, *types.Slice:
		length := len(expression.Elts)
		var elementType types.Type
		if array, ok := underlying.(*types.Array); ok {
			if array.Len() > builderSequenceLimit {
				return e.refuse(expression.Pos(), "builder array bound exceeded")
			}
			length, elementType = int(array.Len()), array.Elem()
		} else {
			elementType = underlying.(*types.Slice).Elem()
			for _, item := range expression.Elts {
				if _, keyed := item.(*ast.KeyValueExpr); keyed {
					return e.refuse(item.Pos(), "keyed slice literal is unsupported")
				}
			}
		}
		if length > builderSequenceLimit {
			return e.refuse(expression.Pos(), "builder sequence bound exceeded")
		}
		result.object = e.newObject()
		result.object.elements = make([]builderValue, length)
		for index := range result.object.elements {
			result.object.elements[index] = e.zero(elementType, expression.Pos())
		}
		next := 0
		for _, item := range expression.Elts {
			valueExpression := item
			if keyed, ok := item.(*ast.KeyValueExpr); ok {
				index, known := builderInt(e.expression(pkg, env, keyed.Key))
				if !known || index < 0 || index >= int64(length) {
					return e.refuse(item.Pos(), "array literal key is unresolved or invalid")
				}
				next, valueExpression = int(index), keyed.Value
			}
			if next >= length {
				return e.refuse(item.Pos(), "array literal exceeds its bound")
			}
			result.object.elements[next] = e.copyValue(e.expression(pkg, env, valueExpression))
			next++
		}
	case *types.Map:
		if len(expression.Elts) > builderSequenceLimit {
			return e.refuse(expression.Pos(), "builder map bound exceeded")
		}
		result.object = e.newObject()
		result.object.entries = map[string]builderValue{}
		for _, item := range expression.Elts {
			keyed, ok := item.(*ast.KeyValueExpr)
			if !ok {
				return e.refuse(item.Pos(), "map literal key is missing")
			}
			key := e.expression(pkg, env, keyed.Key)
			identity, known := builderKey(key)
			if !known {
				result.object.unknown = append(result.object.unknown, e.refuse(item.Pos(), "map literal key is unresolved").unknown...)
				continue
			}
			result.object.keys = append(result.object.keys, key)
			result.object.entries[identity] = e.expression(pkg, env, keyed.Value)
		}
	default:
		return e.refuse(expression.Pos(), "unsupported builder composite type")
	}
	return result
}

func builderCalledObject(pkg *packages.Package, expression ast.Expr) types.Object {
	switch expression := expression.(type) {
	case *ast.Ident:
		return pkg.TypesInfo.Uses[expression]
	case *ast.SelectorExpr:
		return pkg.TypesInfo.Uses[expression.Sel]
	case *ast.IndexExpr:
		return builderCalledObject(pkg, expression.X)
	case *ast.IndexListExpr:
		return builderCalledObject(pkg, expression.X)
	case *ast.ParenExpr:
		return builderCalledObject(pkg, expression.X)
	}
	return nil
}

func (e *builderEvaluator) call(pkg *packages.Package, env *builderEnvironment, call *ast.CallExpr) (result builderValue) {
	var receiver *builderValue
	var arguments []builderValue
	defer func() {
		unknown := append(builderValueReasons(result), e.fatal...)
		if len(unknown) != 0 {
			for _, argument := range arguments {
				unknown = append(unknown, builderValueReasons(argument)...)
			}
			if receiver != nil {
				unknown = append(unknown, builderValueReasons(*receiver)...)
			}
			result.unknown = sortedUnique(append(result.unknown, unknown...))
			e.fatal = sortedUnique(append(e.fatal, result.unknown...))
		}
	}()
	if pkg.TypesInfo.Types[call.Fun].IsType() {
		if len(call.Args) != 1 {
			return e.refuse(call.Pos(), "builder conversion arity is unsupported")
		}
		value := e.expression(pkg, env, call.Args[0])
		return e.convert(value, pkg.TypesInfo.TypeOf(call), call.Pos())
	}
	object := builderCalledObject(pkg, call.Fun)
	if builtin, ok := object.(*types.Builtin); ok {
		return e.builtin(pkg, env, call, builtin.Name())
	}
	if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
		if selection := pkg.TypesInfo.Selections[selector]; selection != nil {
			if selection.Kind() != types.MethodVal {
				return e.refuse(call.Pos(), "method expression builder call is unsupported")
			}
			if len(selection.Index()) != 1 {
				return e.refuseEffect(call.Pos(), "promoted builder method receiver is unsupported")
			}
			value := builderValue{}
			if builderPointerReceiver(selection.Obj()) {
				value = e.address(pkg, env, selector.X)
			} else {
				value = e.expression(pkg, env, selector.X)
			}
			if value.pointer != nil && !builderPointerReceiver(selection.Obj()) {
				value = e.copyValue(e.readCell(value.pointer))
			}
			if selectorField, field := selector.X.(*ast.SelectorExpr); field && builderPointerReceiver(selection.Obj()) {
				for _, argument := range call.Args {
					if _, closure := ast.Unparen(argument).(*ast.FuncLit); !closure && !builderPassiveExpression(pkg, argument, false) {
						return e.refuseEffect(selectorField.Pos(), "state-field method arguments have unsupported effects")
					}
				}
			}
			receiver = &value
		}
	}
	arguments = make([]builderValue, len(call.Args))
	if function, ok := object.(*types.Func); ok && function.Pkg() != nil && function.Pkg().Path() == "fmt" {
		formatted := 1
		if function.Name() == "Fprintf" {
			formatted = 2
		}
		for index := formatted; index < len(call.Args); index++ {
			if builderCustomFormat(pkg.TypesInfo.TypeOf(call.Args[index])) {
				return e.refuseEffect(call.Args[index].Pos(), "format argument has an unresolved formatting method")
			}
		}
	}
	for index, argument := range call.Args {
		arguments[index] = e.copyValue(e.expression(pkg, env, argument))
	}
	if fn, ok := object.(*types.Func); ok && fn.Pkg() != nil {
		if receiver != nil {
			if result, handled := e.libraryMethod(fn, *receiver, arguments, call.Pos()); handled {
				return result
			}
		}
		if fn.Pkg().Path() == "fmt" && fn.Name() == "Fprintf" {
			if len(arguments) < 2 || call.Ellipsis.IsValid() {
				return e.refuse(call.Pos(), "Fprintf requires a builder and concrete argument list")
			}
			text := e.sprintf(arguments[1:], call.Pos())
			if object := builderSpecialObject(arguments[0], "strings.Builder"); object != nil {
				object.text = e.concat(object.text, text, call.Pos())
				if reasons := builderValueReasons(object.text); len(reasons) != 0 {
					object.unknown = sortedUnique(append(object.unknown, reasons...))
					return builderValue{unknown: object.unknown}
				}
				if value, known := builderString(text); known {
					return builderValue{tuple: []builderValue{{literal: constant.MakeInt64(int64(len(value))), typ: types.Typ[types.Int]}, {}}}
				}
				return builderValue{tuple: []builderValue{{typ: types.Typ[types.Int]}, {}}}
			}
			return e.refuse(call.Pos(), "Fprintf requires a tracked strings.Builder")
		}
		if receiver == nil {
			if result, handled := e.library(fn.Pkg().Path(), fn.Name(), arguments, call.Ellipsis.IsValid(), call.Pos()); handled {
				return result
			}
		}
		if function := e.functions[fn]; function != nil {
			if receiver != nil && receiver.pointer != nil && !builderPointerReceiver(fn) {
				value := e.copyValue(e.readCell(receiver.pointer))
				receiver = &value
			}
			return e.invoke(function, receiver, arguments, call.Ellipsis.IsValid(), call.Pos())
		}
	}
	if receiver == nil {
		function := e.expression(pkg, env, call.Fun)
		if function.function != nil && len(function.unknown) == 0 {
			return e.invoke(function.function, nil, arguments, call.Ellipsis.IsValid(), call.Pos())
		}
	}
	reason := e.refuse(call.Pos(), "call has no supported source-bound builder transfer")
	seen := map[*builderObject]bool{}
	for _, argument := range arguments {
		e.taint(argument, reason.unknown, seen)
	}
	if receiver != nil {
		e.taint(*receiver, reason.unknown, seen)
	}
	e.globalTainted = sortedUnique(append(e.globalTainted, reason.unknown...))
	for _, cell := range e.globals {
		cell.unknown = sortedUnique(append(cell.unknown, reason.unknown...))
		e.taint(cell.value, reason.unknown, seen)
	}
	for _, cell := range e.cells {
		if cell.value.function != nil && cell.value.function.closure != nil {
			e.taint(cell.value, reason.unknown, seen)
		}
	}
	return reason
}

func (e *builderEvaluator) convert(value builderValue, typ types.Type, pos token.Pos) builderValue {
	if len(value.unknown) != 0 {
		return value
	}
	basic, ok := typ.Underlying().(*types.Basic)
	if !ok {
		if value.typ != nil && types.Identical(value.typ.Underlying(), typ.Underlying()) {
			value.typ = typ
			return value
		}
		return e.refuse(pos, "unsupported builder conversion")
	}
	if basic.Info()&types.IsInteger != 0 {
		integer, known := builderInt(value)
		if !known {
			return e.refuse(pos, "integer conversion has unresolved value")
		}
		bits := 64
		signed := basic.Info()&types.IsUnsigned == 0
		switch basic.Kind() {
		case types.Int8, types.Uint8:
			bits = 8
		case types.Int16, types.Uint16:
			bits = 16
		case types.Int32, types.Uint32:
			bits = 32
		case types.Int, types.Uint, types.Uintptr:
			for _, pkg := range e.packages {
				if pkg.TypesSizes != nil {
					bits = int(pkg.TypesSizes.Sizeof(types.Typ[types.Int]) * 8)
					break
				}
			}
		}
		if signed && bits < 64 && (integer < -(int64(1)<<(bits-1)) || integer >= int64(1)<<(bits-1)) || !signed && (integer < 0 || bits < 63 && integer >= int64(1)<<bits) {
			return e.refuse(pos, "integer conversion exceeds supported exact range")
		}
		return builderValue{literal: constant.MakeInt64(integer), typ: typ}
	}
	if basic.Info()&types.IsString != 0 {
		if _, known := builderString(value); known || value.fragment != nil {
			value.typ = typ
			return value
		}
	}
	if basic.Info()&types.IsBoolean != 0 {
		if _, known := builderBool(value); known {
			value.typ = typ
			return value
		}
	}
	return e.refuse(pos, "unsupported scalar builder conversion")
}

func (e *builderEvaluator) builtin(pkg *packages.Package, env *builderEnvironment, call *ast.CallExpr, name string) builderValue {
	switch name {
	case "make":
		if len(call.Args) < 1 {
			return e.refuse(call.Pos(), "make has no type")
		}
		typ := pkg.TypesInfo.TypeOf(call.Args[0])
		if typ == nil {
			return e.refuse(call.Pos(), "make has no compiler type")
		}
		result := builderValue{typ: typ, object: e.newObject()}
		switch typ := typ.Underlying().(type) {
		case *types.Map:
			if len(call.Args) > 2 {
				return e.refuse(call.Pos(), "unsupported map make arguments")
			}
			if len(call.Args) == 2 {
				capacity, known := builderInt(e.expression(pkg, env, call.Args[1]))
				if !known || capacity < 0 || capacity > builderSequenceLimit {
					return e.refuse(call.Pos(), "make map capacity is unresolved or exceeds builder bound")
				}
			}
			result.object.entries = map[string]builderValue{}
		case *types.Slice:
			if len(call.Args) < 2 || len(call.Args) > 3 {
				return e.refuse(call.Pos(), "unsupported slice make arguments")
			}
			length, known := builderInt(e.expression(pkg, env, call.Args[1]))
			if !known || length < 0 || length > builderSequenceLimit {
				return e.refuse(call.Pos(), "make length is unresolved or exceeds builder bound")
			}
			if len(call.Args) == 3 {
				capacity, known := builderInt(e.expression(pkg, env, call.Args[2]))
				if !known || capacity < length || capacity > builderSequenceLimit {
					return e.refuse(call.Pos(), "make capacity is unresolved or exceeds builder bound")
				}
			}
			result.object.elements = make([]builderValue, int(length))
			for index := range result.object.elements {
				result.object.elements[index] = e.zero(typ.Elem(), call.Pos())
			}
		default:
			return e.refuse(call.Pos(), "unsupported make type")
		}
		return result
	case "len", "cap":
		if len(call.Args) != 1 {
			return e.refuse(call.Pos(), "length arity is unsupported")
		}
		value := e.expression(pkg, env, call.Args[0])
		if len(value.unknown) != 0 {
			return value
		}
		if name == "cap" {
			return e.refuse(call.Pos(), "builder capacity inspection is unsupported")
		}
		if text, known := builderString(value); known {
			return builderValue{literal: constant.MakeInt64(int64(len(text))), typ: types.Typ[types.Int]}
		}
		if value.object != nil && len(value.object.unknown) == 0 {
			length := len(value.object.elements)
			if value.object.entries != nil {
				length = len(value.object.entries)
			}
			return builderValue{literal: constant.MakeInt64(int64(length)), typ: types.Typ[types.Int]}
		}
		return e.refuse(call.Pos(), "length has unresolved builder object")
	case "append":
		if call != e.selfAppend {
			return e.refuseEffect(call.Pos(), "append requires a direct local self-assignment")
		}
		if len(call.Args) == 0 {
			return e.refuse(call.Pos(), "append has no sequence")
		}
		base := e.expression(pkg, env, call.Args[0])
		if base.object == nil || base.object.entries != nil || len(base.unknown) != 0 || len(base.object.unknown) != 0 {
			return e.refuse(call.Pos(), "append has unresolved sequence")
		}
		var added []builderValue
		for _, expression := range call.Args[1:] {
			value := e.expression(pkg, env, expression)
			if call.Ellipsis.IsValid() {
				if value.object == nil || value.object.entries != nil || len(value.unknown) != 0 || len(value.object.unknown) != 0 {
					return e.refuse(call.Pos(), "append expansion has unresolved sequence")
				}
				added = append(added, value.object.elements...)
			} else {
				added = append(added, value)
			}
		}
		if len(base.object.elements)+len(added) > builderSequenceLimit {
			return e.refuse(call.Pos(), "append exceeds builder sequence bound")
		}
		if !e.uniqueAppendTarget(pkg, env, call.Args[0], base.object) {
			return e.refuse(call.Pos(), "append may mutate an aliased builder sequence")
		}
		base.object.elements = append(base.object.elements, added...)
		for _, value := range added {
			base.object.unknown = sortedUnique(append(base.object.unknown, builderValueReasons(value)...))
		}
		return base
	case "panic":
		return e.refuse(call.Pos(), "builder reaches panic")
	}
	return e.refuse(call.Pos(), "unsupported builder builtin: "+name)
}

func (e *builderEvaluator) invoke(function *builderFunction, receiver *builderValue, arguments []builderValue, expanded bool, pos token.Pos) (result builderValue) {
	previousAppend := e.selfAppend
	e.selfAppend = nil
	defer func() { e.selfAppend = previousAppend }()
	defer func() {
		unknown := sortedUnique(append(builderValueReasons(result), e.fatal...))
		if len(unknown) != 0 {
			result.unknown = sortedUnique(append(result.unknown, unknown...))
			e.fatal = sortedUnique(append(e.fatal, unknown...))
			seen := map[*builderObject]bool{}
			for _, argument := range arguments {
				e.taint(argument, unknown, seen)
			}
			if receiver != nil {
				e.taint(*receiver, unknown, seen)
			}
			for _, cell := range builderCells(function.closure) {
				cell.unknown = sortedUnique(append(cell.unknown, unknown...))
			}
		}
	}()
	if e.depth >= builderDepthLimit {
		return e.refuse(pos, "builder call depth bound exceeded")
	}
	e.depth++
	defer func() { e.depth-- }()
	env := &builderEnvironment{values: map[types.Object]*builderCell{}, parent: function.closure}
	if function.receiver != nil {
		if receiver == nil || len(function.receiver.List) != 1 || len(function.receiver.List[0].Names) != 1 {
			return e.refuse(pos, "builder method receiver is unresolved")
		}
		name := function.receiver.List[0].Names[0]
		object := function.pkg.TypesInfo.Defs[name]
		if _, pointer := object.Type().Underlying().(*types.Pointer); pointer && receiver.pointer == nil {
			return e.refuse(pos, "pointer builder method requires a tracked local address")
		}
		env.values[object] = e.newCell(e.copyValue(*receiver))
	}
	index := 0
	if function.typ.Params != nil {
		for _, field := range function.typ.Params.List {
			_, variadic := field.Type.(*ast.Ellipsis)
			for _, name := range field.Names {
				object := function.pkg.TypesInfo.Defs[name]
				var value builderValue
				if variadic {
					if expanded {
						if index != len(arguments)-1 {
							return e.refuse(pos, "variadic builder expansion arity differs")
						}
						value = arguments[index]
					} else {
						value = builderValue{typ: object.Type(), object: e.newObject()}
						value.object.elements = append([]builderValue(nil), arguments[index:]...)
					}
					index = len(arguments)
				} else {
					if index >= len(arguments) {
						return e.refuse(pos, "builder call has missing argument")
					}
					value = e.copyValue(arguments[index])
					index++
				}
				env.values[object] = e.newCell(value)
			}
		}
	}
	if index != len(arguments) {
		return e.refuse(pos, "builder call has extra arguments")
	}
	e.bindZero(function.pkg, function.typ.Results, env)
	control := e.statements(function.pkg, env, function.body.List)
	if e.stopped {
		return e.refuseEffect(pos, "execution reached through an additional builder call context")
	}
	if len(control.unknown) != 0 {
		reason := builderValue{unknown: control.unknown}
		seen := map[*builderObject]bool{}
		for _, argument := range arguments {
			e.taint(argument, reason.unknown, seen)
		}
		return reason
	}
	if control.kind != token.RETURN {
		if function.typ.Results == nil || len(function.typ.Results.List) == 0 {
			return builderValue{tuple: []builderValue{}}
		}
		return e.refuse(pos, "builder function has no bounded return")
	}
	values := control.values
	if len(values) == 0 && function.typ.Results != nil {
		for _, field := range function.typ.Results.List {
			for _, name := range field.Names {
				cell := env.lookup(function.pkg.TypesInfo.Defs[name])
				if cell == nil {
					return e.refuse(pos, "named builder return is unresolved")
				}
				values = append(values, e.copyValue(e.readCell(cell)))
			}
		}
	}
	if len(values) == 1 {
		return e.copyValue(values[0])
	}
	return builderValue{tuple: values}
}

func (e *builderEvaluator) library(path, name string, arguments []builderValue, expanded bool, pos token.Pos) (result builderValue, handled bool) {
	if path == "fmt" && name == "Sprintf" {
		if expanded {
			return e.refuse(pos, "Sprintf argument expansion is unsupported"), true
		}
		return e.sprintf(arguments, pos), true
	}
	if path == "strconv" && name == "Itoa" {
		if len(arguments) != 1 {
			return e.refuse(pos, "Itoa arity differs"), true
		}
		integer, known := builderInt(arguments[0])
		if !known {
			return e.refuse(pos, "Itoa input is unresolved"), true
		}
		return e.text(strconv.FormatInt(integer, 10), pos), true
	}
	if path == "slices" && name == "Index" {
		if len(arguments) != 2 || arguments[0].object == nil || arguments[0].object.entries != nil || len(arguments[0].unknown) != 0 || len(arguments[0].object.unknown) != 0 || arguments[1].literal == nil || len(arguments[1].unknown) != 0 {
			return e.refuse(pos, "slices.Index input is unresolved"), true
		}
		for index, item := range arguments[0].object.elements {
			if item.literal == nil || len(item.unknown) != 0 || item.literal.Kind() != arguments[1].literal.Kind() {
				return e.refuse(pos, "slices.Index element is unresolved"), true
			}
			if constant.Compare(item.literal, token.EQL, arguments[1].literal) {
				return builderValue{literal: constant.MakeInt64(int64(index)), typ: types.Typ[types.Int]}, true
			}
		}
		return builderValue{literal: constant.MakeInt64(-1), typ: types.Typ[types.Int]}, true
	}
	if path == "slices" && name == "Clone" {
		if len(arguments) != 1 || arguments[0].object == nil || arguments[0].object.entries != nil || len(builderValueReasons(arguments[0])) != 0 {
			return e.refuse(pos, "slices.Clone input is unresolved"), true
		}
		result := builderValue{typ: arguments[0].typ, object: e.newObject()}
		for _, element := range arguments[0].object.elements {
			result.object.elements = append(result.object.elements, e.copyValue(element))
		}
		return result, true
	}
	if path == "slices" && name == "IndexFunc" {
		if len(arguments) != 2 || arguments[0].object == nil || arguments[0].object.entries != nil || arguments[1].function == nil || len(builderValueReasons(arguments[0])) != 0 || len(arguments[1].unknown) != 0 {
			return e.refuse(pos, "slices.IndexFunc input is unresolved"), true
		}
		for index, element := range arguments[0].object.elements {
			matched := e.invoke(arguments[1].function, nil, []builderValue{e.copyValue(element)}, false, pos)
			truth, known := builderBool(matched)
			if !known {
				return e.refuse(pos, "slices.IndexFunc predicate is unresolved"), true
			}
			if truth {
				return builderValue{literal: constant.MakeInt64(int64(index)), typ: types.Typ[types.Int]}, true
			}
		}
		return builderValue{literal: constant.MakeInt64(-1), typ: types.Typ[types.Int]}, true
	}
	if path != "strings" {
		return builderValue{}, false
	}
	switch name {
	case "TrimPrefix", "TrimSuffix":
		if len(arguments) != 2 {
			return e.refuse(pos, "strings trim arity differs"), true
		}
		text, textKnown := builderString(arguments[0])
		trim, trimKnown := builderString(arguments[1])
		if !textKnown || !trimKnown {
			return e.refuse(pos, "strings trim requires literal input"), true
		}
		if name == "TrimPrefix" {
			return e.text(strings.TrimPrefix(text, trim), pos), true
		}
		return e.text(strings.TrimSuffix(text, trim), pos), true
	case "Split":
		if len(arguments) != 2 {
			return e.refuse(pos, "strings.Split arity differs"), true
		}
		text, textKnown := builderString(arguments[0])
		separator, separatorKnown := builderString(arguments[1])
		if !textKnown || !separatorKnown || separator == "" {
			return e.refuse(pos, "strings.Split requires literal text and a nonempty literal separator"), true
		}
		if strings.Count(text, separator)+1 > builderSequenceLimit {
			return e.refuse(pos, "strings.Split exceeds builder sequence bound"), true
		}
		parts := strings.Split(text, separator)
		result := builderValue{typ: types.NewSlice(types.Typ[types.String]), object: e.newObject()}
		result.object.elements = make([]builderValue, len(parts))
		for index, part := range parts {
			result.object.elements[index] = e.text(part, pos)
		}
		return result, true
	case "Join":
		if len(arguments) != 2 || arguments[0].object == nil || arguments[0].object.entries != nil || len(arguments[0].unknown) != 0 || len(arguments[0].object.unknown) != 0 {
			return e.refuse(pos, "strings.Join requires a resolved ordered sequence"), true
		}
		separator, known := builderString(arguments[1])
		if !known {
			return e.refuse(pos, "strings.Join separator is unresolved"), true
		}
		result := e.text("", pos)
		for index, part := range arguments[0].object.elements {
			if index != 0 {
				result = e.concat(result, e.text(separator, pos), pos)
			}
			result = e.concat(result, part, pos)
		}
		return result, true
	case "ReplaceAll":
		if len(arguments) != 3 {
			return e.refuse(pos, "strings.ReplaceAll arity differs"), true
		}
		text, textKnown := builderString(arguments[0])
		old, oldKnown := builderString(arguments[1])
		replacement, replacementKnown := builderString(arguments[2])
		if !textKnown || !oldKnown || !replacementKnown || old == "" {
			return e.refuse(pos, "strings.ReplaceAll requires literal nonempty search input"), true
		}
		count := strings.Count(text, old)
		if len(replacement) > len(old) && count > (builderTextLimit-len(text))/(len(replacement)-len(old)) {
			return e.refuse(pos, "strings.ReplaceAll exceeds builder text bound"), true
		}
		return e.text(strings.ReplaceAll(text, old, replacement), pos), true
	}
	return builderValue{}, false
}

func (e *builderEvaluator) sprintf(arguments []builderValue, pos token.Pos) builderValue {
	if len(arguments) == 0 {
		return e.refuse(pos, "Sprintf has no format")
	}
	format, known := builderString(arguments[0])
	if !known {
		return e.refuse(pos, "Sprintf format is unresolved")
	}
	result := e.text("", pos)
	next := 1
	used := make([]bool, len(arguments))
	for len(format) != 0 {
		start := strings.IndexByte(format, '%')
		if start < 0 {
			for index := 1; index < len(arguments); index++ {
				if !used[index] {
					return e.refuse(pos, "Sprintf has unused arguments")
				}
			}
			return e.concat(result, e.text(format, pos), pos)
		}
		result = e.concat(result, e.text(format[:start], pos), pos)
		format = format[start+1:]
		if len(format) == 0 {
			return e.refuse(pos, "Sprintf has incomplete format")
		}
		if format[0] == '[' {
			end := strings.IndexByte(format, ']')
			if end < 2 {
				return e.refuse(pos, "Sprintf argument index is malformed")
			}
			index, err := strconv.Atoi(format[1:end])
			if err != nil || index < 1 || index >= len(arguments) {
				return e.refuse(pos, "Sprintf argument index is out of range")
			}
			next, format = index, format[end+1:]
			if len(format) == 0 {
				return e.refuse(pos, "Sprintf has incomplete indexed format")
			}
		}
		verb := format[0]
		format = format[1:]
		if verb == '%' {
			result = e.concat(result, e.text("%", pos), pos)
			continue
		}
		if next >= len(arguments) {
			return e.refuse(pos, "Sprintf has missing argument")
		}
		argument := arguments[next]
		used[next] = true
		next++
		switch verb {
		case 's':
			result = e.concat(result, argument, pos)
		case 'd':
			var basic *types.Basic
			if argument.typ != nil {
				basic, _ = argument.typ.Underlying().(*types.Basic)
			}
			if basic == nil || basic.Info()&types.IsInteger == 0 {
				return e.refuse(pos, "Sprintf decimal argument has unsupported type")
			}
			integer, known := builderInt(argument)
			if !known {
				return e.refuse(pos, "Sprintf decimal argument is unresolved")
			}
			result = e.concat(result, e.text(strconv.FormatInt(integer, 10), pos), pos)
		case 'g':
			var basic *types.Basic
			if argument.typ != nil {
				basic, _ = argument.typ.Underlying().(*types.Basic)
			}
			if basic == nil || basic.Kind() != types.Float64 && basic.Kind() != types.UntypedFloat || argument.literal == nil || len(argument.unknown) != 0 || argument.literal.Kind() != constant.Int && argument.literal.Kind() != constant.Float {
				return e.refuse(pos, "Sprintf numeric argument is unresolved")
			}
			number, _ := constant.Float64Val(constant.ToFloat(argument.literal))
			result = e.concat(result, e.text(strconv.FormatFloat(number, 'g', -1, 64), pos), pos)
		default:
			return e.refuse(pos, "unsupported Sprintf format: %"+string(verb))
		}
	}
	for index := 1; index < len(arguments); index++ {
		if !used[index] {
			return e.refuse(pos, "Sprintf has unused arguments")
		}
	}
	return result
}

func (e *builderEvaluator) taint(value builderValue, reasons []string, seen map[*builderObject]bool) {
	if value.pointer != nil && !e.taintedCells[value.pointer] {
		e.taintedCells[value.pointer] = true
		value.pointer.unknown = sortedUnique(append(value.pointer.unknown, reasons...))
		e.taint(value.pointer.value, reasons, seen)
	}
	if value.object != nil && !seen[value.object] {
		seen[value.object] = true
		value.object.unknown = sortedUnique(append(value.object.unknown, reasons...))
		for _, element := range value.object.elements {
			e.taint(element, reasons, seen)
		}
		for _, element := range value.object.entries {
			e.taint(element, reasons, seen)
		}
	}
	for _, field := range value.record {
		e.taint(field, reasons, seen)
	}
	if value.function != nil {
		for _, cell := range builderCells(value.function.closure) {
			cell.unknown = sortedUnique(append(cell.unknown, reasons...))
		}
	}
}

func (e *builderEvaluator) uniqueAppendTarget(pkg *packages.Package, env *builderEnvironment, expression ast.Expr, object *builderObject) bool {
	identifier, ok := expression.(*ast.Ident)
	if !ok {
		return false
	}
	target := env.lookup(pkg.TypesInfo.Uses[identifier])
	if target == nil {
		return false
	}
	for _, cell := range e.cells {
		if cell != target && builderContainsObject(cell.value, object) {
			return false
		}
	}
	return true
}

func builderContainsObject(value builderValue, object *builderObject) bool {
	return builderReferencesObject(value, object, map[*builderObject]bool{}, map[*builderCell]bool{})
}

func builderReferencesObject(value builderValue, object *builderObject, objects map[*builderObject]bool, cells map[*builderCell]bool) bool {
	if value.object == object {
		return true
	}
	if value.pointer != nil && !cells[value.pointer] {
		cells[value.pointer] = true
		if builderReferencesObject(value.pointer.value, object, objects, cells) {
			return true
		}
	}
	if value.object != nil && !objects[value.object] {
		objects[value.object] = true
		for _, element := range value.object.elements {
			if builderReferencesObject(element, object, objects, cells) {
				return true
			}
		}
		for _, element := range value.object.entries {
			if builderReferencesObject(element, object, objects, cells) {
				return true
			}
		}
	}
	for _, field := range value.record {
		if builderReferencesObject(field, object, objects, cells) {
			return true
		}
	}
	return false
}

func builderPassiveExpression(pkg *packages.Package, expression ast.Expr, contextCall bool) bool {
	if expression == nil {
		return true
	}
	passive := true
	ast.Inspect(expression, func(node ast.Node) bool {
		if !passive {
			return false
		}
		switch node := node.(type) {
		case *ast.UnaryExpr:
			passive = node.Op != token.AND && node.Op != token.ARROW
		case *ast.FuncLit:
			passive = false
		case *ast.CallExpr:
			if pkg.TypesInfo.Types[node.Fun].IsType() {
				return true
			}
			function, ok := builderCalledObject(pkg, node.Fun).(*types.Func)
			passive = contextCall && ok && function.Pkg() != nil && function.Pkg().Path() == "context" &&
				function.Name() == "Background" && function.Signature().Recv() == nil && len(node.Args) == 0
			return false
		}
		return passive
	})
	return passive
}

func (e *builderEvaluator) address(pkg *packages.Package, env *builderEnvironment, expression ast.Expr) builderValue {
	static := pkg.TypesInfo.TypeOf(expression)
	if static == nil {
		return e.refuseEffect(expression.Pos(), "method receiver has no compiler type")
	}
	if _, pointer := static.Underlying().(*types.Pointer); pointer {
		value := e.expression(pkg, env, expression)
		if value.pointer == nil {
			refusal := e.refuseEffect(expression.Pos(), "method receiver pointer is unresolved")
			refusal.unknown = sortedUnique(append(refusal.unknown, value.unknown...))
			return refusal
		}
		return value
	}
	switch expression := expression.(type) {
	case *ast.ParenExpr:
		return e.address(pkg, env, expression.X)
	case *ast.Ident:
		if cell := env.lookup(pkg.TypesInfo.Uses[expression]); cell != nil {
			return builderValue{pointer: cell, typ: types.NewPointer(static)}
		}
	case *ast.CompositeLit:
		return builderValue{pointer: e.newCell(e.expression(pkg, env, expression)), typ: types.NewPointer(static)}
	case *ast.SelectorExpr:
		selection := pkg.TypesInfo.Selections[expression]
		if selection == nil || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
			return e.refuseEffect(expression.Pos(), "method receiver field address is unsupported")
		}
		base := e.address(pkg, env, expression.X)
		if base.pointer == nil || len(base.unknown) != 0 {
			return e.refuseEffect(expression.Pos(), "method receiver has no tracked local address")
		}
		value := e.readCell(base.pointer)
		field, exists := value.record[expression.Sel.Name]
		if !exists || field.object == nil || field.object.special == "" {
			return e.refuseEffect(expression.Pos(), "method receiver requires a local record or supported state field")
		}
		return builderValue{object: field.object, typ: types.NewPointer(static), unknown: value.unknown}
	}
	return e.refuseEffect(expression.Pos(), "method receiver has no tracked local address")
}

func builderSpecialObject(value builderValue, special string) *builderObject {
	if len(value.unknown) != 0 {
		return nil
	}
	if value.pointer != nil {
		if len(value.pointer.unknown) != 0 {
			return nil
		}
		value = value.pointer.value
	}
	if len(value.unknown) != 0 {
		return nil
	}
	if value.object != nil && value.object.special == special && len(value.object.unknown) == 0 {
		return value.object
	}
	return nil
}

func (e *builderEvaluator) libraryMethod(fn *types.Func, receiver builderValue, arguments []builderValue, pos token.Pos) (builderValue, bool) {
	signature, ok := fn.Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return builderValue{}, false
	}
	receiverType := signature.Recv().Type()
	if pointer, ok := receiverType.Underlying().(*types.Pointer); ok {
		receiverType = pointer.Elem()
	}
	if builderNamedType(receiverType, "strings", "Builder") {
		object := builderSpecialObject(receiver, "strings.Builder")
		if object == nil {
			return e.refuse(pos, "strings.Builder receiver is unresolved or tainted"), true
		}
		switch fn.Name() {
		case "WriteString":
			if len(arguments) != 1 {
				return e.refuse(pos, "strings.Builder.WriteString arity differs"), true
			}
			object.text = e.concat(object.text, arguments[0], pos)
			if reasons := builderValueReasons(object.text); len(reasons) != 0 {
				object.unknown = sortedUnique(append(object.unknown, reasons...))
				return builderValue{unknown: object.unknown}, true
			}
			count := builderValue{typ: types.Typ[types.Int]}
			if text, known := builderString(arguments[0]); known {
				count = builderValue{literal: constant.MakeInt64(int64(len(text))), typ: types.Typ[types.Int]}
			}
			return builderValue{tuple: []builderValue{count, {}}}, true
		case "String":
			if len(arguments) == 0 {
				return object.text, true
			}
		case "Len":
			if len(arguments) == 0 {
				if text, known := builderString(object.text); known {
					return builderValue{literal: constant.MakeInt64(int64(len(text))), typ: types.Typ[types.Int]}, true
				}
			}
		}
		return e.refuse(pos, "unsupported strings.Builder operation or unresolved length"), true
	}
	if builderNamedType(receiverType, "sync", "Once") && fn.Name() == "Do" {
		object := builderSpecialObject(receiver, "sync.Once")
		if object == nil || len(arguments) != 1 || arguments[0].function == nil || len(arguments[0].unknown) != 0 {
			return e.refuse(pos, "sync.Once.Do requires tracked local state and a source callback"), true
		}
		if object.busy {
			return e.refuseEffect(pos, "recursive sync.Once.Do cannot complete"), true
		}
		if object.done {
			return builderValue{tuple: []builderValue{}}, true
		}
		object.busy = true
		result := e.invoke(arguments[0].function, nil, nil, false, pos)
		object.busy, object.done = false, true
		object.unknown = sortedUnique(append(object.unknown, builderValueReasons(result)...))
		return result, true
	}
	return builderValue{}, false
}

func builderPointerReceiver(object types.Object) bool {
	function, ok := object.(*types.Func)
	if !ok || function.Signature().Recv() == nil {
		return false
	}
	_, pointer := function.Signature().Recv().Type().Underlying().(*types.Pointer)
	return pointer
}

func builderCustomFormat(typ types.Type) bool {
	if typ == nil {
		return true
	}
	if _, dynamic := typ.Underlying().(*types.Interface); dynamic {
		return true
	}
	for _, name := range []string{"Format", "Error", "String"} {
		if method, _, _ := types.LookupFieldOrMethod(typ, false, nil, name); method != nil {
			return true
		}
	}
	return false
}

func (e *builderEvaluator) commaOK(pkg *packages.Package, env *builderEnvironment, expression ast.Expr) (builderValue, bool) {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.IndexExpr:
		value, present := e.mapEntry(pkg, env, expression)
		return builderValue{tuple: []builderValue{value, present}}, true
	case *ast.TypeAssertExpr:
		value, present := e.assertion(pkg, env, expression)
		return builderValue{tuple: []builderValue{value, present}}, true
	}
	return builderValue{}, false
}

func (e *builderEvaluator) mapEntry(pkg *packages.Package, env *builderEnvironment, expression *ast.IndexExpr) (builderValue, builderValue) {
	base := e.expression(pkg, env, expression.X)
	index := e.expression(pkg, env, expression.Index)
	key, known := builderKey(index)
	reasons := append(append([]string(nil), base.unknown...), builderObjectUnknown(base)...)
	var mapping *types.Map
	if typ := pkg.TypesInfo.TypeOf(expression.X); typ != nil {
		mapping, _ = typ.Underlying().(*types.Map)
	}
	if mapping == nil || base.object == nil || base.object.entries == nil || len(reasons) != 0 || !known {
		refusal := e.refuse(expression.Pos(), "map read has unresolved object or key")
		refusal.unknown = sortedUnique(append(append(reasons, index.unknown...), refusal.unknown...))
		return refusal, refusal
	}
	entry, exists := base.object.entries[key]
	present := builderValue{literal: constant.MakeBool(exists), typ: types.Typ[types.Bool]}
	if !exists {
		return e.zero(mapping.Elem(), expression.Pos()), present
	}
	return e.copyValue(entry), present
}

func (e *builderEvaluator) assertion(pkg *packages.Package, env *builderEnvironment, expression *ast.TypeAssertExpr) (builderValue, builderValue) {
	value := e.expression(pkg, env, expression.X)
	asserted := pkg.TypesInfo.TypeOf(expression.Type)
	if value.pointer == nil || value.typ == nil || asserted == nil || len(value.unknown) != 0 {
		refusal := e.refuse(expression.Pos(), "type assertion requires a tracked dynamic pointer")
		refusal.unknown = sortedUnique(append(refusal.unknown, value.unknown...))
		return refusal, refusal
	}
	matches := types.Identical(value.typ, asserted)
	if target, dynamic := asserted.Underlying().(*types.Interface); dynamic {
		matches = types.Implements(value.typ, target)
	}
	present := builderValue{literal: constant.MakeBool(matches), typ: types.Typ[types.Bool]}
	if !matches {
		return e.refuse(expression.Pos(), "failed type assertion has no tracked value"), present
	}
	return value, present
}
