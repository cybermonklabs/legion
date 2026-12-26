package storesites

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type methodSite struct {
	Call string
	At   report.Site
}

func interfaceMethods(pass *analysis.Pass, files []*ast.File) []methodSite {
	var out []methodSite
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			iface, ok := node.(*ast.InterfaceType)
			if !ok {
				return true
			}
			for _, field := range iface.Methods.List {
				for _, name := range field.Names {
					method, ok := pass.TypesInfo.Defs[name].(*types.Func)
					if !ok {
						continue
					}
					if at, ok := report.SiteOf(pass, name.Pos()); ok {
						out = append(out, methodSite{Call: method.Origin().FullName(), At: at})
					}
				}
			}
			return true
		})
	}
	return out
}

func (f *finder) hiddenUses(files []*ast.File, closure map[string]Package, out []Hidden) []Hidden {
	seen := map[string]bool{}
	for _, pkg := range closure {
		for _, hidden := range pkg.Hidden {
			seen[hidden.Call] = true
		}
	}
	for _, hidden := range out {
		seen[hidden.Call] = true
	}
	var pairs map[[2]types.Type]bool
	uses := interfaceUses{info: f.pass.TypesInfo, bind: func(source, target types.Type) {
		if source == nil || target == nil || types.Identical(source, target) {
			return
		}
		iface, ok := target.Underlying().(*types.Interface)
		if !ok {
			return
		}
		pair := [2]types.Type{source, target}
		if pairs[pair] {
			return
		}
		if pairs == nil {
			pairs = map[[2]types.Type]bool{}
		}
		pairs[pair] = true
		for method := range iface.Methods() {
			method = method.Origin()
			if method.Pkg() == nil || !report.InModule(method.Pkg().Path()) {
				continue
			}
			call := method.FullName()
			if _, listed := f.helpers[call]; listed || seen[call] {
				continue
			}
			through, helper, ok := f.helperThrough(method, source)
			if !ok || through == call {
				continue
			}
			var at report.Site
			if method.Pkg() == f.pass.Pkg {
				at, ok = report.SiteOf(f.pass, method.Pos())
			} else {
				ok = false
				for _, site := range closure[method.Pkg().Path()].InterfaceMethods {
					if site.Call == call {
						at, ok = site.At, true
						break
					}
				}
			}
			if ok {
				out = append(out, Hidden{Call: call, Through: through, Helper: helper, At: at})
				seen[call] = true
			}
		}
	}}
	for _, file := range files {
		ast.Walk(uses, file)
	}
	return out
}

type interfaceUses struct {
	info    *types.Info
	results *types.Tuple
	bind    func(source, target types.Type)
}

func (v interfaceUses) Visit(node ast.Node) ast.Visitor {
	switch node := node.(type) {
	case *ast.Ident:
		if instance, ok := v.info.Instances[node]; ok {
			parameters := v.info.Uses[node].Type().(interface{ TypeParams() *types.TypeParamList }).TypeParams()
			for index := range instance.TypeArgs.Len() {
				v.bind(instance.TypeArgs.At(index), parameters.At(index).Constraint())
			}
		}
	case *ast.FuncDecl:
		if function, ok := v.info.Defs[node.Name].(*types.Func); ok {
			v.results = function.Signature().Results()
		}
	case *ast.FuncLit:
		v.results = v.info.TypeOf(node).(*types.Signature).Results()
	case *ast.ValueSpec:
		for index, name := range node.Names {
			if variable := v.info.Defs[name]; variable != nil {
				v.bind(v.valueType(node.Values, index), variable.Type())
			}
		}
	case *ast.AssignStmt:
		for index, lhs := range node.Lhs {
			v.bind(v.valueType(node.Rhs, index), v.info.TypeOf(lhs))
		}
	case *ast.RangeStmt:
		if node.Tok == token.ASSIGN {
			v.rangeAssignment(node)
		}
	case *ast.ReturnStmt:
		for index := range v.results.Len() {
			v.bind(v.valueType(node.Results, index), v.results.At(index).Type())
		}
	case *ast.CallExpr:
		if value, ok := v.info.Types[node.Fun]; ok && value.IsType() {
			v.bind(v.valueType(node.Args, 0), value.Type)
			break
		}
		callee := v.info.TypeOf(node.Fun)
		if callee == nil {
			break
		}
		signature, ok := callee.Underlying().(*types.Signature)
		if !ok {
			break
		}
		count := len(node.Args)
		if count == 1 {
			if tuple, ok := v.info.TypeOf(node.Args[0]).(*types.Tuple); ok {
				count = tuple.Len()
			}
		}
		for index := range count {
			parameter := index
			if signature.Variadic() && parameter >= signature.Params().Len()-1 {
				parameter = signature.Params().Len() - 1
			}
			if parameter >= signature.Params().Len() {
				break
			}
			target := signature.Params().At(parameter).Type()
			if signature.Variadic() && parameter == signature.Params().Len()-1 && !node.Ellipsis.IsValid() {
				target = target.Underlying().(*types.Slice).Elem()
			}
			v.bind(v.valueType(node.Args, index), target)
		}
	case *ast.CompositeLit:
		v.composite(node)
	case *ast.SendStmt:
		if channel, ok := v.info.TypeOf(node.Chan).Underlying().(*types.Chan); ok {
			v.bind(v.info.TypeOf(node.Value), channel.Elem())
		}
	}
	return v
}

func (v interfaceUses) rangeAssignment(statement *ast.RangeStmt) {
	t := v.info.TypeOf(statement.X).Underlying()
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem().Underlying()
	}
	var key, value types.Type
	switch ranged := t.(type) {
	case *types.Array:
		key, value = types.Typ[types.Int], ranged.Elem()
	case *types.Slice:
		key, value = types.Typ[types.Int], ranged.Elem()
	case *types.Map:
		key, value = ranged.Key(), ranged.Elem()
	case *types.Chan:
		key = ranged.Elem()
	case *types.Signature:
		yield := ranged.Params().At(0).Type().Underlying().(*types.Signature)
		if yield.Params().Len() > 0 {
			key = yield.Params().At(0).Type()
		}
		if yield.Params().Len() > 1 {
			value = yield.Params().At(1).Type()
		}
	}
	if statement.Key != nil {
		v.bind(key, v.info.TypeOf(statement.Key))
	}
	if statement.Value != nil {
		v.bind(value, v.info.TypeOf(statement.Value))
	}
}

func (v interfaceUses) valueType(values []ast.Expr, index int) types.Type {
	if len(values) == 1 {
		if tuple, ok := v.info.TypeOf(values[0]).(*types.Tuple); ok {
			if index < tuple.Len() {
				return tuple.At(index).Type()
			}
			return nil
		}
	}
	if index < len(values) {
		return v.info.TypeOf(values[index])
	}
	return nil
}

func (v interfaceUses) composite(literal *ast.CompositeLit) {
	t := v.info.TypeOf(literal).Underlying()
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem().Underlying()
	}
	switch underlying := t.(type) {
	case *types.Struct:
		for index, element := range literal.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				v.bind(v.info.TypeOf(pair.Value), v.info.Uses[pair.Key.(*ast.Ident)].Type())
			} else {
				v.bind(v.info.TypeOf(element), underlying.Field(index).Type())
			}
		}
	case *types.Map:
		for _, element := range literal.Elts {
			pair := element.(*ast.KeyValueExpr)
			v.bind(v.info.TypeOf(pair.Key), underlying.Key())
			v.bind(v.info.TypeOf(pair.Value), underlying.Elem())
		}
	case *types.Slice:
		v.elements(literal.Elts, underlying.Elem())
	case *types.Array:
		v.elements(literal.Elts, underlying.Elem())
	}
}

func (v interfaceUses) elements(elements []ast.Expr, target types.Type) {
	for _, element := range elements {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			element = pair.Value
		}
		v.bind(v.info.TypeOf(element), target)
	}
}
