package contractsource

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

type builderControl struct {
	kind    token.Token
	values  []builderValue
	unknown []string
}

func (e *builderEvaluator) index() {
	for _, pkg := range e.packages {
		if pkg.Module == nil || !pkg.Module.Main {
			continue
		}
		for _, file := range pkg.Syntax {
			for _, declaration := range file.Decls {
				switch declaration := declaration.(type) {
				case *ast.FuncDecl:
					object, _ := pkg.TypesInfo.Defs[declaration.Name].(*types.Func)
					if object != nil && declaration.Body != nil {
						e.functions[object] = &builderFunction{pkg: pkg, typ: declaration.Type, body: declaration.Body, receiver: declaration.Recv}
					}
				case *ast.GenDecl:
					if declaration.Tok != token.VAR {
						continue
					}
					for _, specification := range declaration.Specs {
						spec := specification.(*ast.ValueSpec)
						for index, name := range spec.Names {
							object, _ := pkg.TypesInfo.Defs[name].(*types.Var)
							if object == nil {
								continue
							}
							global := builderGlobal{pkg: pkg, typ: object.Type()}
							if len(spec.Values) == len(spec.Names) {
								global.expression = spec.Values[index]
							} else if len(spec.Values) != 0 {
								global.unsupported = "global tuple initializer is unsupported"
							}
							if ssaPackage := e.a.program.SSA.Package(pkg.Types); ssaPackage != nil {
								global.ssa, _ = ssaPackage.Members[name.Name].(*ssa.Global)
							}
							e.declarations[object] = global
						}
					}
				}
			}
		}
	}
}

func (env *builderEnvironment) lookup(object types.Object) *builderCell {
	for current := env; current != nil; current = current.parent {
		if cell := current.values[object]; cell != nil {
			return cell
		}
	}
	return nil
}

func (e *builderEvaluator) bindUnknown(pkg *packages.Package, fields *ast.FieldList, env *builderEnvironment) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			object := pkg.TypesInfo.Defs[name]
			env.values[object] = e.newCell(e.refuse(name.Pos(), "unbound caller input: "+name.Name))
		}
	}
}

func (e *builderEvaluator) bindZero(pkg *packages.Package, fields *ast.FieldList, env *builderEnvironment) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			object := pkg.TypesInfo.Defs[name]
			env.values[object] = e.newCell(e.zero(object.Type(), name.Pos()))
		}
	}
}

func (e *builderEvaluator) global(object *types.Var, pos token.Pos) builderValue {
	if object.Exported() && object.Pkg() != nil && object.Pkg().Name() != "main" {
		return e.refuse(pos, "exported builder global has external writers")
	}
	if len(e.globalTainted) != 0 {
		return builderValue{unknown: e.globalTainted}
	}
	if cell := e.globals[object]; cell != nil {
		value := cell.value
		value.unknown = append(append([]string(nil), value.unknown...), cell.unknown...)
		return value
	}
	declaration, ok := e.declarations[object]
	if !ok || declaration.ssa == nil {
		return e.refuse(pos, "global has no source-bound initialization: "+object.Name())
	}
	if declaration.unsupported != "" {
		return e.refuse(pos, declaration.unsupported)
	}
	if e.loading[object] {
		return e.refuse(pos, "recursive global builder initialization")
	}
	if !e.globalStable(declaration.ssa, map[ssa.Value]bool{}) {
		return e.refuse(pos, "global builder state has a write or escape outside its initializer: "+object.Name())
	}
	if len(e.loading) >= builderDepthLimit {
		return e.refuse(pos, "global builder initialization depth bound exceeded")
	}
	e.loading[object] = true
	var value builderValue
	if declaration.expression == nil {
		value = e.zero(declaration.typ, pos)
	} else {
		value = e.expression(declaration.pkg, &builderEnvironment{values: map[types.Object]*builderCell{}}, declaration.expression)
	}
	delete(e.loading, object)
	e.globals[object] = e.newCell(value)
	return value
}

func (e *builderEvaluator) globalStable(value ssa.Value, seen map[ssa.Value]bool) bool {
	if seen[value] {
		return true
	}
	seen[value] = true
	var references []ssa.Instruction
	if global, ok := value.(*ssa.Global); ok {
		var indexed bool
		references, indexed = e.a.flow.globalRefs[global]
		if !indexed {
			return false
		}
	} else {
		refs := value.Referrers()
		if refs == nil {
			return false
		}
		references = *refs
	}
	for _, instruction := range references {
		switch instruction := instruction.(type) {
		case *ssa.DebugRef:
		case *ssa.Store:
			if instruction.Addr != value || instruction.Parent() == nil || instruction.Parent().Name() != "init" || instruction.Parent().Synthetic != "package initializer" {
				return false
			}
		case *ssa.FieldAddr:
			if !e.globalStable(instruction, seen) {
				return false
			}
		case *ssa.IndexAddr:
			if !e.globalStable(instruction, seen) {
				return false
			}
		case *ssa.UnOp:
			if instruction.Op != token.MUL {
				return false
			}
			if builderReferenceType(instruction.Type()) && !e.globalStable(instruction, seen) {
				return false
			}
		case *ssa.Slice:
			if !e.globalStable(instruction, seen) {
				return false
			}
		case *ssa.ChangeType:
			if !e.globalStable(instruction, seen) {
				return false
			}
		case *ssa.Call:
			callee := instruction.Common().StaticCallee()
			if callee == nil {
				return false
			}
			object, _ := callee.Object().(*types.Func)
			id := functionIdentity(object)
			if id.Package != "slices" || id.Name != "Index" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func builderReferenceType(typ types.Type) bool {
	if typ == nil {
		return false
	}
	switch typ := typ.Underlying().(type) {
	case *types.Pointer, *types.Map, *types.Slice, *types.Interface, *types.Chan, *types.Signature:
		return true
	case *types.Array:
		return builderReferenceType(typ.Elem())
	case *types.Struct:
		for index := range typ.NumFields() {
			if builderReferenceType(typ.Field(index).Type()) {
				return true
			}
		}
	}
	return false
}

func (e *builderEvaluator) zero(typ types.Type, pos token.Pos) builderValue {
	if typ == nil {
		return e.refuse(pos, "missing compiler type for zero value")
	}
	result := builderValue{typ: typ}
	if builderNamedType(typ, "strings", "Builder") || builderNamedType(typ, "sync", "Once") {
		result.object = e.newObject()
		if builderNamedType(typ, "strings", "Builder") {
			result.object.special = "strings.Builder"
			result.object.text = e.text("", pos)
		} else {
			result.object.special = "sync.Once"
		}
		return result
	}
	switch underlying := typ.Underlying().(type) {
	case *types.Basic:
		switch {
		case underlying.Info()&types.IsString != 0:
			result.literal = constant.MakeString("")
		case underlying.Info()&types.IsBoolean != 0:
			result.literal = constant.MakeBool(false)
		case underlying.Info()&types.IsInteger != 0:
			result.literal = constant.MakeInt64(0)
		default:
			return e.refuse(pos, "unsupported builder zero scalar type")
		}
	case *types.Struct:
		result.record = map[string]builderValue{}
		for index := range underlying.NumFields() {
			field := underlying.Field(index)
			result.record[field.Name()] = e.zero(field.Type(), pos)
		}
	case *types.Array:
		if underlying.Len() > builderSequenceLimit {
			return e.refuse(pos, "builder array bound exceeded")
		}
		result.object = e.newObject()
		result.object.elements = make([]builderValue, int(underlying.Len()))
		for index := range result.object.elements {
			result.object.elements[index] = e.zero(underlying.Elem(), pos)
		}
	case *types.Slice:
		result.object = e.newObject()
	case *types.Map:
		return e.refuse(pos, "nil builder map")
	case *types.Pointer, *types.Signature, *types.Interface:
		return e.refuse(pos, "nil or opaque builder reference")
	default:
		return e.refuse(pos, "unsupported builder zero type")
	}
	return result
}

func (e *builderEvaluator) newObject() *builderObject {
	e.nextID++
	e.objectCount++
	object := &builderObject{id: e.nextID}
	if e.objectCount > builderObjectLimit {
		object.unknown = []string{"builder object bound exceeded"}
	}
	return object
}

func (e *builderEvaluator) readCell(cell *builderCell) builderValue {
	value := cell.value
	value.unknown = append(append([]string(nil), value.unknown...), cell.unknown...)
	return value
}

func (e *builderEvaluator) storeCell(cell *builderCell, value builderValue) {
	cell.unknown = sortedUnique(append(cell.unknown, builderValueReasons(value)...))
	cell.value = value
}

func (e *builderEvaluator) assign(pkg *packages.Package, env *builderEnvironment, expression ast.Expr, value builderValue, define bool) []string {
	switch expression := expression.(type) {
	case *ast.Ident:
		if expression.Name == "_" {
			return nil
		}
		object := pkg.TypesInfo.Uses[expression]
		if define && pkg.TypesInfo.Defs[expression] != nil {
			object = pkg.TypesInfo.Defs[expression]
		}
		if object == nil {
			return e.refuse(expression.Pos(), "assignment has no compiler object").unknown
		}
		cell := env.lookup(object)
		if cell == nil && define {
			cell = e.newCell(builderValue{})
			env.values[object] = cell
		}
		if cell == nil {
			if global, ok := object.(*types.Var); ok && e.declarations[global].ssa != nil {
				cell = e.newCell(value)
				cell.unknown = sortedUnique(append(cell.unknown, e.refuse(expression.Pos(), "builder writes package state").unknown...))
				e.globals[object] = cell
				return cell.unknown
			}
			return e.refuse(expression.Pos(), "assignment target is outside the bound frame").unknown
		}
		e.storeCell(cell, value)
	case *ast.SelectorExpr:
		return e.updateAggregate(pkg, env, expression.X, func(base builderValue) (builderValue, []string) {
			if base.record == nil || len(base.unknown) != 0 {
				return base, append(base.unknown, e.refuse(expression.Pos(), "field assignment has unresolved aggregate").unknown...)
			}
			if _, exists := base.record[expression.Sel.Name]; !exists {
				return base, e.refuse(expression.Pos(), "field assignment has no stored field").unknown
			}
			record := make(map[string]builderValue, len(base.record))
			for name, field := range base.record {
				record[name] = field
			}
			record[expression.Sel.Name] = e.copyValue(value)
			base.record = record
			return base, nil
		})
	case *ast.IndexExpr:
		if typ := pkg.TypesInfo.TypeOf(expression.X); typ != nil {
			if _, array := typ.Underlying().(*types.Array); array {
				index := e.expression(pkg, env, expression.Index)
				return e.updateAggregate(pkg, env, expression.X, func(base builderValue) (builderValue, []string) {
					i, known := builderInt(index)
					if base.object == nil || len(builderValueReasons(base)) != 0 || !known || i < 0 || i >= int64(len(base.object.elements)) {
						reasons := append(builderValueReasons(base), index.unknown...)
						return base, append(reasons, e.refuse(expression.Pos(), "array write has unresolved object or index").unknown...)
					}
					object := e.newObject()
					object.elements = append([]builderValue(nil), base.object.elements...)
					object.elements[i] = e.copyValue(value)
					base.object = object
					return base, nil
				})
			}
		}
		base := e.expression(pkg, env, expression.X)
		index := e.expression(pkg, env, expression.Index)
		if base.object == nil || len(base.unknown) != 0 {
			return append(base.unknown, e.refuse(expression.Pos(), "indexed assignment has unresolved object").unknown...)
		}
		object := base.object
		if object.entries != nil {
			key, known := builderKey(index)
			if !known {
				object.unknown = sortedUnique(append(object.unknown, e.refuse(expression.Pos(), "map write has unresolved key").unknown...))
				return object.unknown
			}
			if _, exists := object.entries[key]; !exists {
				if len(object.keys) >= builderSequenceLimit {
					object.unknown = append(object.unknown, e.refuse(expression.Pos(), "builder map bound exceeded").unknown...)
					return object.unknown
				}
				object.keys = append(object.keys, index)
			}
			object.entries[key] = value
		} else {
			i, known := builderInt(index)
			if !known || i < 0 || i >= int64(len(object.elements)) {
				object.unknown = sortedUnique(append(object.unknown, e.refuse(expression.Pos(), "sequence write has unresolved or invalid index").unknown...))
				return object.unknown
			}
			object.elements[i] = value
		}
		object.unknown = sortedUnique(append(object.unknown, builderValueReasons(value)...))
	case *ast.StarExpr:
		pointer := e.expression(pkg, env, expression.X)
		if pointer.pointer == nil {
			return e.refuse(expression.Pos(), "pointer store has unresolved address").unknown
		}
		e.storeCell(pointer.pointer, value)
	default:
		return e.refuse(expression.Pos(), "unsupported builder assignment target").unknown
	}
	return nil
}

func (e *builderEvaluator) updateAggregate(pkg *packages.Package, env *builderEnvironment, expression ast.Expr, update func(builderValue) (builderValue, []string)) []string {
	var cell *builderCell
	if identifier, ok := expression.(*ast.Ident); ok {
		if local := env.lookup(pkg.TypesInfo.Uses[identifier]); local != nil && local.value.pointer == nil {
			cell = local
		}
	}
	if cell == nil {
		base := e.expression(pkg, env, expression)
		if len(base.unknown) != 0 {
			return base.unknown
		}
		if base.pointer == nil {
			updated, unknown := update(base)
			if len(unknown) != 0 {
				return unknown
			}
			return e.assign(pkg, env, expression, updated, false)
		}
		cell = base.pointer
	}
	updated, unknown := update(e.readCell(cell))
	if len(unknown) != 0 {
		cell.unknown = sortedUnique(append(cell.unknown, unknown...))
		return unknown
	}
	e.storeCell(cell, updated)
	return nil
}

func (e *builderEvaluator) statements(pkg *packages.Package, env *builderEnvironment, statements []ast.Stmt) builderControl {
	for index, statement := range statements {
		if len(e.fatal) != 0 {
			return builderControl{unknown: e.fatal}
		}
		if e.stopped {
			return builderControl{}
		}
		if exhausted := e.tick(statement.Pos()); len(exhausted.unknown) != 0 {
			return builderControl{unknown: exhausted.unknown}
		}
		var control builderControl
		if conditional, ok := statement.(*ast.IfStmt); ok {
			control = e.conditional(pkg, env, conditional, statements[index+1:])
		} else {
			control = e.statement(pkg, env, statement)
		}
		if len(e.fatal) != 0 {
			return builderControl{unknown: e.fatal}
		}
		if control.kind != token.ILLEGAL || len(control.unknown) != 0 {
			return control
		}
	}
	return builderControl{}
}

func (e *builderEvaluator) enterLoop() func() {
	e.loopDepth++
	return func() { e.loopDepth-- }
}

func (e *builderEvaluator) statement(pkg *packages.Package, env *builderEnvironment, statement ast.Stmt) builderControl {
	switch statement := statement.(type) {
	case *ast.AssignStmt:
		values := make([]builderValue, 0, len(statement.Rhs))
		previousAppend := e.selfAppend
		defer func() { e.selfAppend = previousAppend }()
		e.selfAppend = nil
		if len(statement.Lhs) == 1 && len(statement.Rhs) == 1 && statement.Tok == token.ASSIGN {
			left, leftOK := statement.Lhs[0].(*ast.Ident)
			call, rightOK := statement.Rhs[0].(*ast.CallExpr)
			if leftOK && rightOK && len(call.Args) != 0 {
				first, firstOK := call.Args[0].(*ast.Ident)
				if firstOK && pkg.TypesInfo.Uses[left] == pkg.TypesInfo.Uses[first] {
					e.selfAppend = call
				}
			}
		}
		for _, expression := range statement.Rhs {
			value, paired := builderValue{}, false
			if len(statement.Rhs) == 1 && len(statement.Lhs) == 2 {
				value, paired = e.commaOK(pkg, env, expression)
			}
			if !paired {
				value = e.expression(pkg, env, expression)
			}
			if e.stopped {
				return builderControl{}
			}
			if len(statement.Rhs) == 1 && value.tuple != nil {
				values = append(values, value.tuple...)
			} else {
				values = append(values, value)
			}
		}
		e.selfAppend = previousAppend
		if len(values) != len(statement.Lhs) {
			return builderControl{unknown: e.refuse(statement.Pos(), "assignment arity is unresolved").unknown}
		}
		for index, expression := range statement.Lhs {
			value := values[index]
			if statement.Tok != token.ASSIGN && statement.Tok != token.DEFINE {
				op := statement.Tok - token.ADD_ASSIGN + token.ADD
				value = e.binary(op, e.expression(pkg, env, expression), value, statement.Pos())
			}
			if unknown := e.assign(pkg, env, expression, value, statement.Tok == token.DEFINE); len(unknown) != 0 {
				return builderControl{unknown: unknown}
			}
		}
	case *ast.DeclStmt:
		declaration, ok := statement.Decl.(*ast.GenDecl)
		if !ok || declaration.Tok != token.VAR && declaration.Tok != token.CONST && declaration.Tok != token.TYPE {
			return builderControl{unknown: e.refuse(statement.Pos(), "unsupported builder declaration").unknown}
		}
		if declaration.Tok != token.VAR {
			return builderControl{}
		}
		for _, specification := range declaration.Specs {
			spec := specification.(*ast.ValueSpec)
			values := make([]builderValue, len(spec.Names))
			if len(spec.Values) == 1 && len(spec.Names) > 1 {
				value, paired := builderValue{}, false
				if len(spec.Names) == 2 {
					value, paired = e.commaOK(pkg, env, spec.Values[0])
				}
				if !paired {
					value = e.expression(pkg, env, spec.Values[0])
				}
				if len(value.tuple) != len(spec.Names) {
					return builderControl{unknown: e.refuse(spec.Pos(), "declaration tuple is unresolved").unknown}
				}
				values = value.tuple
			} else {
				for index, name := range spec.Names {
					if len(spec.Values) == 0 {
						values[index] = e.zero(pkg.TypesInfo.Defs[name].Type(), name.Pos())
					} else {
						values[index] = e.expression(pkg, env, spec.Values[index])
					}
				}
			}
			for index, name := range spec.Names {
				if unknown := e.assign(pkg, env, name, values[index], true); len(unknown) != 0 {
					return builderControl{unknown: unknown}
				}
			}
		}
	case *ast.ExprStmt:
		value := e.expression(pkg, env, statement.X)
		if e.stopped {
			return builderControl{}
		}
		if len(value.unknown) != 0 {
			return builderControl{unknown: value.unknown}
		}
	case *ast.ReturnStmt:
		var values []builderValue
		for _, expression := range statement.Results {
			value := e.expression(pkg, env, expression)
			if e.stopped {
				return builderControl{}
			}
			if len(statement.Results) == 1 && value.tuple != nil {
				values = append(values, value.tuple...)
			} else {
				values = append(values, value)
			}
		}
		return builderControl{kind: token.RETURN, values: values}
	case *ast.BlockStmt:
		return e.statements(pkg, &builderEnvironment{values: map[types.Object]*builderCell{}, parent: env}, statement.List)
	case *ast.IfStmt:
		return e.conditional(pkg, env, statement, nil)
	case *ast.SwitchStmt:
		local := &builderEnvironment{values: map[types.Object]*builderCell{}, parent: env}
		if statement.Init != nil {
			if control := e.statement(pkg, local, statement.Init); control.kind != token.ILLEGAL || len(control.unknown) != 0 {
				return control
			}
		}
		tag := builderValue{literal: constant.MakeBool(true), typ: types.Typ[types.Bool]}
		if statement.Tag != nil {
			tag = e.expression(pkg, local, statement.Tag)
		}
		var selected *ast.CaseClause
		for _, item := range statement.Body.List {
			clause := item.(*ast.CaseClause)
			if clause.List == nil {
				if selected == nil {
					selected = clause
				}
				continue
			}
			matched := false
			for _, expression := range clause.List {
				result := e.binary(token.EQL, tag, e.expression(pkg, local, expression), expression.Pos())
				if e.stopped {
					return builderControl{}
				}
				truth, known := builderBool(result)
				if !known {
					return builderControl{unknown: append(builderValueReasons(result), e.refuse(expression.Pos(), "switch case is unresolved").unknown...)}
				}
				if truth {
					matched = true
					break
				}
			}
			if matched {
				selected = clause
				break
			}
		}
		if e.stopped || selected == nil {
			return builderControl{}
		}
		control := e.statements(pkg, &builderEnvironment{values: map[types.Object]*builderCell{}, parent: local}, selected.Body)
		if control.kind == token.BREAK {
			return builderControl{unknown: control.unknown}
		}
		return control
	case *ast.RangeStmt:
		if e.target != nil && statement.Pos() <= e.target.Pos() && e.target.End() <= statement.End() {
			return builderControl{unknown: e.refuseEffect(statement.Pos(), "target execution inside a builder loop is unsupported").unknown}
		}
		leave := e.enterLoop()
		defer leave()
		sequence := e.expression(pkg, env, statement.X)
		keyType := types.Type(types.Typ[types.Int])
		if count, known := builderInt(sequence); known {
			if count > builderSequenceLimit {
				return builderControl{unknown: e.refuse(statement.Pos(), "builder range bound exceeded").unknown}
			}
			if sequence.typ != nil {
				keyType = types.Default(sequence.typ)
			}
			sequence = builderValue{object: e.newObject()}
			if count > 0 {
				sequence.object.elements = make([]builderValue, int(count))
			}
		}
		if sequence.object == nil || len(sequence.unknown) != 0 || len(sequence.object.unknown) != 0 || sequence.object.entries != nil {
			return builderControl{unknown: append(append(sequence.unknown, e.refuse(statement.Pos(), "range requires a resolved ordered sequence").unknown...), builderObjectUnknown(sequence)...)}
		}
		if len(sequence.object.elements) > builderSequenceLimit {
			return builderControl{unknown: e.refuse(statement.Pos(), "builder range bound exceeded").unknown}
		}
		for index, element := range sequence.object.elements {
			if len(sequence.object.unknown) != 0 {
				return builderControl{unknown: sequence.object.unknown}
			}
			local := &builderEnvironment{values: map[types.Object]*builderCell{}, parent: env}
			if statement.Key != nil {
				if unknown := e.assign(pkg, local, statement.Key, builderValue{literal: constant.MakeInt64(int64(index)), typ: keyType}, statement.Tok == token.DEFINE); len(unknown) != 0 {
					return builderControl{unknown: unknown}
				}
			}
			if statement.Value != nil {
				if unknown := e.assign(pkg, local, statement.Value, e.copyValue(element), statement.Tok == token.DEFINE); len(unknown) != 0 {
					return builderControl{unknown: unknown}
				}
			}
			control := e.statements(pkg, local, statement.Body.List)
			if control.kind == token.BREAK {
				return builderControl{}
			}
			if control.kind != token.CONTINUE && (control.kind != token.ILLEGAL || len(control.unknown) != 0) {
				return control
			}
			if e.stopped {
				return builderControl{}
			}
		}
	case *ast.ForStmt:
		if e.target != nil && statement.Pos() <= e.target.Pos() && e.target.End() <= statement.End() {
			return builderControl{unknown: e.refuseEffect(statement.Pos(), "target execution inside a builder loop is unsupported").unknown}
		}
		leave := e.enterLoop()
		defer leave()
		local := &builderEnvironment{values: map[types.Object]*builderCell{}, parent: env}
		if statement.Init != nil {
			if control := e.statement(pkg, local, statement.Init); control.kind != token.ILLEGAL || len(control.unknown) != 0 {
				return control
			}
		}
		for iteration := range builderSequenceLimit + 1 {
			if statement.Cond == nil {
				return builderControl{unknown: e.refuse(statement.Pos(), "unbounded builder loop").unknown}
			}
			truth, known := builderBool(e.expression(pkg, local, statement.Cond))
			if !known {
				return builderControl{unknown: e.refuse(statement.Cond.Pos(), "builder loop condition is unresolved").unknown}
			}
			if !truth {
				return builderControl{}
			}
			if iteration == builderSequenceLimit {
				return builderControl{unknown: e.refuse(statement.Pos(), "builder loop bound exceeded").unknown}
			}
			control := e.statement(pkg, local, statement.Body)
			if control.kind == token.BREAK {
				return builderControl{}
			}
			if control.kind != token.CONTINUE && (control.kind != token.ILLEGAL || len(control.unknown) != 0) {
				return control
			}
			if e.stopped {
				return builderControl{}
			}
			if statement.Post != nil {
				if control := e.statement(pkg, local, statement.Post); control.kind != token.ILLEGAL || len(control.unknown) != 0 {
					return control
				}
			}
		}
	case *ast.IncDecStmt:
		operation := token.ADD
		if statement.Tok == token.DEC {
			operation = token.SUB
		}
		value := e.binary(operation, e.expression(pkg, env, statement.X), builderValue{literal: constant.MakeInt64(1)}, statement.Pos())
		return builderControl{unknown: e.assign(pkg, env, statement.X, value, false)}
	case *ast.BranchStmt:
		if statement.Label != nil || statement.Tok != token.BREAK && statement.Tok != token.CONTINUE {
			return builderControl{unknown: e.refuse(statement.Pos(), "unsupported builder branch").unknown}
		}
		return builderControl{kind: statement.Tok}
	case *ast.EmptyStmt:
	default:
		return builderControl{unknown: e.refuse(statement.Pos(), "unsupported builder statement").unknown}
	}
	return builderControl{}
}

func builderObjectUnknown(value builderValue) []string {
	if value.object != nil {
		return value.object.unknown
	}
	return nil
}

func (e *builderEvaluator) copyValue(value builderValue) builderValue {
	if value.object != nil && value.object.special != "" {
		if value.object.special == "strings.Builder" {
			if text, known := builderString(value.object.text); !known || text != "" {
				return e.refuseEffect(value.source, "copying a nonzero strings.Builder is unsupported")
			}
		}
		object := e.newObject()
		object.special, object.text = value.object.special, value.object.text
		object.done, object.busy = value.object.done, value.object.busy
		object.unknown = sortedUnique(append(object.unknown, value.object.unknown...))
		value.object = object
	}
	if value.record != nil {
		record := make(map[string]builderValue, len(value.record))
		for name, field := range value.record {
			record[name] = e.copyValue(field)
		}
		value.record = record
	}
	if value.typ != nil {
		if _, array := value.typ.Underlying().(*types.Array); array && value.object != nil {
			object := e.newObject()
			object.unknown = sortedUnique(append(object.unknown, value.object.unknown...))
			object.elements = make([]builderValue, len(value.object.elements))
			for index, element := range value.object.elements {
				object.elements[index] = e.copyValue(element)
			}
			value.object = object
		}
	}
	return value
}

func builderCells(env *builderEnvironment) map[types.Object]*builderCell {
	result := map[types.Object]*builderCell{}
	for current := env; current != nil; current = current.parent {
		for object, cell := range current.values {
			if result[object] == nil {
				result[object] = cell
			}
		}
	}
	return result
}

func (e *builderEvaluator) conditional(pkg *packages.Package, env *builderEnvironment, statement *ast.IfStmt, continuation []ast.Stmt) builderControl {
	local := &builderEnvironment{values: map[types.Object]*builderCell{}, parent: env}
	if statement.Init != nil {
		control := e.statement(pkg, local, statement.Init)
		if len(control.unknown) != 0 || control.kind != token.ILLEGAL {
			return control
		}
	}
	condition := e.expression(pkg, local, statement.Cond)
	if len(e.fatal) != 0 {
		return builderControl{unknown: e.fatal}
	}
	if truth, known := builderBool(condition); known {
		if truth {
			return e.statement(pkg, local, statement.Body)
		}
		if statement.Else != nil {
			return e.statement(pkg, local, statement.Else)
		}
		return builderControl{}
	}
	if statement.Else == nil && len(statement.Body.List) == 1 && len(continuation) == 1 {
		_, leftReturn := statement.Body.List[0].(*ast.ReturnStmt)
		_, rightReturn := continuation[0].(*ast.ReturnStmt)
		if leftReturn && rightReturn {
			copy := *statement
			copy.Else = &ast.BlockStmt{List: continuation}
			return e.branch(pkg, local, &copy)
		}
	}
	return e.branch(pkg, local, statement)
}

func (e *builderEvaluator) branch(pkg *packages.Package, env *builderEnvironment, statement *ast.IfStmt) builderControl {
	e.branches++
	if e.branches > builderBranchLimit {
		return builderControl{unknown: e.refuse(statement.Pos(), "builder branch bound exceeded").unknown}
	}
	cells := builderCells(env)
	for _, arm := range []ast.Node{statement.Body, statement.Else} {
		if arm == nil {
			continue
		}
		unsafe := false
		ast.Inspect(arm, func(node ast.Node) bool {
			identifier, ok := node.(*ast.Ident)
			if ok {
				cell := env.lookup(pkg.TypesInfo.Uses[identifier])
				unsafe = unsafe || cell != nil && (builderReferenceValue(cell.value) || builderReferenceType(identifierType(pkg, identifier)))
			}
			return !unsafe
		})
		if unsafe {
			return builderControl{unknown: e.refuseEffect(statement.Pos(), "unknown branch touches mutable builder references").unknown}
		}
	}
	before := map[*builderCell]builderCell{}
	for _, cell := range cells {
		if builderReferenceValue(cell.value) {
			continue
		}
		before[cell] = builderCell{value: e.copyValue(cell.value), unknown: append([]string(nil), cell.unknown...)}
	}
	left := e.statement(pkg, env, statement.Body)
	if e.stopped {
		return builderControl{unknown: e.refuse(statement.Pos(), "execution lies in an unresolved conditional").unknown}
	}
	leftValues := map[*builderCell]builderCell{}
	for cell, original := range before {
		leftValues[cell] = builderCell{value: e.copyValue(cell.value), unknown: append([]string(nil), cell.unknown...)}
		*cell = builderCell{value: e.copyValue(original.value), unknown: append([]string(nil), original.unknown...)}
	}
	right := builderControl{}
	if statement.Else != nil {
		right = e.statement(pkg, env, statement.Else)
	}
	if e.stopped {
		return builderControl{unknown: e.refuse(statement.Pos(), "execution lies in an unresolved conditional").unknown}
	}
	id := e.identity(statement.Pos())
	for cell := range before {
		leftCell := leftValues[cell]
		cell.value = e.joinValue(leftCell.value, cell.value, id, statement.Pos())
		cell.unknown = sortedUnique(append(leftCell.unknown, cell.unknown...))
	}
	unknown := append(left.unknown, right.unknown...)
	if len(unknown) != 0 {
		return builderControl{unknown: unknown}
	}
	if left.kind == right.kind && left.kind == token.ILLEGAL {
		return builderControl{}
	}
	if left.kind == token.RETURN && right.kind == token.RETURN && len(left.values) == len(right.values) {
		values := make([]builderValue, len(left.values))
		for index := range values {
			values[index] = e.joinValue(left.values[index], right.values[index], id, statement.Pos())
		}
		return builderControl{kind: token.RETURN, values: values}
	}
	if left.kind == token.RETURN && right.kind == token.ILLEGAL || left.kind == token.ILLEGAL && right.kind == token.RETURN {
		return builderControl{unknown: e.refuse(statement.Pos(), "conditional early return requires a continuation join").unknown}
	}
	return builderControl{unknown: e.refuse(statement.Pos(), "conditional control flow differs").unknown}
}

func builderReferenceValue(value builderValue) bool {
	if value.object != nil || value.pointer != nil || value.function != nil {
		return true
	}
	for _, field := range value.record {
		if builderReferenceValue(field) {
			return true
		}
	}
	return false
}

func identifierType(pkg *packages.Package, identifier *ast.Ident) types.Type {
	if object := pkg.TypesInfo.Uses[identifier]; object != nil {
		return object.Type()
	}
	return nil
}
