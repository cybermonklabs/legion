package kvwatchtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// LocalResult is one call of a copy's local results (kvwatch.Copy's Put, Apply, Evict and
// FenceFor) in a package's production source: the file it is in, the declaration it is in, named
// Type.method for a method and by its name for a function, and the method it calls.
type LocalResult struct {
	File     string
	Function string
	Method   string
}

func (c LocalResult) String() string { return c.File + " " + c.Function + " " + c.Method }

// localResultMethods are the methods of a copy that take a result of the listener's own KV call,
// or read the fence one is held to (kvwatch.Copy.Put, Apply, Evict, FenceFor).
var localResultMethods = []string{"Put", "Apply", "Evict", "FenceFor"}

// LocalResultRow is a package's row for one call of a copy's local results: whether the call can
// carry a result for a key the copy holds no entry for, and, where it can, Proof, the forced-order
// test that a result at or below the revision the copy is complete through changes nothing and
// that the call answers as it did before the rule: a test of the package's own, or one of
// internal/kvwatch's (PutProof, ApplyProof, EvictProof).
type LocalResultRow struct {
	Call    LocalResult
	Carries bool
	Proof   string
}

// The proofs of internal/kvwatch's a row may name, each a test there that a result of one method
// of a copy (Put, Apply, Evict) at or below the revision the copy is complete through, for a key
// the copy holds no entry for, changes nothing. internal/kvwatch's own test holds each to a
// top-level test of that package (RequireKVWatchProofs), so a renamed test fails there.
const (
	PutProof   = "kvwatch.TestAPutBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
	ApplyProof = "kvwatch.TestAnApplyBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
	EvictProof = "kvwatch.TestAnEvictBelowTheCompleteThroughRevisionForAForgottenKeySetsNoFence"
)

// kvwatchProofs is every proof of internal/kvwatch's a row may name.
var kvwatchProofs = []string{PutProof, ApplyProof, EvictProof}

// RequireLocalResultRows fails the test unless rows name every call of a copy's local results in
// the package importPath (localResults, with holders), and no other, and each row that carries a
// result names its proof: a test of the package's own existing in its test files, or one of
// internal/kvwatch's proofs (kvwatchProofs). A proof named kvwatch.<name> that is none of those
// fails whether its row carries a result or not.
func RequireLocalResultRows(t testing.TB, importPath string, rows []LocalResultRow, holders ...reflect.Type) {
	t.Helper()
	listed := make([]LocalResult, 0, len(rows))
	for _, row := range rows {
		listed = append(listed, row.Call)
	}
	slices.SortFunc(listed, func(a, b LocalResult) int { return strings.Compare(a.String(), b.String()) })
	if found := localResults(t, importPath, holders...); !slices.Equal(found, listed) {
		t.Errorf("the calls of a copy's local results in %s are\n%v\nand the rows name\n%v\n"+
			"give each call a row that says whether it can carry a result for a key the copy holds no entry for, and its proof; take out a row whose call is gone",
			importPath, found, listed)
	}
	tests := testFunctions(t)
	for _, row := range rows {
		switch {
		case row.Carries && row.Proof == "":
			t.Errorf("%v carries a result for a key the copy may hold no entry for, and its row names no proof", row.Call)
		case strings.HasPrefix(row.Proof, "kvwatch.") && !slices.Contains(kvwatchProofs, row.Proof):
			t.Errorf("%v names its proof %s, which is none of internal/kvwatch's proofs %v", row.Call, row.Proof, kvwatchProofs)
		case row.Carries && !strings.HasPrefix(row.Proof, "kvwatch.") && !tests[row.Proof]:
			t.Errorf("%v names its proof %s, which is no test of %s", row.Call, row.Proof, importPath)
		}
	}
}

// RequireKVWatchProofs fails the test unless each proof of internal/kvwatch's a row may name
// (kvwatchProofs) is a top-level function of the Go test files of the test's directory, which is
// internal/kvwatch's: that package's own test calls it.
func RequireKVWatchProofs(t testing.TB) {
	t.Helper()
	tests := testFunctions(t)
	for _, proof := range kvwatchProofs {
		if name := strings.TrimPrefix(proof, "kvwatch."); !tests[name] {
			t.Errorf("the proof %s names %s, which is no top-level test of internal/kvwatch; rename the proof with its test", proof, name)
		}
	}
}

// testFunctions is the name of every top-level function the Go test files of the test's directory
// declare.
func testFunctions(t testing.TB) map[string]bool {
	t.Helper()
	names, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("list the package's test files: %v", err)
	}
	declared := map[string]bool{}
	positions := token.NewFileSet()
	for _, name := range names {
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Recv == nil {
				declared[function.Name.Name] = true
			}
		}
	}
	return declared
}

// localResults is every call of a copy's local results in the production Go files of the test's
// directory, the package importPath, sorted, each listed once. A call counts when the type checker
// resolves it to a method of kvwatch.Copy, or of a type holders names (a pointer to a named type,
// kvchunk.Chunks say), through whatever expression holds the receiver: a field, a parameter, a
// local copy of either. A call of the same name on another type, a sync.Pool's Put or a
// bus.KeyValue write, is none. It type-checks the package's own source with every import an empty
// stub but kvwatch and the packages of holders, whose stubs declare each type with the methods
// reflect reads from the real one, so it needs nothing built for the package's imports.
func localResults(t testing.TB, importPath string, holders ...reflect.Type) []LocalResult {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the package's Go files: %v", err)
	}
	positions := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("found no production Go file of %s in the test's directory", importPath)
	}
	stubs := stubImports{}
	targets := map[*types.TypeName]bool{}
	for _, holder := range append([]reflect.Type{reflect.TypeFor[*kvwatch.Copy[struct{}]]()}, holders...) {
		targets[stubs.declare(t, holder)] = true
	}
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := types.Config{Importer: stubs, Error: func(error) {}}
	_, _ = config.Check(importPath, positions, files, info)
	var calls []LocalResult
	for _, file := range files {
		name := filepath.Base(positions.Position(file.Pos()).Filename)
		for _, decl := range file.Decls {
			function := declarationName(decl)
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok || !slices.Contains(localResultMethods, selector.Sel.Name) {
					return true
				}
				selection := info.Selections[selector]
				if selection == nil || selection.Kind() != types.MethodVal || !targets[namedOrigin(selection.Recv())] {
					return true
				}
				calls = append(calls, LocalResult{File: name, Function: function, Method: selector.Sel.Name})
				return true
			})
		}
	}
	slices.SortFunc(calls, func(a, b LocalResult) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(calls)
}

// namedOrigin is the declared type a receiver of type typ, or a pointer to it, instantiates, and
// nil for any other type.
func namedOrigin(typ types.Type) *types.TypeName {
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	named, ok := typ.(*types.Named)
	if !ok {
		return nil
	}
	return named.Origin().Obj()
}

// declarationName names decl as localResults reports a call's site: Type.method for a method, its
// name for a function, and "a package-level declaration" for any other.
func declarationName(decl ast.Decl) string {
	function, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "a package-level declaration"
	}
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	return types.ExprString(receiver) + "." + function.Name.Name
}

// stubImports imports each package as an empty one but those it holds, so localResults
// type-checks a package's own source with nothing built for its imports.
type stubImports map[string]*types.Package

func (s stubImports) Import(importPath string) (*types.Package, error) {
	stub, ok := s[importPath]
	if !ok {
		stub = types.NewPackage(importPath, path.Base(importPath))
		s[importPath] = stub
	}
	stub.MarkComplete()
	return stub, nil
}

// declare checks a small source declaration so generic receivers have ordinary Go type
// parameters. Reflection supplies the real method names; NewCopy and Rows retain their generic
// relationship so a locally constructed or aliased copy is resolved as well as a struct field.
func (s stubImports) declare(t testing.TB, holder reflect.Type) *types.TypeName {
	t.Helper()
	if holder.Kind() != reflect.Pointer || holder.Elem().Name() == "" {
		t.Fatalf("%v is not a pointer to a named type", holder)
	}
	elem := holder.Elem()
	name, arguments, generic := strings.Cut(elem.Name(), "[")
	var source strings.Builder
	fmt.Fprintf(&source, "package %s\n", path.Base(elem.PkgPath()))
	receiver := name
	if generic {
		var parameters, names []string
		for index := 0; index <= strings.Count(arguments, ","); index++ {
			parameter := fmt.Sprintf("T%d", index)
			parameters = append(parameters, parameter+" any")
			names = append(names, parameter)
		}
		fmt.Fprintf(&source, "type %s[%s] struct{}\n", name, strings.Join(parameters, ","))
		receiver += "[" + strings.Join(names, ",") + "]"
	} else {
		fmt.Fprintf(&source, "type %s struct{}\n", name)
	}
	if elem.PkgPath() == "github.com/sjawhar/envoy/internal/kvwatch" && name == "Copy" {
		source.WriteString(`type Entry struct{}
type Read struct{}
type Watcher struct{}
type Rows[V any] struct {
	Decode func(Entry) (V, bool, error)
	Stored func(string, V)
	Removed func(string, V)
}
func NewCopy[V any](Rows[V]) Copy[V] { return Copy[V]{} }
`)
	}
	for index := range holder.NumMethod() {
		method := holder.Method(index).Name
		result := ""
		if name == "Copy" && generic {
			switch method {
			case "All":
				result = "func(func(string, T0) bool)"
			case "Get":
				result = "(T0, bool)"
			case "Len", "FenceLen", "Put", "Evict":
				result = "int"
			case "FenceFor":
				result = "uint64"
			case "Apply":
				result = "(int, error)"
			}
		}
		fmt.Fprintf(&source, "func (c *%s) %s(...any) %s { panic(\"type-checking stub\") }\n", receiver, method, result)
	}
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "copy-stub.go", source.String(), 0)
	if err != nil {
		t.Fatalf("parse the receiver stub for %v: %v", holder, err)
	}
	config := types.Config{}
	pkg, err := config.Check(elem.PkgPath(), positions, []*ast.File{file}, nil)
	if err != nil {
		t.Fatalf("check the receiver stub for %v: %v", holder, err)
	}
	s[elem.PkgPath()] = pkg
	return pkg.Scope().Lookup(name).(*types.TypeName)
}
