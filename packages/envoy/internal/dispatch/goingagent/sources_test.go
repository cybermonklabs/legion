package goingagent

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestARunSavesItsSourcesOnceBeforeItsPlanAndOnlyWhileTheyWait(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200":   `{"items":[{"key":"DEMO","name":"Demo"}]}`,
		"/api/v1/people":               `[]`,
		"/api/v2/issues/DEMO-1":        `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels": `{"labels":["wontfix"]}`,
	}
	yes := map[string]bool{"op:label_add": true, "add:DEMO-1:wontfix": true}
	for _, tc := range []struct {
		name    string
		unsaved bool
		noted   int
	}{
		{"the reads wait to be saved", true, 1},
		{"the server saved every read", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				switch {
				case request.Kind == agentwire.KindDecision:
					return agentwire.CallAnswer{Status: 200, Decision: decided(yes, nil, request.Decision)}, nil
				case request.Read != "":
					answer, known := reads[request.Read]
					if !known {
						t.Errorf("a read of %s the test does not answer", request.Read)
						return agentwire.CallAnswer{Status: 404, Unsaved: tc.unsaved}, nil
					}
					return agentwire.CallAnswer{Status: 200, Body: []byte(answer), Unsaved: tc.unsaved}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			run := agentwire.ClaimedRun{ID: "run-sources", LeaseToken: "lease-sources", Words: "label DEMO-1 wontfix", Person: "person@example.com"}
			(&Agent{Wire: wire}).Work(t.Context(), run)
			said := wire.said()
			plan := slices.Index(said, "call "+agentwire.KindPlan)
			if plan < 0 || said[len(said)-1] != "end waiting " {
				t.Fatalf("the run made no plan and waited for no one:\n%s", strings.Join(said, "\n"))
			}
			labels := slices.Index(said, "read /api/v2/projects/DEMO/labels")
			if labels < 0 || !slices.Contains(said[:labels], "step model: Read DEMO-1") {
				t.Fatalf("the plan read the labels after no model step:\n%s", strings.Join(said, "\n"))
			}
			noted := 0
			for _, line := range said {
				if line == "step model: "+savedNote {
					noted++
				}
			}
			if noted != tc.noted {
				t.Errorf("the run noted what it read %d times, want %d:\n%s", noted, tc.noted, strings.Join(said, "\n"))
			}
			if tc.noted == 1 && (said[plan-1] != "step model: "+savedNote || plan-1 < labels) {
				t.Errorf("the run did not save its last read just before its plan:\n%s", strings.Join(said, "\n"))
			}
		})
	}
}
