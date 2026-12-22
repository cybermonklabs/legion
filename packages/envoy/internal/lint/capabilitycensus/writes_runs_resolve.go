package capabilitycensus

import (
	"go/token"
	"go/types"
	"reflect"
	"slices"
)

// runLists is each list of methods a call or a statement runs: methodsRun's, statementRuns and
// argumentRuns.
func runLists() [][]runMethod {
	lists := [][]runMethod{statementRuns, argumentRuns}
	for _, entry := range methodsRun {
		lists = append(lists, entry.runs)
	}
	return lists
}

// resolveRuns is the interface of each method of runLists that names one, as the pass's packages
// hold the types it is made of (runInterface), and the fault of each the census is built with no
// such method of (compiledFault): a misspelt entry would run its method on no value, so it reports
// in every pass, as a stale entry of the census table does. A package of an interface is one the
// package whose calls run the method names in its own API, so the pass loads it wherever such a
// call is made; one it does not load, or loads in another build that declares no such interface,
// as a test tree's stub does, the walk cannot type, so it runs that method by its name.
func (c *checker) resolveRuns() (map[runMethod]types.Type, []finding) {
	through, faults := resolveRuns(c.typesPackage, runLists()...)
	var findings []finding
	for _, fault := range faults {
		findings = append(findings, finding{check: checkWrites, subject: "methodsRun", message: fault})
	}
	return through, findings
}

// resolveRuns is the interface of each method of lists that names one (runInterface), its package
// read by lookup, which answers nil for one the pass does not load, none where lookup's package
// declares no such interface, and the fault of each the census is built with no such method of,
// sorted.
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

// compiledFault is the fault of method where its runSpec holds no method of that name as the
// census is built with it: an interface without it, a type without the method it stands for, a
// signature that is no func type of the language's own types, or no type at all; "" where it holds
// one.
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

// reflectSignature is t, a func type of no name, as go/types writes it, of the predeclared types,
// func types and slices, pointers and maps of them; nil for one of any other type.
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

// reflectType is t as go/types writes it, for a predeclared type or a func type, slice, pointer or
// map of the types it writes; nil for any other.
func reflectType(t reflect.Type) types.Type {
	if t.Name() != "" {
		if declared, ok := types.Universe.Lookup(t.Name()).(*types.TypeName); ok && t.PkgPath() == "" {
			return declared.Type()
		}
		return nil
	}
	switch t.Kind() {
	case reflect.Func:
		if sig := reflectSignature(t); sig != nil {
			return sig
		}
	case reflect.Slice:
		if elem := reflectType(t.Elem()); elem != nil {
			return types.NewSlice(elem)
		}
	case reflect.Pointer:
		if elem := reflectType(t.Elem()); elem != nil {
			return types.NewPointer(elem)
		}
	case reflect.Map:
		if key, elem := reflectType(t.Key()), reflectType(t.Elem()); key != nil && elem != nil {
			return types.NewMap(key, elem)
		}
	}
	return nil
}

// runInterface is the interface method runs through, as pkg, its runSpec's package, declares it: a
// named interface that holds method's name, or an interface of method's name alone with the
// signature of the runSpec's method of its type; nil where pkg declares neither.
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
