//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
			method: http.MethodPut, path: "/issues/{key}/claim", body: `{"colour":"red"}`,
			policy: routing.Policy{Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue},
			seen:   "/api/v2/issues/SEEN-1/claim", hidden: "/api/v2/issues/HIDDEN-1/claim", refusal: "ISSUE_NOT_FOUND",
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
			ran := 0
			called.policy.Caller = routing.Caller{Kind: routing.CallerSignedIn}
			called.policy.Sight, called.policy.Versions = routing.SightPath, routing.OnlyV2
			address := huma.Operation{Method: called.method, Path: called.path}
			binding := counted[keyedPath](address, called.policy, &ran)
			if called.body != "" {
				binding = counted[testserver.PaintInput](address, called.policy, &ran)
			}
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

type keyedPath struct {
	Key string `path:"key"`
}

func counted[I any](address huma.Operation, policy routing.Policy, ran *int) routing.Binding {
	return routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[I, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path, operation.Policy = address.Method, address.Path, policy
	}), func(context.Context, *I) (*testserver.PaintOutput, error) {
		*ran++
		return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: "red"}}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "SEEN", false, nil },
	})
}

// TestTheGoingCatalogueIsTheSameWhereAModuleServesItsRoutes: the catalogue names a route by its
// method and its path, so a route that it names moves to a module with no change of the going table.
func TestTheGoingCatalogueIsTheSameWhereAModuleServesItsRoutes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	catalogue := func(modules []app.Module) string {
		mux := http.NewServeMux()
		testcleanup.Add(t, app.Build(modules, rig.Deps()).Mount(mux, t.Context()).Wait)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, rig.Request(t, http.MethodGet, "/api/v2/going-actions", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("the catalogue answered %d %s, want 200", response.Code, response.Body)
		}
		return response.Body.String()
	}
	served := catalogue(app.Modules())
	bindings, rows := testserver.MovedGoingRoutes()
	for _, row := range rows {
		if pattern, atV2 := strings.CutPrefix(row, http.MethodPost+" /api/v2"); atV2 && !strings.Contains(served, pattern+`"`) {
			t.Fatalf("the catalogue does not name %s, so its move proves nothing", row)
		}
	}
	if moved := catalogue(apptest.Replacing(bindings, rows...)); moved != served {
		t.Errorf("with the routes of a module the catalogue is\n%s\nwant\n%s", moved, served)
	}
}
