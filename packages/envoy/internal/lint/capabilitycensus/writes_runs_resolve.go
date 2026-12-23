package capabilitycensus

import (
	"go/token"
	"go/types"
	"reflect"
	"slices"
)

func runLists() [][]runMethod {
	lists := [][]runMethod{statementRuns, argumentRuns}
	for _, entry := range methodsRun {
		lists = append(lists, entry.runs)
	}
	return lists
}

func (c *checker) resolveRuns() (map[runMethod]types.Type, []finding) {
	through, faults := resolveRuns(c.typesPackage, runLists()...)
	var findings []finding
	for _, fault := range faults {
		findings = append(findings, finding{check: checkWrites, subject: "methodsRun", message: fault})
	}
	return through, findings
}

func resolveRuns(lookup func(path string) *types.Package, lists ...[]runMethod) (map[runMethod]types.Type, []string) {
	through := map[runMethod]types.Type{}
	packages := map[string]*types.Package{}
	var faults []string
	for _, list := range lists {
		for _, method := range list {
			if _, done := through[method]; done || method.in == (runSpec{}) {
				continue
			}
			through[method] = nil
			if fault := compiledFault(method); fault != "" {
				faults = append(faults, fault)
				continue
			}
			if method.in.shape() {
				through[method] = types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, method.name, reflectSignature(method.in.t))}, nil).Complete()
				continue
			}
			pkg, read := packages[method.in.path()]
			if !read {
				pkg = lookup(method.in.path())
				packages[method.in.path()] = pkg
			}
			if pkg == nil {
				continue
			}
			through[method] = runInterface(pkg, method)
		}
	}
	slices.Sort(faults)
	return through, slices.Compact(faults)
}

func compiledFault(method runMethod) string {
	spec := method.in
	switch {
	case spec.t == nil:
		return "it runs " + method.name + " through no type, so the census cannot tell what it runs it through: build the entry with through, asserted, alone or shaped"
	case spec.shape():
		if reflectSignature(spec.t) == nil {
			return "it runs " + method.name + " through " + spec.String() + ", a signature of types the census cannot rebuild: give it of the language's own types"
		}
	case spec.method != "":
		if _, held := reflect.PointerTo(spec.t).MethodByName(spec.method); !held {
			return "it runs " + method.name + " through " + spec.String() + ", which names no method of " + spec.path() + "." + spec.typ() + ": name the method it stands for"
		}
	case spec.t.Kind() != reflect.Interface:
		return "it runs " + method.name + " through " + spec.String() + ", which is no interface: name the interface the call tests its values against"
	default:
		if _, held := spec.t.MethodByName(method.name); !held {
			return "it runs " + method.name + " through " + spec.String() + ", which declares no such method: name a method the interface declares"
		}
	}
	return ""
}

func reflectSignature(t reflect.Type) *types.Signature {
	var params, results []*types.Var
	for index := range t.NumIn() {
		param := reflectType(t.In(index))
		if param == nil {
			return nil
		}
		params = append(params, types.NewParam(token.NoPos, nil, "", param))
	}
	for index := range t.NumOut() {
		result := reflectType(t.Out(index))
		if result == nil {
			return nil
		}
		results = append(results, types.NewParam(token.NoPos, nil, "", result))
	}
	return types.NewSignatureType(nil, nil, nil, types.NewTuple(params...), types.NewTuple(results...), t.IsVariadic())
}

func reflectType(t reflect.Type) types.Type {
	if t.Name() != "" {
		if declared, ok := types.Universe.Lookup(t.Name()).(*types.TypeName); ok && t.PkgPath() == "" {
			return declared.Type()
		}
		return nil
	}
	if t.Kind() == reflect.Func {
		if sig := reflectSignature(t); sig != nil {
			return sig
		}
	}
	return nil
}

func runInterface(pkg *types.Package, method runMethod) types.Type {
	declared, ok := pkg.Scope().Lookup(method.in.typ()).(*types.TypeName)
	if !ok {
		return nil
	}
	if method.in.method == "" {
		if !types.IsInterface(declared.Type()) {
			return nil
		}
		if held, _, _ := types.LookupFieldOrMethod(declared.Type(), false, pkg, method.name); held == nil {
			return nil
		}
		return declared.Type()
	}
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, method.in.method)
	fn, ok := object.(*types.Func)
	if !ok {
		return nil
	}
	sig := fn.Signature()
	alone := types.NewFunc(token.NoPos, nil, method.name, types.NewSignatureType(nil, nil, nil, sig.Params(), sig.Results(), sig.Variadic()))
	return types.NewInterfaceType([]*types.Func{alone}, nil).Complete()
}
