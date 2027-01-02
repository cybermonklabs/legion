//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const v2RoutesOf31DecemberFile = "../../testdata/v2-routes-2026-12-31.txt"

var routePlaceholder = regexp.MustCompile(`\{[^}]*\}`)

var (
	endedV2Route    = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/v2(/([^/ ?{}]+|\{[a-z_]+\}))+$`)
	programsAddress = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/internal/[^ ?]+$`)
)

// TestEachEndedV2RouteNamesAServedSuccessor holds each file of routes/v2/ended/ to the routes that a
// deployment of this build serves, and to the one address outside /api/ that the API declares.
func TestEachEndedV2RouteNamesAServedSuccessor(t *testing.T) {
	t.Parallel()
	served := map[string][]string{}
	for _, name := range slices.Concat(servedRoutes(t, "/api/v2"), servedRoutes(t, "/api/internal")) {
		served[name] = nil
	}
	for _, route := range api.ComposedRoutesForTest(composed(t, apptest.WithoutTestHooks()), nil) {
		if name := route.Method + " " + route.Pattern; strings.HasPrefix(route.Pattern, "/api/v2") && !route.HasEnded() {
			served[name] = testserver.DeclaredQueryKeys(route)
		}
	}
	sourceMap := platform.SourceMapRoute(nil)
	served[sourceMap.Method+" "+sourceMap.Pattern] = nil
	stands := endedNames(apptest.New(t, apptest.WithoutTestHooks()))
	for _, fault := range endedRouteFaults(routes.EndedV2Routes, served, stands) {
		t.Errorf("packages/envoy/internal/dispatch/routes/v2/ended/: %s", fault)
	}
}

// TestAnEndedV2RouteThatNamesNoServedSuccessorIsRefused gives the check made-up files, each with the
// fault that it has, or none. A route whose code still stands keeps its address from PATCH /widgets/{id}.
func TestAnEndedV2RouteThatNamesNoServedSuccessorIsRefused(t *testing.T) {
	t.Parallel()
	served := map[string][]string{
		"GET /api/v2/paints": {"limit", "widget"}, "PATCH /api/v2/widgets/{id}": nil, "GET /api/internal/paints": nil,
		"GET /pictures/{paint}.png": nil,
	}
	stands := map[string]bool{"PATCH /api/v2/widgets/size": true}
	for _, tc := range []struct{ route, line, fault string }{
		{"GET /api/v2/paints", routes.NoSuccessor, "GET /api/v2/paints is still served, as GET /api/v2/paints"},
		{"PATCH /api/v2/widgets/{key}", routes.NoSuccessor, "PATCH /api/v2/widgets/{key} is still served, as PATCH /api/v2/widgets/{id}"},
		{"PATCH /api/v2/widgets/colour", routes.NoSuccessor, "PATCH /api/v2/widgets/colour is still served, as PATCH /api/v2/widgets/{id}"},
		{"GET /api/v1/paint", routes.NoSuccessor, "GET /api/v1/paint is no /api/v2 route"},
		{"GET /api/v2/paint/{$}", routes.NoSuccessor, "GET /api/v2/paint/{$} is no /api/v2 route"},
		{"GET /api/v2/paint/{id...}", routes.NoSuccessor, "GET /api/v2/paint/{id...} is no /api/v2 route"},
		{"GET /api/v2/paint/", routes.NoSuccessor, "GET /api/v2/paint/ is no /api/v2 route"},
		{"PATCH /api/v2/widgets/size", routes.NoSuccessor, ""},
		{"GET /api/v2/paint", "", `GET /api/v2/paint names "", which this build does not serve`},
		{"GET /api/v2/paint", "GET /api/v2/colours", `GET /api/v2/paint names "GET /api/v2/colours", which this build does not serve`},
		{"GET /api/v2/paint", "GET /pictures/{paint}.jpg", `GET /api/v2/paint names "GET /pictures/{paint}.jpg", which this build does not serve`},
		{"GET /api/v2/paint", "GET /pictures/{paint}.png?size=1", `GET /api/v2/paint names the query key "size", which GET /pictures/{paint}.png does not take`},
		{"GET /api/v2/paint", "GET /api/v2/paints?colour={id}", `GET /api/v2/paint names the query key "colour", which GET /api/v2/paints does not take`},
		{"POST /api/v2/paint", "PATCH /api/v2/widgets/{id} and POST /api/v2/colours", `POST /api/v2/paint names "POST /api/v2/colours", which this build does not serve`},
		{"GET /api/v2/paint", "for programs: GET /api/v2/paints", `GET /api/v2/paint names "GET /api/v2/paints" for programs, which is no /api/internal route`},
		{"GET /api/v2/paint", "for programs: GET /api/internal/paint", `GET /api/v2/paint names "GET /api/internal/paint" for programs, which this build does not serve`},
		{"GET /api/v2/paint", "for programs: GET /api/internal/paints", ""},
		{"GET /api/v2/paint", "GET /pictures/{paint}.png", ""},
		{"GET /api/v2/paint", routes.NoSuccessor, ""},
		{"POST /api/v2/paint", "GET /api/v2/paints?widget={id}&limit=1 and PATCH /api/v2/widgets/{id}", ""},
	} {
		var want []string
		if tc.fault != "" {
			want = []string{tc.fault}
		}
		if faults := endedRouteFaults(map[string]string{tc.route: tc.line}, served, stands); !slices.Equal(faults, want) {
			t.Errorf("%s with the line %q has the faults %q, want %q", tc.route, tc.line, faults, want)
		}
	}
}

// TestEachV2RouteOf31DecemberIsServedOrEnded refuses a pull request that takes a route away and leaves its
// callers a 404. Its list is the 314 routes that main served at 6aadcf76db1030da8984e649d551a7ef3b3fea30,
// and never changes. A route keeps its address when only the name of a placeholder changes.
func TestEachV2RouteOf31DecemberIsServedOrEnded(t *testing.T) {
	t.Parallel()
	listed, err := os.ReadFile(v2RoutesOf31DecemberFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range lostRoutes(strings.Split(strings.TrimSpace(string(listed)), "\n"), servedRoutes(t, "/api/v2"), routes.EndedV2Routes) {
		t.Errorf("%s was served on 2026-12-31 and is gone: add packages/envoy/internal/dispatch/routes/v2/ended/%s, whose one line names the route that took its place, or none", route, url.PathEscape(route))
	}
}

// TestARouteThatIsNeitherServedNorEndedIsLost gives the check made-up routes.
func TestARouteThatIsNeitherServedNorEndedIsLost(t *testing.T) {
	t.Parallel()
	listed := []string{"GET /api/v2/paints/{id}", "GET /api/v2/colours", "POST /api/v2/colours", "GET /api/v2/shades"}
	served := []string{"GET /api/v2/paints/{key}", "GET /api/v2/colours"}
	ended := map[string]string{"GET /api/v2/shades": routes.NoSuccessor}
	if lost, want := lostRoutes(listed, served, ended), []string{"POST /api/v2/colours"}; !slices.Equal(lost, want) {
		t.Errorf("the lost routes are %q, want %q", lost, want)
	}
}

func addressOf(route string) string { return routePlaceholder.ReplaceAllString(route, "{}") }

func lostRoutes(listed, served []string, ended map[string]string) []string {
	kept := map[string]bool{}
	for _, route := range served {
		kept[addressOf(route)] = true
	}
	for route := range ended {
		kept[addressOf(route)] = true
	}
	return slices.DeleteFunc(slices.Clone(listed), func(route string) bool { return kept[addressOf(route)] })
}

func stillServed(ended, served []string) []string {
	mounted := http.NewServeMux()
	for _, route := range served {
		if apiRoot(route) != "" {
			mounted.Handle(route, http.NotFoundHandler())
		}
	}
	var faults []string
	for _, route := range ended {
		method, address, _ := strings.Cut(route, " ")
		if _, pattern := mounted.Handler(httptest.NewRequest(method, address, nil)); pattern != "" {
			faults = append(faults, fmt.Sprintf("%s is still served, as %s", route, pattern))
		}
	}
	return faults
}

func endedRouteFaults(ended map[string]string, served map[string][]string, stands map[string]bool) []string {
	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	for _, route := range slices.Sorted(maps.Keys(ended)) {
		if !endedV2Route.MatchString(route) {
			fault("%s is no /api/v2 route", route)
		}
		if !stands[route] {
			faults = append(faults, stillServed([]string{route}, slices.Collect(maps.Keys(served)))...)
		}
		line := ended[route]
		if line == routes.NoSuccessor {
			continue
		}
		if address, forPrograms := strings.CutPrefix(line, routes.ForPrograms); forPrograms {
			if !programsAddress.MatchString(address) {
				fault("%s names %q for programs, which is no /api/internal route", route, address)
			} else if _, serves := served[address]; !serves {
				fault("%s names %q for programs, which this build does not serve", route, address)
			}
			continue
		}
		for _, successor := range strings.Split(line, routes.SuccessorJoin) {
			name, query, _ := strings.Cut(successor, "?")
			keys, serves := served[name]
			if !serves {
				fault("%s names %q, which this build does not serve", route, name)
				continue
			}
			asked, err := url.ParseQuery(query)
			if err != nil {
				fault("%s names the query %q: %v", route, query, err)
			}
			for _, key := range slices.Sorted(maps.Keys(asked)) {
				if !slices.Contains(keys, key) {
					fault("%s names the query key %q, which %s does not take", route, key, name)
				}
			}
		}
	}
	return faults
}
