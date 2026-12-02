// Package historytypes holds the rule that each History of package internal/dispatch/specgraph is
// an input type: each exported type a non-test file of specgraph declares that is no interface and
// implements History (internal/dispatch/specgraph/history.go), by value or by pointer, is named
// in libraryInputTypes, the list of internal/dispatch/specgraph/members_test.go.
//
// The marks of an input type's members (members.go) are checked by the tests over each type
// libraryInputTypes names and each type those types hold. A type of the package that implements
// History is reached through an interface, which no walk of the types enters, so the list names
// each one: a History the list does not name is an input whose members no test checks. A caller
// gives only an exported type, so an unexported one is no input; a type of a caller that
// implements History is the caller's.
//
// The rule reads the package as its non-test files declare it: a type a test file declares, or a
// method a test file declares that would make a type implement History, is not read. A name of
// the list is the name reflect gives its type (Type.Name): a defined type's own name, and none for
// a pointer, a slice or another type with no name. The list is a test file's, so the rule is judged
// in the pass of package specgraph whose files hold its test files; the package's plain pass
// reports nothing. It reports each History the list does not name, and a package where no type
// implements History, since the rule then reads none.
package historytypes

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each exported History of specgraph that libraryInputTypes does not name, and a
// package with no History.
var Analyzer = &analysis.Analyzer{
	Name: "historytypes",
	Doc:  "reports an exported non-interface type of internal/dispatch/specgraph that implements History and that libraryInputTypes does not name, and a package where no such type implements History",
	Run:  run,
}

const (
	// specgraphPackage is the package whose source and test files the rule reads.
	specgraphPackage = "github.com/sjawhar/envoy/internal/dispatch/specgraph"
	// history is the interface whose implementations the rule reads.
	history = "History"
	// census is the test files' list of the input types.
	census = "libraryInputTypes"
	// reflectPackage is the package whose TypeFor and TypeOf a census entry is built with.
	reflectPackage = "reflect"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != specgraphPackage {
		return nil, nil
	}
	isTest := func(pos token.Pos) bool {
		return strings.HasSuffix(pass.Fset.File(pos).Name(), "_test.go")
	}
	if !slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return isTest(file.Pos()) }) {
		return nil, nil
	}
	historyName, _ := pass.Pkg.Scope().Lookup(history).(*types.TypeName)
	if historyName == nil || isTest(historyName.Pos()) || !types.IsInterface(historyName.Type()) {
		report.Absence(pass, token.NoPos, "package specgraph declares no interface %s in a non-test file, so the rule reads no history", history)
		return nil, nil
	}
	historyInterface := historyName.Type().Underlying().(*types.Interface)
	named, ok := censusNames(pass)
	if !ok {
		return nil, nil
	}
	// implements is whether a value of t has the methods of History, each declared in a non-test
	// file, as the package's non-test files alone would make it.
	implements := func(t types.Type) bool {
		if !types.Implements(t, historyInterface) {
			return false
		}
		for method := range historyInterface.Methods() {
			object, _, _ := types.LookupFieldOrMethod(t, true, pass.Pkg, method.Name())
			if object == nil || isTest(object.Pos()) {
				return false
			}
		}
		return true
	}
	found := 0
	for _, name := range pass.Pkg.Scope().Names() {
		typeName, ok := pass.Pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok || isTest(typeName.Pos()) || !typeName.Exported() || types.IsInterface(typeName.Type()) {
			continue
		}
		if !implements(typeName.Type()) && !implements(types.NewPointer(typeName.Type())) {
			continue
		}
		found++
		if !slices.Contains(named, name) {
			report.Reportf(pass, typeName.Pos(), "%s implements %s, and %s does not name it, so no test checks the marks of its members", name, history, census)
		}
	}
	if found == 0 {
		report.Absence(pass, historyName.Pos(), "no exported type of the package implements %s, so the rule reads none", history)
	}
	return nil, nil
}

// censusNames is the name of each type libraryInputTypes holds, as reflect names it: each entry is
// reflect.TypeFor[T]() or reflect.TypeOf(v) of a value whose type is no interface. An entry in
// another form is reported where it is, never passed over; ok is false when no file of the pass
// declares the list, or it is no composite literal, either reported.
func censusNames(pass *analysis.Pass) (names []string, ok bool) {
	variable, _ := pass.Pkg.Scope().Lookup(census).(*types.Var)
	var value ast.Expr
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				valueSpec, isValue := spec.(*ast.ValueSpec)
				if !isValue || len(valueSpec.Names) != len(valueSpec.Values) {
					continue
				}
				for index, declared := range valueSpec.Names {
					if variable != nil && pass.TypesInfo.Defs[declared] == variable {
						value = valueSpec.Values[index]
					}
				}
			}
		}
	}
	if value == nil {
		report.Absence(pass, token.NoPos, "no file of package specgraph declares %s with a value, so nothing names the input types a History must be among", census)
		return nil, false
	}
	literal, isLiteral := value.(*ast.CompositeLit)
	if !isLiteral {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the types it names", census)
		return nil, false
	}
	for _, element := range literal.Elts {
		t := entryType(pass, element)
		if t == nil {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as reflect.TypeFor[T]() or reflect.TypeOf of a value of a type that is no interface", census)
			continue
		}
		names = append(names, reflectName(t))
	}
	return names, true
}

// entryType is the type an entry of the list is the reflect.Type of, or nil for an entry the rule
// cannot read.
func entryType(pass *analysis.Pass, element ast.Expr) types.Type {
	call, ok := element.(*ast.CallExpr)
	if !ok {
		return nil
	}
	function := call.Fun
	var typeArguments []ast.Expr
	switch indexed := function.(type) {
	case *ast.IndexExpr:
		function, typeArguments = indexed.X, []ast.Expr{indexed.Index}
	case *ast.IndexListExpr:
		function, typeArguments = indexed.X, indexed.Indices
	}
	selector, ok := function.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	object, ok := pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	if !ok || object.Pkg() == nil || object.Pkg().Path() != reflectPackage {
		return nil
	}
	switch {
	case object.Name() == "TypeFor" && len(typeArguments) == 1 && len(call.Args) == 0:
		return pass.TypesInfo.Types[typeArguments[0]].Type
	case object.Name() == "TypeOf" && typeArguments == nil && len(call.Args) == 1:
		t := pass.TypesInfo.Types[call.Args[0]].Type
		if t == nil || types.IsInterface(t) {
			return nil
		}
		return t
	}
	return nil
}

// reflectName is the name reflect gives a value of type t (reflect.Type.Name): a defined type's
// own name, a basic type's, and none for any other type, an instance of a generic type among them,
// whose name reflect writes with its type arguments.
func reflectName(t types.Type) string {
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		if t.TypeArgs().Len() > 0 {
			return ""
		}
		return t.Obj().Name()
	case *types.Basic:
		return t.Name()
	}
	return ""
}
