//go:build !race

package api

import (
	"go/ast"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The guard is static, as the copy-lock and keyed-write guards whose graph it reads are: the race
// detector adds nothing to it.

// writingCheckFunction is the check every prose route calls, as the call graph names it.
const writingCheckFunction = "api.server.writingCheck"

// writingCheckMethods are the methods a write takes a body on.
func writingCheckMethods(method string) bool {
	return method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut
}

// writingRouteHandlers is the handlers of every POST, PATCH and PUT route of the table, by route.
func writingRouteHandlers(t *testing.T, graph *lockGraph) map[string][]*lockFunction {
	return routeTableHandlers(t, graph, func(name string) bool {
		method, _, _ := strings.Cut(name, " ")
		return writingCheckMethods(method)
	})
}

// reachesWritingCheck reports whether running one of handlers runs writingCheck, anywhere in what
// the handler runs inside package api.
func reachesWritingCheck(graph *lockGraph, handlers []*lockFunction) bool {
	return routeReaches(graph, handlers, func(call *ast.CallExpr) bool {
		return calledFunctionName(graph, call) == writingCheckFunction
	})
}

// TestTheRegistryRoutesThatCarryProse holds the registry to the five ask routes the decision-block
// rule leaves alone, at /api/v1: the writing check reads every one of them, and the decision-block
// rule still exempts each. A JSON handoff, a related-project link and a going request carry no
// prose a person reads.
func TestTheRegistryRoutesThatCarryProse(t *testing.T) {
	t.Parallel()
	requests := mountedRequests()
	for _, name := range []string{
		"POST /api/v1/issues/{key}/asks", "POST /api/v1/artifacts/{id}/asks", "PATCH /api/v1/asks/{id}",
		"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve",
	} {
		if !slices.ContainsFunc(requests[name], requestCarriesProse) {
			t.Errorf("%s carries no prose, want the ask's own words read", name)
		}
		if _, exempt := decisionBlockExempt[name]; !exempt {
			t.Errorf("%s is no longer in decisionBlockExempt; the writing check leaves that rule alone", name)
		}
	}
	for _, name := range []string{"POST /api/v1/issues/{key}/handoffs/{phase}", "POST /api/v1/projects/{key}/related", "POST /api/v1/going/requests"} {
		if _, mounted := requests[name]; !mounted {
			t.Errorf("%s is no mounted route", name)
		}
		if slices.ContainsFunc(requests[name], requestCarriesProse) {
			t.Errorf("%s carries prose, want none: it is no prose a person reads", name)
		}
	}
}

// TestEveryRouteThatTakesProseReachesTheWritingCheck holds every POST, PATCH or PUT route of the
// table, at both versions, whose request carries a member the registry marks prose, in any arm of
// a union, to reaching writingCheck in what its handler runs; a route whose dry run the check does
// not read (writingRoute.DryRun) is held to reaching it nowhere, so a reason that stopped being
// true is deleted.
func TestEveryRouteThatTakesProseReachesTheWritingCheck(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	routes := writingRouteHandlers(t, graph)
	requests := mountedRequests()
	facts := map[string]writingRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		facts[route.Method+" "+route.Pattern] = route.Writing
	}
	if len(routes) == 0 {
		t.Fatal("the guard sees no write routes")
	}
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if !slices.ContainsFunc(requests[name], requestCarriesProse) {
			continue
		}
		checks := reachesWritingCheck(graph, routes[name])
		if reason := facts[name].DryRun; reason != "" {
			if checks {
				t.Errorf("%s reaches the check despite its dry-run reason: %s", name, reason)
			}
		} else if !checks {
			t.Errorf("%s carries prose but never reaches %s", name, writingCheckFunction)
		}
	}
}

// TestTheWritingCheckGuardFailsAnUncheckedProseRoute is the guard's negative control: a route whose
// request carries no prose reaches no check, the comment-body PUT is followed to the check through
// its helpers, and a function that does not exist is reached by no route.
func TestTheWritingCheckGuardFailsAnUncheckedProseRoute(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	routes := writingRouteHandlers(t, graph)
	if reachesWritingCheck(graph, routes["POST /api/v2/issues/{key}/handoffs"]) {
		t.Error("the JSON handoff unexpectedly reaches the prose check")
	}
	if !reachesWritingCheck(graph, routes["PUT /api/v2/comments/{id}/body"]) {
		t.Error("the guard must follow the comment-body PUT to the prose check")
	}
	if routeReaches(graph, routes["POST /api/v1/issues/{key}/comments"], func(call *ast.CallExpr) bool {
		return calledFunctionName(graph, call) == "api.server.noSuchWritingCheck"
	}) {
		t.Error("the guard reached a function that does not exist")
	}
}
