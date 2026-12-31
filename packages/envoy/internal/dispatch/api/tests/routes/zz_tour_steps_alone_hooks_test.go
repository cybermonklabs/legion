//go:build testhooks

package routes_test

// An audit for INFRA-9347, kept on a scratch branch and never merged. It answers one question for
// every step of the contract walk of TestV2RouteTour: does the step's answer hold anything that only
// another step's write put there? It runs the whole walk once, in the walk's order, and then runs
// each step alone on a fresh tour (only the fixture and the step's own setup), and compares the shape
// of the two answers: every JSON path with its value's type, arrays collapsed to "*", and the value
// of each member named kind or type. A path the walk's answer holds and the lone answer lacks is
// something the contract check observes only because another step wrote it.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)



var aloneVariable = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9]+`)

func aloneShape(response *httptest.ResponseRecorder) map[string]bool {
	shape := map[string]bool{
		fmt.Sprintf("status %d", response.Code):                    true,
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

// TestV2RouteTourStepsAlone runs the audit over every step.
func TestV2RouteTourStepsAlone(t *testing.T) {
	table := api.ComposedRoutesForTest(composed(t), nil)
	steps := testserver.TourSteps()
	walked := make([]map[string]bool, len(steps))
	walkedBodies := make([]string, len(steps))
	t.Run("walk", func(t *testing.T) {
		tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
		for index, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				route := tour.StepRoute(t, step)
				tour, request := step.SetupMethod(t, tour)
				answer := tour.Send(t, route, request, "")
				walked[index] = aloneShape(answer)
				walkedBodies[index] = answer.Body.String()
			})
		}
	})
	var mu sync.Mutex
	compared, depends := 0, 0
	t.Run("alone", func(t *testing.T) {
		for index, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				t.Parallel()
				tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
				route := tour.StepRoute(t, step)
				tour, request := step.SetupMethod(t, tour)
				answer := tour.Send(t, route, request, "")
				alone := aloneShape(answer)
				if walked[index] == nil {
					t.Fatalf("UNKNOWN: the walk recorded no answer for this step")
				}
				var lacks []string
				for path := range walked[index] {
					if !alone[path] {
						lacks = append(lacks, path)
					}
				}
				slices.Sort(lacks)
				mu.Lock()
				compared++
				if len(lacks) > 0 {
					depends++
				}
				mu.Unlock()
				if len(lacks) > 0 {
					t.Errorf("DEPENDS\t%d\t%s\talone lacks %d of the walk's %d paths:\n\t%s\nWALK-BODY %s\nALONE-BODY %s", index, step.NameMethod(),
						len(lacks), len(walked[index]), strings.Join(lacks, "\n\t"), cutAloneBody(walkedBodies[index]), cutAloneBody(answer.Body.String()))
				}
				extra := slices.Sorted(maps.Keys(alone))
				extra = slices.DeleteFunc(extra, func(path string) bool { return walked[index][path] })
				if len(extra) > 0 {
					t.Logf("ALONE-MORE\t%d\t%s\t%s", index, step.NameMethod(), strings.Join(extra, " | "))
				}
			})
		}
	})
	if compared == 0 {
		t.Fatalf("UNKNOWN: the audit compared no step")
	}
	t.Logf("compared %d steps of %d, %d depend on another step", compared, len(steps), depends)
}
