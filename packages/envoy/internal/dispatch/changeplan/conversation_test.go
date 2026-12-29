package changeplan

import (
	"slices"
	"strings"
	"testing"
)

func said(notes []string, question string, words ...string) bool {
	return slices.ContainsFunc(append(slices.Clone(notes), question), func(line string) bool {
		return !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(line, word) })
	})
}

func TestAValueAnIssueAlreadyHoldsIsSaidAndNotPlanned(t *testing.T) {
	t.Parallel()
	ben := "ben@example.com"
	var notes []string
	source := scripted{notes: &notes, people: []Person{{Email: ben, Name: "Ben"}},
		issues: board(demo("DEMO-2", func(i *Issue) { i.Status = "done" }), demo("DEMO-6", func(i *Issue) { i.Status = "todo" }),
			demo("DEMO-7", func(i *Issue) { i.Status = "in_progress"; i.Assignee = &ben })),
		yes:     map[string]bool{"op:status": true, "op:assignee": true},
		choices: map[string]string{"status:DEMO-2": "done", "status:DEMO-6": "done", "assignee:DEMO-7": ben}}
	outcome, err := Plan(t.Context(), source, Request{Words: "Close DEMO-2 and DEMO-6, and make ben the assignee of DEMO-7", Project: "DEMO"})
	if err != nil || outcome.Proposal == nil {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	var got []string
	for _, change := range outcome.Proposal.Changes {
		got = append(got, string(change.Arguments))
	}
	if !slices.Equal(got, []string{`{"issue":"DEMO-6","status":"done"}`}) {
		t.Errorf("plan = %q, want only DEMO-6 closed", got)
	}
	if !said(notes, "", "DEMO-2 is already done") || !said(notes, "", "DEMO-7 is already assigned to Ben") {
		t.Errorf("notes = %q; want them to say that DEMO-2 is already done and Ben already holds DEMO-7", notes)
	}
	if said(notes, "", "I found nothing to change for the assignee") {
		t.Errorf("notes = %q; the assignee was not missing, Ben already holds it", notes)
	}
}

func TestAChangeToAClosedIssueIsAskedAboutBeforeItIsPlanned(t *testing.T) {
	t.Parallel()
	ben := "ben@example.com"
	closed := func(i *Issue) { i.Status = "done" }
	for name, tc := range map[string]struct {
		issues   map[string]Issue
		words    string
		choices  map[string]string
		want     []string
		question bool
	}{
		"only the closed issue": {board(demo("DEMO-5", closed)), "Make DEMO-5 urgent and assign it to ben",
			map[string]string{"priority:DEMO-5": "0", "assignee:DEMO-5": ben}, nil, true},
		"beside an open issue": {board(demo("DEMO-5", closed), demo("DEMO-6", nil)), "Make DEMO-5 and DEMO-6 urgent",
			map[string]string{"priority:DEMO-5": "0", "priority:DEMO-6": "0"}, []string{`{"issue":"DEMO-6","priority":0}`}, false},
		"reopened first": {board(demo("DEMO-5", closed)), "Reopen DEMO-5 and make it urgent",
			map[string]string{"priority:DEMO-5": "0", "status:DEMO-5": "todo"}, []string{`{"issue":"DEMO-5","status":"todo"}`, `{"issue":"DEMO-5","priority":0}`}, false},
	} {
		var notes []string
		source := scripted{notes: &notes, people: []Person{{Email: ben, Name: "Ben"}}, issues: tc.issues,
			yes: map[string]bool{"op:priority": true, "op:assignee": true, "op:status": true}, choices: tc.choices}
		outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: "DEMO-5", Project: "DEMO"})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		if outcome.Proposal != nil {
			for _, change := range outcome.Proposal.Changes {
				got = append(got, string(change.Arguments))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
		if tc.question != (outcome.Question != "") || (tc.want == nil || len(tc.want) == 1) && !said(notes, outcome.Question, "DEMO-5 is closed") {
			t.Errorf("%s: question = %q, notes = %q; want the bar to say that DEMO-5 is closed (asking: %t)", name, outcome.Question, notes, tc.question)
		}
	}
}

func TestALabelAnIssueAlreadyHasIsSaidInTheQuestion(t *testing.T) {
	t.Parallel()
	source := scripted{labels: []string{"ui"}, issues: board(demo("DEMO-8", func(i *Issue) { i.Labels = []string{"board", "ui"} })),
		yes: map[string]bool{"op:label_add": true, "this": true, "add:DEMO-8:ui": true}}
	outcome, err := Plan(t.Context(), source, Request{Words: "add the label ui to this", Issue: "DEMO-8", Project: "DEMO"})
	if err != nil || outcome.Proposal != nil || !strings.Contains(outcome.Question, "DEMO-8 already has the label ui") {
		t.Errorf("outcome = %+v, %v; want a question that says DEMO-8 already has the label ui", outcome, err)
	}
}

func TestWhatARequestSaysOfThisIssueStaysOffTheNewIssues(t *testing.T) {
	t.Parallel()
	dana := "dana@example.com"
	child := `{"parent":"DEMO-12","project":"DEMO","title":"Quote CSV fields"}`
	for name, tc := range map[string]struct {
		words   string
		yes     []string
		choices map[string]string
		want    []string
	}{
		"priority": {"file a child of this issue for quoting CSV fields and make this issue P0", []string{"op:priority"},
			map[string]string{"priority:$0": "0", "priority:DEMO-12": "0"}, []string{child, `{"issue":"DEMO-12","priority":0}`}},
		"assignee": {"file a child of this issue for quoting CSV fields and assign this issue to dana", []string{"op:assignee"},
			map[string]string{"assignee:$0": dana, "assignee:DEMO-12": dana}, []string{child, `{"assignee":"dana@example.com","issue":"DEMO-12"}`}},
		"label": {"file a child of this issue for quoting CSV fields and label this issue ui", []string{"op:label_add", "add:DEMO-12:ui", "label:$0:ui"},
			nil, []string{child, `{"issue":"DEMO-12","labels_add":["ui"]}`}},
		"said of the new issue too": {"file a P0 child of this issue for quoting CSV fields and make this issue P0 too",
			[]string{"op:priority", "again:priority:$0"}, map[string]string{"priority:$0": "0", "priority:DEMO-12": "0"},
			[]string{`{"parent":"DEMO-12","priority":0,"project":"DEMO","title":"Quote CSV fields"}`, `{"issue":"DEMO-12","priority":0}`}},
	} {
		yes := map[string]bool{"op:create": true, "this": true}
		for _, id := range tc.yes {
			yes[id] = true
		}
		choices := map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-12"}
		for id, choice := range tc.choices {
			choices[id] = choice
		}
		source := scripted{labels: []string{"ui"}, people: []Person{{Email: dana, Name: "Dana"}}, issues: board(demo("DEMO-12", nil)),
			titles: `{"issues":[{"title":"Quote CSV fields"}]}`, yes: yes, choices: choices}
		outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: "DEMO-12", Project: "DEMO"})
		if err != nil || outcome.Proposal == nil {
			t.Fatalf("%s: outcome = %+v, %v", name, outcome, err)
		}
		var got []string
		for _, change := range outcome.Proposal.Changes {
			got = append(got, string(change.Arguments))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

func TestAStatusForThisIssueIsNeverCalledTheStatusOfANewIssue(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{notes: &notes, issues: board(demo("DEMO-12", func(i *Issue) { i.Status = "todo" })),
		titles: `{"issues":[{"title":"Quote CSV fields"}]}`, yes: map[string]bool{"op:create": true, "op:status": true, "this": true},
		choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-12"}, unsure: map[string]bool{"status:DEMO-12": true}}
	if _, err := Plan(t.Context(), source, Request{Words: "file a child of this issue for quoting CSV fields and start this issue",
		Issue: "DEMO-12", Project: "DEMO"}); err != nil {
		t.Fatal(err)
	}
	if said(notes, "", "a new issue cannot get its status") || !said(notes, "", "Left out") {
		t.Errorf("notes = %q; want a note that leaves out the status of DEMO-12, not one about a new issue", notes)
	}
}
