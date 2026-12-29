package changeplan

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func yesTo(ids ...string) map[string]bool {
	yes := map[string]bool{}
	for _, id := range ids {
		yes[id] = true
	}
	return yes
}

func noted(notes []string, prefix string) bool {
	return slices.ContainsFunc(notes, func(note string) bool { return strings.HasPrefix(note, prefix) })
}

// A message goes on the issue that the request names before the page's issue, and the bar asks
// when the agent works on more than one of the issues named.
func TestAMessageGoesOnTheIssueTheRequestNames(t *testing.T) {
	t.Parallel()
	worker := func(keys ...string) map[string][]Agent {
		agents := map[string][]Agent{}
		for _, key := range keys {
			agents[key] = []Agent{{ID: "session-impl-01", Title: "Implementer", Role: "implementer", Issues: []string{key}}}
		}
		return agents
	}
	source := func(agents map[string][]Agent) scripted {
		return scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", nil)), agents: agents,
			yes: yesTo("op:send", "pick:send:session-impl-01"), choices: map[string]string{"val:send:session-impl-01:delivery": "steer"},
			bodies: `{"items":[{"id":"send:session-impl-01","body":"Rebase first."}]}`}
	}
	question := "Implementer works on DEMO-2 and DEMO-3. Which issue should the message go on?"
	for name, tc := range map[string]struct {
		agents  map[string][]Agent
		request Request
		want    string
	}{
		"the named issue before the page's": {worker("DEMO-1", "DEMO-2"), Request{Words: "tell the agent on DEMO-2 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-2","session":"session-impl-01"}`},
		"the page's issue when none is named": {worker("DEMO-1", "DEMO-2"), Request{Words: "tell the implementer to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-1","session":"session-impl-01"}`},
		"two named issues the agent works on": {worker("DEMO-2", "DEMO-3"), Request{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			question},
		"the issue the answer names": {worker("DEMO-2", "DEMO-3"), Request{Words: "DEMO-3", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Reply: question}}},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-3","session":"session-impl-01"}`},
	} {
		if got := calls(t, source(tc.agents), tc.request); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

// Each comment or message the bar does not plan, and each issue whose agents it does not read,
// has a line that says so; and no line says that something was left out that was never asked.
func TestNothingAskedIsLeftOutWithoutALine(t *testing.T) {
	t.Parallel()
	bodies := `{"items":[{"id":"comment:DEMO-1","body":"Said."},{"id":"comment:DEMO-7","body":"Said."},{"id":"comment:DEMO-14","body":"Said."},{"id":"comment:DEMO-18","body":"Said."},{"id":"send:session-planner-01","body":"Said."}]}`
	planner := Agent{ID: "session-planner-01", Title: "Planner of DEMO-7", Role: "planner", Issues: []string{"DEMO-7"}}
	many := []Issue{}
	var keys []string
	for n := 1; n <= 22; n++ {
		many = append(many, demo(fmt.Sprintf("DEMO-%d", n), nil))
		keys = append(keys, fmt.Sprintf("DEMO-%d", n))
	}
	for name, tc := range map[string]struct {
		source  scripted
		request Request
		want    string
		not     string
	}{
		"the issues past the agents read": {scripted{issues: board(many...), yes: yesTo("op:send")},
			Request{Words: "tell the agents on " + strings.Join(keys, ", ") + " to stop", Project: "DEMO"},
			"Left out: messages to the agents on DEMO-21 and DEMO-22; I look for agents on at most 20 issues", ""},
		"no agent to message beside a comment": {scripted{issues: board(demo("DEMO-7", nil)), yes: yesTo("op:comment", "op:send", "only:comment", "pick:comment:DEMO-7")},
			Request{Words: "comment that it ships friday and tell the reviewer", Issue: "DEMO-7", Project: "DEMO"},
			"Left out: I found no agent to message", ""},
		"an agent list that cannot be read": {scripted{issues: board(demo("DEMO-7", nil)), unread: true, yes: yesTo("op:comment", "op:send", "only:comment", "pick:comment:DEMO-7")},
			Request{Words: "comment that it ships friday and tell the triage agent", Issue: "DEMO-7", Project: "DEMO"},
			"Left out: I could not read the list of agents, so I found no agent to message", ""},
		"a comment the message question also heard": {scripted{issues: board(demo("DEMO-7", nil)), agents: map[string][]Agent{"DEMO-7": {planner}},
			yes: yesTo("op:comment", "op:send", "pick:comment:DEMO-7", "pick:send:session-planner-01")},
			Request{Words: "tell the planner on DEMO-7: are you stuck?", Project: "DEMO"},
			"Left out: a comment on the issue, since I took your words for the message", ""},
		"one of two comments the judgment is unsure of": {scripted{issues: board(demo("DEMO-14", nil), demo("DEMO-18", nil)),
			yes: yesTo("op:comment", "pick:comment:DEMO-14"), scores: map[string]float64{"pick:comment:DEMO-18": 0.4}},
			Request{Words: "comment on DEMO-14 and DEMO-18 that the tests wait", Project: "DEMO"},
			"Left out: the comment on DEMO-18, since I was not sure that you asked for it", ""},
		"comments on described issues beside a field change": {scripted{issues: board(demo("DEMO-7", nil)),
			yes: yesTo("op:priority", "only:priority", "op:comment", "only:comment", "comment_described"), choices: map[string]string{"priority:DEMO-7": "1"}},
			Request{Words: "make DEMO-7 P1 and comment on every login bug that the fix ships", Project: "DEMO"},
			"Left out: comments on issues that you described but did not name, beside the other changes; ask for them on their own", ""},
		"a status only said in the comment": {scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil)), yes: yesTo("op:comment", "op:status", "pick:comment:DEMO-1")},
			Request{Words: "comment on DEMO-1 that DEMO-2 is now closed", Project: "DEMO"},
			"", "Left out: I found nothing to change for the status"},
	} {
		var notes []string
		tc.source.notes, tc.source.bodies = &notes, bodies
		tc.source.choices = mergedChoices(tc.source.choices, map[string]string{"val:send:session-planner-01:delivery": "aside"})
		got := calls(t, tc.source, tc.request)
		if tc.want != "" && !slices.Contains(notes, tc.want) {
			t.Errorf("%s: notes = %q (plan %q); want the line %q", name, notes, got, tc.want)
		}
		if tc.not != "" && (noted(notes, tc.not) || len(got) != 1 || !strings.HasPrefix(got[0], "dispatch_comment ")) {
			t.Errorf("%s: notes = %q, plan %q; want the comment alone and no line %q", name, notes, got, tc.not)
		}
	}
}

func mergedChoices(into, more map[string]string) map[string]string {
	merged := map[string]string{}
	for _, from := range []map[string]string{more, into} {
		for id, choice := range from {
			merged[id] = choice
		}
	}
	return merged
}
