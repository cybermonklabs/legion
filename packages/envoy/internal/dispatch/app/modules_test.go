package app_test

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// TestTheModuleListIsSorted reads the module list in modules.go: api first while it holds rows,
// v1legacy second, then every other module in sorted order, each once. Two branches that each add
// a module then meet at two lines of their own rather than at the list's end, and a reader finds a
// module where its name puts it.
func TestTheModuleListIsSorted(t *testing.T) {
	t.Parallel()
	names := moduleListNames(t, "modules.go")
	if len(names) < 2 || names[0] != "api" || names[1] != "v1legacy" {
		t.Fatalf("the module list begins %q, want api then v1legacy", names)
	}
	for index := 3; index < len(names); index++ {
		if names[index-1] >= names[index] {
			t.Errorf("the module list holds %s before %s, after v1legacy: want every later module once, in sorted order", names[index-1], names[index])
		}
	}
}

// moduleListNames is the Name of each line of the modules list in file, in the list's order.
func moduleListNames(t *testing.T, file string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	found := false
	ast.Inspect(parsed, func(node ast.Node) bool {
		spec, isValue := node.(*ast.ValueSpec)
		if !isValue || len(spec.Names) != 1 || spec.Names[0].Name != "modules" || len(spec.Values) != 1 {
			return true
		}
		found = true
		list, isList := spec.Values[0].(*ast.CompositeLit)
		if !isList {
			t.Fatalf("%s: the module list is no composite literal", file)
		}
		for _, element := range list.Elts {
			line, isLine := element.(*ast.CompositeLit)
			if !isLine {
				t.Fatalf("%s: a line of the module list is no composite literal", file)
			}
			for _, field := range line.Elts {
				if pair, isPair := field.(*ast.KeyValueExpr); isPair && pair.Key.(*ast.Ident).Name == "Name" {
					literal, isLiteral := pair.Value.(*ast.BasicLit)
					if !isLiteral {
						t.Fatalf("%s: a module's name is no string literal", file)
					}
					name, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					names = append(names, name)
				}
			}
		}
		return false
	})
	if !found {
		t.Fatalf("%s declares no modules list", file)
	}
	return names
}

// TestV1LegacyHoldsTheFrozenList holds the routes the v1legacy module serves to the frozen list,
// testdata/v1-only-routes.txt of package api, both ways: a route of v1legacy the list does not hold
// fails by name, and so does a line of the list that v1legacy does not serve.
func TestV1LegacyHoldsTheFrozenList(t *testing.T) {
	t.Parallel()
	composed, faults := app.Compose(app.Modules(), api.Deps{})
	if len(faults) > 0 {
		t.Fatalf("the composition refused the module list: %s", strings.Join(faults, "; "))
	}
	served := map[string]bool{}
	for _, route := range composed {
		if route.Module == "v1legacy" {
			served[route.Key()] = true
		}
	}
	listed := frozenList(t, filepath.Join(apiDir, "testdata", "v1-only-routes.txt"))
	if len(served) == 0 || len(listed) == 0 {
		t.Fatalf("v1legacy serves %d routes and the frozen list holds %d, so the comparison read nothing", len(served), len(listed))
	}
	for _, route := range slices.Sorted(maps.Keys(served)) {
		if !listed[route] {
			t.Errorf("v1legacy serves %s, which the frozen list does not hold", route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(listed)) {
		if !served[route] {
			t.Errorf("the frozen list holds %s, which v1legacy does not serve", route)
		}
	}
}

// frozenList is each `METHOD path` line of the frozen list at file, less its comments and each
// line's note after ` # `.
func frozenList(t *testing.T, file string) map[string]bool {
	t.Helper()
	opened, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	listed := map[string]bool{}
	scanner := bufio.NewScanner(opened)
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), " # ")
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			listed[line] = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return listed
}

// TestEveryRouteResolvesItsPolicy holds every route the module list composes, the test hooks
// among them, to a resolved policy: a GET states its read class and a write its write scope, with
// no module default deciding either, so the composition refuses none of them.
func TestEveryRouteResolvesItsPolicy(t *testing.T) {
	t.Parallel()
	composed, faults := app.Compose(app.Modules(), api.Deps{TestHooksEnabled: true})
	if len(composed) == 0 {
		t.Fatal("the module list composes no route")
	}
	if len(faults) > 0 {
		t.Errorf("the composition refused %d routes:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}
