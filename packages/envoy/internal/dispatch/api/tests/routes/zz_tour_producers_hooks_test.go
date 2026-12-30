//go:build testhooks

package routes_test

// A probe for INFRA-9347, kept on a scratch branch and never merged. For each watched read step of
// the route tour, it walks every step once in the walk's order and, after each step, sends the
// watched step's request again. It logs, for each answer shape path (as the steps-alone audit spells
// it), the first step after which the path appeared: that step's write made it.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var aloneVariable = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9]+`)

func aloneShape(response *httptest.ResponseRecorder) map[string]bool {
	shape := map[string]bool{
		fmt.Sprintf("status %d", response.Code):                 true,
		"content-type " + response.Header().Get("Content-Type"): true,
	}
	var value any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		if response.Body.Len() > 0 {
			shape["a body that is not JSON"] = true
		}
		return shape
	}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			shape[path+" object"] = true
			for key, member := range value {
				walk(path+"/"+aloneVariable.ReplaceAllString(key, "#"), member)
				if text, isText := member.(string); isText && (key == "kind" || key == "type") {
					shape[path+"/"+key+" = "+text] = true
				}
			}
		case []any:
			shape[path+" array"] = true
			for _, item := range value {
				walk(path+"/*", item)
			}
		case string:
			shape[path+" string"] = true
		case float64:
			shape[path+" number"] = true
		case bool:
			shape[path+" bool"] = true
		case nil:
			shape[path+" null"] = true
		}
	}
	walk("", value)
	return shape
}

func cutAloneBody(body string) string {
	if len(body) > 3000 {
		return body[:3000] + "..."
	}
	return body
}

var producersWatched = []string{
	"GET /api/v2/me/marks",
	"GET /api/v2/me/definitions",
	"GET /api/v2/nodes",
	"GET /api/v2/search-results",
	"GET /api/v2/me/inbox",
	"GET /api/v2/search-coverage",
	"GET /api/v2/search-results: narrowed to two kinds",
	"GET /api/v2/me/inbox: the counts alone",
	"GET /api/v2/me/agent-tokens",
	"GET /api/v2/known-sessions",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/events: a page above an id, newest first",
	"GET /api/v2/events",
	"GET /api/v2/asks: read by a token that does not name a private project",
	"GET /api/v2/asks: read by a person who does not see a private project",
	"GET /api/v2/asks",
	"GET /api/v2/agents/{session_id}/messages",
}

type producerWatch struct {
	name    string
	tour    *testserver.RouteTour
	route   core.ApiRouteForTest
	request testserver.TourRequest
	seen    map[string]bool
}

// TestV2RouteTourProducers logs FIRST<TAB>watched step<TAB>index<TAB>step<TAB>path for each path of
// a watched step's answer that first appeared after that step.
func TestV2RouteTourProducers(t *testing.T) {
	table := api.ComposedRoutesForTest(composed(t), nil)
	steps := testserver.TourSteps()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
	var watches []*producerWatch
	for _, name := range producersWatched {
		at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == name })
		if at < 0 {
			t.Errorf("UNKNOWN: the tour has no step %s", name)
			continue
		}
		step := steps[at]
		route := tour.StepRoute(t, step)
		stepTour, request := step.SetupMethod(t, tour)
		watches = append(watches, &producerWatch{name, stepTour, route, request, aloneShape(stepTour.Send(t, route, request, ""))})
	}
	if len(watches) == 0 {
		t.Fatal("UNKNOWN: the probe watches no step")
	}
	logged := 0
	for index, step := range steps {
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			stepTour, request := step.SetupMethod(t, tour)
			stepTour.Send(t, route, request, "")
		})
		for _, watch := range watches {
			shape := aloneShape(watch.tour.Send(t, watch.route, watch.request, ""))
			for _, path := range slices.Sorted(maps.Keys(shape)) {
				if !watch.seen[path] {
					watch.seen[path] = true
					logged++
					t.Logf("FIRST\t%s\t%d\t%s\t%s", watch.name, index, step.NameMethod(), path)
				}
			}
		}
	}
	t.Logf("probe: %d steps walked, %d watched, %d first paths logged", len(steps), len(watches), logged)
	_ = strings.Join
	_ = cutAloneBody
}
