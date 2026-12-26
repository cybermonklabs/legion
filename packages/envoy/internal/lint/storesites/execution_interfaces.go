package storesites

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

type executionInterfaceMethod struct {
	ID        string
	Signature string
	Source    register.Source
}

type executionImplementation struct {
	SourceType string
	TargetType string
	Methods    []executionInterfaceMethod
}

type executionInterfaceCache struct {
	relations []executionImplementation
	resolved  map[register.Source][]register.Source
}

func (f *finder) executionMethodSources() []register.Source {
	var sources []register.Source
	for method := range f.decls {
		if method.Signature().Recv() == nil {
			continue
		}
		if source, ok := f.executionMethodSource(method, nil); ok {
			sources = append(sources, source)
		}
	}
	slices.SortFunc(sources, executionInterfaceSourceCompare)
	return slices.Compact(sources)
}

func (f *finder) executionMethodSource(method *types.Func, definitions map[register.Source]register.Source) (register.Source, bool) {
	method = method.Origin()
	if method.Pkg() == nil {
		return register.Source{}, false
	}
	source := register.Source{Package: method.Pkg().Path(), Function: callableName(method)}
	if !report.InModule(source.Package) {
		_, native := f.methods[method.FullName()]
		return source, native
	}
	if receiver := method.Signature().Recv(); receiver != nil {
		if _, abstract := receiver.Type().Underlying().(*types.Interface); abstract {
			return register.Source{}, false
		}
	}
	if method.Pkg() != f.pass.Pkg {
		definition, ok := definitions[source]
		return definition, ok && executionInterfaceDefinition(definition)
	}
	at, ok := report.SiteOf(f.pass, method.Pos())
	if !ok {
		return register.Source{}, false
	}
	source.Origin = register.Origin{Path: at.Path, Line: at.Line, Column: at.Column}
	return source, executionInterfaceDefinition(source)
}

func (f *finder) executionInterfaceUses(files []*ast.File, closure map[string]Package) []executionImplementation {
	definitions := map[register.Source]register.Source{}
	paths := make([]string, 0, len(closure))
	for path := range closure {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	cache := &executionInterfaceCache{}
	for _, path := range paths {
		pkg := closure[path]
		cache.relations = append(cache.relations, pkg.Implementations...)
		for _, source := range pkg.ExecutionMethods {
			key := source
			key.Origin = register.Origin{}
			definitions[key] = source
		}
	}
	seen := map[[2]types.Type]bool{}
	catalogued := map[types.Type]bool{}
	var own []executionImplementation
	addBinding := func(source, target types.Type) {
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
		relation := executionImplementation{SourceType: executionInterfaceType(source), TargetType: executionInterfaceType(target)}
		for method := range iface.Methods() {
			if method.Pkg() != nil {
				relation.Methods = append(relation.Methods, executionInterfaceMethod{
					ID: method.Id(), Signature: executionInterfaceSignature(method.Signature()),
					Source: register.Source{Package: method.Pkg().Path(), Function: callableName(method.Origin())},
				})
			}
		}
		executionInterfaceSortMethods(relation.Methods)
		own = append(own, relation)
		if !catalogued[source] {
			catalogued[source] = true
			catalog := f.executionInterfaceCatalog(source, definitions)
			_, abstract := source.Underlying().(*types.Interface)
			if !abstract || slices.ContainsFunc(catalog.Methods, func(method executionInterfaceMethod) bool {
				return method.Source.Package != ""
			}) {
				own = append(own, catalog)
			}
		}
	}
	uses := interfaceUses{info: f.pass.TypesInfo, bind: addBinding}
	for _, file := range files {
		ast.Walk(uses, file)
		ast.Inspect(file, func(node ast.Node) bool {
			if assertion, ok := node.(*ast.TypeAssertExpr); ok && assertion.Type != nil {
				addBinding(f.pass.TypesInfo.TypeOf(assertion.X), f.pass.TypesInfo.TypeOf(assertion.Type))
			}
			return true
		})
	}
	slices.SortFunc(own, func(a, b executionImplementation) int {
		return cmp.Or(cmp.Compare(a.SourceType, b.SourceType), cmp.Compare(a.TargetType, b.TargetType),
			slices.CompareFunc(a.Methods, b.Methods, executionInterfaceMethodCompare))
	})
	own = slices.CompactFunc(own, func(a, b executionImplementation) bool {
		return a.SourceType == b.SourceType && a.TargetType == b.TargetType && slices.Equal(a.Methods, b.Methods)
	})
	cache.relations = append(cache.relations, own...)
	f.executionInterfaces = cache
	return own
}

func (f *finder) executionInterfaceCatalog(t types.Type, definitions map[register.Source]register.Source) executionImplementation {
	catalog := executionImplementation{SourceType: executionInterfaceType(t)}
	set := types.NewMethodSet(t)
	for index := range set.Len() {
		method := set.At(index).Obj().(*types.Func)
		source, ok := f.executionMethodSource(method, definitions)
		if !ok {
			source = register.Source{}
		}
		catalog.Methods = append(catalog.Methods, executionInterfaceMethod{
			ID: method.Id(), Signature: executionInterfaceSignature(method.Signature()), Source: source,
		})
	}
	executionInterfaceSortMethods(catalog.Methods)
	return catalog
}

func (f *finder) executionImplementations(method *types.Func) []register.Source {
	if method == nil || method.Pkg() == nil || f.executionInterfaces == nil {
		return nil
	}
	cache := f.executionInterfaces
	if cache.resolved == nil {
		cache.resolved = executionInterfaceImplementations(cache.relations)
	}
	key := register.Source{Package: method.Pkg().Path(), Function: callableName(method.Origin())}
	return cache.resolved[key]
}

func executionInterfaceImplementations(relations []executionImplementation) map[register.Source][]register.Source {
	catalogs := map[string]map[string]executionInterfaceMethod{}
	for _, relation := range relations {
		if relation.TargetType != "" {
			continue
		}
		methods := catalogs[relation.SourceType]
		if methods == nil {
			methods = map[string]executionInterfaceMethod{}
			catalogs[relation.SourceType] = methods
		}
		for _, method := range relation.Methods {
			held, ok := methods[method.ID]
			if !ok || held.Source.Package == "" || method.Source.Package != "" && executionInterfaceSourceCompare(method.Source, held.Source) < 0 {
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
		for _, relation := range relations {
			if relation.TargetType == "" {
				continue
			}
			for concrete := range flow[relation.SourceType] {
				methods := catalogs[concrete]
				compatible := true
				for _, method := range relation.Methods {
					if concreteMethod, ok := methods[method.ID]; !ok || concreteMethod.Signature != method.Signature {
						compatible = false
						break
					}
				}
				if !compatible || flow[relation.TargetType][concrete] {
					continue
				}
				if flow[relation.TargetType] == nil {
					flow[relation.TargetType] = map[string]bool{}
				}
				flow[relation.TargetType][concrete] = true
				changed = true
			}
		}
	}
	resolved := map[register.Source][]register.Source{}
	for _, relation := range relations {
		if relation.TargetType == "" {
			continue
		}
		for concrete := range flow[relation.TargetType] {
			methods := catalogs[concrete]
			for _, method := range relation.Methods {
				source := methods[method.ID].Source
				if source.Package == "" || report.InModule(source.Package) && !executionInterfaceDefinition(source) {
					continue
				}
				resolved[method.Source] = append(resolved[method.Source], source)
			}
		}
	}
	for method, sources := range resolved {
		slices.SortFunc(sources, executionInterfaceSourceCompare)
		resolved[method] = slices.Compact(sources)
	}
	return resolved
}

func executionInterfaceSignature(signature *types.Signature) string {
	unnamed := func(tuple *types.Tuple) *types.Tuple {
		variables := make([]*types.Var, tuple.Len())
		for index := range tuple.Len() {
			variables[index] = types.NewVar(token.NoPos, nil, "", types.Unalias(tuple.At(index).Type()))
		}
		return types.NewTuple(variables...)
	}
	return executionInterfaceType(types.NewSignatureType(nil, nil, nil,
		unnamed(signature.Params()), unnamed(signature.Results()), signature.Variadic()))
}

func executionInterfaceType(t types.Type) string {
	return types.TypeString(types.Unalias(t), func(pkg *types.Package) string { return pkg.Path() })
}

func executionInterfaceDefinition(source register.Source) bool {
	return source.Package != "" && source.Function != "" && source.Origin.Path != "" &&
		filepath.IsLocal(filepath.FromSlash(source.Origin.Path)) && source.Origin.Line > 0 && source.Origin.Column > 0
}

func executionInterfaceSortMethods(methods []executionInterfaceMethod) {
	slices.SortFunc(methods, executionInterfaceMethodCompare)
}

func executionInterfaceMethodCompare(a, b executionInterfaceMethod) int {
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Signature, b.Signature), executionInterfaceSourceCompare(a.Source, b.Source))
}

func executionInterfaceSourceCompare(a, b register.Source) int {
	return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Function, b.Function),
		cmp.Compare(a.Origin.Path, b.Origin.Path), cmp.Compare(a.Origin.Line, b.Origin.Line), cmp.Compare(a.Origin.Column, b.Origin.Column))
}
