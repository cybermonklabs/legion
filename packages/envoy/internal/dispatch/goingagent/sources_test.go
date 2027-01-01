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
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// TestARunSavesItsSourcesBeforeItShowsAReadStartAndBeforeItsPlanOnlyWhileTheyWait plans a change
// whose reads the server leaves unsaved, and one whose reads it saved: the run saves what it read
// before the first read shows its start, as the server has nothing saved yet, and again just before
// its plan only where reads wait to be saved.
func TestARunSavesItsSourcesBeforeItShowsAReadStartAndBeforeItsPlanOnlyWhileTheyWait(t *testing.T) {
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
		{"the reads wait to be saved", true, 2},
		{"the server saved every read", false, 1},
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
			if tc.unsaved && (said[plan-1] != "step model: "+savedNote || plan-1 < labels) {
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

func TestThePartOfTheWordsThatNoRowMakesIsNotedOnlyAfterThePlanAndItsRows(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	const words, part = "label DEMO-1 wontfix and ask the tester to rerun it", "ask the tester to rerun it"
	yes := map[string]bool{"op:label_add": true, "lost": true}
	for _, tc := range []struct {
		name   string
		answer string
		writes int
		end    string
	}{
		{"the plan waits for the person", `{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`, 0, agentwire.StateWaiting},
		{"every row was approved", `{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}],
			"run":[{"plan":1,"row":0,"tool":"dispatch","arguments":{}}]}`, 1, agentwire.StateDone},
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
				case request.Kind == agentwire.KindGrant && request.Prose:
					return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
				case readOf(request) != "":
					if answer, known := reads[readOf(request)]; known {
						return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
					}
					t.Errorf("a read of %s the test does not answer", readOf(request))
					return agentwire.CallAnswer{Status: 404}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			writer := &boundWriter{written: changeplan.Written{Words: part}}
			run := agentwire.ClaimedRun{ID: "run-lost", LeaseToken: "lease-lost", Words: words, Line: agentwire.LineDo, Person: "person@example.com"}
			(&Agent{Wire: wire, Writer: writer}).Work(t.Context(), run)
			said := wire.said()
			want := "step model: Not in this plan: “" + part + "”. Say it again to add it."
			plan, noted := slices.Index(said, "call "+agentwire.KindPlan), slices.Index(said, want)
			if plan < 0 || said[len(said)-1] != "end "+tc.end+" " || noted < 0 {
				t.Fatalf("want a plan, the line %q and the end %q:\n%s", want, tc.end, strings.Join(said, "\n"))
			}
			writes := 0
			for at, line := range said {
				if line == "write row 0" {
					writes++
					if at > noted {
						t.Errorf("the row was written after the part no row makes was noted:\n%s", strings.Join(said, "\n"))
					}
				}
			}
			if noted < plan || writes != tc.writes {
				t.Errorf("want the part no row makes noted after the plan and its %d writes:\n%s", tc.writes, strings.Join(said, "\n"))
			}
			steps := map[string]int{}
			for _, e := range wire.seen() {
				switch {
				case e.call != nil && (e.call.Kind == agentwire.KindPlan || e.call.Row != nil):
					steps[e.String()] = e.call.Step
				case e.step != nil && e.String() == want:
					steps["note"] = e.step.Step
				}
			}
			for line, step := range steps {
				if line != "note" && step >= steps["note"] {
					t.Errorf("the note is step %d, and %s is step %d; want the note in a step of its own after it", steps["note"], line, step)
				}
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

func TestAFollowUpQuestionReadsAFinishedOrAnsweredTurnAsNoOpenRequest(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: "list_issue_comments", Method: "GET", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "List an issue's comments."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		earlier agentwire.EarlierTurn
		want    string
	}{
		{name: "a change that was carried out", earlier: agentwire.EarlierTurn{Words: "close DEMO-1", Reply: "I closed DEMO-1.", Done: true}},
		{name: "a change the person undid", earlier: agentwire.EarlierTurn{Words: "close DEMO-1", Reply: "I closed DEMO-1.", Dropped: true}},
		{name: "a question that was answered", earlier: agentwire.EarlierTurn{Words: "close DEMO-1?", Reply: "DEMO-1 is open.", Question: true},
			want: "Before this request, the person asked questions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var chosen []string
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				if request.Kind != agentwire.KindDecision {
					return agentwire.CallAnswer{Status: 404}, nil
				}
				var state struct {
					Request string  `json:"request"`
					Read    *string `json:"read"`
				}
				if json.Unmarshal(request.Decision.State, &state) == nil && state.Read != nil {
					chosen = append(chosen, state.Request)
				}
				return agentwire.CallAnswer{Status: 200, Decision: decided(nil, map[string]string{"read_group": "issues"}, request.Decision)}, nil
			}
			run := agentwire.ClaimedRun{ID: "run-follow-up", LeaseToken: "lease-follow-up", Words: "who commented on DEMO-2", Line: agentwire.LineAsk,
				Person: "person@example.com", Earlier: []agentwire.EarlierTurn{tc.earlier}}
			(&Agent{Wire: wire, Catalogue: &catalogue}).Work(t.Context(), run)
			if len(chosen) == 0 {
				t.Fatalf("control: no decision chose a read with the request in its state, so this reading sees nothing:\n%s", strings.Join(wire.said(), "\n"))
			}
			for _, request := range chosen {
				if strings.Contains(request, "corrected") || tc.want == "" && strings.Contains(request, "close DEMO-1") || !strings.Contains(request, tc.want) {
					t.Errorf("the reads were chosen for the request %q; want %s not read as an open request the new words correct", request, tc.name)
				}
			}
		})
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
