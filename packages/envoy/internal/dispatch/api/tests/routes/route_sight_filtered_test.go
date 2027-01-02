//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const filteredBefore = "it said so when this list was made"

var filteredSights = map[string]string{
	"GET /api/v2/agents/{session_id}/comments":        "it gives the conversation with their own agent, and with another that they may write to the threads they wrote in",
	"GET /api/v2/agents/{session_id}/messages":        "it gives the conversation with their own agent, and with another that they may write to the threads they wrote in",
	"POST /api/v2/agents/{session_id}/comments":       "it sends to the agents that they may write to, and answers for every other id as for one that nobody knows",
	"POST /api/v2/agents/{session_id}/messages":       "it sends to the agents that they may write to, and answers for every other id as for one that nobody knows",
	"GET /api/v2/agents/{session_id}/stream/history":  "the handler asks who may read the agent's conversation, before it asks the agent and again after",
	"GET /api/v2/ci-verification":                     filteredBefore,
	"GET /api/v2/design-gate-changes":                 filteredBefore,
	"GET /api/v2/issues":                              filteredBefore,
	"GET /api/v2/projects":                            "it lists the projects that the caller sees, and counts those alone",
	"GET /api/v2/reference-reads":                     filteredBefore,
	"GET /api/v2/reference-row-count":                 filteredBefore,
	"GET /api/v2/reference-rows":                      filteredBefore,
	"GET /api/v2/repositories/{owner}/{repo}/snippet": filteredBefore,
	"GET /api/v2/search-coverage":                     filteredBefore,
	"GET /api/v2/search-records":                      filteredBefore,
	"GET /api/v2/search-results":                      filteredBefore,
	"GET /api/v2/settings/new-issue":                  filteredBefore,
	"GET /api/v2/snippets":                            "it answers what GET /api/v2/repositories/{owner}/{repo}/snippet answers, by the same function",
	"GET /api/v2/workflow-changes":                    filteredBefore,
	"POST /api/v2/delivery-rank":                      filteredBefore,
	"POST /api/v2/going-requests":                     filteredBefore,
	"POST /api/v2/issues":                             "the body names the project, the parent and the blockers, and the handler refuses each that they do not see as one that does not exist",
	"POST /api/v2/search-records/{id}/opened-hits":    filteredBefore,
	"GET /api/internal/search-coverage":               "it answers by the function of GET /api/v2/search-coverage, which refuses whoever may not read every project",
	"GET /api/internal/search-records":                "it reads the records that GET /api/v2/search-records reads, by the same rule of who sees which",
	"PATCH /api/internal/search-records/{id}":         "it notes a hit by the function of POST /api/v2/search-records/{id}/opened-hits, of the caller's own search alone",
}

func filteredSightFaults(routes []core.ApiRouteForTest, listed map[string]string) []string {
	var faults []string
	served := map[string]bool{}
	for route := range core.AnsweringRoutes(routes) {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV2 || route.Sight != core.SightFilteredForAPI || route.AtSecondAddress() || served[name] {
			continue
		}
		served[name] = true
		if listed[name] == "" {
			faults = append(faults, fmt.Sprintf("%s says SightFiltered, so a restricted member may call it: say SightOpenOnly, or say in filteredSights why", name))
		}
	}
	return faults
}

func TestEachRouteThatAnswersARestrictedMemberSaysWhy(t *testing.T) {
	t.Parallel()
	routes := slices.Clone(testserver.ServedRoutes(composedServer(t)))
	if faults := filteredSightFaults(routes, filteredSights); len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2 && route.Sight == core.SightOpenOnlyForAPI
	})
	if at < 0 {
		t.Fatal("the server serves no route that refuses a restricted member")
	}
	routes[at].Sight = core.SightFilteredForAPI
	if faults := filteredSightFaults(routes, filteredSights); len(faults) != 1 || !strings.HasPrefix(faults[0], routes[at].Method+" "+routes[at].Pattern+" says SightFiltered") {
		t.Errorf("after %s %s was opened the list says %q", routes[at].Method, routes[at].Pattern, faults)
	}
}

func TestARowAtTwoAddressesIsListedByItsPublicOne(t *testing.T) {
	t.Parallel()
	both := core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-reports", Versions: routing.OnlyV2, Sight: routing.SightFiltered,
		Internal: core.InternalAddress{Programs: []core.Program{"a program of the test"}, Pattern: "/moved-reports"},
	}
	alone := both
	alone.Pattern, alone.Versions, alone.Internal.Pattern = "/made-up-counts", routing.OnlyInternal, ""
	routes := slices.Concat(requestkit.MountRowForTest(both), requestkit.MountRowForTest(alone))
	if len(routes) != 3 {
		t.Fatalf("the two rows stand at %d addresses, want 3", len(routes))
	}
	for _, each := range []struct {
		listed map[string]string
		want   []string
	}{
		{map[string]string{}, []string{"GET /api/v2/made-up-reports", "GET /api/internal/made-up-counts"}},
		{map[string]string{"GET /api/v2/made-up-reports": "a line"}, []string{"GET /api/internal/made-up-counts"}},
	} {
		var asked []string
		for _, fault := range filteredSightFaults(routes, each.listed) {
			name, _, _ := strings.Cut(fault, " says ")
			asked = append(asked, name)
		}
		if !slices.Equal(asked, each.want) {
			t.Errorf("with the lines %v the list asks for %q, want %q", each.listed, asked, each.want)
		}
	}
}
