//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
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

// TestTheGoingCatalogueIsTheSameWhereAModuleServesItsRoutes: the server builds the command bar's
// catalogue from the routes it serves, a module's operations among them, and an operation brings
// the Going declaration of its policy. So a route that moves to a module keeps what the bar may do
// with it, and a route that the bar leaves out stays out. Each route that moves is named before
// the move, and at least one moves, so the comparison cannot pass on nothing.
func TestTheGoingCatalogueIsTheSameWhereAModuleServesItsRoutes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	catalogue := func(modules []app.Module) map[string]string {
		background := app.Build(modules, rig.Deps()).Mount(http.NewServeMux(), t.Context())
		testcleanup.Add(t, background.Wait)
		declared := map[string]string{}
		for _, operation := range background.Server.GoingAPI.Operations() {
			declared[operation.Name] = fmt.Sprintf("the row %q with the words %v", operation.Row, operation.Words)
		}
		for _, left := range background.Server.GoingAPI.LeftOut() {
			declared[left.Name] = "left out: " + left.Reason
		}
		return declared
	}
	served := catalogue(app.Modules())
	bindings, rows := testserver.MovedGoingRoutes()
	moving := 0
	for _, row := range rows {
		if pattern, atV2 := strings.CutPrefix(row, http.MethodPost+" /api/v2"); atV2 {
			moving++
			if served[http.MethodPost+" "+pattern] == "" && served[row] == "" {
				t.Fatalf("the catalogue does not name %s, so its move proves nothing", row)
			}
		}
	}
	if moving == 0 {
		t.Fatal("no route of the catalogue moves to the module, so the comparison proves nothing")
	}
	moved := catalogue(apptest.Replacing(bindings, rows...))
	for name, want := range served {
		if got := moved[name]; got != want {
			t.Errorf("with the routes of a module the catalogue declares %s as %q, want %q", name, got, want)
		}
	}
	for name, got := range moved {
		if _, named := served[name]; !named {
			t.Errorf("with the routes of a module the catalogue declares %s as %q, which it does not name without them", name, got)
		}
	}
}
