//go:build testhooks

package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var everyRouteDeps = core.Deps{TestHooks: core.TestHooks{Enabled: true}}

// TestEveryRouteResolvesItsPolicy holds every route the module list composes, the test hooks
// among them, to a resolved policy: a GET states its read class and a write its write scope, with
// no module default deciding either, so the composition refuses none of them.
func TestEveryRouteResolvesItsPolicy(t *testing.T) {
	t.Parallel()
	composition := app.Build(app.Modules(), everyRouteDeps)
	if len(composition.Routes) == 0 {
		t.Fatal("the module list composes no route")
	}
	if faults := composition.Faults; len(faults) > 0 {
		t.Errorf("the composition refused %d routes:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// TestTheCompositionRefusesARouteOfAnotherModule: the composition refuses a route two modules
// serve, and a module line that serves another module's routes, naming the route and the modules.
func TestTheCompositionRefusesARouteOfAnotherModule(t *testing.T) {
	t.Parallel()
	t.Run("a route two modules declare", func(t *testing.T) {
		claimed := routeOf(t, app.Build(app.Modules(), everyRouteDeps).Routes, "POST /api/v2/issues")
		composition := app.Build(append(app.Modules(), app.Module{
			Name:  "scratch",
			Build: func(core.Deps) app.Built { return app.Built{Rows: []core.Route{claimed.Route}} },
		}), everyRouteDeps)
		requireFault(t, composition.Faults, "POST /api/v2/issues is declared by api and by scratch")
	})
	t.Run("a line that serves another module's routes", func(t *testing.T) {
		renamed := app.Modules()
		renamed[0].Name = "scratch"
		composition := app.Build(renamed, everyRouteDeps)
		requireFault(t, composition.Faults, "scratch: POST /api/v2/issues is a route of module api")
	})
}

func TestTheCompositionJudgesTheEntriesOfARouteWithCases(t *testing.T) {
	t.Parallel()
	composed := app.Build(app.Modules(), everyRouteDeps).Routes
	served := routeOf(t, composed, "POST /api/v2/issues/{key}/handoffs").Route
	compose := func(entry core.RouteRow) []string {
		route := served
		route.ModuleForAPI, route.Defaults = "scratch", routing.Policy{}
		route.Route.RouteRow = core.RouteRow{
			Method: http.MethodPost, Pattern: "/api/v2/scratch-handoffs", Cases: core.Cases{"issue": {Entry: entry}},
		}
		route.Route.MountCases()
		return app.BuildSets([]app.Module{scratch(route)}, nil, everyRouteDeps).Faults
	}
	if faults := compose(served.Route.RouteRow); len(faults) > 0 {
		t.Errorf("a route whose entry states all is refused: %q", faults)
	}
	bare := served.Route.RouteRow
	bare.Handler, bare.Scope = nil, ""
	faults := compose(bare)
	requireFault(t, faults, "scratch: the case issue of POST /api/v2/scratch-handoffs has no handler")
	requireFault(t, faults, "scratch: the case issue of POST /api/v2/scratch-handoffs is a write with no write scope")
}

// What a read class is asked by is the name of a route, and the name of an entry that no address
// serves any more is such a name too.
func TestTheCompositionKnowsTheReadClassOfAnEntry(t *testing.T) {
	t.Parallel()
	composed := app.Build(app.Modules(), everyRouteDeps).Routes
	route := routeOf(t, composed, "GET /api/v2/issues/{key}/comments").Route
	entry := route.Route.RouteRow
	entry.Pattern = "/issues/{key}/scratch-comments"
	route.ModuleForAPI, route.Defaults = "scratch", routing.Policy{}
	route.Route.RouteRow = core.RouteRow{
		Method: http.MethodGet, Pattern: "/api/v2/scratch-comments", Cases: core.Cases{"issue": {Entry: entry}},
	}
	route.Route.MountCases()
	deps := app.ComposedDepsForTest([]app.Module{scratch(route)}, everyRouteDeps)
	if read := deps.Reads("GET /api/v2/issues/{key}/scratch-comments"); read != entry.Read || read == (routing.Read{}) {
		t.Errorf("the class of the entry reads %+v, want %+v", read, entry.Read)
	}
}

// TestAServerBuildsEachModuleOnce: a module's Build runs once for a server, whether the server
// mounts it (Composition.Mount) or a test reads what was composed (apptest.New), so what the module
// built is what serves.
func TestAServerBuildsEachModuleOnce(t *testing.T) {
	t.Parallel()
	built := 0
	counted := app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
		built++
		return app.Built{}
	}}
	background := app.Build(append(app.Modules(), counted), core.Deps{}).Mount(http.NewServeMux(), t.Context())
	testcleanup.Add(t, background.Wait)
	if built != 1 {
		t.Errorf("Build and Mount built the module %d times for one server, want once", built)
	}
	built = 0
	apptest.New(t, apptest.WithModule(counted))
	if built != 1 {
		t.Errorf("apptest.New built the module %d times for one server, want once", built)
	}
}

// TestAModulesLoopsRunInItsServersBackground: a module's Background gets the Background the server
// answered when it mounted, and what the module puts there is what the process drives.
func TestAModulesLoopsRunInItsServersBackground(t *testing.T) {
	t.Parallel()
	ran, registered := false, false
	looping := app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
		return app.Built{Background: func(background *api.Background) {
			registered = background.Wait != nil
			background.RunGitHubSnippetEvictions = func(context.Context, <-chan struct{}) { ran = true }
		}}
	}}
	background := app.Build(append(app.Modules(), looping), core.Deps{}).Mount(http.NewServeMux(), t.Context())
	testcleanup.Add(t, background.Wait)
	if !registered {
		t.Error("the module's Background got no Background of a registered server")
	}
	background.RunGitHubSnippetEvictions(t.Context(), nil)
	if !ran {
		t.Error("the process's Background did not run the loop the module put in it")
	}
}

// TestTheServerMountsOnlyWhatTheCompositionHolds: a server whose composition leaves out a row of
// package api's table does not start, and its refusal names the row; with the row in place it
// starts and serves it.
func TestTheServerMountsOnlyWhatTheCompositionHolds(t *testing.T) {
	t.Parallel()
	const left = "GET /api/v2"
	const want = "the composition leaves out a route of the route table: " + left
	if refusal := apptest.StartRefusal(t, modulesWithout(left), core.Deps{}); !strings.HasSuffix(refusal, want) {
		t.Errorf("a server composed without %s refused %q, want it to end %q", left, refusal, want)
	}

	mux := http.NewServeMux()
	background := app.Build(app.Modules(), core.Deps{}).Mount(mux, t.Context())
	testcleanup.Add(t, background.Wait)
	method, path, _ := strings.Cut(left, " ")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	if response.Code != http.StatusOK {
		t.Errorf("a server composed with %s answered it %d %s, want 200", left, response.Code, response.Body.String())
	}
}

// TestAServerNeverStartsWithAToolThatNoModuleServes: each address that a tool of the going catalogue calls
// is a row or an operation of a module, or the server refuses to start and names the tool and the address.
func TestAServerNeverStartsWithAToolThatNoModuleServes(t *testing.T) {
	t.Parallel()
	const fault = "the tool dispatch_claim calls PUT /api/v2/issues/{key}/claim, which no module serves under /api/v2"
	leaving := modulesWithout("PUT /api/v2/issues/{key}/claim")
	if refusal := apptest.StartRefusal(t, leaving, core.Deps{}); !strings.Contains(refusal, fault) {
		t.Errorf("a server without the address of a tool refused %q, want it to hold %q", refusal, fault)
	}
	type input struct {
		Key string `path:"key"`
	}
	claim := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[input, struct{}]{
		Huma: huma.Operation{Method: http.MethodPut, Path: "/issues/{key}/claim", Description: "Claim the issue."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
			Resource: "claim", Kind: routing.KindSingleton, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		},
	})
	serving := append(leaving, app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
		return app.Built{Operations: []routing.Binding{
			routing.Bind(claim, func(context.Context, *input) (*struct{}, error) { return nil, nil }, routing.Hooks{}),
		}}
	}})
	if faults := app.Build(serving, everyRouteDeps).Faults; slices.Contains(faults, fault) {
		t.Errorf("a module's operation at the address of a tool leaves the fault %q", fault)
	}
}

// TestAComposedServerNeverStartsWithoutAReadThatAReadOfSeveralRecordsNames: the sets are left out, since
// a server without a module of theirs refuses before it looks at the reads.
func TestAComposedServerNeverStartsWithoutAReadThatAReadOfSeveralRecordsNames(t *testing.T) {
	t.Parallel()
	const want = "the read of several records names GET /api/v2/asks/{id}, a route the server does not hold"
	leaving := slices.DeleteFunc(app.Modules(), func(module app.Module) bool { return module.Name == "asks" })
	refusal := func() (refusal string) {
		defer func() { refusal, _ = recover().(string) }()
		app.BuildSets(leaving, nil, core.Deps{}).Mount(http.NewServeMux(), t.Context())
		return ""
	}()
	if !strings.HasSuffix(refusal, want) {
		t.Errorf("a server composed without the asks refused %q, want it to end %q", refusal, want)
	}
}

func modulesWithout(address string) []app.Module {
	leaving := app.Modules()
	whole := leaving[0].Build
	leaving[0].Build = func(deps core.Deps) app.Built {
		built := whole(deps)
		built.Rows = slices.DeleteFunc(built.Rows, func(route core.Route) bool {
			return route.Method()+" "+route.Pattern() == address
		})
		return built
	}
	return leaving
}

func scratch(route core.Route) app.Module {
	return app.Module{Name: "scratch", Build: func(core.Deps) app.Built { return app.Built{Rows: []core.Route{route}} }}
}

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

func requireFault(t *testing.T, faults []string, want string) {
	t.Helper()
	if !slices.Contains(faults, want) {
		t.Errorf("the faults are %q, want them to hold %q", faults, want)
	}
}
