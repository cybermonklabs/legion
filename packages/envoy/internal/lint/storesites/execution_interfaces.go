package storesites

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

type boundMethod struct {
	ID        string
	Signature string
	Source    register.Source
}

type typeBinding struct {
	SourceType string
	TargetType string
	Methods    []boundMethod
}

func (f *finder) typeBindings(files []*ast.File) []typeBinding {
	seen := map[[2]types.Type]bool{}
	catalogued := map[types.Type]bool{}
	var own []typeBinding
	bind := func(source, target types.Type) {
		if source == nil || target == nil {
			return
		}
		source, target = types.Unalias(source), types.Unalias(target)
		if parameter, ok := source.(*types.TypeParam); ok {
			source = parameter.Constraint()
		}
		if parameter, ok := target.(*types.TypeParam); ok {
			target = parameter.Constraint()
		}
		if types.Identical(source, target) {
			return
		}
		iface, ok := target.Underlying().(*types.Interface)
		if !ok {
			return
		}
		pair := [2]types.Type{source, target}
		if seen[pair] {
			return
		}
		seen[pair] = true
		binding := typeBinding{SourceType: f.typeName(source), TargetType: f.typeName(target)}
		for method := range iface.Methods() {
			if method.Pkg() != nil {
				binding.Methods = append(binding.Methods, boundMethod{
					ID: method.Id(), Signature: f.signatureName(method.Signature()), Source: f.declaration(method),
				})
			}
		}
		slices.SortFunc(binding.Methods, compareMethods)
		own = append(own, binding)
		if !catalogued[source] {
			catalogued[source] = true
			catalog := f.methodCatalog(source)
			if !types.IsInterface(source) || slices.ContainsFunc(catalog.Methods, func(method boundMethod) bool {
				return method.Source.Package != ""
			}) {
				own = append(own, catalog)
			}
		}
	}
	uses := interfaceUses{info: f.pass.TypesInfo, bind: bind}
	for _, file := range files {
		ast.Walk(uses, file)
		ast.Inspect(file, func(node ast.Node) bool {
			if assertion, ok := node.(*ast.TypeAssertExpr); ok && assertion.Type != nil {
				bind(f.pass.TypesInfo.TypeOf(assertion.X), f.pass.TypesInfo.TypeOf(assertion.Type))
			}
			return true
		})
	}
	slices.SortFunc(own, func(a, b typeBinding) int {
		return cmp.Or(cmp.Compare(a.SourceType, b.SourceType), cmp.Compare(a.TargetType, b.TargetType),
			slices.CompareFunc(a.Methods, b.Methods, compareMethods))
	})
	return slices.CompactFunc(own, func(a, b typeBinding) bool {
		return a.SourceType == b.SourceType && a.TargetType == b.TargetType && slices.Equal(a.Methods, b.Methods)
	})
}

func (f *finder) methodCatalog(t types.Type) typeBinding {
	catalog := typeBinding{SourceType: f.typeName(t)}
	set := types.NewMethodSet(t)
	for index := range set.Len() {
		method := set.At(index).Obj().(*types.Func)
		catalog.Methods = append(catalog.Methods, boundMethod{
			ID: method.Id(), Signature: f.signatureName(method.Signature()), Source: f.implementation(method),
		})
	}
	slices.SortFunc(catalog.Methods, compareMethods)
	return catalog
}

func (f *finder) implementation(method *types.Func) register.Source {
	if method.Pkg() == nil {
		return register.Source{}
	}
	if path := method.Pkg().Path(); !report.InModule(path) {
		if path != natsGo && path != jetStream {
			return register.Source{}
		}
	} else if receiver := method.Origin().Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return register.Source{}
	}
	return f.declaration(method)
}

func interfaceWiring(bindings []typeBinding) []register.InterfaceBinding {
	catalogs := map[string]map[string]boundMethod{}
	for _, binding := range bindings {
		if binding.TargetType != "" {
			continue
		}
		methods := catalogs[binding.SourceType]
		if methods == nil {
			methods = map[string]boundMethod{}
			catalogs[binding.SourceType] = methods
		}
		for _, method := range binding.Methods {
			held, exists := methods[method.ID]
			if !exists || held.Source.Package == "" || method.Source.Package != "" && compareSources(method.Source, held.Source) < 0 {
				methods[method.ID] = method
			}
		}
	}
	flow := map[string]map[string]bool{}
	for concrete := range catalogs {
		flow[concrete] = map[string]bool{concrete: true}
	}
	for changed := true; changed; {
		changed = false
		for _, binding := range bindings {
			if binding.TargetType == "" {
				continue
			}
			for concrete := range flow[binding.SourceType] {
				if flow[binding.TargetType][concrete] || !implements(catalogs[concrete], binding.Methods) {
					continue
				}
				if flow[binding.TargetType] == nil {
					flow[binding.TargetType] = map[string]bool{}
				}
				flow[binding.TargetType][concrete] = true
				changed = true
			}
		}
	}
	wiring := map[register.Source][]register.Source{}
	for _, binding := range bindings {
		if binding.TargetType == "" {
			continue
		}
		for concrete := range flow[binding.TargetType] {
			for _, method := range binding.Methods {
				if source := catalogs[concrete][method.ID].Source; source.Package != "" {
					wiring[method.Source] = append(wiring[method.Source], source)
				}
			}
		}
	}
	out := make([]register.InterfaceBinding, 0, len(wiring))
	for _, method := range slices.SortedFunc(maps.Keys(wiring), compareSources) {
		implementations := wiring[method]
		slices.SortFunc(implementations, compareSources)
		out = append(out, register.InterfaceBinding{Method: method, Implementations: slices.Compact(implementations)})
	}
	return out
}

func implements(catalog map[string]boundMethod, methods []boundMethod) bool {
	return !slices.ContainsFunc(methods, func(method boundMethod) bool {
		held, ok := catalog[method.ID]
		return !ok || held.Signature != method.Signature
	})
}

func (f *finder) signatureName(signature *types.Signature) string {
	unnamed := func(tuple *types.Tuple) *types.Tuple {
		variables := make([]*types.Var, tuple.Len())
		for index := range tuple.Len() {
			variables[index] = types.NewVar(token.NoPos, nil, "", types.Unalias(tuple.At(index).Type()))
		}
		return types.NewTuple(variables...)
	}
	return f.typeName(types.NewSignatureType(nil, nil, nil,
		unnamed(signature.Params()), unnamed(signature.Results()), signature.Variadic()))
}

func (f *finder) typeName(t types.Type) string {
	var name strings.Builder
	name.WriteString(types.TypeString(types.Unalias(t), (*types.Package).Path))
	index := 0
	var visit func(types.Type)
	visit = func(t types.Type) {
		index++
		switch t := types.Unalias(t).(type) {
		case *types.Named:
			object := t.Origin().Obj()
			if object.Pkg() != nil && object.Parent() != object.Pkg().Scope() {
				at := f.originOf(object.Pos())
				name.WriteByte('#')
				name.WriteString(strconv.Itoa(index))
				name.WriteByte(':')
				name.WriteString(strconv.Quote(at.Path))
				name.WriteByte(':')
				name.WriteString(strconv.Itoa(at.Line))
				name.WriteByte(':')
				name.WriteString(strconv.Itoa(at.Column))
			}
			for argument := range t.TypeArgs().Types() {
				visit(argument)
			}
		case *types.Pointer:
			visit(t.Elem())
		case *types.Slice:
			visit(t.Elem())
		case *types.Array:
			visit(t.Elem())
		case *types.Chan:
			visit(t.Elem())
		case *types.Map:
			visit(t.Key())
			visit(t.Elem())
		case *types.Struct:
			for field := range t.Fields() {
				visit(field.Type())
			}
		case *types.Interface:
			for method := range t.ExplicitMethods() {
				visit(method.Type())
			}
			for embedded := range t.EmbeddedTypes() {
				visit(embedded)
			}
		case *types.Signature:
			visit(t.Params())
			visit(t.Results())
		case *types.Tuple:
			for variable := range t.Variables() {
				visit(variable.Type())
			}
		case *types.Union:
			for term := range t.Terms() {
				visit(term.Type())
			}
		}
	}
	visit(t)
	return name.String()
}

func compareMethods(a, b boundMethod) int {
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Signature, b.Signature), compareSources(a.Source, b.Source))
}

func compareSources(a, b register.Source) int {
	return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Function, b.Function),
		cmp.Compare(a.Origin.Path, b.Origin.Path), cmp.Compare(a.Origin.Line, b.Origin.Line), cmp.Compare(a.Origin.Column, b.Origin.Column))
}
