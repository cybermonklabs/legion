//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachServerServesItsOwnHandlers: a module is built for each server, so two servers of one
// process each answer its operation from their own dependencies.
func TestEachServerServesItsOwnHandlers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	scratch := app.Module{Name: "scratch", Build: func(deps core.Deps) app.Built {
		painted := func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
			return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: deps.NewIssueLabel}}, nil
		}
		return app.Built{Operations: []routing.Binding{routing.Bind(testserver.PaintOperation(nil), painted, routing.Hooks{
			Project: func(context.Context, routing.PathValues) (string, bool, error) {
				return apitest.BrokerTestProject, false, nil
			},
		}).AtServedAddress()}}
	}}
	labels := []string{"red", "blue"}
	var servers []*http.ServeMux
	for _, label := range labels {
		deps, mux := rig.Deps(), http.NewServeMux()
		deps.NewIssueLabel = label
		testcleanup.Add(t, app.Build(append(app.Modules(), scratch), deps).Mount(mux, t.Context()).Wait)
		servers = append(servers, mux)
	}
	for index, mux := range servers {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/paints", testserver.Paint{Colour: "green"}))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"colour":"`+labels[index]+`"`) {
			t.Errorf("the server of %s answered %d %s, want 200 and its own handler's answer", labels[index], response.Code, response.Body.String())
		}
	}
}

func composedAt(t *testing.T, binding routing.Binding) core.Route {
	t.Helper()
	composition := app.Build(append(app.Modules(), apptest.Serving("scratch", binding)), core.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the operation: %s", strings.Join(composition.Faults, "; "))
	}
	ref := binding.Facts().Ref
	for _, route := range composition.Routes {
		if route.Module == "scratch" && route.Key() == ref.Method+" /api/v2"+ref.Path {
			return route.Route
		}
	}
	t.Fatalf("the composition holds no route of %s %s", ref.Method, ref.Path)
	return core.Route{}
}

// TestTheCompositionHoldsEachOperationAtItsVersions: a module's operation is in the composed list,
// under its module, at each version it is served at, with its policy and its description, and it is
// one declaration at both.
func TestTheCompositionHoldsEachOperationAtItsVersions(t *testing.T) {
	t.Parallel()
	both := routing.Bind(testserver.PaintOperation(nil), testserver.Paints, routing.Hooks{})
	onlyV2 := routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Huma.Path, operation.Policy.Versions = "/projects/{key}/varnishes", routing.OnlyV2
	}), testserver.Paints, routing.Hooks{})
	composition := app.Build(append(app.Modules(), apptest.Serving("scratch", both, onlyV2)), core.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the operations: %s", strings.Join(composition.Faults, "; "))
	}
	var held []string
	refs := map[core.RouteRef]bool{}
	for _, route := range composition.Routes {
		if route.Module != "scratch" {
			continue
		}
		held = append(held, route.Key())
		refs[route.Ref()] = true
		if policy := route.Policy(); policy.Scope != routing.ScopeProject || policy.ProjectOf != routing.ProjectPathProject {
			t.Errorf("%s holds the policy %+v, want its operation's", route.Key(), policy)
		}
		row := route.Route.Route
		if row.Description != "Paint the project." {
			t.Errorf("%s is described %q, want its operation's description", route.Key(), row.Description)
		}
	}
	want := []string{"POST /api/v1/projects/{key}/paints", "POST /api/v2/projects/{key}/paints", "POST /api/v2/projects/{key}/varnishes"}
	if !slices.Equal(held, want) {
		t.Errorf("the composition holds %q of module scratch, want %q", held, want)
	}
	if len(refs) != 2 {
		t.Errorf("the 3 routes of 2 operations hold %d references, want one for each operation", len(refs))
	}
}

// TestTheServerRefusesAnOperationItCannotServe: a server does not start with an operation that has
// no handler, that another module or package api declares, or whose policy a refusal of the route
// table names, and its refusal names the route.
func TestTheServerRefusesAnOperationItCannotServe(t *testing.T) {
	t.Parallel()
	const path = "POST /api/v2/projects/{key}/paints"
	bound := routing.Bind(testserver.PaintOperation(nil), testserver.Paints, routing.Hooks{})
	for _, refused := range []struct {
		why    string
		module app.Module
		want   string
	}{
		{"a nil handler", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(nil), testserver.PaintHandler(nil), routing.Hooks{})),
			"scratch: " + path + " has no handler"},
		{"another module's operation", apptest.Serving("other", bound), "other: " + path + " is a route of module scratch"},
		{"an operation bound twice", apptest.Serving("scratch", bound, bound), path + " is declared by scratch and by scratch"},
		{"a route of package api", apptest.Serving("scratch", routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[struct{ Body testserver.Paint }, testserver.PaintOutput]) {
			operation.Huma.Path = "/issues"
		}), testserver.Paints, routing.Hooks{})), "POST /api/v2/issues is declared by api and by scratch"},
		{"no write scope", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Scope = ""
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " is a write with no write scope"},
		{"no caller rule", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Caller = routing.Caller{}
		}), testserver.Paints, routing.Hooks{})), path + ": states no caller rule (Caller)"},
		{"no hook for a check its policy makes", apptest.Serving("scratch", bound), "POST /projects/{key}/paints of module scratch: its policy reads the Project hook, and its binding gives none"},
		{"no sight class", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Sight = routing.SightUnset
		}), testserver.Paints, routing.Hooks{})), path + ": no sight class"},
		{"an internal address for no program", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions = routing.OnlyInternal
		}), testserver.Paints, routing.Hooks{})), "POST /api/internal/projects/{key}/paints names no program that it is for"},
		{"an internal address for a program with no name", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.Programs = routing.OnlyInternal, []routing.Program{routing.WebPage, ""}
		}), testserver.Paints, routing.Hooks{})), "POST /api/internal/projects/{key}/paints names no program that it is for"},
		{"programs at a public address", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Programs = []routing.Program{routing.WebPage}
		}), testserver.Paints, routing.Hooks{})), "scratch: POST /projects/{key}/paints names programs that an address under /api/internal is for, and is served at a public one"},
		{"the keys of an address that nobody served", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "PUT /api/v2/projects/{key}/rusts"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of PUT /api/v2/projects/{key}/rusts, which is no write of /api/v2 that holds keys of its own or has ended"},
		{"the keys of an address of /api/internal", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "PUT /api/internal/projects/{key}/fence"
		}), testserver.Paints, routing.Hooks{})), "PUT /api/internal/projects/{key}/fence, which is no write of /api/v2 that holds keys of its own or has ended"},
		{"the keys of an address with other path values", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "POST /api/v2/issues"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of POST /api/v2/issues, and holds the path values [key] where that address holds []"},
		{"the keys of a read", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "GET /api/v2/projects/{key}/membership"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of GET /api/v2/projects/{key}/membership, which is no write of /api/v2 that holds keys of its own or has ended"},
		{"the keys of a write that takes none", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "POST /api/v2/projects/{key}/delivery-rank"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of POST /api/v2/projects/{key}/delivery-rank, which is no write of /api/v2 that holds keys of its own or has ended"},
		{"shared keys at an address that takes none", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.NoRequestKey, operation.Policy.SharedKeysOf = routing.OnlyV2, true, "PATCH /api/v2/projects/{key}"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of PATCH /api/v2/projects/{key}, and takes no Idempotency-Key itself"},
		{"shared keys at an address of /api/v1 too", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.SharedKeysOf = "PATCH /api/v2/projects/{key}"
		}), testserver.Paints, routing.Hooks{})), "shares the Idempotency-Keys of PATCH /api/v2/projects/{key}, and /api/v1 serves it too, where its keys are its own"},
		{"a session's own keys at one of two addresses", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.SessionOwnsKey, operation.Policy.SharedKeysOf = routing.OnlyV2, true, "PATCH /api/v2/projects/{key}"
		}), testserver.Paints, routing.Hooks{})), "scratch: " + path + " shares the Idempotency-Keys of PATCH /api/v2/projects/{key}, and only one of the two gives a session its own keys (SessionOwnsKey)"},
		{"a session's own keys at an address whose ended one had none", apptest.Serving("scratch", routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[struct{ Body testserver.Paint }, testserver.PaintOutput]) {
			operation.Huma.Path = "/paints"
			operation.Policy.Versions, operation.Policy.SessionOwnsKey, operation.Policy.SharedKeysOf = routing.OnlyV2, true, "POST /api/v2/me/capability-checks"
		}), testserver.Paints, routing.Hooks{})), "scratch: POST /api/v2/paints shares the Idempotency-Keys of POST /api/v2/me/capability-checks, and only one of the two gives a session its own keys (SessionOwnsKey)"},
		{"no judge of a kept answer that the other address has", apptest.Serving("scratch", routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[struct{ Body testserver.Paint }, testserver.PaintOutput]) {
			operation.Huma.Path = "/paints"
			operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "POST /api/v2/issues"
		}), testserver.Paints, routing.Hooks{})), "scratch: POST /api/v2/paints shares the Idempotency-Keys of POST /api/v2/issues, and only one of the two judges who still gets a kept answer (AuthorizeStoredSuccess)"},
		{"the keys of an address whose cases hold them", app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
			built := app.Built{Operations: []routing.Binding{routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[struct{ Body testserver.Paint }, testserver.PaintOutput]) {
				operation.Huma.Path = "/paints"
				operation.Policy.Versions, operation.Policy.SharedKeysOf = routing.OnlyV2, "POST /api/v2/_test/made-up-writings"
			}), testserver.Paints, routing.Hooks{})}}
			for _, route := range testserver.MadeUpRoutes() {
				built.Rows = append(built.Rows, core.Route{Route: route, ModuleForAPI: "scratch"})
			}
			return built
		}}, "scratch: POST /api/v2/paints shares the Idempotency-Keys of POST /api/v2/_test/made-up-writings, which is no write of /api/v2 that holds keys of its own or has ended"},
		{"a test hook under /api/internal alone", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions, operation.Policy.TestHook = routing.OnlyInternal, true
			operation.Policy.Programs = []routing.Program{routing.WebPage}
		}), testserver.Paints, routing.Hooks{})), "scratch: POST /projects/{key}/paints is served under /api/internal alone, and a test hook stands under /api/v2/_test"},
		{"a served address that none of its operations has", app.Module{Name: "scratch", Served: []string{"GET /rusts"}, Build: func(core.Deps) app.Built {
			return app.Built{Operations: []routing.Binding{bound}}
		}}, "scratch: its line says that GET /rusts was served before, and it binds no such operation"},
		{"one operation named by two served addresses", app.Module{Name: "scratch", Served: []string{"POST /projects/{key}/paints", "POST /api/v1/projects/{key}/paints"}, Build: func(core.Deps) app.Built {
			return app.Built{Operations: []routing.Binding{bound}}
		}}, "scratch: its line says that POST /api/v1/projects/{key}/paints was served before, and it binds no such operation"},
		{"a path that names a project whose sight it does not read", apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.ProjectOf, operation.Policy.Scope, operation.Policy.Sight = routing.ProjectPathNone, routing.ScopeDeployment, routing.SightOpenOnly
		}), testserver.Paints, routing.Hooks{})), path + ": its path names a row, which sightOpenOnly serves without reading whether its caller sees that row (sightPath)"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := apptest.StartRefusal(t, append(app.Modules(), refused.module), core.Deps{}); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

// TestAnOperationTakesARowsPlaceWithItsRulesForRepeatedWrites: a server starts with an operation in the
// place of a row where the operation states each rule that the row has for a repeat under one
// Idempotency-Key. It does not start where the row has a rule that no operation can state, or has a
// KeptAnswer, a Resumes or a hook that the operation leaves out, and its refusal names the address and the rule.
func TestAnOperationTakesARowsPlaceWithItsRulesForRepeatedWrites(t *testing.T) {
	t.Parallel()
	const (
		cannotState = "api.Register: an operation takes the place of a row that states a rule for repeated writes which no operation can state, so the row must stay: "
		leavesOut   = "api.Register: the route table holds a write that doesn't say what its kept answer names (KeptAnswer): "
		leavesRule  = "api.Register: an operation takes the place of a row that states a rule for repeated writes, and leaves that rule out: "
		reports     = "PUT /api/v2/issues/{key}/runs/{run}/reports "
	)
	ofIssue := routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue}
	stating := func(policy routing.Policy, names routing.KeptAnswer) routing.Policy {
		policy.KeptAnswer = names
		return policy
	}
	anID := &routing.IDRoute{Reason: "a made-up id"}
	ofComment := routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, IDs: anID}
	byKey, byID, byNothing := ruled[keyInPath], ruled[testserver.PaintByID], ruled[struct{}]
	t.Run("a free address", func(t *testing.T) {
		free := byKey(http.MethodPost, "/projects/{key}/paints", routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject})
		if refusal := apptest.StartRefusal(t, append(app.Modules(), apptest.Serving("scratch", free)), core.Deps{}); refusal != "" {
			t.Errorf("the server's start refused %q, want no refusal", refusal)
		}
	})
	for _, started := range []struct {
		why, method, path string
		bind              func(method, path string, policy routing.Policy) routing.Binding
		policy            routing.Policy
		refusal           string
	}{
		{"a row without a rule", http.MethodPost, "/artifacts/{id}/restores", byID,
			routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact, IDs: anID}, ""},
		{"a row with a KeptAnswer that the operation states", http.MethodPost, "/issues/{key}/results", byKey, stating(ofIssue, routing.KeptCheck), ""},
		{"a row with a KeptAnswer, at the sight of its path", http.MethodPost, "/issues/{key}/results", byKey, ofIssue, leavesOut + "POST /api/v2/issues/{key}/results"},
		{"a row with a KeptAnswer, at its caller's own sight", http.MethodPost, "/going-runs", byNothing,
			routing.Policy{Sight: routing.SightOwn, Scope: routing.ScopeDeployment}, leavesOut + "POST /api/v2/going-runs"},
		{"a row with Recovery", http.MethodPost, "/definitions", byNothing,
			routing.Policy{Sight: routing.SightOpenOnly, Scope: routing.ScopeSession, KeptAnswer: routing.KeptNoProject}, cannotState + "POST /api/v2/definitions (Recovery)"},
		{"a row with a KeyedFor that the operation gives", http.MethodPost, "/issues/{key}/check-in/reminders", selecting[keyInPath], stating(ofIssue, routing.KeptReminder), ""},
		{"a row with a KeyedFor that the operation leaves out", http.MethodPost, "/issues/{key}/check-in/reminders", byKey, stating(ofIssue, routing.KeptReminder),
			leavesRule + "POST /api/v2/issues/{key}/check-in/reminders (KeyedFor)"},
		{"a row with a Reread that the operation gives", http.MethodPost, "/comments/{id}/replies", rereading[testserver.PaintByID], ofComment, ""},
		{"a row with a Reread that the operation leaves out", http.MethodPost, "/comments/{id}/replies", byID, ofComment, leavesRule + "POST /api/v2/comments/{id}/replies (Reread)"},
		{"a Reread beside a judge of the kept answer", http.MethodPost, "/comments/{id}/replies", rereadingPastAJudge[testserver.PaintByID], ofComment,
			"api.Register: an operation gives Reread beside a hook that judges the kept answer, which the server would then never ask: POST /api/v2/comments/{id}/replies"},
		{"a row with a WithholdsStoredSuccess that the operation gives", http.MethodPost, "/issues/{key}/risks", withholding[keyInPath], ofIssue, ""},
		{"a row with a WithholdsStoredSuccess that the operation leaves out", http.MethodPost, "/issues/{key}/risks", byKey, ofIssue,
			leavesRule + "POST /api/v2/issues/{key}/risks (WithholdsStoredSuccess)"},
		{"a row with AuthorizeBeforeRun and a Resumes that the operation states", http.MethodPut, "/going-runs/{id}/reversal", byID,
			routing.Policy{Sight: routing.SightOwn, Scope: routing.ScopeDeployment, IDs: anID, KeptAnswer: routing.KeptNoProject, Resumes: true},
			cannotState + "PUT /api/v2/going-runs/{id}/reversal (AuthorizeBeforeRun)"},
		{"a row with a Resumes that the operation leaves out", http.MethodPut, "/going-runs/{id}/reversal", byID,
			routing.Policy{Sight: routing.SightOwn, Scope: routing.ScopeDeployment, IDs: anID, KeptAnswer: routing.KeptNoProject},
			cannotState + "PUT /api/v2/going-runs/{id}/reversal (AuthorizeBeforeRun); " + leavesRule + "PUT /api/v2/going-runs/{id}/reversal (Resumes)"},
		{"a row with BeforeClaim and KeepsDecision", http.MethodPut, "/issues/{key}/runs/{run}/reports", ruled[runInPath], ofIssue,
			cannotState + strings.Join([]string{reports + "(Recovery)", reports + "(BeforeClaim)", reports + "(AuthorizeBeforeRun)", reports + "(KeepsDecision)"}, "; ")},
	} {
		t.Run(started.why, func(t *testing.T) {
			binding := started.bind(started.method, started.path, started.policy)
			if refusal := apptest.StartRefusal(t, apptest.Replacing([]routing.Binding{binding}, started.method+" /api/v2"+started.path), core.Deps{}); refusal != started.refusal {
				t.Errorf("the server's start refused %q, want %q", refusal, started.refusal)
			}
		})
	}
}

// TestTheRouteListNamesAnOperationThatReleasesItsRefusals: RouteDeclarations reads the routes with no server
// to put an operation's hooks into its row.
func TestTheRouteListNamesAnOperationThatReleasesItsRefusals(t *testing.T) {
	t.Parallel()
	ofProject := routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject}
	for _, listed := range []struct {
		why      string
		bind     func(method, path string, policy routing.Policy) routing.Binding
		releases bool
	}{
		{"with WithholdsStoredSuccess", withholding[keyInPath], true},
		{"without it", ruled[keyInPath], false},
	} {
		t.Run(listed.why, func(t *testing.T) {
			binding := listed.bind(http.MethodPost, "/projects/{key}/paints", ofProject)
			var routes []core.Route
			for _, composed := range app.Build([]app.Module{apptest.Serving("scratch", binding)}, core.Deps{}).Routes {
				routes = append(routes, composed.Route)
			}
			declared := api.RouteDeclarations(routes)
			if len(declared) != 1 || declared[0].Path != "/api/v2/projects/{key}/paints" || declared[0].ReleasesRefusals != listed.releases {
				t.Errorf("the list holds %+v, want the one operation, which releases its refusals: %t", declared, listed.releases)
			}
		})
	}
}

type keyInPath struct {
	Key string `path:"key"`
}

type runInPath struct {
	Key string `path:"key"`
	Run string `path:"run"`
}

func ruled[I any](method, path string, policy routing.Policy) routing.Binding {
	return ruledBy[I](method, path, policy, routing.Hooks{})
}

func withholding[I any](method, path string, policy routing.Policy) routing.Binding {
	return ruledBy[I](method, path, policy, routing.Hooks{
		WithholdsStoredSuccess: func(context.Context, *routing.Request, []byte) (bool, error) { return false, nil },
	})
}

func selecting[I any](method, path string, policy routing.Policy) routing.Binding {
	return ruledBy[I](method, path, policy, routing.Hooks{
		KeyedFor: func(context.Context, *routing.Request) (routing.KeyedRule, bool) { return routing.KeyedRule{}, false },
	})
}

func rereading[I any](method, path string, policy routing.Policy) routing.Binding {
	return ruledBy[I](method, path, policy, routing.Hooks{Reread: rereadNothing})
}

func rereadingPastAJudge[I any](method, path string, policy routing.Policy) routing.Binding {
	return ruledBy[I](method, path, policy, routing.Hooks{
		Reread:                 rereadNothing,
		AuthorizeStoredSuccess: func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) { return stored, nil },
	})
}

func rereadNothing(context.Context, *routing.Request, string, int, []byte) (any, error) {
	return nil, nil
}

func ruledBy[I any](method, path string, policy routing.Policy, hooks routing.Hooks) routing.Binding {
	policy.Caller, policy.Versions = routing.Caller{Kind: routing.CallerSignedIn}, routing.OnlyV2
	owner := func(context.Context, routing.PathValues) (string, bool, error) { return "", false, nil }
	hooks.Project, hooks.DocumentOwner = owner, owner
	return routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[I, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path, operation.Policy = method, path, policy
	}), testserver.Paints, hooks)
}

const (
	revokeAtV1 = "POST /api/v1/machine-logins/{id}/revoke"
	revokeAtV2 = "DELETE /api/v2/machine-logins/{id}"
)

func movedRevoke() []app.Module {
	return apptest.Replacing([]routing.Binding{routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[testserver.PaintByID, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodDelete, "/machine-logins/{id}"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Sight: routing.SightOwn, Scope: routing.ScopeDeployment,
			Versions: routing.OnlyV2, IDs: &routing.IDRoute{Reason: "a machine login id"}, ApproveOnly: true,
		}
	}), testserver.Paints, routing.Hooks{})}, revokeAtV2)
}

// TestTheDocumentReadsTheServersPolicyOfAnOperation: the composition over an empty core.Deps, which
// the published document reads, gives an operation the policy that a server holds it to, with the
// grant to an approve-only token that the operation states.
func TestTheDocumentReadsTheServersPolicyOfAnOperation(t *testing.T) {
	t.Parallel()
	composition := app.Build(movedRevoke(), core.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the moved route: %s", strings.Join(composition.Faults, "; "))
	}
	var read routing.Policy
	for _, route := range composition.Routes {
		if route.Key() == revokeAtV2 {
			read = route.Policy()
		}
	}
	if served := testserver.ServedOperationPolicy(t, composition, revokeAtV2); !served.ApproveOnly || !reflect.DeepEqual(read, served) {
		t.Errorf("the server holds %s to %+v and the document reads %+v, want one policy, with the approve-only admission", revokeAtV2, served, read)
	}
}

// TestTheServerRefusesAnOperationWhoseGrantItsGateCannotEnforce: a server does not start with an
// operation that grants a limited token what the gate of that token cannot hold it to, as it does not
// with a row of package api, and its refusal names the operation.
func TestTheServerRefusesAnOperationWhoseGrantItsGateCannotEnforce(t *testing.T) {
	t.Parallel()
	const paintsAtV2 = "POST /api/v2/projects/{key}/paints"
	stating := func(state func(*routing.Policy)) []app.Module {
		return append(app.Modules(), apptest.Serving("scratch", routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			state(&operation.Policy)
		}), testserver.Paints, routing.Hooks{})))
	}
	type byState struct {
		Key  string `path:"key"`
		Body any
	}
	takingStates := func(states ...string) []app.Module {
		return append(app.Modules(), apptest.Serving("scratch", routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[byState, testserver.PaintOutput]) {
			operation.Policy.ApproveOnly, operation.Policy.ApproveStates = true, states
			operation.Body = routing.BodyForm{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
				"dry": reflect.TypeFor[testserver.Paint](), "wet": reflect.TypeFor[testserver.Paint](),
			}}
		}), testserver.Paints, routing.Hooks{})))
	}
	type tries struct {
		Key    string `path:"key"`
		DryRun bool   `query:"dry_run"`
		Shade  string `query:"shade"`
		Body   testserver.Paint
	}
	tried := func(key string, state func(*routing.Policy)) []app.Module {
		return append(app.Modules(), apptest.Serving("scratch", routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[tries, testserver.PaintOutput]) {
			operation.Policy.DryRunKey = key
			if state != nil {
				state(&operation.Policy)
			}
		}), testserver.Paints, routing.Hooks{})))
	}
	for _, refused := range []struct {
		why     string
		modules []app.Module
		want    string
	}{
		{"an approval-asks mark without the approve-only admission", stating(func(policy *routing.Policy) { policy.ApproveApprovalAsks = true }),
			paintsAtV2 + " limits what an approve-only token may do there and does not state ApproveOnly"},
		{"an approve-only state that its body does not take", stating(func(policy *routing.Policy) {
			policy.ApproveOnly, policy.ApproveStates = true, []string{"kept"}
		}), paintsAtV2 + " names the states kept for an approve-only token, and takes no state"},
		{"the approve-only admission to each of several operations by state", takingStates(), paintsAtV2 + " names no state for an approve-only token, and takes several operations by state, which the grant would all admit"},
		{"an approve-only state that its body does not declare", takingStates("varnished"), paintsAtV2 + " names the state varnished for an approve-only token, which it does not declare"},
		{"a delegated state that its body does not take", stating(func(policy *routing.Policy) {
			policy.Delegation, policy.DelegationState = routing.DelegationResolve, "resolved"
		}), paintsAtV2 + " names the state resolved for a delegated write, which it does not declare"},
		{"a delegation read on a write that stores", stating(func(policy *routing.Policy) { policy.DelegationRead = true }),
			paintsAtV2 + " states a computation read but is no POST computation that stores nothing"},
		{"a dry run by a key that its query does not take", stating(func(policy *routing.Policy) { policy.DryRunKey = "dry_run" }),
			paintsAtV2 + " states a dry run by dry_run, which is no boolean of its query"},
		{"a dry run by a key that is no boolean", tried("shade", nil), paintsAtV2 + " states a dry run by shade, which is no boolean of its query"},
		{"a dry run beside a computation read", tried("dry_run", func(policy *routing.Policy) { policy.DelegationRead = true }),
			paintsAtV2 + " states a dry run beside another delegation grant"},
		{"a dry run beside a delegated write", tried("dry_run", func(policy *routing.Policy) { policy.Delegation = routing.DelegationIssueComment }),
			paintsAtV2 + " states a dry run beside another delegation grant"},
		{"a dry run of a computation", tried("dry_run", func(policy *routing.Policy) { policy.Kind = routing.KindComputation }),
			paintsAtV2 + " states a dry run and stores nothing without one"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := apptest.StartRefusal(t, refused.modules, core.Deps{}); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

// TestAnOperationIsHeldToTheProjectOfItsPathAsARowIs: an operation that states no ProjectOf gets the one
// that the route table gives a row of the same path.
func TestAnOperationIsHeldToTheProjectOfItsPathAsARowIs(t *testing.T) {
	t.Parallel()
	named := map[routing.ProjectPath]bool{}
	for _, path := range []string{
		"/issues/{key}/paints", "/projects/{key}/paints", "/artifacts/{id}", "/asks/{id}/paints", "/comments/{id}", "/messages/{id}", "/results/{id}", "/paints/{id}",
	} {
		facts := testserver.PaintOperationOf(func(operation *routing.Operation[testserver.PaintByID, testserver.PaintOutput]) {
			operation.Huma.Path, operation.Policy.ProjectOf = strings.Replace(path, "{key}", "{id}", 1), routing.ProjectPathNone
		}).Facts()
		facts.Huma.Path = path
		for _, row := range requestkit.MountRowForTest(core.RouteRow{Method: http.MethodPost, Pattern: path, Versions: routing.OnlyV2}) {
			route, served := humaserve.RouteAt(facts, row.Version)
			if !served || route.Pattern != row.Pattern || route.ProjectOf != row.ProjectOf {
				t.Errorf("the operation at %s is held to the project of %v, and the row at %s to that of %v", route.Pattern, route.ProjectOf, row.Pattern, row.ProjectOf)
			}
			named[route.ProjectOf] = true
		}
	}
	if len(named) != 8 {
		t.Errorf("the 8 paths name %d kinds of project, want 7 and none", len(named))
	}
}

// TestAReadOfSeveralRecordsTakesAnOperation: GET /api/v2/reference-reads answers a single read that a
// module's typed operation serves, and with its own answer.
func TestAReadOfSeveralRecordsTakesAnOperation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	read := routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[struct{}, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodGet, "/reference-targets"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOpenOnly, Scope: routing.ScopeNoWrite, Versions: routing.OnlyV2,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		}
	}), func(context.Context, *struct{}) (*testserver.PaintOutput, error) {
		return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: "red"}}, nil
	}, routing.Hooks{})
	mux := http.NewServeMux()
	testcleanup.Add(t, app.Build(apptest.Replacing([]routing.Binding{read}, "GET /api/v2/reference-targets"), rig.Deps()).Mount(mux, t.Context()).Wait)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, rig.Request(t, http.MethodGet, "/api/v2/reference-reads?read=/api/v2/reference-targets", nil))
	var page struct {
		Items []struct {
			Status int              `json:"status"`
			Body   testserver.Paint `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK {
		t.Fatalf("the read of one record answered %d %s (%v), want 200", response.Code, response.Body, err)
	}
	if len(page.Items) != 1 || page.Items[0].Status != http.StatusOK || page.Items[0].Body.Colour != "red" {
		t.Errorf("the read of one record answered %s, want the operation's own answer", response.Body)
	}
}

// TestTheServerRefusesAModuleDefaultThatOnlyAnOperationStates: a server does not start with a module
// whose set decides for its operations who may call them or what they read and write, and its
// refusal names the module and each such field. A default that a set may give starts.
func TestTheServerRefusesAModuleDefaultThatOnlyAnOperationStates(t *testing.T) {
	t.Parallel()
	with := func(defaults routing.Policy) []app.Module {
		operation := testserver.PaintOperation(nil)
		return append(app.Modules(), apptest.Serving("scratch", routing.Bind(routing.Declare(routing.NewSet("scratch", defaults), operation), testserver.Paints, routing.Hooks{
			Project: func(context.Context, routing.PathValues) (string, bool, error) { return "", false, nil },
		})))
	}
	refusal := apptest.StartRefusal(t, with(routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Scope: routing.ScopeProject, CallerIntrospection: true,
		ResultsScope: true, ApproveOnly: true, Judge: &routing.JudgeAdmission{}, DeploysScope: true, Delegation: routing.DelegationResolve,
		DelegationRead: true, DryRunKey: "dry_run", VariesOnAsks: true,
	}), core.Deps{})
	for _, field := range []string{"Caller", "Sight", "Scope", "CallerIntrospection", "ResultsScope", "ApproveOnly", "Judge", "DeploysScope", "Delegation", "DelegationRead", "DryRunKey"} {
		if want := "module scratch: its default policy sets " + field + ", which only a route's own declaration states"; !strings.Contains(refusal, want) {
			t.Errorf("the server's start refused %q, want it to hold %q", refusal, want)
		}
	}
	if strings.Contains(refusal, "sets VariesOnAsks") {
		t.Errorf("the server's start refused VariesOnAsks, which a set may give: %q", refusal)
	}
	if refusal := apptest.StartRefusal(t, with(routing.Policy{VariesOnAsks: true}), core.Deps{}); refusal != "" {
		t.Errorf("a server with a set that gives only VariesOnAsks refused to start: %q", refusal)
	}
}

// TestAnOperationsProjectCheckReadsItsProjectHook: the project check of a composed operation reads
// the project and its privacy from the binding's Project hook. A session whose credential names one
// project writes to that project and to a public one, and is refused a private one and a path that
// names nothing.
func TestAnOperationsProjectCheckReadsItsProjectHook(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	for _, write := range []struct {
		project string
		private bool
		runs    bool
	}{
		{"BRK", true, true},
		{"SEEN", false, true},
		{"HIDDEN", true, false},
		{"", false, false},
	} {
		asked := 0
		route := composedAt(t, routing.Bind(testserver.PaintOperation(nil), testserver.Paints, routing.Hooks{
			Project: func(context.Context, routing.PathValues) (string, bool, error) {
				asked++
				return write.project, write.private, nil
			},
		}))
		ran := false
		response := rig.Send(t, route, func(w http.ResponseWriter, _ *http.Request) {
			ran = true
			w.WriteHeader(http.StatusOK)
		}, "/api/v2/projects/NOWHERE/paints", testserver.Paint{Colour: "red"})
		if asked != 1 {
			t.Errorf("project %q, private %t: the project check asked the hook %d times, want once", write.project, write.private, asked)
		}
		if ran != write.runs || !write.runs && (response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"PROJECT_SCOPE"`)) {
			t.Errorf("project %q, private %t: the write ran %t and answered %d %s, want it to run %t, and 403 PROJECT_SCOPE where it does not",
				write.project, write.private, ran, response.Code, response.Body.String(), write.runs)
		}
	}
}

const (
	paintedDocument   = "/api/v2/scratch/artifacts/{id}/paint"
	paintedDocumentID = "0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b10"
)

func paintedDocumentOf(project string) routing.Binding {
	read := testserver.PaintOperationOf(func(operation *routing.Operation[testserver.PaintByID, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodGet, strings.TrimPrefix(paintedDocument, "/api/v2")
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightUntilPrivate,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
			IDs:  &routing.IDRoute{Reason: "a painted document's id"}, Refusals: []apicode.Refusal{core.DocumentMissingRefusal},
		}
	})
	return routing.Bind(read, testserver.Paints, routing.Hooks{
		DocumentOwner: func(_ context.Context, path routing.PathValues) (string, bool, error) {
			if path.PathValue("id") != paintedDocumentID {
				return "", false, nil
			}
			return project, project == "HIDDEN", nil
		},
	})
}

// TestAnOperationsDocumentCheckReadsItsDocumentOwnerHook: the hidden-document check of a composed
// operation reads the document's project from the binding's DocumentOwner hook, and answers a
// document of a project the caller does not see as one that does not exist.
func TestAnOperationsDocumentCheckReadsItsDocumentOwnerHook(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	for project, status := range map[string]int{"SEEN": http.StatusOK, "": http.StatusOK, "HIDDEN": http.StatusNotFound} {
		response := rig.Send(t, composedAt(t, paintedDocumentOf(project)), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
			strings.Replace(paintedDocument, "{id}", paintedDocumentID, 1), nil)
		if response.Code != status {
			t.Errorf("a document of project %q answered %d %s, want %d", project, response.Code, response.Body.String(), status)
		}
	}
}

// TestAnOperationsShortIDIsResolvedByItsIDHook: a composed operation that takes an id written short
// resolves it through the binding's ID hook, which gets what the caller sees, the path's hole and the
// prefix; the handler reads the whole id. A prefix the hook finds nothing for answers the route's own
// 404, and one of a row that the caller does not see answers the same.
func TestAnOperationsShortIDIsResolvedByItsIDHook(t *testing.T) {
	t.Parallel()
	const prefix, hidden, whole = "0c0f8f1e", "feedbeef", "0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b10"
	rig := testserver.NewOperationRig(t)
	read := testserver.PaintOperationOf(func(operation *routing.Operation[testserver.PaintByID, testserver.PaintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodGet, "/paints/{id}"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
			IDs:  &routing.IDRoute{Kind: "paint", NotFound: apicode.NotFound},
		}
	})
	route := composedAt(t, routing.Bind(read, testserver.Paints, routing.Hooks{
		ID: func(_ context.Context, viewer any, _ routing.PathValues, hole, written string) (string, error) {
			switch {
			case hole == "id" && written == prefix:
				return whole, nil
			case hole == "id" && written == hidden && viewer.(model.Viewer).All:
				return hidden + whole[len(hidden):], nil
			}
			return "", nil
		},
	}))
	var seen string
	handler := func(w http.ResponseWriter, r *http.Request) {
		seen = r.PathValue("id")
		w.WriteHeader(http.StatusOK)
	}
	if response := rig.Send(t, route, handler, "/api/v2/paints/"+prefix, nil); response.Code != http.StatusOK || seen != whole {
		t.Errorf("the short id %s answered %d %s and its handler read %q, want 200 and %s", prefix, response.Code, response.Body.String(), seen, whole)
	}
	free := rig.Send(t, route, handler, "/api/v2/paints/deadbeef", nil)
	if free.Code != http.StatusNotFound {
		t.Errorf("a short id the hook finds nothing for answered %d %s, want 404", free.Code, free.Body.String())
	}
	unseen := rig.Send(t, route, handler, "/api/v2/paints/"+hidden, nil)
	if unseen.Code != free.Code || strings.ReplaceAll(unseen.Body.String(), hidden, "deadbeef") != free.Body.String() {
		t.Errorf("a short id of a row that the caller does not see answered %d %s, and a free one %d %s, want one answer", unseen.Code, unseen.Body, free.Code, free.Body)
	}
}

func served(t *testing.T, deps core.Deps, bindings ...routing.Binding) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	testcleanup.Add(t, app.Build(append(app.Modules(), apptest.Serving("scratch", bindings...)), deps).Mount(mux, t.Context()).Wait)
	return mux
}

// TestAnOperationsChainRefusesAPrivateProjectItsHookNames: a session whose credential names BRK
// reaches a public project through an operation's chain and is refused a private one, and the
// binding's Project hook alone says which the path names. The same project, named public by the
// hook, is written to.
func TestAnOperationsChainRefusesAPrivateProjectItsHookNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	private, ran := false, 0
	server := served(t, rig.Deps(), routing.Bind(testserver.PaintOperation(nil), func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
		ran++
		return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: "red"}}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "HIDDEN", private, nil },
	}))
	for _, private = range []bool{false, true} {
		ran = 0
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/HIDDEN/paints", testserver.Paint{Colour: "red"}))
		if private && (ran != 0 || response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"PROJECT_SCOPE"`)) {
			t.Errorf("the project the hook names private answered %d %s and ran the handler %d times, want 403 PROJECT_SCOPE and no run",
				response.Code, response.Body.String(), ran)
		}
		if !private && (ran != 1 || response.Code != http.StatusOK) {
			t.Errorf("the project the hook names public answered %d %s and ran the handler %d times, want 200 and one run",
				response.Code, response.Body.String(), ran)
		}
	}
}

// TestAnOperationForFullMembersIsServedToNoLimitedMember: a policy that states FullMembersOnly holds an
// operation as it holds a row, before any layer that reads the project of the path.
func TestAnOperationForFullMembersIsServedToNoLimitedMember(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	ran := 0
	server := served(t, rig.Deps(), routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Policy.FullMembersOnly = true
	}), func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
		ran++
		return &testserver.PaintOutput{Status: http.StatusOK, Body: testserver.Paint{Colour: "red"}}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) {
			return apitest.BrokerTestProject, false, nil
		},
	}))
	for _, member := range []struct {
		kind, holds  string
		status, runs int
	}{
		{"full", `"colour":"red"`, http.StatusOK, 1},
		{"restricted", "POST /api/v2/projects/{key}/paints is served to no restricted member", http.StatusForbidden, 0},
	} {
		apitest.SeedExec(t, rig.Deps().Store, "make the caller a "+member.kind+" member", `insert into people (email, member_kind) values ($1, $2)
			on conflict (email) do update set member_kind = excluded.member_kind`, apitest.BrokerTestPerson, member.kind)
		ran = 0
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/paints", testserver.Paint{Colour: "red"}))
		if response.Code != member.status || ran != member.runs || !strings.Contains(response.Body.String(), member.holds) {
			t.Errorf("a %s member was answered %d %s and ran the handler %d times, want %d with %s and %d runs",
				member.kind, response.Code, response.Body.String(), ran, member.status, member.holds, member.runs)
		}
	}
}

// TestAKeyedWriteIsHeldToItsModulesHooks: a write sent with an Idempotency-Key asks the binding's
// AuthorizeRequestKey hook before its key is looked up, and AuthorizeStoredSuccess, which gets the
// stored answer's body, before that answer is given again: what the hook answers is what the caller
// gets. A refusal of either answers the request and the handler does not run. A write without a key
// asks neither.
func TestAKeyedWriteIsHeldToItsModulesHooks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	refusal := apicode.Refuse(apicode.ProjectScope, "no longer the project's painter")
	var keyRefusal, storedRefusal error
	var cut []byte
	var asked []string
	server := served(t, rig.Deps(), routing.Bind(testserver.PaintOperation(nil), func(_ context.Context, in *testserver.PaintInput) (*testserver.PaintOutput, error) {
		asked = append(asked, "the handler")
		return &testserver.PaintOutput{Status: http.StatusOK, Body: in.Body}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
		AuthorizeRequestKey: func(_ context.Context, request *routing.Request) error {
			asked = append(asked, "the key of "+request.PathValue("key"))
			return keyRefusal
		},
		AuthorizeStoredSuccess: func(_ context.Context, request *routing.Request, stored []byte) ([]byte, error) {
			var paint testserver.Paint
			if err := json.Unmarshal(stored, &paint); err != nil {
				t.Errorf("the hook is given %q, want the stored answer's body: %v", stored, err)
			}
			asked = append(asked, "the stored "+paint.Colour+" of "+request.PathValue("key"))
			if cut != nil {
				return cut, storedRefusal
			}
			return stored, storedRefusal
		},
	}))
	for _, sent := range []struct {
		why, key      string
		refuse        *error
		asked         []string
		cut           string
		refused, kept bool
	}{
		{why: "with no key", asked: []string{"the handler"}},
		{why: "with a new key", key: "one", asked: []string{"the key of BRK", "the handler"}},
		{why: "again", key: "one", asked: []string{"the key of BRK", "the stored red of BRK"}, kept: true},
		{why: "again, its stored answer cut", key: "one", cut: `{"colour":"dim"}`, asked: []string{"the key of BRK", "the stored red of BRK"}, kept: true},
		{why: "again, its stored answer refused", key: "one", refuse: &storedRefusal, asked: []string{"the key of BRK", "the stored red of BRK"}, refused: true},
		{why: "again, its key refused", key: "one", refuse: &keyRefusal, asked: []string{"the key of BRK"}, refused: true},
		{why: "with another key, refused", key: "two", refuse: &keyRefusal, asked: []string{"the key of BRK"}, refused: true},
	} {
		asked, keyRefusal, storedRefusal, cut = nil, nil, nil, nil
		colour := `"colour":"red"`
		if sent.cut != "" {
			cut, colour = []byte(sent.cut), `"colour":"dim"`
		}
		if sent.refuse != nil {
			*sent.refuse = refusal
		}
		request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/paints", testserver.Paint{Colour: "red"})
		if sent.key != "" {
			request.Header.Set("Idempotency-Key", sent.key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if !slices.Equal(asked, sent.asked) {
			t.Errorf("a write sent %s asked %q, want %q", sent.why, asked, sent.asked)
		}
		if sent.refused {
			if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), refusal.Message) || strings.Contains(response.Body.String(), "red") {
				t.Errorf("a write sent %s answered %d %s, want the hook's 403 alone", sent.why, response.Code, response.Body)
			}
			continue
		}
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), colour) || (response.Header().Get("Idempotency-Replayed") == "?1") != sent.kept {
			t.Errorf("a write sent %s answered %d %v %s, want the paint's 200, replayed: %t", sent.why, response.Code, response.Header(), response.Body, sent.kept)
		}
	}
}

// TestAPutAndADeleteThatHumaReadsRunOnceUnderOneKey: a PUT and a DELETE whose input Huma reads take an
// Idempotency-Key as a row does. A repeat gets the first answer and the handler does not run, and a
// request under another key runs it.
func TestAPutAndADeleteThatHumaReadsRunOnceUnderOneKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			ran := 0
			binding := routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
				operation.Huma.Method, operation.Policy.Versions = method, routing.OnlyV2
			}), func(_ context.Context, in *testserver.PaintInput) (*testserver.PaintOutput, error) {
				ran++
				return &testserver.PaintOutput{Body: testserver.Paint{Colour: fmt.Sprintf("%s %d", in.Body.Colour, ran)}}, nil
			}, routing.Hooks{
				Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
			})
			if at, _ := binding.Facts().At(2); at.Reader != routing.ReadByHuma {
				t.Fatalf("the input of the %s has the reader %d, want Huma", method, at.Reader)
			}
			server := served(t, rig.Deps(), binding)
			send := func(key string) *httptest.ResponseRecorder {
				request := rig.Request(t, method, "/api/v2/projects/BRK/paints", testserver.Paint{Colour: "red"})
				request.Header.Set("Idempotency-Key", method+"-"+key)
				response := httptest.NewRecorder()
				server.ServeHTTP(response, request)
				return response
			}
			first, again := send("one"), send("one")
			if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"colour":"red 1"`) {
				t.Fatalf("the first %s answered %d %s, want the 200 of its first run", method, first.Code, first.Body)
			}
			if ran != 1 || again.Code != first.Code || again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "?1" {
				t.Errorf("the %s sent again under its key ran the handler %d times and answered %d %v %s, want one run and the first answer, replayed", method, ran, again.Code, again.Header(), again.Body)
			}
			ran = 1
			if other := send("two"); ran != 2 || !strings.Contains(other.Body.String(), `"colour":"red 2"`) {
				t.Errorf("the %s under another key answered %d %s, want the answer of a run of its own", method, other.Code, other.Body)
			}
		})
	}
}

// TestAnOperationWithholdsAKeptAnswerAsARowDoes: each write of an operation with the hook
// WithholdsStoredSuccess is answered as the same write is at a row with that rule. A repeat gets the kept
// answer, or a refusal that says that the write stands where the rule withholds the answer, or the rule's
// own error. A refused write keeps no answer, so it runs again under its key.
func TestAnOperationWithholdsAKeptAnswerAsARowDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	refusal := apicode.Refuse(apicode.ProjectScope, "no longer the project's painter")
	var asked []string
	var withheld bool
	var judged, written error
	write := func(project string) (testserver.Paint, error) {
		asked = append(asked, "the handler of "+project)
		return testserver.Paint{Colour: "red"}, written
	}
	withholds := func(project string, stored []byte) (bool, error) {
		var paint testserver.Paint
		if err := json.Unmarshal(stored, &paint); err != nil {
			t.Errorf("the rule is given %q, want the stored answer's body: %v", stored, err)
		}
		asked = append(asked, "the stored "+paint.Colour+" of "+project)
		return withheld, judged
	}
	refusals := []apicode.Refusal{core.ProjectNotCoveredRefusal}
	operation := served(t, rig.Deps(), routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Policy.Refusals = refusals
	}), func(_ context.Context, in *testserver.PaintInput) (*testserver.PaintOutput, error) {
		paint, err := write(in.Key)
		if err != nil {
			return nil, err
		}
		return &testserver.PaintOutput{Status: http.StatusOK, Body: paint}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
		WithholdsStoredSuccess: func(_ context.Context, request *routing.Request, stored []byte) (bool, error) {
			return withholds(request.PathValue("key"), stored)
		},
	}))
	row := http.NewServeMux()
	rowServer := app.MountTableForTest(testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
		return core.RouteRow{
			Method: http.MethodPost, Pattern: "/projects/{key}/varnishes", Versions: routing.OnlyV2, Description: "Varnish the project.",
			Resource: "varnishes", Kind: routing.KindCollection,
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
			Body:     routing.RequestBody{Kind: routing.BodyJSON, Type: testserver.Paint{}},
			Shape:    core.RouteShape{Status: http.StatusOK, Response: testserver.Paint{}},
			Refusals: refusals,
			Handler: func(w http.ResponseWriter, r *http.Request) {
				paint, err := write(r.PathValue("key"))
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				core.WriteJSON(w, http.StatusOK, paint)
			},
			WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) { return withholds(r.PathValue("key"), stored) },
		}
	}))(row, t.Context(), rig.Deps())
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, rowServer) })
	const handler, stored, paint = "the handler of BRK", "the stored red of BRK", `"colour":"red"`
	for _, sent := range []struct {
		why, key         string
		withheld         bool
		judged, written  error
		asked            string
		status           int
		says             string
		replayed, paints bool
	}{
		{why: "with a new key", key: "one", asked: handler, status: http.StatusOK, says: paint, paints: true},
		{why: "again", key: "one", asked: stored, status: http.StatusOK, says: paint, replayed: true, paints: true},
		{why: "again, its answer withheld", key: "one", withheld: true, asked: stored, status: http.StatusOK, says: apicode.AnswerNotKept.Name(), replayed: true},
		{why: "again, its rule refusing", key: "one", judged: refusal, asked: stored, status: http.StatusForbidden, says: refusal.Message},
		{why: "with another key, refused", key: "two", written: refusal, asked: handler, status: http.StatusForbidden, says: refusal.Message},
		{why: "again after its refusal", key: "two", asked: handler, status: http.StatusOK, says: paint, paints: true},
		{why: "again after its success", key: "two", asked: stored, status: http.StatusOK, says: paint, replayed: true, paints: true},
	} {
		withheld, judged, written = sent.withheld, sent.judged, sent.written
		answers := map[string]*httptest.ResponseRecorder{}
		for noun, server := range map[string]http.Handler{"paints": operation, "varnishes": row} {
			asked = nil
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun, testserver.Paint{Colour: "red"})
			request.Header.Set("Idempotency-Key", sent.key+"-"+noun)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if !slices.Equal(asked, []string{sent.asked}) {
				t.Errorf("a write of %s sent %s asked %q, want %q alone", noun, sent.why, asked, sent.asked)
			}
			body := response.Body.String()
			if response.Code != sent.status || !strings.Contains(body, sent.says) || strings.Contains(body, paint) != sent.paints ||
				(response.Header().Get("Idempotency-Replayed") == "?1") != sent.replayed {
				t.Errorf("a write of %s sent %s answered %d %v %s, want %d that says %q, replayed: %t", noun, sent.why, response.Code, response.Header(), body, sent.status, sent.says, sent.replayed)
			}
			response.Header().Del("Idempotency-Key")
			answers[noun] = response
		}
		got, want := answers["paints"], answers["varnishes"]
		if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("sent %s, the operation answered %d %v %s, and the row %d %v %s",
				sent.why, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
		}
	}
}

type triedPaintInput struct {
	Key    string `path:"key"`
	DryRun bool   `query:"dry_run"`
	Body   testserver.Paint
}

// TestADryRunThatTheQueryNamesLeavesItsKeyFree: an operation whose request Huma reads selects its dry runs
// by their query. Each dry run runs, and the write under the same key runs after them, once.
func TestADryRunThatTheQueryNamesLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	var ran []bool
	server := served(t, rig.Deps(), routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[triedPaintInput, testserver.PaintOutput]) {
		operation.Policy.Versions = routing.OnlyV2
	}), func(_ context.Context, in *triedPaintInput) (*testserver.PaintOutput, error) {
		ran = append(ran, in.DryRun)
		return &testserver.PaintOutput{Status: http.StatusOK, Body: in.Body}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
		KeyedFor: func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
			return routing.KeyedRule{Unkeyed: true}, slices.Equal(request.Values["dry_run"], []string{"true"})
		},
	}))
	for _, sent := range []struct {
		query    string
		replayed bool
	}{{"?dry_run=true", false}, {"?dry_run=true", false}, {"", false}, {"", true}} {
		request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/paints"+sent.query, testserver.Paint{Colour: "red"})
		request.Header.Set(contracts.IdempotencyKeyHeader, "tried-first")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if replayed := response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"; response.Code != http.StatusOK || replayed != sent.replayed {
			t.Errorf("the write with the query %q answered %d %v %s, want %d, replayed: %t", sent.query, response.Code, response.Header(), response.Body, http.StatusOK, sent.replayed)
		}
	}
	if want := []bool{true, true, false}; !slices.Equal(ran, want) {
		t.Errorf("the handler ran as a dry run: %v, want %v", ran, want)
	}
}

// TestAnOperationSelectsTheRequestsThatTakeNoKey by their body, which the server's decoder has read at an
// address that was served before and of which only the bytes are there at a new one. A request that takes no
// key runs the write each time it is sent. A step of an invocation takes its key where the rule says so, and
// the binding's own hook judges its kept answer.
func TestAnOperationSelectsTheRequestsThatTakeNoKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	rules := map[string]routing.KeyedRule{"blue": {Unkeyed: true}, "green": {Unkeyed: true, KeyedInInvocation: true}}
	for _, address := range []struct {
		why    string
		change func(*routing.Operation[testserver.PaintInput, testserver.PaintOutput])
		colour func(*routing.Request) (string, error)
	}{
		{"served before", nil, func(request *routing.Request) (string, error) {
			colour := request.Body.(testserver.Paint).Colour
			if member := string(request.Members["colour"]); member != strconv.Quote(colour) {
				return "", fmt.Errorf("the member colour is %s, and the body says %q", member, colour)
			}
			return colour, nil
		}},
		{"new", func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
			operation.Policy.Versions = routing.OnlyV2
		}, func(request *routing.Request) (string, error) {
			var paint testserver.Paint
			err := routing.ReadJSON(request.Raw, &paint)
			return paint.Colour, err
		}},
	} {
		t.Run(address.why, func(t *testing.T) {
			var runs, judged int
			server := served(t, rig.Deps(), routing.Bind(testserver.PaintOperation(address.change), func(_ context.Context, in *testserver.PaintInput) (*testserver.PaintOutput, error) {
				runs++
				return &testserver.PaintOutput{Status: http.StatusOK, Body: in.Body}, nil
			}, routing.Hooks{
				Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
				AuthorizeStoredSuccess: func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
					judged++
					return stored, nil
				},
				KeyedFor: func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
					colour, err := address.colour(request)
					if err != nil {
						t.Errorf("the hook cannot read the request: %v", err)
					}
					rule, selected := rules[colour]
					return rule, selected
				},
			}))
			for _, sent := range []struct {
				colour string
				step   bool
				runs   int
			}{{"red", false, 1}, {"red", true, 1}, {"blue", false, 2}, {"blue", true, 2}, {"green", false, 2}, {"green", true, 1}} {
				runs, judged = 0, 0
				var repeat *httptest.ResponseRecorder
				for range 2 {
					request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/paints", testserver.Paint{Colour: sent.colour})
					request.Header.Set(contracts.IdempotencyKeyHeader, address.why[:3]+"-"+sent.colour+"-"+strconv.FormatBool(sent.step))
					if sent.step {
						request.Header.Set(contracts.DispatchInvocationIDHeader, address.why[:3]+"-"+sent.colour)
						request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
					}
					repeat = httptest.NewRecorder()
					server.ServeHTTP(repeat, request)
				}
				replayed := repeat.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
				if runs != sent.runs || judged != 2-sent.runs || replayed != (sent.runs == 1) || repeat.Code != http.StatusOK || !strings.Contains(repeat.Body.String(), sent.colour) {
					t.Errorf("a %s paint, a step of an invocation: %t, sent twice ran %d times, asked the binding's own hook %d times and answered %d %v %s, want %d runs",
						sent.colour, sent.step, runs, judged, repeat.Code, repeat.Header(), repeat.Body, sent.runs)
				}
			}
		})
	}
}

type paintedPost struct {
	ID   string  `json:"id"`
	Body *string `json:"body,omitempty"`
}

type paintedPostOutput struct{ Body paintedPost }

// TestAnOperationRereadsAKeptAnswerAsARowDoes: an operation and a row with one rule for a repeat, each
// sent the same writes. The rule reads what was written as it is now, also where the body that was kept or the one
// of now is empty. A kept success with no body goes back as it was kept.
func TestAnOperationRereadsAKeptAnswerAsARowDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	refusal, refusals := apicode.Refuse(apicode.ProjectScope, "no longer the project's painter"), []apicode.Refusal{core.ProjectNotCoveredRefusal}
	var asked []string
	var now *string
	var refused, judged error
	write := func(project string) (paintedPost, error) {
		asked = append(asked, "the handler of "+project)
		return paintedPost{ID: "the post", Body: now}, refused
	}
	reread := func(project, id string, status int, stored []byte) (paintedPost, error) {
		var kept paintedPost
		if err := json.Unmarshal(stored, &kept); err != nil || kept.Body == nil {
			t.Errorf("the rule is given the kept answer %q, want one with a body: %v", stored, err)
			return kept, judged
		}
		asked = append(asked, fmt.Sprintf("%s of %s, kept with %d as %q", id, project, status, *kept.Body))
		return paintedPost{ID: id, Body: now}, judged
	}
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Versions: routing.OnlyV2, Refusals: refusals,
	}
	operation := served(t, rig.Deps(), routing.Bind(routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[testserver.PaintInput, paintedPostOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/paints", Description: "Write a post in paint."}, Policy: policy,
	}), func(_ context.Context, in *testserver.PaintInput) (*paintedPostOutput, error) {
		post, err := write(in.Key)
		if err != nil {
			return nil, err
		}
		return &paintedPostOutput{Body: post}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
		Reread: func(_ context.Context, request *routing.Request, id string, status int, stored []byte) (any, error) {
			return reread(request.PathValue("key"), id, status, stored)
		},
	}))
	row := http.NewServeMux()
	rowServer := app.MountTableForTest(testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
		return core.RouteRow{
			Method: http.MethodPost, Pattern: "/projects/{key}/varnishes", Versions: policy.Versions, Description: "Write a post in varnish.",
			Resource: "varnishes", Kind: routing.KindCollection,
			Caller: policy.Caller, Sight: policy.Sight, Scope: policy.Scope, ProjectOf: policy.ProjectOf,
			Body:     routing.RequestBody{Kind: routing.BodyJSON, Type: testserver.Paint{}},
			Shape:    core.RouteShape{Status: http.StatusOK, Response: paintedPost{}},
			Refusals: refusals,
			Handler: func(w http.ResponseWriter, r *http.Request) {
				post, err := write(r.PathValue("key"))
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				core.WriteJSON(w, http.StatusOK, post)
			},
			Reread: func(_ *core.Server, w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
				post, err := reread(r.PathValue("key"), id, status, stored)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				s.WriteRefreshed(w, r, status, stored, post)
			},
		}
	}))(row, t.Context(), rig.Deps())
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, rowServer) })
	handler, wet, empty := []string{"the handler of BRK"}, []string{`the post of BRK, kept with 200 as "wet"`}, []string{`the post of BRK, kept with 200 as ""`}
	for _, sent := range []struct {
		why, key string
		now      *string
		refused  error
		judged   error
		asked    []string
		status   int
		says     string
		replayed bool
	}{
		{why: "with a new key", key: "one", now: new("wet"), asked: handler, status: http.StatusOK, says: `"body":"wet"`},
		{why: "again, the post changed since", key: "one", now: new("dry"), asked: wet, status: http.StatusOK, says: `"body":"dry"`, replayed: true},
		{why: "again, the post emptied since", key: "one", now: new(""), asked: wet, status: http.StatusOK, says: `"body":""`, replayed: true},
		{why: "again, its rule refusing", key: "one", now: new("dry"), judged: refusal, asked: wet, status: http.StatusForbidden, says: refusal.Message, replayed: true},
		{why: "with a new key, its body empty", key: "two", now: new(""), asked: handler, status: http.StatusOK, says: `"body":""`},
		{why: "again after an empty body", key: "two", now: new("dry"), asked: empty, status: http.StatusOK, says: `"body":"dry"`, replayed: true},
		{why: "with a new key, no body in its answer", key: "three", asked: handler, status: http.StatusOK, says: `"id":"the post"`},
		{why: "again after an answer with no body", key: "three", now: new("dry"), status: http.StatusOK, says: `"id":"the post"`, replayed: true},
		{why: "with a new key, refused", key: "four", refused: refusal, asked: handler, status: http.StatusForbidden, says: refusal.Message},
		{why: "again after a refusal", key: "four", now: new("dry"), status: http.StatusForbidden, says: refusal.Message, replayed: true},
	} {
		now, refused, judged = sent.now, sent.refused, sent.judged
		answers := map[string]*httptest.ResponseRecorder{}
		for noun, server := range map[string]http.Handler{"paints": operation, "varnishes": row} {
			asked = nil
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun, testserver.Paint{Colour: "red"})
			request.Header.Set("Idempotency-Key", sent.key+"-"+noun)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if !slices.Equal(asked, sent.asked) {
				t.Errorf("a write of %s sent %s asked %q, want %q", noun, sent.why, asked, sent.asked)
			}
			if body := response.Body.String(); response.Code != sent.status || !strings.Contains(body, sent.says) ||
				(response.Header().Get("Idempotency-Replayed") == "?1") != sent.replayed {
				t.Errorf("a write of %s sent %s answered %d %v %s, want %d that says %q, replayed: %t", noun, sent.why, response.Code, response.Header(), body, sent.status, sent.says, sent.replayed)
			}
			response.Header().Del("Idempotency-Key")
			answers[noun] = response
		}
		got, want := answers["paints"], answers["varnishes"]
		if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("sent %s, the operation answered %d %v %s, and the row %d %v %s",
				sent.why, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
		}
	}
}

// TestATypedWriteRunsAgainAfterAConflict: a typed handler returns the error that Postgres ended its
// statement with, and Huma writes the answer. The attempts of a write still learn of the conflict.
func TestATypedWriteRunsAgainAfterAConflict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	deps := rig.Deps()
	const read = "select 7486"
	var conflicts, runs int
	server := served(t, deps, routing.Bind(testserver.PaintOperation(nil), func(ctx context.Context, in *testserver.PaintInput) (*testserver.PaintOutput, error) {
		if runs++; runs <= conflicts {
			if err := store.AttemptFrom(ctx).ArmConflict(store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: read}); err != nil {
				t.Fatal(err)
			}
			_, err := deps.Store.Pool.Exec(ctx, read)
			return nil, err
		}
		return &testserver.PaintOutput{Status: http.StatusOK, Body: in.Body}, nil
	}, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil },
	}))
	for _, sent := range []struct {
		why, key                string
		conflicts, runs, status int
		says                    string
	}{
		{why: "with no key", conflicts: 1, runs: 2, status: http.StatusOK, says: "red"},
		{why: "with a key", key: "met", conflicts: 1, runs: 2, status: http.StatusOK, says: "red"},
		{why: "with no key and a conflict each time", conflicts: core.MaxWriteAttempts, runs: core.MaxWriteAttempts, status: http.StatusServiceUnavailable, says: apicode.WriteConflict.Name()},
		{why: "with a key and a conflict each time", key: "lost", conflicts: core.MaxWriteAttempts, runs: core.MaxWriteAttempts, status: http.StatusServiceUnavailable, says: apicode.WriteConflict.Name()},
	} {
		conflicts, runs = sent.conflicts, 0
		request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/paints", testserver.Paint{Colour: "red"})
		if sent.key != "" {
			request.Header.Set("Idempotency-Key", sent.key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if runs != sent.runs || response.Code != sent.status || !strings.Contains(response.Body.String(), sent.says) {
			t.Errorf("a write sent %s ran %d times and answered %d %s, want %d runs and %d %s", sent.why, runs, response.Code, response.Body, sent.runs, sent.status, sent.says)
		}
	}
}

// TestATypedWriteNamesItsRecipientsAsARowDoes: a typed write, whose answer Huma writes, answers the
// bytes and the headers that the same write answers through WriteJSON, its write_recipients
// included, sent alone, sent with an Idempotency-Key, and replayed from that key.
func TestATypedWriteNamesItsRecipientsAsARowDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	hooks := routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil }}
	answer := testserver.Paint{Colour: "red & <blue>"}
	typed := routing.Bind(testserver.PaintOperation(nil), func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
		return &testserver.PaintOutput{Status: http.StatusCreated, Body: answer}, nil
	}, hooks)
	written := routing.BindHandler(routing.Generated(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Huma.Path = "/projects/{key}/varnishes"
	})), func(w http.ResponseWriter, _ *http.Request) { routing.WriteJSON(w, http.StatusCreated, answer) }, hooks).AtServedAddress()
	server := served(t, rig.Deps(), typed, written)
	for _, sent := range []struct{ why, key string }{{"alone", ""}, {"with a key", "a-key"}, {"replayed", "a-key"}} {
		answers := map[string]*httptest.ResponseRecorder{}
		for _, noun := range []string{"paints", "varnishes"} {
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun, testserver.Paint{Colour: "red"})
			if sent.key != "" {
				request.Header.Set("Idempotency-Key", sent.key+"-"+noun)
			}
			answers[noun] = httptest.NewRecorder()
			server.ServeHTTP(answers[noun], request)
			header := answers[noun].Header()
			if echoed := header.Get("Idempotency-Key"); echoed != request.Header.Get("Idempotency-Key") {
				t.Errorf("sent %s, the write of %s gives back the key %q, want %q", sent.why, noun, echoed, request.Header.Get("Idempotency-Key"))
			}
			header.Del("Idempotency-Key")
		}
		got, want := answers["paints"], answers["varnishes"]
		if want.Code != http.StatusCreated || !strings.Contains(want.Body.String(), `"write_recipients":`) ||
			(want.Header().Get("Idempotency-Replayed") == "?1") != (sent.why == "replayed") {
			t.Fatalf("sent %s, the write through WriteJSON answered %d %v %s, want 201 naming its recipients", sent.why, want.Code, want.Header(), want.Body.String())
		}
		if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("sent %s, the typed write answered %d %v %s, and the write through WriteJSON %d %v %s",
				sent.why, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
		}
	}
}

// TestTheCompositionAsksForTheHooksThatAPolicyReads: an operation needs a hook only where a layer of
// its policy reads one, so a binding that gives none is refused there and no nil hook is reached at
// a request.
func TestTheCompositionAsksForTheHooksThatAPolicyReads(t *testing.T) {
	t.Parallel()
	read := func(sight routing.SightClass, ids *routing.IDRoute) routing.Policy {
		return routing.Policy{Sight: sight, IDs: ids, Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}}
	}
	for _, needing := range []struct {
		why, method, path string
		policy            routing.Policy
		want              routing.HookNeeds
	}{
		{"a write to a project", http.MethodPost, "/projects/{key}/paints", routing.Policy{Scope: routing.ScopeProject, Sight: routing.SightPath}, routing.HookNeeds{Project: true}},
		{"a write to the deployment", http.MethodPost, "/paints", routing.Policy{Scope: routing.ScopeDeployment, Sight: routing.SightOwn}, routing.HookNeeds{}},
		{"a read of a document no statement holds yet", http.MethodGet, "/scratch/artifacts/{id}", read(routing.SightUntilPrivate, &routing.IDRoute{Reason: "a document id"}), routing.HookNeeds{DocumentOwner: true}},
		{"a read of a document its sight class holds", http.MethodGet, "/scratch/artifacts/{id}", read(routing.SightPath, &routing.IDRoute{Reason: "a document id"}), routing.HookNeeds{}},
		{"an id written short", http.MethodGet, "/paints/{id}", read(routing.SightDeployment, &routing.IDRoute{Kind: "paint"}), routing.HookNeeds{ID: true}},
		{"a block id written short", http.MethodGet, "/paints/{id}/blocks/{block_id}", read(routing.SightDeployment, &routing.IDRoute{Blocks: true}), routing.HookNeeds{ID: true}},
		{"an id taken whole", http.MethodGet, "/paints/{id}", read(routing.SightDeployment, &routing.IDRoute{Reason: "a paint id"}), routing.HookNeeds{}},
	} {
		facts := routing.OperationFacts{Huma: huma.Operation{Method: needing.method, Path: needing.path}, Policy: needing.policy}
		if got := api.OperationNeeds(facts); got != needing.want {
			t.Errorf("%s needs %+v, want %+v", needing.why, got, needing.want)
		}
	}
}
