package app_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// apiDir is package api's directory, whose route files the tests read.
const apiDir = "../api"

// TestEachRouteIsDeclaredByOneModule reads, through a recording mux, every pattern the server
// registers on its router mux, and finds each declared by exactly one module: a route a module of
// the module list serves (api's rows and test hooks, v1legacy's frozen routes), or an unversioned
// mount, whose row names its module. Its log lists each route with its module, and the count of
// each module's routes. It fails, naming what it finds, for a registered pattern no module
// declares, a route two declarations claim, a composed route the server does not register, a route
// of v1legacy, the frozen /api/v1 routes, outside /api/v1, and a route file of package api that
// declares nothing; the composition (app.Compose) refuses a route with no handler, a route whose
// policy is not resolved, a handler key no module binds and a line that serves another module's
// route before the server is built. Each sub-test plants one of these and the walk names it.
func TestEachRouteIsDeclaredByOneModule(t *testing.T) {
	t.Parallel()
	server := apptest.New(t)
	declared, faults := declaringModules(server.Mux.Mounts, server.Composed)
	faults = append(faults, emptyRouteFiles(t, apiDir)...)
	counts := map[string]int{}
	for _, pattern := range slices.Sorted(maps.Keys(declared)) {
		t.Logf("%s\t%s", declared[pattern], pattern)
		counts[declared[pattern]]++
	}
	for _, module := range slices.Sorted(maps.Keys(counts)) {
		t.Logf("module %s declares %d routes", module, counts[module])
	}
	if len(declared) == 0 {
		t.Fatal("the recording mux holds no pattern, so the walk read nothing")
	}
	if len(faults) > 0 {
		t.Errorf("%d routes are not declared by exactly one module:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}

	t.Run("a pattern no module declares", func(t *testing.T) {
		mux := &routing.RecordingMux{Mounts: slices.Clone(server.Mux.Mounts)}
		mux.HandleFunc("GET /unclaimed", func(http.ResponseWriter, *http.Request) {})
		_, faults := declaringModules(mux.Mounts, server.Composed)
		requireFault(t, faults, "GET /unclaimed is registered and no module declares it")
	})
	t.Run("a route two modules declare", func(t *testing.T) {
		claimed := routeOf(t, server.Composed, "POST /api/v2/issues")
		_, faults := app.Compose(append(app.Modules(), app.Module{
			Name:     "scratch",
			Bindings: func(api.Deps) []api.Route { return []api.Route{claimed.Route} },
		}), api.Deps{TestHooksEnabled: true})
		requireFault(t, faults, "POST /api/v2/issues is declared by api and by scratch")
	})
	t.Run("a line that serves another module's routes", func(t *testing.T) {
		renamed := app.Modules()
		renamed[0].Name = "scratch"
		_, faults := app.Compose(renamed, api.Deps{TestHooksEnabled: true})
		requireFault(t, faults, "scratch: POST /api/v2/issues is a route of module api")
	})
	t.Run("a composed route the server does not register", func(t *testing.T) {
		unmounted := slices.DeleteFunc(slices.Clone(server.Mux.Mounts), func(mount routing.RecordedMount) bool {
			return mount.Pattern == "GET /api/v1/issues/{key}"
		})
		_, faults := declaringModules(unmounted, server.Composed)
		requireFault(t, faults, "GET /api/v1/issues/{key} is declared by v1legacy and the server does not register it")
	})
	t.Run("a route of v1legacy outside /api/v1", func(t *testing.T) {
		moved := routeOf(t, server.Composed, "POST /api/v2/issues")
		moved.Module = "v1legacy"
		_, faults := declaringModules(server.Mux.Mounts, append(slices.Clone(server.Composed), moved))
		requireFault(t, faults, "POST /api/v2/issues is a route of v1legacy outside /api/v1")
	})
	t.Run("a route file that declares nothing", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "route_api_v2_widgets+get.go"), []byte("package api\n\nvar widgets = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		requireFault(t, emptyRouteFiles(t, dir), "route_api_v2_widgets+get.go declares no route")
	})
}

// declaringModules is the module that declares each pattern the mounts register, and a fault for
// each pattern that no module declares or two declarations claim, for each composed route no mount
// registers, and for each route of v1legacy outside /api/v1.
func declaringModules(mounts []routing.RecordedMount, composed []app.ComposedRoute) (map[string]string, []string) {
	byKey := map[string]string{}
	var faults []string
	for _, route := range composed {
		byKey[route.Key()] = route.Module
		if pattern := route.Pattern(); route.Module == "v1legacy" && pattern != "/api/v1" && !strings.HasPrefix(pattern, "/api/v1/") {
			faults = append(faults, route.Key()+" is a route of v1legacy outside /api/v1")
		}
	}
	declared := map[string]string{}
	for _, mount := range mounts {
		module, composedHere := byKey[mount.Pattern]
		switch {
		case mount.Row.Package != "" && composedHere:
			faults = append(faults, fmt.Sprintf("%s is declared by %s's mount and by %s", mount.Pattern, mount.Row.Module, module))
			continue
		case mount.Row.Package != "":
			module = mount.Row.Module
		case !composedHere:
			faults = append(faults, mount.Pattern+" is registered and no module declares it")
			continue
		}
		if other, seen := declared[mount.Pattern]; seen {
			faults = append(faults, fmt.Sprintf("%s is registered twice, by %s and by %s", mount.Pattern, other, module))
			continue
		}
		declared[mount.Pattern] = module
	}
	for key, module := range byKey {
		if _, registered := declared[key]; !registered {
			faults = append(faults, fmt.Sprintf("%s is declared by %s and the server does not register it", key, module))
		}
	}
	slices.Sort(faults)
	return declared, faults
}

// emptyRouteFiles names each route file of dir, route_<path>+<method>.go, that holds no call of
// declareRoute or declareRow.
func emptyRouteFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "route_*+*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		declares := false
		ast.Inspect(parsed, func(node ast.Node) bool {
			if call, isCall := node.(*ast.CallExpr); isCall {
				if name, isIdent := call.Fun.(*ast.Ident); isIdent && (name.Name == "declareRoute" || name.Name == "declareRow") {
					declares = true
				}
			}
			return !declares
		})
		if !declares {
			faults = append(faults, filepath.Base(file)+" declares no route")
		}
	}
	return faults
}

// routeOf is the composed route key names.
func routeOf(t *testing.T, composed []app.ComposedRoute, key string) app.ComposedRoute {
	t.Helper()
	for _, route := range composed {
		if route.Key() == key {
			return route
		}
	}
	t.Fatalf("no module composes %s", key)
	return app.ComposedRoute{}
}

// requireFault fails unless faults holds want.
func requireFault(t *testing.T, faults []string, want string) {
	t.Helper()
	if !slices.Contains(faults, want) {
		t.Errorf("the faults are %q, want them to hold %q", faults, want)
	}
}
