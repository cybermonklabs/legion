package changeplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func calls(t *testing.T, source Source, request Request) []string {
	t.Helper()
	outcome, err := Plan(t.Context(), source, request)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		return []string{outcome.Question}
	}
	var out []string
	for _, change := range outcome.Proposal.Changes {
		out = append(out, change.Tool+" "+string(change.Arguments))
	}
	return out
}

func TestACommentGoesOnlyOnTheIssuesTheTypedJudgmentPicks(t *testing.T) {
	t.Parallel()
	issues := board(demo("DEMO-14", nil), demo("DEMO-18", nil))
	bodies := `{"items":[{"id":"comment:DEMO-14","body":"This blocks the DEMO-18 tests."},{"id":"comment:DEMO-18","body":"DEMO-14 blocks these tests."}]}`
	for name, tc := range map[string]struct {
		picks []string
		want  []string
	}{
		"the issue it comments on": {[]string{"pick:comment:DEMO-14"}, []string{
			`dispatch_comment {"body":"This blocks the DEMO-18 tests.","issue":"DEMO-14"}`}},
		"both issues": {[]string{"pick:comment:DEMO-14", "pick:comment:DEMO-18"}, []string{
			`dispatch_comment {"body":"This blocks the DEMO-18 tests.","issue":"DEMO-14"}`,
			`dispatch_comment {"body":"DEMO-14 blocks these tests.","issue":"DEMO-18"}`}},
	} {
		yes := map[string]bool{"op:comment": true}
		for _, pick := range tc.picks {
			yes[pick] = true
		}
		source := scripted{issues: issues, yes: yes, bodies: bodies}
		if got := calls(t, source, Request{Words: "comment on DEMO-14 that it blocks the DEMO-18 tests", Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

func TestAMessageGoesToThePickedAgentOnTheIssueItWorksOn(t *testing.T) {
	t.Parallel()
	impl := Agent{ID: "session-impl-01", Title: "Implementer of DEMO-15", Role: "implementer", Issues: []string{"DEMO-15"}}
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	agents := map[string][]Agent{"DEMO-15": {impl}, "": {{ID: impl.ID, Title: impl.Title, State: "live"}, triage}}
	for name, tc := range map[string]struct {
		request Request
		pick    string
		want    string
	}{
		"the agent on the page's issue": {Request{Words: "tell the implementer to stop and switch to DEMO-16 first", Issue: "DEMO-15", Project: "DEMO"},
			"session-impl-01", `dispatch_send_to_agent {"body":"Stop and switch to DEMO-16 first.","delivery":"steer","issue":"DEMO-15","session":"session-impl-01"}`},
		"an agent with no issue of the request": {Request{Words: "message the triage agent: please triage OPS-31 today"},
			"session-triage-01", `dispatch_send_to_agent {"body":"Please triage OPS-31 today.","delivery":"steer","session":"session-triage-01"}`},
	} {
		body := "Stop and switch to DEMO-16 first."
		if tc.pick == triage.ID {
			body = "Please triage OPS-31 today."
		}
		source := scripted{issues: board(demo("DEMO-15", nil), demo("DEMO-16", nil), Issue{Key: "OPS-31", Project: "OPS"}), agents: agents,
			yes:     map[string]bool{"op:send": true, "pick:send:" + tc.pick: true, "on:send:session-impl-01:DEMO-15": true},
			choices: map[string]string{"val:send:" + tc.pick + ":delivery": "steer"},
			bodies:  `{"items":[{"id":"send:` + tc.pick + `","body":"` + body + `"}]}`}
		if got := calls(t, source, tc.request); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

func TestTheWritingModelOnlyWritesTheBodiesOfPickedItems(t *testing.T) {
	t.Parallel()
	var wrote string
	source := scripted{issues: board(demo("DEMO-7", nil)), wrote: &wrote,
		yes:    map[string]bool{"op:comment": true, "pick:comment:DEMO-7": true},
		bodies: `{"items":[{"id":"comment:DEMO-9","body":"Not asked for."}]}`}
	got := calls(t, source, Request{Words: "comment that the drag handle must stay visible", Issue: "DEMO-7", Project: "DEMO"})
	if !slices.Equal(got, []string{"What should the comment on DEMO-7 say?"}) {
		t.Errorf("plan = %q; want the bar to ask, not to post words for an item nobody picked", got)
	}
	var input struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(wrote), &input); err != nil || len(input.Items) != 1 || input.Items[0]["id"] != "comment:DEMO-7" {
		t.Errorf("the writing model was given %s; want only the picked comment", wrote)
	}
}

func TestFieldChangesComeBeforeTheWordsThatGoWithThem(t *testing.T) {
	t.Parallel()
	reviewer := Agent{ID: "session-reviewer-01", Title: "Reviewer of DEMO-22", Role: "reviewer", Issues: []string{"DEMO-22"}}
	source := scripted{issues: board(demo("DEMO-22", nil)), agents: map[string][]Agent{"DEMO-22": {reviewer}},
		yes:     map[string]bool{"op:priority": true, "only:priority": true, "op:send": true, "this": true, "pick:send:session-reviewer-01": true, "on:send:session-reviewer-01:DEMO-22": true},
		choices: map[string]string{"priority:DEMO-22": "1", "val:send:session-reviewer-01:delivery": "aside"},
		bodies:  `{"items":[{"id":"send:session-reviewer-01","body":"Please finish the review today."}]}`}
	got := calls(t, source, Request{Words: "make this P1 and tell the reviewer to finish the review today", Issue: "DEMO-22", Project: "DEMO"})
	want := []string{`dispatch_issue_update {"issue":"DEMO-22","priority":1}`,
		`dispatch_send_to_agent {"body":"Please finish the review today.","delivery":"aside","issue":"DEMO-22","session":"session-reviewer-01"}`}
	if !slices.Equal(got, want) {
		t.Errorf("plan = %q, want %q", got, want)
	}
}

func TestWordsTheBarCannotWriteYetAreLeftOutByName(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-7", nil)), notes: &notes,
		yes:    map[string]bool{"op:comment": true, "pick:comment:DEMO-7": true, "beyond": true},
		bodies: `{"items":[{"id":"comment:DEMO-7","body":"The handle stays."}]}`}
	calls(t, source, Request{Words: "comment that the handle stays and rewrite the spec", Issue: "DEMO-7", Project: "DEMO"})
	at := slices.IndexFunc(notes, func(note string) bool { return strings.HasPrefix(note, "Left out: I cannot") })
	if at < 0 || strings.Contains(notes[at], "comment") || strings.Contains(notes[at], "message") {
		t.Errorf("notes = %q; want a note that leaves out what the bar cannot write, and no longer names comments or messages", notes)
	}
}

func TestWhatACommentOrAMessageSaysIsNotAChangeOfItsOwn(t *testing.T) {
	t.Parallel()
	planner := Agent{ID: "session-planner-01", Title: "Planner of DEMO-7", Role: "planner", Issues: []string{"DEMO-7"}}
	for name, tc := range map[string]struct {
		words string
		yes   []string
		want  []string
	}{
		"a blocker only said in the comment": {"comment on DEMO-14 that it blocks DEMO-7",
			[]string{"op:comment", "op:block", "pick:comment:DEMO-14", "wait:DEMO-7:DEMO-14"},
			[]string{`dispatch_comment {"body":"Said.","issue":"DEMO-14"}`}},
		"a blocker asked beside the comment": {"make DEMO-14 block DEMO-7 and comment on DEMO-14 why",
			[]string{"op:comment", "op:block", "only:block", "only:comment", "pick:comment:DEMO-14", "wait:DEMO-7:DEMO-14"},
			[]string{`dispatch_issue_blocker_add {"blocked_by":["DEMO-14"],"issue":"DEMO-7"}`, `dispatch_comment {"body":"Said.","issue":"DEMO-14"}`}},
		"a message the comment question also heard": {"tell the planner on DEMO-7: are you stuck?",
			[]string{"op:comment", "op:send", "pick:comment:DEMO-7", "pick:send:session-planner-01", "on:send:session-planner-01:DEMO-7"},
			[]string{`dispatch_send_to_agent {"body":"Said.","delivery":"aside","issue":"DEMO-7","session":"session-planner-01"}`}},
		"a comment and a message both asked": {"comment on DEMO-7 that the order is per person and tell the planner too",
			[]string{"op:comment", "op:send", "only:comment", "pick:comment:DEMO-7", "pick:send:session-planner-01", "on:send:session-planner-01:DEMO-7"},
			[]string{`dispatch_comment {"body":"Said.","issue":"DEMO-7"}`, `dispatch_send_to_agent {"body":"Said.","delivery":"aside","issue":"DEMO-7","session":"session-planner-01"}`}},
	} {
		yes := map[string]bool{}
		for _, id := range tc.yes {
			yes[id] = true
		}
		source := scripted{issues: board(demo("DEMO-7", nil), demo("DEMO-14", nil)), yes: yes,
			agents:  map[string][]Agent{"DEMO-7": {planner}},
			choices: map[string]string{"val:send:session-planner-01:delivery": "aside"},
			bodies:  `{"items":[{"id":"comment:DEMO-14","body":"Said."},{"id":"comment:DEMO-7","body":"Said."},{"id":"send:session-planner-01","body":"Said."}]}`}
		if got := calls(t, source, Request{Words: tc.words, Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

func TestANewIssueTheCommentQuestionAlsoHeardIsNotAComment(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		yes  []string
		want []string
	}{
		"only the follow-up": {[]string{"op:create", "op:comment", "this", "pick:comment:OPS-1"},
			[]string{`dispatch_issue {"parent":"OPS-1","project":"OPS","title":"Alert on the dead-letter queue"}`}},
		"the follow-up and a comment": {[]string{"op:create", "op:comment", "only:comment", "this", "pick:comment:OPS-1"},
			[]string{`dispatch_issue {"parent":"OPS-1","project":"OPS","title":"Alert on the dead-letter queue"}`, `dispatch_comment {"body":"Said.","issue":"OPS-1"}`}},
	} {
		yes := map[string]bool{}
		for _, id := range tc.yes {
			yes[id] = true
		}
		source := scripted{issues: board(Issue{Key: "OPS-1", Project: "OPS", Title: "Queue backlog"}), yes: yes,
			titles:  `{"issues":[{"title":"Alert on the dead-letter queue"}]}`,
			choices: map[string]string{"project:$0": "OPS", "parent:$0": "OPS-1", "priority:$0": none, "assignee:$0": nobody},
			bodies:  `{"items":[{"id":"comment:OPS-1","body":"Said."}]}`}
		got := calls(t, source, Request{Words: "add a follow-up under this incident: alert when the dead-letter queue grows", Issue: "OPS-1", Project: "OPS"})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}
