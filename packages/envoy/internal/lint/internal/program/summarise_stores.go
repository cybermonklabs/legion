package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (b *builder) recordStores() {
	table := &storeTable{stores: map[string]*storeWrites{}, open: map[string]bool{}, aliased: map[*types.Var]bool{}}
	for _, n := range b.nodes {
		if n != b.initial {
			b.readStores(n.body, n, table)
		}
	}
	var declarations []*ast.GenDecl
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			if decl, ok := declared.(*ast.GenDecl); ok {
				b.readStores(decl, nil, table)
				declarations = append(declarations, decl)
			}
		}
	}
	for _, n := range b.nodes {
		if n.lit == nil && n != b.initial {
			b.readStoreEscapes(b.parentsOf(n), table)
		}
	}
	for _, decl := range declarations {
		b.readStoreEscapes(ParentsIn(decl), table)
	}
	slices.Sort(table.keys)
	for _, key := range table.keys {
		each := table.stores[key]
		store := Store{Var: b.str(key), Values: each.values, Params: each.params, Results: each.results, Passed: each.passed, Inert: each.inert, Open: each.open, Map: each.mapped, Retained: each.retained != ""}
		for _, copied := range slices.Compact(slices.Sorted(slices.Values(each.copies))) {
			store.Copies = append(store.Copies, b.str(copied))
		}
		if each.elem != "" {
			store.Elem = b.str(each.elem) + 1
		}
		if each.retained != "" {
			store.Elem = b.str(each.retained) + 1
		}
		b.pkg.Stores = append(b.pkg.Stores, store)
	}
	for _, elem := range slices.Sorted(maps.Keys(table.open)) {
		b.pkg.OpenElements = append(b.pkg.OpenElements, b.str(elem))
	}
	b.recordRetainedEscapes()
}

type storeWrites struct {
	values   []Value
	params   []StoredParam
	results  []StoredResult
	copies   []string
	passed   []Read
	inert    bool
	open     bool
	elem     string
	mapped   bool
	retained string
}

type storeTable struct {
	stores  map[string]*storeWrites
	keys    []string
	open    map[string]bool
	aliased map[*types.Var]bool
}

func (t *storeTable) of(key string) *storeWrites {
	if t.stores[key] == nil {
		t.stores[key] = &storeWrites{}
		t.keys = append(t.keys, key)
	}
	return t.stores[key]
}

func (b *builder) readStores(root ast.Node, n *node, table *storeTable) {
	info := b.pass.TypesInfo
	writes := func(variable *types.Var) *storeWrites {
		return table.of(b.varKey(variable.Origin()))
	}
	write := func(target ast.Expr, value ast.Expr) {
		if index, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
			variable := storedRoot(info, index)
			var elem types.Type
			if variable != nil {
				elem = leafFunc(variable.Type())
			}
			switch {
			case elem != nil:
				each := writes(variable)
				each.elem, each.mapped = types.TypeString(elem, nil), isMap(variable.Type())
				switch {
				case value == nil:
					each.open = true
				case isFuncType(info.TypeOf(index)):
					b.storeFunc(each, value, n)
				default:
					b.storeElements(each, variable, value, n, table)
				}
			case variable == nil && leafFunc(info.TypeOf(index.X)) != nil:
				table.open[types.TypeString(leafFunc(info.TypeOf(index.X)), nil)] = true
			}
			return
		}
		variable := storeVar(info, target)
		if variable == nil {
			return
		}
		_, isFunc := variable.Type().Underlying().(*types.Signature)
		elem := leafFunc(variable.Type())
		switch {
		case value == nil && (isFunc || elem != nil):
			writes(variable).open = true
		case isFunc:
			b.storeFunc(writes(variable), value, n)
		case elem != nil:
			each := writes(variable)
			each.elem, each.mapped = types.TypeString(elem, nil), isMap(variable.Type())
			b.storeElements(each, variable, value, n, table)
		case value != nil:
			var values []Value
			for _, t := range b.functionValue(value) {
				if v, ok := b.value(t); ok && b.targetLive(t) {
					values = append(values, v)
				}
			}
			if len(values) > 0 {
				each := writes(variable)
				each.values = append(each.values, values...)
			}
		}
	}
	tuple := func(target ast.Expr, values []ast.Expr, index int) {
		call, isCall := ast.Unparen(values[0]).(*ast.CallExpr)
		_, isElement := ast.Unparen(target).(*ast.IndexExpr)
		variable := storeVar(info, target)
		if element, ok := ast.Unparen(values[0]).(*ast.IndexExpr); ok && len(values) == 1 && index == 0 && !isElement && variable != nil &&
			leafFunc(variable.Type()) != nil {
			write(target, element)
			return
		}
		if !isCall || len(values) != 1 || isElement || variable == nil {
			write(target, nil)
			return
		}
		if _, isFunc := variable.Type().Underlying().(*types.Signature); !isFunc {
			write(target, nil)
			return
		}
		if each := writes(variable); !b.storeResult(each, call, index, n) {
			each.open = true
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				assigns := x.Tok == token.ASSIGN || x.Tok == token.DEFINE
				switch {
				case assigns && len(x.Lhs) == len(x.Rhs):
					write(target, x.Rhs[index])
				case assigns:
					tuple(target, x.Rhs, index)
				default:
					write(target, nil)
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				switch {
				case len(x.Values) == len(x.Names):
					write(name, x.Values[index])
				case len(x.Values) > 0:
					tuple(name, x.Values, index)
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						write(target, nil)
					}
				}
			}
			if x.Tok == token.DEFINE && x.Value != nil {
				if variable := storeVar(info, x.Value); variable != nil && leafFunc(variable.Type()) != nil {
					if root := storedRoot(info, x.X); root != nil && nested(root.Type()) {
						b.alias(table, variable, root)
					} else {
						writes(variable).open = true
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				write(x.X, nil)
			}
		case *ast.CompositeLit:
			structure, ok := info.TypeOf(x).Underlying().(*types.Struct)
			if !ok {
				break
			}
			for index, element := range x.Elts {
				field, value := (*types.Var)(nil), element
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					key, _ := pair.Key.(*ast.Ident)
					if key != nil {
						field, _ = info.Uses[key].(*types.Var)
					}
					value = pair.Value
				} else if index < structure.NumFields() {
					field = structure.Field(index)
				}
				if field != nil {
					b.writeField(field, value, n, table)
				}
			}
		case *ast.CallExpr:
			if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && len(x.Args) == 2 {
				if builtin, ok := info.Uses[ident].(*types.Builtin); ok && builtin.Name() == "copy" {
					write(&ast.IndexExpr{X: x.Args[0]}, nil)
				}
			}
			if pointer, value, ok := atomicStore(info, x); ok {
				if variable := storeVar(info, pointer); variable != nil {
					if value == nil {
						writes(variable).open = true
					} else {
						b.storeFunc(writes(variable), value, n)
					}
				}
			}
			if key, value := contextStore(info, x); key != "" {
				_, isFunc := info.TypeOf(value).Underlying().(*types.Signature)
				_, boxed := info.TypeOf(value).Underlying().(*types.Interface)
				if isFunc || boxed {
					b.storeFunc(table.of(key), value, n)
				}
			}
		}
		return true
	})
}

func (b *builder) writeField(field *types.Var, value ast.Expr, n *node, table *storeTable) {
	_, isFunc := field.Type().Underlying().(*types.Signature)
	elem := leafFunc(field.Type())
	each := func() *storeWrites { return table.of(b.varKey(field.Origin())) }
	switch {
	case isFunc:
		b.storeFunc(each(), value, n)
	case elem != nil:
		held := each()
		held.elem, held.mapped = types.TypeString(elem, nil), isMap(field.Type())
		b.storeElements(held, field, value, n, table)
	default:
		var values []Value
		for _, t := range b.functionValue(value) {
			if v, ok := b.value(t); ok && b.targetLive(t) {
				values = append(values, v)
			}
		}
		if len(values) > 0 {
			held := each()
			held.values = append(held.values, values...)
		}
	}
}

func isMap(t types.Type) bool {
	for t != nil && !isFuncType(t) {
		switch container := t.Underlying().(type) {
		case *types.Map:
			return true
		case *types.Slice:
			t = container.Elem()
		case *types.Array:
			t = container.Elem()
		default:
			return false
		}
	}
	return false
}

func (b *builder) storedParamHolder(n *node) *node {
	info := b.pass.TypesInfo
	var holder *node
	param := func(value ast.Expr) {
		ident, ok := ast.Unparen(value).(*ast.Ident)
		if !ok || holder != nil {
			return
		}
		variable, ok := info.Uses[ident].(*types.Var)
		if !ok {
			return
		}
		for each := n; each != nil; each = each.within {
			if each.sig != nil && slices.Contains(slices.Collect(each.sig.Params().Variables()), variable) {
				holder = each
				return
			}
		}
	}
	held := func(target ast.Expr) bool {
		variable := storedRoot(info, target)
		if variable == nil {
			return false
		}
		_, isFunc := variable.Type().Underlying().(*types.Signature)
		return isFunc || leafFunc(variable.Type()) != nil
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				break
			}
			for index, target := range x.Lhs {
				if !held(target) {
					continue
				}
				value := x.Rhs[index]
				if c, ok := ast.Unparen(value).(*ast.CallExpr); ok && len(c.Args) > 1 {
					for _, element := range c.Args[1:] {
						param(element)
					}
				}
				param(value)
			}
		case *ast.KeyValueExpr:
			if key, ok := x.Key.(*ast.Ident); ok {
				if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() {
					if _, isFunc := field.Type().Underlying().(*types.Signature); isFunc || leafFunc(field.Type()) != nil {
						param(x.Value)
					}
				}
			}
		case *ast.CallExpr:
			if pointer, value, ok := atomicStore(info, x); ok && value != nil && storeVar(info, pointer) != nil {
				param(value)
			}
			if key, value := contextStore(info, x); key != "" {
				param(value)
			}
		}
		return holder == nil
	})
	return holder
}

func (b *builder) storeFunc(each *storeWrites, value ast.Expr, n *node) {
	if targets := b.functionValue(value); len(targets) > 0 {
		for _, t := range targets {
			if v, ok := b.value(t); ok {
				each.values = append(each.values, v)
			} else if ref, ok := b.literalRef(t); ok {
				each.values = append(each.values, Value{Func: -(b.ref(ref) + 1)})
			} else {
				each.inert = true
			}
		}
		return
	}
	if runs := b.onceRuns(value); runs != nil {
		b.storeFunc(each, runs, n)
		return
	}
	if call, ok := ast.Unparen(value).(*ast.CallExpr); ok && b.storeResult(each, call, 0, n) {
		return
	}
	if ident, ok := ast.Unparen(value).(*ast.Ident); ok {
		switch object := b.pass.TypesInfo.Uses[ident].(type) {
		case *types.Nil:
			return
		case *types.Var:
			for holder := n; holder != nil; holder = holder.within {
				if holder.sig == nil {
					continue
				}
				index := slices.Index(slices.Collect(holder.sig.Params().Variables()), object)
				if index < 0 {
					continue
				}
				if holder.recorded && holder.sink != nil && holder.sink.unassigned(index) {
					each.params = append(each.params, StoredParam{Func: holder.index + 1, Param: index})
					return
				}
				break
			}
		}
	}
	if n != nil && n.sink != nil {
		b.storeOrigins(each, n.sink.FuncOrigins(value), n)
		return
	}
	each.open = true
}

func (b *builder) storeOrigins(each *storeWrites, origins []Origin, n *node) {
	for _, origin := range origins {
		switch origin.Kind {
		case ReadNil:
		case ReadFunc:
			b.storeFunc(each, origin.Expr, n)
		case ReadOutside:
			b.outsideAnswer(each, origin.Call, n)
		case ReadEither:
			b.storeOrigins(each, origin.Of, n)
		case ReadResult:
			if origin.Call == nil || !b.storeResult(each, origin.Call, origin.Value, n) {
				each.open = true
			}
		case ReadFuncCall:
			if origin.Call == nil || !b.storeResult(each, origin.Call, origin.Result, n) {
				each.open = true
			}
		case ReadParam:
			if origin.Value < 0 || !n.recorded {
				each.open = true
				continue
			}
			each.params = append(each.params, StoredParam{Func: n.index + 1, Param: origin.Value})
		case ReadCapture:
			declaring := n.within
			for declaring != nil && !declares(declaring.body, declaring.sig, origin.Var) {
				declaring = declaring.within
			}
			if declaring == nil || declaring.sink == nil {
				each.open = true
				continue
			}
			captured := declaring.sink.Captured
			if origin.Elements {
				captured = declaring.sink.CapturedElements
			}
			held, ok := captured(origin.Var, n.at)
			if !ok {
				each.open = true
				continue
			}
			b.storeOrigins(each, held, declaring)
		case ReadStored:
			if origin.Var == nil {
				each.copies = append(each.copies, origin.Name)
			} else if _, isFunc := origin.Var.Type().Underlying().(*types.Signature); !isFunc {
				each.open = true
			} else if key := b.keyer.Key(origin.Var.Origin()); key != "" {
				each.copies = append(each.copies, key)
			} else {
				each.open = true
			}
		default:
			each.open = true
		}
	}
}

func (b *builder) storeResult(each *storeWrites, call *ast.CallExpr, index int, n *node) bool {
	if n == nil {
		n = b.initial
	}
	if n == nil || !n.recorded {
		return false
	}
	if _, ok := callSignature(b.pass.TypesInfo, call); !ok {
		return false
	}
	if fn := b.calledFunction(call); fn != nil && fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()) {
		b.outsideAnswer(each, call, n)
		return true
	}
	for _, c := range n.calls {
		if c.expr == call && c.index >= 0 {
			each.results = append(each.results, StoredResult{Func: n.index + 1, Call: c.index + 1, Result: index})
			return true
		}
	}
	return false
}

func (b *builder) outsideAnswer(each *storeWrites, call *ast.CallExpr, n *node) {
	if call == nil {
		each.inert = true
		return
	}
	fn := b.calledFunction(call)
	if fn == nil || fn.Pkg() == nil || report.InModule(fn.Pkg().Path()) {
		each.inert = true
		return
	}
	each.values = append(each.values, Value{Func: -(b.ref(Ref{Path: fn.Pkg().Path(), Name: functionName(fn)}) + 1)})
	if n.sink == nil {
		each.open = true
		return
	}
	for _, argument := range n.sink.passed(call, map[*types.Var]bool{}) {
		name, iface, typed := b.argumentType(argument.Expr, argument.Elements)
		switch {
		case typed:
			each.passed = append(each.passed, Read{Kind: ReadArgument, Value: argument.Value, Name: name, Interface: iface})
		case argument.Elements:
			each.open = true
		default:
			b.storeFunc(each, argument.Expr, n)
		}
	}
}

func (b *builder) storeElements(each *storeWrites, variable *types.Var, value ast.Expr, n *node, table *storeTable) {
	info := b.pass.TypesInfo
	if root := storedRoot(info, value); root != nil {
		switch {
		case root.Origin() == variable.Origin():
			return
		case leafFunc(root.Type()) != nil && (nested(variable.Type()) || nested(root.Type())):
			b.alias(table, variable, root)
			return
		}
	}
	switch x := ast.Unparen(value).(type) {
	case *ast.Ident:
		if _, isNil := info.Uses[x].(*types.Nil); isNil {
			return
		}
		if n != nil && n.recorded && n.sink != nil {
			if param := n.sink.VariadicParam(x); param >= 0 {
				key := retainedElementKey(info.TypeOf(x))
				if key == "" {
					each.open = true
					return
				}
				each.retained = key
				each.params = append(each.params, StoredParam{Func: n.index + 1, Param: param})
				return
			}
		}
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			b.storeElement(each, variable, element, n, table)
		}
		return
	case *ast.CallExpr:
		if copied := copiedSlice(info, x); copied != nil {
			b.storeElements(each, variable, copied, n, table)
			return
		}
		builtin, _ := ast.Unparen(x.Fun).(*ast.Ident)
		if builtin == nil || len(x.Args) == 0 {
			break
		}
		called, ok := info.Uses[builtin].(*types.Builtin)
		switch {
		case !ok:
		case called.Name() == "make":
			return
		case called.Name() == "append":
			b.storeElements(each, variable, x.Args[0], n, table)
			if x.Ellipsis.IsValid() {
				if len(x.Args) == 2 {
					b.storeElements(each, variable, x.Args[1], n, table)
				} else {
					each.open = true
				}
				return
			}
			for _, element := range x.Args[1:] {
				b.storeElement(each, variable, element, n, table)
			}
			return
		}
	}
	each.open = true
}

func (b *builder) storeElement(each *storeWrites, variable *types.Var, element ast.Expr, n *node, table *storeTable) {
	if isFuncType(b.pass.TypesInfo.TypeOf(element)) {
		b.storeFunc(each, element, n)
		return
	}
	b.storeElements(each, variable, element, n, table)
}

func (b *builder) alias(table *storeTable, variable, other *types.Var) {
	for _, pair := range [2][2]*types.Var{{variable, other}, {other, variable}} {
		each := table.of(b.varKey(pair[0].Origin()))
		each.elem, each.mapped = types.TypeString(leafFunc(pair[0].Type()), nil), isMap(pair[0].Type())
		each.copies = append(each.copies, b.varKey(pair[1].Origin()))
		if !pair[0].IsField() && !packageLevel(pair[0]) {
			table.aliased[pair[0]] = true
		}
	}
}

func (b *builder) readStoreEscapes(parents map[ast.Node]ast.Node, table *storeTable) {
	info := b.pass.TypesInfo
	for visited := range parents {
		e, ok := visited.(ast.Expr)
		if !ok {
			continue
		}
		var held *types.Var
		if ident, ok := e.(*ast.Ident); ok {
			variable, ok := info.Uses[ident].(*types.Var)
			if !ok {
				continue
			}
			if table.aliased[variable] {
				held = variable
			}
		}
		if root := storedRoot(info, e); held == nil && root != nil && nested(root.Type()) && leafFunc(info.TypeOf(e)) != nil {
			held = root
		}
		if held != nil && !b.staysStored(e, parents) {
			table.of(b.varKey(held.Origin())).open = true
		}
	}
}

func (b *builder) staysStored(e ast.Expr, parents map[ast.Node]ast.Node) bool {
	info := b.pass.TypesInfo
	held := func(target ast.Expr) bool {
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok && ident.Name == "_" {
			return true
		}
		return storedRoot(info, target) != nil && leafFunc(info.TypeOf(target)) != nil
	}
	switch parent := parents[e].(type) {
	case *ast.ParenExpr:
		return b.staysStored(parent, parents)
	case *ast.SliceExpr:
		return parent.X == e && b.staysStored(parent, parents)
	case *ast.SelectorExpr:
		return parent.Sel == e && b.staysStored(parent, parents)
	case *ast.IndexExpr, *ast.RangeStmt, *ast.BinaryExpr:
		return true
	case *ast.CallExpr:
		if value, ok := info.Types[parent.Fun]; ok && value.IsType() {
			return b.staysStored(parent, parents)
		}
		builtin, _ := ast.Unparen(parent.Fun).(*ast.Ident)
		if builtin == nil {
			return false
		}
		called, ok := info.Uses[builtin].(*types.Builtin)
		switch {
		case !ok:
			return false
		case called.Name() == "append":
			return b.staysStored(parent, parents)
		}
		return slices.Contains([]string{"len", "cap", "delete", "clear", "copy"}, called.Name())
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, e) {
			return true
		}
		index := slices.Index(parent.Rhs, e)
		switch {
		case index >= 0 && len(parent.Lhs) == len(parent.Rhs):
			return held(parent.Lhs[index])
		case index == 0 && len(parent.Rhs) == 1:
			return held(parent.Lhs[0])
		}
	case *ast.ValueSpec:
		index := slices.Index(parent.Values, e)
		switch {
		case index >= 0 && len(parent.Names) == len(parent.Values):
			return held(parent.Names[index])
		case index == 0 && len(parent.Values) == 1:
			return held(parent.Names[0])
		}
	case *ast.KeyValueExpr:
		key, _ := parent.Key.(*ast.Ident)
		field, _ := info.Uses[key].(*types.Var)
		return parent.Key == e || field != nil && field.IsField() && leafFunc(field.Type()) != nil
	}
	return false
}

func (b *builder) recordRetainedEscapes() {
	info := b.pass.TypesInfo
	open := map[string]bool{}
	aggregates := namedSeen{}
	mark := func(e ast.Expr) {
		if key := retainedElementKey(info.TypeOf(e)); key != "" {
			open[key] = true
		}
	}
	alias := func(e ast.Expr) {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			if _, nilValue := info.Uses[x].(*types.Nil); !nilValue {
				mark(e)
			}
		case *ast.SelectorExpr, *ast.SliceExpr, *ast.IndexExpr, *ast.TypeAssertExpr, *ast.StarExpr:
			mark(e)
		}
	}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					if indexed, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
						mark(indexed.X)
					}
				}
				for _, source := range x.Rhs {
					alias(source)
				}
			case *ast.RangeStmt:
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						if indexed, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
							mark(indexed.X)
						}
					}
				}
			case *ast.ValueSpec:
				for _, source := range x.Values {
					alias(source)
				}
			case *ast.ReturnStmt:
				for _, result := range x.Results {
					mark(result)
				}
			case *ast.SendStmt:
				mark(x.Value)
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					mark(x.X)
					if indexed, ok := ast.Unparen(x.X).(*ast.IndexExpr); ok {
						mark(indexed.X)
					}
				}
			case *ast.CallExpr:
				if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
					if builtin, ok := info.Uses[ident].(*types.Builtin); ok {
						if builtin.Name() != "len" && builtin.Name() != "cap" {
							for index, argument := range x.Args {
								if builtin.Name() == "append" && index == 1 && len(x.Args) == 2 && x.Ellipsis.IsValid() && funcElement(info.TypeOf(x.Args[0])) != nil {
									continue
								}
								alias(argument)
							}
						}
						return true
					}
				}
				fn := b.calledFunction(x)
				for index, argument := range x.Args {
					safe := false
					if fn != nil && fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) &&
						(fn.Signature().Recv() == nil || !types.IsInterface(fn.Signature().Recv().Type())) {
						params := fn.Origin().Signature().Params()
						at := index
						if fn.Origin().Signature().Variadic() {
							at = min(at, params.Len()-1)
						}
						key := retainedElementKey(info.TypeOf(argument))
						safe = at >= 0 && at < params.Len() && key != "" && types.Identical(info.TypeOf(argument), params.At(at).Type()) &&
							retainedElementKey(params.At(at).Type()) == key
					}
					if !safe {
						markRetainedType(info.TypeOf(argument), aggregates, open)
					}
				}
			case *ast.CompositeLit:
				for _, element := range x.Elts {
					source := element
					if pair, ok := source.(*ast.KeyValueExpr); ok {
						if key, ok := pair.Key.(*ast.Ident); ok {
							if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() && !field.Exported() && types.Identical(field.Origin().Type(), info.TypeOf(pair.Value)) {
								continue
							}
						}
						source = pair.Value
					}
					mark(source)
				}
			}
			return true
		})
	}
	for _, elem := range slices.Sorted(maps.Keys(open)) {
		b.pkg.RetainedOpen = append(b.pkg.RetainedOpen, b.str(elem))
	}
}

func markRetainedType(t types.Type, seen namedSeen, open map[string]bool) {
	if t == nil {
		return
	}
	if key := retainedElementKey(t); key != "" {
		open[key] = true
		return
	}
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		if seen.add(t) {
			markRetainedType(t.Underlying(), seen, open)
		}
	case *types.Pointer:
		markRetainedType(t.Elem(), seen, open)
	case *types.Struct:
		for field := range t.Fields() {
			markRetainedType(field.Type(), seen, open)
		}
	case *types.Tuple:
		for variable := range t.Variables() {
			markRetainedType(variable.Type(), seen, open)
		}
	case *types.Slice:
		markRetainedType(t.Elem(), seen, open)
	case *types.Array:
		markRetainedType(t.Elem(), seen, open)
	case *types.Map:
		markRetainedType(t.Key(), seen, open)
		markRetainedType(t.Elem(), seen, open)
	}
}

func retainedElementKey(t types.Type) string {
	elem := leafFunc(t)
	if elem == nil {
		return ""
	}
	named, ok := types.Unalias(elem).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Parent() != named.Obj().Pkg().Scope() ||
		named.TypeParams().Len() != 0 || named.TypeArgs().Len() != 0 {
		return ""
	}
	return types.TypeString(named, nil)
}

func storeVar(info *types.Info, expression ast.Expr) *types.Var {
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := info.ObjectOf(x).(*types.Var)
		return variable
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[x]; ok {
			variable, _ := selection.Obj().(*types.Var)
			return variable
		}
		variable, _ := info.Uses[x.Sel].(*types.Var)
		return variable
	}
	return nil
}

func funcElement(t types.Type) types.Type {
	var elem types.Type
	switch container := t.Underlying().(type) {
	case *types.Slice:
		elem = container.Elem()
	case *types.Array:
		elem = container.Elem()
	case *types.Map:
		elem = container.Elem()
	default:
		return nil
	}
	if _, isFunc := elem.Underlying().(*types.Signature); !isFunc {
		return nil
	}
	return elem
}

func leafFunc(t types.Type) types.Type {
	seen := namedSeen{}
	for t != nil {
		if named, ok := types.Unalias(t).(*types.Named); ok && !seen.add(named) {
			return nil
		}
		var elem types.Type
		switch container := t.Underlying().(type) {
		case *types.Slice:
			elem = container.Elem()
		case *types.Array:
			elem = container.Elem()
		case *types.Map:
			elem = container.Elem()
		default:
			return nil
		}
		if isFuncType(elem) {
			return elem
		}
		t = elem
	}
	return nil
}

func nested(t types.Type) bool {
	return leafFunc(t) != nil && funcElement(t) == nil
}

func storedRoot(info *types.Info, expression ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.IndexExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		default:
			return storeVar(info, x)
		}
	}
}

func isFuncType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, isFunc := t.Underlying().(*types.Signature)
	return isFunc
}

// ContextKeySuffix ends the key of the values a context holds under one key type (contextKeyOf),
// which no variable's or field's key ends with.
const ContextKeySuffix = "{}"

func contextKeyOf(info *types.Info, key ast.Expr) string {
	literal, ok := ast.Unparen(key).(*ast.CompositeLit)
	if !ok || len(literal.Elts) > 0 {
		return ""
	}
	named, ok := types.Unalias(info.TypeOf(literal)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	if _, isStruct := named.Underlying().(*types.Struct); !isStruct {
		return ""
	}
	return objectName(named.Obj()) + ContextKeySuffix
}

func contextStore(info *types.Info, c *ast.CallExpr) (key string, value ast.Expr) {
	fn := calledFunc(info, c)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "context" || fn.Name() != "WithValue" || len(c.Args) != 3 {
		return "", nil
	}
	return contextKeyOf(info, c.Args[1]), c.Args[2]
}

func contextLoad(info *types.Info, c *ast.CallExpr) string {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Value" || len(c.Args) != 1 {
		return ""
	}
	if method, ok := info.Uses[selector.Sel].(*types.Func); !ok || method.FullName() != "(context.Context).Value" {
		return ""
	}
	return contextKeyOf(info, c.Args[0])
}

func atomicFunc(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "sync/atomic" || named.Obj().Name() != "Pointer" || named.TypeArgs().Len() != 1 {
		return false
	}
	_, isFunc := named.TypeArgs().At(0).Underlying().(*types.Signature)
	return isFunc
}

func atomicStore(info *types.Info, c *ast.CallExpr) (pointer, value ast.Expr, ok bool) {
	selector, isSelector := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !isSelector || !atomicFunc(info.TypeOf(selector.X)) {
		return nil, nil, false
	}
	at := -1
	switch selector.Sel.Name {
	case "Store", "Swap":
		at = 0
	case "CompareAndSwap":
		at = 1
	}
	if at < 0 || at >= len(c.Args) {
		return nil, nil, false
	}
	if address, isAddress := ast.Unparen(c.Args[at]).(*ast.UnaryExpr); isAddress && address.Op == token.AND {
		return selector.X, address.X, true
	}
	if info.Types[c.Args[at]].IsNil() {
		return selector.X, c.Args[at], true
	}
	return selector.X, nil, true
}

func atomicLoad(info *types.Info, c *ast.CallExpr) ast.Expr {
	selector, isSelector := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !isSelector || selector.Sel.Name != "Load" || len(c.Args) != 0 || !atomicFunc(info.TypeOf(selector.X)) {
		return nil
	}
	return selector.X
}
