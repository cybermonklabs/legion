//go:build testhooks

package routes_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const filteredBefore = "it said so when this list was made"

var filteredSights = map[string]string{
	"GET /api/v2/ci-verification":                     filteredBefore,
	"GET /api/v2/design-gate-changes":                 filteredBefore,
	"GET /api/v2/issues":                              filteredBefore,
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
	"POST /api/v2/search-records/{id}/opened-hits":    filteredBefore,
}

func filteredSightFaults(routes []core.ApiRouteForTest, listed map[string]string) []string {
	var faults []string
	served := map[string]bool{}
	for route := range core.AnsweringRoutes(routes) {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV2 || route.Sight != routing.SightFiltered || served[name] {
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
		return route.Version == core.ApiV2 && route.Sight == routing.SightOpenOnly
	})
	if at < 0 {
		t.Fatal("the server serves no route that refuses a restricted member")
	}
	routes[at].Sight = routing.SightFiltered
	if faults := filteredSightFaults(routes, filteredSights); len(faults) != 1 || !strings.HasPrefix(faults[0], routes[at].Method+" "+routes[at].Pattern+" says SightFiltered") {
		t.Errorf("after %s %s was opened the list says %q", routes[at].Method, routes[at].Pattern, faults)
	}
}
