package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestARunSavesItsSourcesOnceBeforeItsPlanAndOnlyWhileTheyWait(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	yes := map[string]bool{"op:label_add": true}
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
					return agentwire.CallAnswer{Status: 200, Decision: decided(yes, map[string]string{"add:DEMO-1": "wontfix"}, request.Decision)}, nil
				case request.Kind == agentwire.KindPlan:
					return agentwire.CallAnswer{Status: 200, Body: []byte(`{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`)}, nil
				case readOf(request) != "":
					answer, known := reads[readOf(request)]
					if !known {
						t.Errorf("a read of %s the test does not answer", readOf(request))
						return agentwire.CallAnswer{Status: 404, Unsaved: tc.unsaved}, nil
					}
					return agentwire.CallAnswer{Status: 200, Body: []byte(answer), Unsaved: tc.unsaved}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			run := agentwire.ClaimedRun{ID: "run-sources", LeaseToken: "lease-sources", Words: "label DEMO-1 wontfix", Line: agentwire.LineDo, Person: "person@example.com"}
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

func TestAPlanWritesTheRowsAutoReviewApprovedAndWaitsOnlyForTheRest(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	yes := map[string]bool{"op:label_add": true}
	for _, tc := range []struct {
		name   string
		answer string
		writes int
		end    string
	}{
		{"no row runs before the person", `{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`, 0, agentwire.StateWaiting},
		{"every row was approved", `{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}],
			"run":[{"plan":1,"row":0,"tool":"dispatch","arguments":{}}]}`, 1, agentwire.StateDone},
		{"a row still waits", `{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}},{"row":1,"tool":"dispatch","arguments":{}}],
			"run":[{"plan":1,"row":0,"tool":"dispatch","arguments":{}}],"rows_wait":true}`, 1, agentwire.StateWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				switch {
				case request.Kind == agentwire.KindDecision:
					return agentwire.CallAnswer{Status: 200, Decision: decided(yes, map[string]string{"add:DEMO-1": "wontfix"}, request.Decision)}, nil
				case request.Kind == agentwire.KindPlan:
					return agentwire.CallAnswer{Status: 200, Body: []byte(tc.answer)}, nil
				case readOf(request) != "":
					if answer, known := reads[readOf(request)]; known {
						return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
					}
					t.Errorf("a read of %s the test does not answer", readOf(request))
					return agentwire.CallAnswer{Status: 404}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			run := agentwire.ClaimedRun{ID: "run-auto", LeaseToken: "lease-auto", Words: "label DEMO-1 wontfix", Line: agentwire.LineDo, Person: "person@example.com"}
			(&Agent{Wire: wire}).Work(t.Context(), run)
			said := wire.said()
			plan := slices.Index(said, "call "+agentwire.KindPlan)
			writes := 0
			for at, line := range said {
				if line == "write row 0" {
					writes++
					if at < plan {
						t.Errorf("the row was written before its plan was kept:\n%s", strings.Join(said, "\n"))
					}
				}
			}
			if plan < 0 || writes != tc.writes || said[len(said)-1] != "end "+tc.end+" " {
				t.Fatalf("want a plan, %d writes and the end %q:\n%s", tc.writes, tc.end, strings.Join(said, "\n"))
			}
		})
	}
}

func TestAnEarlierQuestionReachesThePlannerAsNoPartOfTheRequest(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	yes := map[string]bool{"op:label_add": true}
	var intent []string
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch {
		case request.Kind == agentwire.KindDecision:
			if _, held := request.Decision.Questions["op:label_add"]; held {
				var state struct {
					Request string `json:"request"`
				}
				if err := json.Unmarshal(request.Decision.State, &state); err != nil {
					t.Error(err)
				}
				if _, line := request.Decision.Questions["wants"]; !line {
					intent = append(intent, state.Request)
				}
			}
			return agentwire.CallAnswer{Status: 200, Decision: decided(yes, map[string]string{"add:DEMO-1": "wontfix"}, request.Decision)}, nil
		case request.Kind == agentwire.KindPlan:
			return agentwire.CallAnswer{Status: 200, Body: []byte(`{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`)}, nil
		case readOf(request) != "":
			if answer, known := reads[readOf(request)]; known {
				return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
			}
			return agentwire.CallAnswer{Status: 404}, nil
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-asked-before", LeaseToken: "lease-asked-before", Words: "label it wontfix", Line: agentwire.LineDo, Person: "person@example.com",
		Earlier: []agentwire.EarlierTurn{{Words: "What is DEMO-1?", Reply: "DEMO-1 is the export page.", Question: true}}}
	(&Agent{Wire: wire}).Work(t.Context(), run)
	if len(intent) != 1 {
		t.Fatalf("the planner asked which changes the words ask for %d times; want once:\n%s", len(intent), strings.Join(wire.said(), "\n"))
	}
	if !strings.HasSuffix(intent[0], "\n\nThe request: label it wontfix") || !strings.Contains(intent[0], "What is DEMO-1?") {
		t.Errorf("the planner read the request as %q; want the earlier question before it, as no part of it", intent[0])
	}
}

func TestAReadThePersonMayNotHaveIsNothingThere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		refused string
		found   bool
		failed  string
	}{
		{status: http.StatusOK, found: true},
		{status: http.StatusForbidden},
		{status: http.StatusNotFound},
		{status: http.StatusBadRequest},
		{status: http.StatusInternalServerError, failed: apicode.AgentCallFailed.FrameName()},
		{refused: apicode.AgentCallRefused.FrameName()},
		{refused: apicode.AgentGrantEnded.FrameName(), failed: apicode.AgentGrantEnded.FrameName()},
	} {
		wire := &fakeWire{answer: func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
			if tc.refused != "" {
				return agentwire.CallAnswer{}, &agentwire.Error{Code: tc.refused, Message: "refused for the test"}
			}
			return agentwire.CallAnswer{Status: tc.status, Body: []byte(`{"key":"DEMO-1"}`)}, nil
		}}
		w := &Work{a: &Agent{Wire: wire}, run: agentwire.ClaimedRun{ID: "run-read", LeaseToken: "lease-read"}}
		body, found, err := w.Read(t.Context(), "/api/v2/issues/DEMO-1", nil)
		var refusal *agentwire.Error
		if found != tc.found || (err != nil) != (tc.failed != "") || tc.failed != "" && (!errors.As(err, &refusal) || refusal.Code != tc.failed) ||
			found && string(body) != `{"key":"DEMO-1"}` {
			t.Errorf("a read answered %d, refused %q gave %s, found %t, error %v", tc.status, tc.refused, body, found, err)
		}
		if tc.status == http.StatusForbidden {
			if _, found, err := w.Issue(t.Context(), "DEMO-1"); found || err != nil {
				t.Errorf("an issue read answered 403 is found %t, error %v; want nothing there", found, err)
			}
		}
	}
}
