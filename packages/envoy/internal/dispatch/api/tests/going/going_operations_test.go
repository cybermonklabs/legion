//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAGoingRunReachesTheOperationsOfAModule: a write and a read that a going run may call answer
// the run from the operation that serves them, behind that operation's layers: the run's person
// reaches the handler for a project it sees, and is refused somebody else's private one.
func TestAGoingRunReachesTheOperationsOfAModule(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	for _, called := range []struct {
		method, path, body    string
		policy                routing.Policy
		seen, hidden, refusal string
	}{
		{
			method: http.MethodPatch, path: "/issues/{key}", body: `{"colour":"red"}`,
			policy: routing.Policy{Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue},
			seen:   "/api/v2/issues/SEEN-1", hidden: "/api/v2/issues/HIDDEN-1", refusal: "ISSUE_NOT_FOUND",
		},
		{
			method: http.MethodGet, path: "/projects/{key}/architecture",
			policy: routing.Policy{
				Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}, ProjectOf: routing.ProjectPathProject,
			},
			seen: "/api/v2/projects/SEEN/architecture", hidden: "/api/v2/projects/HIDDEN/architecture", refusal: "PROJECT_NOT_FOUND",
		},
	} {
		t.Run(called.method+" "+called.path, func(t *testing.T) {
			operation := testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
				operation.Huma.Method, operation.Huma.Path = called.method, called.path
				operation.Policy = called.policy
				operation.Policy.Caller = routing.Caller{Kind: routing.CallerSignedIn}
				operation.Policy.Sight, operation.Policy.Versions = routing.SightPath, routing.OnlyV2
				if called.body == "" {
					operation.Body = routing.RequestBody{}
				}
			})
			ran := 0
			binding := routing.Bind(operation, func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
				ran++
				return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: "red"}}, nil
			}, routing.Hooks{
				Project: func(context.Context, routing.PathValues) (string, bool, error) { return "SEEN", false, nil },
			})
			modules := apptest.Replacing([]routing.Binding{binding}, called.method+" /api/v2"+called.path)
			background := app.Build(modules, rig.Deps()).Mount(http.NewServeMux(), t.Context())
			testcleanup.Add(t, background.Wait)
			run := testserver.NewGoingRun(t, background)
			if answer := run.Call(t.Context(), called.method, called.seen, called.body); answer.Status != http.StatusOK || ran != 1 || !strings.Contains(string(answer.Body), `"colour":"red"`) {
				t.Errorf("the run's call of %s answered %d %s and ran the handler %d times, want 200, the handler's answer and one run", called.seen, answer.Status, answer.Body, ran)
			}
			ran = 0
			if answer := run.Call(t.Context(), called.method, called.hidden, called.body); answer.Status != http.StatusNotFound || ran != 0 || !strings.Contains(string(answer.Body), `"`+called.refusal+`"`) {
				t.Errorf("the run's call of %s answered %d %s and ran the handler %d times, want 404 %s and no run", called.hidden, answer.Status, answer.Body, ran, called.refusal)
			}
		})
	}
}

// TestAGoingToolsRowNamesTheOperationThatServesItsRoute moves each route that a row of the going
// table names by package api's own declaration to a module. With the row left as it is, the server
// does not start, and its refusal says what the row has to name. With the operation's reference in
// the row, both catalogues are the ones a server answers that serves the route as a row. With both
// routes moved and both rows naming operations, each walk of the going table passes too.
//
//nolint:paralleltest // it changes rows of the going table (NameOperationInGoingTable), which every server of the process reads as it starts.
func TestAGoingToolsRowNamesTheOperationThatServesItsRoute(t *testing.T) {
	rig := testserver.NewOperationRig(t)
	catalogues := func(t *testing.T, modules []app.Module) string {
		t.Helper()
		mux := http.NewServeMux()
		testcleanup.Add(t, app.Build(modules, rig.Deps()).Mount(mux, t.Context()).Wait)
		var read strings.Builder
		for _, path := range []string{"/api/v1/going/catalogue", "/api/v2/going-actions"} {
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, rig.Request(t, http.MethodGet, path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s, want 200", path, response.Code, response.Body)
			}
			read.WriteString(response.Body.String())
		}
		return read.String()
	}
	served := catalogues(t, app.Modules())
	for _, moved := range testserver.MovedGoingRoutes() {
		t.Run(moved.AtV1, func(t *testing.T) {
			for _, name := range []string{moved.AtV1, moved.AtV2} {
				if _, pattern, _ := strings.Cut(name, " "); !strings.Contains(served, `"`+pattern+`"`) {
					t.Fatalf("the catalogues do not name %s, so its move proves nothing", pattern)
				}
			}
			modules := func() []app.Module {
				return apptest.Replacing([]routing.Binding{moved.Binding}, moved.AtV1, moved.AtV2)
			}
			want := moved.ToolRow + " names the row of package api that " + moved.AtV1 + ", an operation of module scratch, replaces: give the row that operation's reference"
			if refusal := apptest.StartRefusal(t, modules(), core.Deps{}); !strings.Contains(refusal, want) {
				t.Errorf("with the row left as it is the server's start refused %q, want it to hold %q", refusal, want)
			}
			testserver.NameOperationInGoingTable(t, moved)
			if got := catalogues(t, modules()); got != served {
				t.Errorf("with the operation's reference in the row the catalogues are\n%s\nwant\n%s", got, served)
			}
		})
	}
	t.Run("both routes", func(t *testing.T) {
		bindings, rows := testserver.MoveGoingRoutes(t)
		routes := api.ComposedRoutesForTest(apptest.Composed(t, apptest.Replacing(bindings, rows...)), nil)
		for name, holds := range map[string]func(*testing.T, []core.ApiRouteForTest){
			"TestTheCatalogueIsTheDispatchToolsThatWrite":                       theCatalogueIsTheDispatchToolsThatWrite,
			"TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument":   everyGoingActionAcceptsItsExampleAndRefusesAMissingArgument,
			"TestAGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade": aGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade,
			"TestAGoingResultCallNamingAProjectFillsNoRoute":                    aGoingResultCallNamingAProjectFillsNoRoute,
			"TestAGoingCarryUsesOnlyTheDedicatedRoute":                          aGoingCarryUsesOnlyTheDedicatedRoute,
			"TestAGoingCallerNamesItsRunOnEveryWriteItMakes":                    aGoingCallerNamesItsRunOnEveryWriteItMakes,
			"TestAGoingCallerSendsTheDeleteCountOnlyAsTheWritesOwn":             aGoingCallerSendsTheDeleteCountOnlyAsTheWritesOwn,
			"TestAGoingRelationOutsideBothEdgeFamiliesFails":                    aGoingRelationOutsideBothEdgeFamiliesFails,
			"TestGoingRegistryFollowsLiveToolSpec":                              goingRegistryFollowsLiveToolSpec,
			"TestGoingCandidateBindingsAreMountedReads":                         goingCandidateBindingsAreMountedReads,
		} {
			t.Run(name, func(t *testing.T) { holds(t, routes) })
		}
	})
}
