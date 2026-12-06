package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routefile"
	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// v2RouteKey is a key that names an /api/v2 route the way a table of routes keys one.
var v2RouteKey = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/v2(/|$)`)

// routeKeyConstants is stringConstants over sources and the net/http method constants a key of
// this package is spelled with, which no file of the module declares: they are read as one more
// source, so a constant written from one (http.MethodGet + " /api/v2/...") folds whole.
func routeKeyConstants(t *testing.T, sources []sourcetest.Source) map[string]string {
	t.Helper()
	positions := token.NewFileSet()
	methods, err := parser.ParseFile(positions, "net/http", fmt.Sprintf("package http\n\nconst (\n"+
		"\tMethodGet = %q\n\tMethodPost = %q\n\tMethodPut = %q\n\tMethodPatch = %q\n\tMethodDelete = %q\n)\n",
		http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete), 0)
	if err != nil {
		t.Fatal(err)
	}
	constants, err := sourcetest.StringConstants(append(slices.Clip(sources), sourcetest.Source{Path: "net/http", File: methods, Positions: positions}))
	if err != nil {
		t.Fatal(err)
	}
	return constants
}

// v2RouteKeysIn names, as "<file>:<line>", each key of a composite literal in source whose value
// (literalText: a literal, a constant, or a + of them) names an /api/v2 route.
func v2RouteKeysIn(source sourcetest.Source, constants map[string]string) []string {
	var keys []string
	ast.Inspect(source.File, func(node ast.Node) bool {
		if pair, isPair := node.(*ast.KeyValueExpr); isPair {
			if key, known := sourcetest.LiteralText(pair.Key, source.File.Name.Name, constants); known && v2RouteKey.MatchString(key) {
				keys = append(keys, source.Positions.Position(pair.Key.Pos()).String())
			}
		}
		return true
	})
	return keys
}

// Every fact of an /api/v2 route is a field of its own row file, so two changes that add
// different routes edit no line in common, where a table outside the row files keyed by route is
// one every route addition edits. A key is read by its value, whether written as a literal, a
// constant or a + of them. The control is a source holding such a table under each spelling
// beside an /api/v1 key, which the reading must find and pass over, so a clean answer is one the
// reading could have refused.
func TestNoTableOutsideARouteFileIsKeyedByAV2Route(t *testing.T) {
	t.Parallel()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "control.go", "package api\n\nimport \"net/http\"\n\n"+
		"const asksRoute = http.MethodGet + \" /api/v2/asks\"\n\n"+
		"var classes = map[string]int{\n\t\"GET /api/v2/me\": 1,\n\tasksRoute: 2,\n"+
		"\thttp.MethodPatch + \" /api/v2/issues/{key}\": 3,\n\t\"GET /api/v1/asks\": 4,\n}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	control := sourcetest.Source{Path: "control.go", File: file, Positions: positions}
	if found := v2RouteKeysIn(control, routeKeyConstants(t, []sourcetest.Source{control})); len(found) != 3 {
		t.Fatalf("the control: a table keyed by three /api/v2 routes, each spelled another way, and one /api/v1 "+
			"route reads as %v, want the three", found)
	}

	sources := sourcetest.ModuleSources(t)
	constants := routeKeyConstants(t, sources)
	here := filepath.Join(sourcetest.ModuleRoot, "internal", "dispatch", "api")
	var keyed []string
	read := 0
	for _, source := range sources {
		if filepath.Dir(source.Path) != here || routefile.Is(filepath.Base(source.Path)) {
			continue
		}
		read++
		keyed = append(keyed, v2RouteKeysIn(source, constants)...)
	}
	if read < 50 {
		t.Fatalf("read %d files of the package that are no route file, too few to be the package", read)
	}
	if len(keyed) > 0 {
		slices.Sort(keyed)
		t.Errorf("%d keys of a table outside the route files name an /api/v2 route; move each fact into a field of "+
			"its route's row:\n\t%s", len(keyed), strings.Join(keyed, "\n\t"))
	}
}
