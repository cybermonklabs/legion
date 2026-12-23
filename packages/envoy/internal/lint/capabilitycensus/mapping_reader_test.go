package capabilitycensus

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const composedGoingBindings = `package goingtools
import "slices"
type Route struct { Method, Pattern string; BodyArguments map[string]string }
type fieldWrite struct { routes []Route }
func WritesV2() map[string][]Route { return writeRoutesV2 }
func legacyWritesV2(table map[string][]Route) map[string][]Route {
	for name, write := range fieldWrites {
		if !slices.ContainsFunc(write.routes, func(row Route) bool { return len(row.BodyArguments) != 0 }) {
			table[name] = write.routes
		}
	}
	return table
}
var writeRoutesV2 = legacyWritesV2(map[string][]Route{
	"base": {{Method: "POST", Pattern: "/api/v2/base"}},
	"replace": {{Method: "POST", Pattern: "/api/v2/old"}},
	"absent": nil,
})
var fieldWrites = map[string]fieldWrite{
	"replace": {routes: []Route{{Method: "PATCH", Pattern: "/api/v2/replaced"}}},
	"admitted": {routes: []Route{{Method: "GET", Pattern: "/api/v2/admitted", BodyArguments: map[string]string{}}}},
	"blocked": {routes: []Route{
		{Method: "POST", Pattern: "/api/v2/blocked"},
		{Method: "PATCH", Pattern: "/api/v2/blocked", BodyArguments: map[string]string{"from": "to"}},
	}},
}
`

func TestGoingBindingsComposeOnlyAdmittedFieldWrites(t *testing.T) {
	pass := goingMappingPass(t, composedGoingBindings)
	bindings, faults := routes.ReadGoingBindings(pass)
	if len(faults) != 0 {
		t.Fatalf("reading composed mappings: %v", faults)
	}
	got := map[string]string{}
	for _, binding := range bindings {
		got[binding.Tool] = binding.Route
	}
	want := map[string]string{"base": "POST /api/v2/base", "replace": "PATCH /api/v2/replaced", "admitted": "GET /api/v2/admitted"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bindings = %v, want %v", got, want)
	}
}

func TestGoingBindingsFailClosedOnUnreadComposition(t *testing.T) {
	for _, test := range []struct{ name, old, replacement string }{
		{"different return", "return writeRoutesV2", "return nil"},
		{"different filter", "!= 0", "== 0"},
		{"different overlay", "table[name] = write.routes", "table[name] = nil"},
		{"unread producer", "var fieldWrites = map[string]fieldWrite{", "func makeFields() map[string]fieldWrite { return map[string]fieldWrite{} }; var fieldWrites = makeFields(); var unused = map[string]fieldWrite{"},
		{"unread arguments", "BodyArguments: map[string]string{}", "BodyArguments: unknownArguments()"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(composedGoingBindings, test.old, test.replacement, 1)
			source += "\nfunc unknownArguments() map[string]string { return nil }\n"
			_, faults := routes.ReadGoingBindings(goingMappingPass(t, source))
			if len(faults) == 0 {
				t.Fatal("unread mapping composition returned no fault")
			}
		})
	}
}

func TestGoingBindingsReadDirectExtractedLiteral(t *testing.T) {
	pass := goingMappingPass(t, `package goingtools
	type Route struct { Method, Pattern string }
	func WritesV2() map[string][]Route { return writeRoutesV2 }
	var writeRoutesV2 = map[string][]Route{"one": {{Method: "PUT", Pattern: "/api/v2/one"}}}
	`)
	bindings, faults := routes.ReadGoingBindings(pass)
	if len(faults) != 0 || len(bindings) != 1 || bindings[0].Route != "PUT /api/v2/one" {
		t.Fatalf("bindings = %v, faults = %v", bindings, faults)
	}
}

func TestGoingBindingsReportMissingRegistry(t *testing.T) {
	_, faults := routes.ReadGoingBindings(goingMappingPass(t, "package goingtools"))
	if len(faults) == 0 {
		t.Fatal("missing mappings returned no fault")
	}
}

func TestGoingBindingsDriveServedWalkRoots(t *testing.T) {
	table := goingMappingTable(t, composedGoingBindings)
	if table.BoundUnread || len(table.Bound) != 3 {
		t.Fatalf("catalogue fact has bindings %v, unread %t; want all 3 composed rows", table.Bound, table.BoundUnread)
	}
	table.Declarations = []routes.Declaration{
		{Method: "GET", Pattern: "/api/v2/admitted", Handler: "(*" + apiPath + ".server).admitted"},
		{Method: "GET", Pattern: "/api/v2/unbound", Handler: "(*" + apiPath + ".server).unbound"},
		{Method: "POST", Pattern: "/api/v2/base", Handler: "(*" + apiPath + ".server).base"},
	}
	result := &program.Result{Summary: &program.Summary{Packages: []*program.Package{{
		Path: apiPath, Name: "api", Functions: []program.Function{
			{Name: "server.admitted"}, {Name: "server.unbound"}, {Name: "server.base"}, {Name: "server.unwalked"},
		},
	}}}}
	prog := result.Program()
	var got []string
	for _, fn := range walkRoots(prog, table) {
		got = append(got, fn.Name)
	}
	if want := []string{"api.server.admitted", "api.server.base"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("walk roots = %v, want %v", got, want)
	}
	table = goingMappingTable(t, strings.Replace(composedGoingBindings, "!= 0", "== 0", 1))
	if roots := walkRoots(prog, table); len(roots) != 4 {
		t.Fatalf("unread catalogue discovers %d walk roots, want all 4 API functions", len(roots))
	}
}

func goingMappingTable(t *testing.T, source string) *routes.Table {
	t.Helper()
	going := goingMappingPass(t, source)
	var fact analysis.Fact
	going.ExportPackageFact = func(exported analysis.Fact) { fact = exported }
	if _, err := routes.Analyzer.Run(going); err != nil {
		t.Fatal(err)
	}
	api := goingMappingPass(t, "package api")
	api.Pkg = types.NewPackage(apiPath, "api")
	api.Pkg.SetImports([]*types.Package{going.Pkg})
	api.ImportPackageFact = func(pkg *types.Package, target analysis.Fact) bool {
		if pkg != going.Pkg {
			return false
		}
		*target.(*routes.GoingBindings) = *fact.(*routes.GoingBindings)
		return true
	}
	api.ExportPackageFact = func(analysis.Fact) {}
	result, err := routes.Analyzer.Run(api)
	if err != nil {
		t.Fatal(err)
	}
	return result.(*routes.Result).Table
}

func goingMappingPass(t *testing.T, source string) *analysis.Pass {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "mappings.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check(routes.GoingPackage, fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &analysis.Pass{Fset: fset, Files: []*ast.File{file}, Pkg: pkg, TypesInfo: info}
}
