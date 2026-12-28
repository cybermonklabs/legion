package changeplan

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func TestFileIsReadFromTheLatestWordsAndTheAnswersToTheBarsQuestions(t *testing.T) {
	t.Parallel()
	source := scripted{titles: `{"issues":[{"title":"Search is slow"}]}`, scores: map[string]float64{"op:create": 0.1}}
	file := []string{`{"project":"DEMO","title":"Search is slow"}`}
	for name, tc := range map[string]struct {
		request Request
		files   bool
	}{
		"a correction of a filed plan":    {Request{Words: "no, do not file it", Earlier: []Turn{{Words: "file: search is slow"}}, Project: "DEMO"}, false},
		"an answer to the bar's question": {Request{Words: "file: search is slow", Earlier: []Turn{{Words: "search is slow", Reply: "What should change, and on which issue?"}}, Project: "DEMO"}, true},
		"a request the bar asked about":   {Request{Words: "OPS", Earlier: []Turn{{Words: "file: search is slow", Reply: "Which project should hold the new issue?"}}, Project: "DEMO"}, true},
		"a correction after an answer": {Request{Words: "no, leave it", Earlier: []Turn{
			{Words: "file: search is slow", Reply: "Which project should hold the new issue?"}, {Words: "DEMO"}}, Project: "DEMO"}, false},
	} {
		got := planned(t, source, tc.request)
		if files := slices.Equal(got, file); files != tc.files {
			t.Errorf("%s: plan = %s, want a new issue: %t", name, got, tc.files)
		}
	}
}

func TestAReleaseBesideALabelIsAskedAgainAndNotedWhenUnsure(t *testing.T) {
	t.Parallel()
	issues := board(demo("DEMO-1", func(i *Issue) { i.Claimed = true }))
	for name, tc := range map[string]struct {
		release float64
		want    []string
		note    bool
	}{
		"clearly asked":  {0.9, []string{`{"issue":"DEMO-1","release":true}`, `{"issue":"DEMO-1","labels_add":["late"]}`}, false},
		"not sure":       {0.45, []string{`{"issue":"DEMO-1","labels_add":["late"]}`}, true},
		"only the label": {0.1, []string{`{"issue":"DEMO-1","labels_add":["late"]}`}, false},
	} {
		var notes []string
		source := scripted{issues: issues, labels: []string{"late"}, notes: &notes,
			yes:    map[string]bool{"op:label_add": true, "add:DEMO-1:late": true},
			scores: map[string]float64{"op:release": 0.4, "release:DEMO-1": tc.release}}
		if got := planned(t, source, Request{Words: "release DEMO-1 and label it late"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %s, want %s", name, got, tc.want)
		}
		noted := slices.Contains(notes, "Left out: I was not sure that you asked to release DEMO-1")
		if noted != tc.note {
			t.Errorf("%s: notes = %q, want the release noted: %t", name, notes, tc.note)
		}
	}
}

func changes(t *testing.T, source Source, request Request) []string {
	t.Helper()
	outcome, err := Plan(t.Context(), source, request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		return []string{outcome.Question}
	}
	var rows []string
	for _, change := range outcome.Proposal.Changes {
		row := change.Tool + " " + string(change.Arguments)
		if len(change.Needs) != 0 {
			needs, _ := json.Marshal(change.Needs)
			row += " needs " + string(needs)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestAClaimOfAReopenedIssueWaitsForTheReopen(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-20", func(i *Issue) { i.Status = "done" })),
		yes: map[string]bool{"op:status": true, "op:claim": true, "claim:DEMO-20": true}, choices: map[string]string{"status:DEMO-20": "todo"}}
	want := []string{`dispatch_issue_update {"issue":"DEMO-20","status":"todo"}`, `dispatch_claim {"issue":"DEMO-20"} needs [0]`}
	if got := changes(t, source, Request{Words: "reopen DEMO-20 and claim it"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %q, want %q", got, want)
	}
}

func TestANewIssueUnderAReopenedIssueIsFiledAfterTheReopen(t *testing.T) {
	t.Parallel()
	source := scripted{issues: board(demo("DEMO-1", func(i *Issue) { i.Status = "done" })), titles: `{"issues":[{"title":"Write the parser"}]}`,
		yes: map[string]bool{"op:create": true, "op:status": true}, choices: map[string]string{"status:DEMO-1": "todo", "parent:$0": "DEMO-1", "project:$0": "DEMO"}}
	want := []string{`dispatch_issue_update {"issue":"DEMO-1","status":"todo"}`,
		`dispatch_issue {"parent":"DEMO-1","project":"DEMO","title":"Write the parser"} needs [0]`}
	if got := changes(t, source, Request{Words: "reopen DEMO-1 and file write the parser under it"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %q, want %q", got, want)
	}
	source.titles = `{"issues":[{"title":"Write the parser"},{"title":"Write the writer"}]}`
	source.choices = map[string]string{"status:DEMO-1": "todo", "parent:$0": "DEMO-1", "parent:$1": "$0", "project:$0": "DEMO", "project:$1": "DEMO"}
	want = []string{`dispatch_issue_update {"issue":"DEMO-1","status":"todo"}`,
		`dispatch_issue {"parent":"DEMO-1","project":"DEMO","title":"Write the parser"} needs [0]`,
		`dispatch_issue {"parent":"$1","project":"DEMO","title":"Write the writer"} needs [1]`}
	if got := changes(t, source, Request{Words: "reopen DEMO-1, file the parser under it and the writer under the parser"}); !slices.Equal(got, want) {
		t.Fatalf("plan = %q, want %q", got, want)
	}
}

func TestAValueLeftOutForOneOfSeveralIssuesIsNoted(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil)), notes: &notes,
		yes: map[string]bool{"op:priority": true}, choices: map[string]string{"priority:DEMO-1": "1", "priority:DEMO-2": "1"},
		unsure: map[string]bool{"priority:DEMO-2": true}}
	if got, want := planned(t, source, Request{Words: "set DEMO-1 and DEMO-2 to P1"}), []string{`{"issue":"DEMO-1","priority":1}`}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if want := "Left out: I was not sure of the priority of DEMO-2"; !slices.Contains(notes, want) {
		t.Fatalf("notes = %q, want %q", notes, want)
	}
}

type seen struct {
	scripted
	states *[]string
}

func (s seen) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	for id := range questions {
		if strings.HasPrefix(id, "wait:") {
			*s.states = append(*s.states, string(state))
			break
		}
	}
	return s.scripted.Decide(ctx, state, questions)
}

func TestThisInABlockIsThePagesIssue(t *testing.T) {
	t.Parallel()
	var states []string
	source := seen{scripted: scripted{issues: board(demo("DEMO-22", nil), demo("DEMO-24", nil), demo("DEMO-31", nil)),
		yes: map[string]bool{"op:status": true, "op:block": true}, choices: map[string]string{"status:DEMO-22": "done"}}, states: &states}
	planned(t, source, Request{Words: "close DEMO-22 and mark this blocked by DEMO-31", Issue: "DEMO-24", Project: "DEMO"})
	if len(states) == 0 {
		t.Fatal("no blocker question was asked")
	}
	for _, state := range states {
		var shown struct{ Request string }
		if err := json.Unmarshal([]byte(state), &shown); err != nil || shown.Request != "close DEMO-22 and mark this (DEMO-24) blocked by DEMO-31" {
			t.Fatalf("the blocker questions read %q, want this named as the page's issue", shown.Request)
		}
	}
}
