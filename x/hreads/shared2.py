import subprocess
C = '/legion/scratch/tmp/i10462/clone1'
P = 'packages/envoy/internal/dispatch/'
WHOLE = '''packages/envoy/cmd/dispatch/request_series_test.go
packages/envoy/cmd/dispatch/startup_http.go
packages/envoy/cmd/dispatch/subcommand_problem_types.go
packages/envoy/cmd/dispatch/subcommand_route_declarations.go
packages/envoy/internal/dispatch/api/apitest/testserver/auth_gates.go
packages/envoy/internal/dispatch/api/bridge_shared_testhooks.go
packages/envoy/internal/dispatch/api/declared_routes.go
packages/envoy/internal/dispatch/api/route_declarations.go
packages/envoy/internal/dispatch/api/server.go
packages/envoy/internal/dispatch/api/server_embedding.go
packages/envoy/internal/dispatch/api/v2_row_refusals.go
packages/envoy/internal/dispatch/app/declared.go
packages/envoy/internal/dispatch/app/humadoc/humadoc.go
packages/envoy/internal/dispatch/app/scratch_rig_test.go
packages/envoy/internal/dispatch/platform/routing/finish_fields_test.go
packages/envoy/internal/dispatch/platform/routing/operation.go
packages/envoy/internal/dispatch/platform/routing/operation_test.go
packages/envoy/internal/dispatch/platform/routing/registry.go
packages/envoy/internal/dispatch/routes/access_log_test.go
packages/envoy/internal/dispatch/routes/client_address.go
packages/envoy/internal/dispatch/routes/csp_reports.go
packages/envoy/internal/dispatch/routes/dashboard_files.go
packages/envoy/internal/dispatch/routes/mounted_paths.go
packages/envoy/internal/dispatch/routes/router.go'''.split()

def taken(path):
    return lambda _: subprocess.run(['git', '-C', C, 'show', f'refs/hreads/prio3:{path}'], capture_output=True, text=True, check=True).stdout

D = '        "//packages/envoy/internal/dispatch/'
def one(part, old, new):
    assert part.count(old) == 1, (old, part.count(old))
    return part.replace(old, new)

def build(text):
    at = text.index('name = "app_test"')
    library, test = text[:at], text[at:]
    library = one(library, '        "compose_testhooks.go",\n', '        "compose_testhooks.go",\n        "declared.go",\n')
    library = one(library, D + 'api/core",\n', D + 'api/apicode",\n' + D + 'api/core",\n' + D + 'api/core/requestkit",\n')
    test = one(test, '        "call_test.go",\n', '        "call_test.go",\n        "declared_operation_test.go",\n')
    if D + 'api/core/requestkit",\n' not in test:
        test = one(test, D + 'api/core",\n', D + 'api/core",\n' + D + 'api/core/requestkit",\n')
    return library + test

TEST = '''//go:build testhooks

package app_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesAnOperation holds each list that is read from a server's routes
// beside serving them to an operation on Huma: the words of the access log, the methods and the dry runs
// of the request metrics, the docs site's declarations of the routes and the conditions of its problem
// types.
func TestEachListReadFromTheRoutesNamesAnOperation(t *testing.T) {
	t.Parallel()
	type input struct {
		routing.Chain
		DryRun bool `query:"dry_run"`
	}
	refusal := apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[input, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch-trials", Description: "Try a paint."},
		Policy: routing.Policy{
			Versions: routing.OnlyV2, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Resource: "scratch-trials", Kind: routing.KindComputation, Scope: routing.ScopeNoWrite, Refusals: []apicode.Refusal{refusal},
		},
	})
	modules := append(app.Modules(), apptest.Serving("scratch", routing.Bind(operation, func(context.Context, *input) (*struct{}, error) {
		return nil, nil
	}, routing.Hooks{})))
	background := app.MountModules(modules)(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	var routes []core.Route
	for _, route := range app.Build(modules, core.Deps{}).Routes {
		routes = append(routes, route.Route)
	}
	want := api.MountedRoute{Method: http.MethodPost, Pattern: "/api/v2/scratch-trials"}
	for list, named := range map[string][]api.MountedRoute{
		"the words of the access log":        background.DeclaredRoutes,
		"the methods of the request metrics": api.DeclaredRoutes(routes),
		"the dry runs of the metrics":        api.DryRunRoutes(routes),
	} {
		if !slices.Contains(named, want) {
			t.Errorf("%s leave out %v", list, want)
		}
	}
	if !slices.ContainsFunc(api.RouteDeclarations(routes), func(declared requestkit.RouteDeclaration) bool {
		return declared.Method == want.Method && declared.Path == want.Pattern
	}) {
		t.Errorf("route-declarations does not list %v", want)
	}
	if !slices.Contains(api.V2RowRefusals(routes), refusal) {
		t.Errorf("problem-types names no condition %+v of %v", refusal, want)
	}
}
'''
EDIT = {path: taken(path) for path in WHOLE}
EDIT[P + 'app/BUILD.bazel'] = build
EDIT[P + 'app/declared_operation_test.go'] = lambda _: TEST
def guide(text):
    first = '- Dispatch\'s API is composed from one module list, `internal/dispatch/app/modules.go`, and each route is declared by exactly one module.\n'
    return one(text, first, first + '''  A route is a row of package `api` or an operation on Huma, which a package under `dispatchops` declares and a module binds to its handler.
  Each list that is read from the routes beside serving them, such as the published document or the words of the access log, reads the composed routes, since the rows alone leave an operation out.
''')
EDIT['packages/envoy/ARCHITECTURE.md'] = guide
