package goingplan

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

// wordsFixture shows a priority change of DSP-5, from P1, and the words of a comment or message.
type wordsFixture struct{}

func (wordsFixture) Authorize(context.Context, agentwire.PlanChange, []Row) error { return nil }

func (wordsFixture) Observe(_ context.Context, change agentwire.PlanChange) (Observation, error) {
	var arguments map[string]any
	if err := json.Unmarshal(change.Arguments, &arguments); err != nil {
		return Observation{}, err
	}
	delete(arguments, "issue")
	after, _ := json.Marshal(arguments)
	if change.Tool == "dispatch_issue_update" {
		return Observation{Item: "DSP-5", Issue: "DSP-5", Fields: []string{"priority"}, Before: json.RawMessage(`{"priority":1}`), After: after}, nil
	}
	return Observation{Item: "DSP-5", Issue: "DSP-5", After: after}, nil
}

func (wordsFixture) StatusSteps(context.Context, StatusOptions) ([]StatusStep, error) {
	return nil, nil
}

// A review that changes a row a comment or message needs sends those words back, waiting and
// marked, with the review's edits kept; a second review then approves them. Words that do not need
// the row, or that the review rewrote too, go as approved.
func TestAReviewThatChangesWhatWordsSayHoldsTheWordsBack(t *testing.T) {
	t.Parallel()
	ticked := true
	plan := func(needs ...int) Plan {
		rows := []Row{
			{Number: 0, Tool: "dispatch_issue_update", Class: "field", State: "waiting", Arguments: json.RawMessage(`{"issue":"DSP-5","priority":2}`)},
			{Number: 1, Tool: "dispatch_comment", Class: "text", State: "waiting", Arguments: json.RawMessage(`{"issue":"DSP-5","body":"This is P2 now."}`), Needs: needs},
			{Number: 2, Tool: "dispatch_send_to_agent", Class: "send", State: "waiting", Arguments: json.RawMessage(`{"issue":"DSP-5","session":"s1","delivery":"aside","body":"DSP-5 is P2 now."}`), Needs: needs},
		}
		for i := range rows {
			rows[i].Observation, _ = wordsFixture{}.Observe(t.Context(), rows[i].Change())
		}
		return Plan{Run: "run", Number: 1, Mode: "ask", State: "waiting", Rows: rows}
	}
	p3 := map[string]json.RawMessage{"priority": json.RawMessage(`3`)}
	for name, tc := range map[string]struct {
		plan    Plan
		ticks   []Tick
		marked  []bool
		waiting bool
	}{
		"words that need the changed row": {plan(0), []Tick{{0, &ticked, p3}, {1, &ticked, nil}, {2, &ticked, nil}}, []bool{false, true, true}, true},
		"words the review rewrote too": {plan(0), []Tick{{0, &ticked, p3}, {1, &ticked, map[string]json.RawMessage{"body": json.RawMessage(`"This is P3 now."`)}},
			{2, &ticked, map[string]json.RawMessage{"body": json.RawMessage(`"DSP-5 is P3 now."`)}}}, []bool{false, false, false}, false},
		"words that do not need the row": {plan(), []Tick{{0, &ticked, p3}, {1, &ticked, nil}, {2, &ticked, nil}}, []bool{false, false, false}, false},
		"a review that changes nothing":  {plan(0), []Tick{{0, &ticked, nil}, {1, &ticked, nil}, {2, &ticked, nil}}, []bool{false, false, false}, false},
		"a review that sends the same value": {plan(0), []Tick{{0, &ticked, map[string]json.RawMessage{"priority": json.RawMessage(`2`)}}, {1, &ticked, nil}, {2, &ticked, nil}},
			[]bool{false, false, false}, false},
	} {
		next, refreshed, err := Review(t.Context(), tc.plan, tc.ticks, wordsFixture{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if refreshed != tc.waiting || (next.State == "waiting") != tc.waiting {
			t.Errorf("%s: plan %s, refreshed %t; want it back waiting: %t", name, next.State, refreshed, tc.waiting)
		}
		for i, row := range next.Rows {
			if (row.Changed != "") != tc.marked[i] || tc.marked[i] && !strings.Contains(row.Changed, "you changed the priority of DSP-5") {
				t.Errorf("%s: row %d is marked %q; want a mark: %t", name, i, row.Changed, tc.marked[i])
			}
		}
		if !tc.waiting {
			continue
		}
		if string(next.Rows[0].Arguments) != `{"issue":"DSP-5","priority":3}` || next.Rows[1].State != "waiting" {
			t.Errorf("%s: the plan came back as %+v; want the review's P3 kept and the words waiting", name, next.Rows)
		}
		again, refreshed, err := Review(t.Context(), next, []Tick{{0, &ticked, nil}, {1, &ticked, nil}, {2, &ticked, nil}}, wordsFixture{})
		if err != nil || refreshed || again.State != "approved" || again.Rows[1].Changed != "" || again.Rows[2].State != "approved" {
			t.Errorf("%s: the second review gave %+v, %t, %v; want it approved and unmarked", name, again, refreshed, err)
		}
	}
}
