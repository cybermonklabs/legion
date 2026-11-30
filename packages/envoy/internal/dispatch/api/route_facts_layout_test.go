package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routefile"
)

// v2RouteKey is a key that names an /api/v2 route the way a table of routes keys one.
var v2RouteKey = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/v2(/|$)`)

// v2RouteKeysIn names, as "<file>:<line>", each key of a composite literal in source that names
// an /api/v2 route.
func v2RouteKeysIn(t *testing.T, name string, source []byte) []string {
	t.Helper()
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var keys []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		pair, isPair := node.(*ast.KeyValueExpr)
		if !isPair {
			return true
		}
		literal, isString := pair.Key.(*ast.BasicLit)
		if !isString || literal.Kind != token.STRING {
			return true
		}
		if key, err := strconv.Unquote(literal.Value); err == nil && v2RouteKey.MatchString(key) {
			keys = append(keys, files.Position(literal.Pos()).String())
		}
		return true
	})
	return keys
}

// Every fact of an /api/v2 route is a field of its own route file, so two pull requests that add
// different routes edit no line in common (dispatch://INFRA-6759, as #5409 made the /api/v1
// routes' files). A table outside the route files keyed by the routes - the read class of every
// GET row was one, v2ReadClasses - is a table every route addition edits, in one gofmt-aligned
// block that a key longer than the rest realigns whole. The control is a source holding such a
// table, which the reading must find, so a clean answer is one the reading could have refused.
func TestNoTableOutsideARouteFileIsKeyedByAV2Route(t *testing.T) {
	t.Parallel()
	control := []byte("package api\n\nvar classes = map[string]int{\n\t\"GET /api/v2/asks\": 1,\n\t\"GET /api/v1/asks\": 2,\n}\n")
	if found := v2RouteKeysIn(t, "control.go", control); len(found) != 1 {
		t.Fatalf("the control: a table keyed by one /api/v2 route reads as %v, want its one key", found)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var keyed []string
	read := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || routefile.Is(name) {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		read++
		keyed = append(keyed, v2RouteKeysIn(t, name, source)...)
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
