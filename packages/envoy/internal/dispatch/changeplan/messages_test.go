package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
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

// A message goes on an issue that the request means its agent works on, or asks the message to go
// on: not on an issue that is only news inside the message, even when the agent works on it too.
// The bar asks when the request means more than one of them, or when the judgment is unsure.
func TestAMessageGoesOnTheIssueTheRequestNames(t *testing.T) {
	t.Parallel()
	titled := func(title string, keys ...string) map[string][]Agent {
		agents := map[string][]Agent{}
		for _, key := range keys {
			agents[key] = []Agent{{ID: "session-impl-01", Title: title, Role: "implementer", Issues: []string{key}}}
		}
		return agents
	}
	worker := func(keys ...string) map[string][]Agent { return titled("Implementer", keys...) }
	on := func(scores ...any) map[string]float64 {
		scored := map[string]float64{}
		for at := 0; at < len(scores); at += 2 {
			scored["on:send:session-impl-01:"+scores[at].(string)] = scores[at+1].(float64)
		}
		return scored
	}
	source := func(agents map[string][]Agent, scores map[string]float64) scripted {
		return scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", nil), demo("DEMO-9", nil)), agents: agents, scores: scores,
			yes: yesTo("op:send", "pick:send:session-impl-01"), choices: map[string]string{"val:send:session-impl-01:delivery": "steer"},
			bodies: `{"items":[{"id":"send:session-impl-01","body":"Rebase first."}]}`}
	}
	sent := func(issue string) string {
		if issue == "" {
			return `dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","session":"session-impl-01"}`
		}
		return `dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"` + issue + `","session":"session-impl-01"}`
	}
	question := "Implementer works on DEMO-2 and DEMO-3. Which issue should the message go on?"
	news := "tell the implementer of this issue that DEMO-2 landed, so rebase"
	lines := map[string]string{"an answer that still means both": "The message to Implementer goes on DEMO-2 only, since a message goes on one issue"}
	both := Request{Words: "both", Issue: "DEMO-1", Project: "DEMO", Earlier: []Turn{{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Reply: question}}}
	for name, tc := range map[string]struct {
		agents  map[string][]Agent
		scores  map[string]float64
		request Request
		want    string
	}{
		"an issue that is only news, as in the review": {worker("DEMO-1", "DEMO-9"), on("DEMO-1", 1.0, "DEMO-9", 0.1),
			Request{Words: "tell the implementer of this issue that DEMO-9 landed, so rebase", Issue: "DEMO-1", Project: "DEMO"}, sent("DEMO-1")},
		"an agent with no title": {titled(" ", "DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 1.0),
			Request{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			"session-impl-01 works on DEMO-2 and DEMO-3. Which issue should the message go on?"},
		"an answer that still means both": {worker("DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 1.0), both, sent("DEMO-2")},
		"an answer to another question that still means both": {worker("DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 1.0),
			Request{Words: "both", Issue: "DEMO-1", Project: "DEMO", Earlier: []Turn{{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Reply: "Which agent do you mean?"}}},
			question},
		"the named issue before the page's": {worker("DEMO-1", "DEMO-2"), on("DEMO-2", 1.0), Request{Words: "tell the agent on DEMO-2 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			sent("DEMO-2")},
		"the page's issue when none is named": {worker("DEMO-1", "DEMO-2"), on("DEMO-1", 1.0), Request{Words: "tell the implementer to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			sent("DEMO-1")},
		"the page's issue when the words only name another as news": {worker("DEMO-1", "DEMO-2"), on("DEMO-1", 1.0, "DEMO-2", 0.1),
			Request{Words: news, Issue: "DEMO-1", Project: "DEMO"}, sent("DEMO-1")},
		"an issue the judgment is unsure of": {worker("DEMO-1", "DEMO-2"), on("DEMO-1", 1.0, "DEMO-2", 0.4),
			Request{Words: news, Issue: "DEMO-1", Project: "DEMO"}, "Implementer works on DEMO-1 and DEMO-2. Which issue should the message go on?"},
		"one issue the judgment is unsure of, beside one it is not meant for": {worker("DEMO-1", "DEMO-2"), on("DEMO-1", 0.4, "DEMO-2", 0.1),
			Request{Words: news, Issue: "DEMO-1", Project: "DEMO"}, "Implementer works on DEMO-1 and DEMO-2. Which issue should the message go on?"},
		"the issue the answer to that names": {worker("DEMO-1", "DEMO-2"), on("DEMO-1", 0.4, "DEMO-2", 0.4), Request{Words: "on DEMO-1", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: news, Reply: "Implementer works on DEMO-1 and DEMO-2. Which issue should the message go on?"}}}, sent("DEMO-1")},
		"an issue named in the answer to another question": {worker("DEMO-1", "DEMO-9"), on("DEMO-1", 1.0, "DEMO-9", 0.0), Request{Words: "P1, the same as DEMO-9", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: "tell the implementer of this issue to rebase first", Reply: "What should the priority of DEMO-1 be?"}}}, sent("DEMO-1")},
		"the issue the answer to that rules out": {worker("DEMO-1", "DEMO-9"), on("DEMO-1", 1.0, "DEMO-9", 0.0), Request{Words: "not DEMO-9", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: "tell the implementer on DEMO-1 and DEMO-9 to rebase first", Reply: "Implementer works on DEMO-1 and DEMO-9. Which issue should the message go on?"}}}, sent("DEMO-1")},
		"two named issues the agent works on": {worker("DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 1.0),
			Request{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Issue: "DEMO-1", Project: "DEMO"}, question},
		"the issue the answer names": {worker("DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 1.0), Request{Words: "DEMO-3", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Reply: question}}}, sent("DEMO-3")},
		"no issue the request means": {worker("DEMO-2", "DEMO-3"), nil, Request{Words: "message the implementer: DEMO-2 and DEMO-3 are done, rebase first", Project: "DEMO"},
			sent("")},
	} {
		var notes []string
		planned := source(tc.agents, tc.scores)
		planned.notes = &notes
		if got := calls(t, planned, tc.request); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
		if note := lines[name]; note != "" && !slices.Contains(notes, note) {
			t.Errorf("%s: notes = %q; want %q", name, notes, note)
		}
	}
	// The words name the agent by one of its issues and post a comment on the other: the message
	// goes on the first, and the bar asks nothing.
	planned := source(worker("DEMO-2", "DEMO-3"), on("DEMO-2", 1.0, "DEMO-3", 0.1))
	planned.yes["op:comment"], planned.yes["only:comment"], planned.yes["pick:comment:DEMO-3"] = true, true, true
	planned.bodies = `{"items":[{"id":"send:session-impl-01","body":"Rebase first."},{"id":"comment:DEMO-3","body":"Stopped."}]}`
	got := calls(t, planned, Request{Words: "tell the agent on DEMO-2 to stop and comment on DEMO-3", Project: "DEMO"})
	if !slices.Contains(got, sent("DEMO-2")) || !slices.Contains(got, `dispatch_comment {"body":"Stopped.","issue":"DEMO-3"}`) {
		t.Errorf("a message by one issue and a comment on the other: plan = %q; want the message on DEMO-2 and the comment on DEMO-3", got)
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
		"the issues past the agents read": {scripted{issues: board(many...), yes: yesTo("op:send", "unread")},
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

// A change of a closed issue needs its reopen, so unticking the reopen unticks it. A comment or
// message needs the changes on its own issue and those its words report, so a failed close holds
// back a "Closed."; it does not wait for a change it does not speak of.
func TestRowsNeedTheReopenAndTheChangesTheirWordsReport(t *testing.T) {
	t.Parallel()
	closedOne := board(demo("DEMO-20", func(i *Issue) { i.Status = "done" }))
	reopen := scripted{issues: closedOne, yes: yesTo("op:status", "op:priority", "only:status", "only:priority"),
		choices: map[string]string{"status:DEMO-20": "todo", "priority:DEMO-20": "1"}}
	want := []string{`dispatch_issue_update {"issue":"DEMO-20","status":"todo"}`, `dispatch_issue_update {"issue":"DEMO-20","priority":1} needs [0]`}
	if got := changes(t, reopen, Request{Words: "reopen DEMO-20 and make it P1"}); !slices.Equal(got, want) {
		t.Errorf("reopen and P1: plan = %q, want %q", got, want)
	}
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	closeAndTell := func(score float64, set bool) scripted {
		source := scripted{issues: board(demo("DEMO-7", nil), demo("DEMO-8", nil)), agents: map[string][]Agent{"": {triage}},
			yes:     yesTo("op:status", "only:status", "op:send", "pick:send:session-triage-01"),
			choices: map[string]string{"status:DEMO-7": "done", "val:send:session-triage-01:delivery": "aside"},
			bodies:  `{"items":[{"id":"send:session-triage-01","body":"DEMO-7 is closed."},{"id":"comment:DEMO-8","body":"Closed."}]}`}
		if set {
			source.scores = map[string]float64{"needs:send:session-triage-01:DEMO-7": score}
		}
		return source
	}
	closed := `dispatch_issue_update {"issue":"DEMO-7","status":"done"}`
	for name, tc := range map[string]struct {
		source scripted
		words  string
		want   []string
	}{
		"a message that reports the close": {closeAndTell(1, true), "close DEMO-7 and tell the triage agent that it is closed",
			[]string{closed, `dispatch_send_to_agent {"body":"DEMO-7 is closed.","delivery":"aside","session":"session-triage-01"} needs [0]`}},
		"a message the judgment is unsure of": {closeAndTell(0.4, true), "close DEMO-7 and tell the triage agent that it is closed",
			[]string{closed, `dispatch_send_to_agent {"body":"DEMO-7 is closed.","delivery":"aside","session":"session-triage-01"} needs [0]`}},
		"a message that does not speak of it": {closeAndTell(0.1, true), "close DEMO-7 and ask the triage agent for its queue",
			[]string{closed, `dispatch_send_to_agent {"body":"DEMO-7 is closed.","delivery":"aside","session":"session-triage-01"}`}},
		"a comment on the issue it closes": {scripted{issues: board(demo("DEMO-8", nil)), yes: yesTo("op:status", "only:status", "op:comment", "only:comment", "pick:comment:DEMO-8"),
			choices: map[string]string{"status:DEMO-8": "done"}, bodies: `{"items":[{"id":"comment:DEMO-8","body":"Closed."}]}`},
			"close DEMO-8 and comment that it is closed",
			[]string{`dispatch_issue_update {"issue":"DEMO-8","status":"done"}`, `dispatch_comment {"body":"Closed.","issue":"DEMO-8"} needs [0]`}},
	} {
		if got := changes(t, tc.source, Request{Words: tc.words, Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

// A message that speaks of a comment of the same plan waits for it, and a comment that says that a
// message was sent goes after that message; words that speak of neither wait for nothing.
func TestWordsWaitForTheCommentsAndMessagesTheySpeakOf(t *testing.T) {
	t.Parallel()
	impl := Agent{ID: "session-impl-07", Title: "Implementer of DEMO-7", Role: "implementer", Issues: []string{"DEMO-7"}}
	source := func(scores map[string]float64) scripted {
		return scripted{issues: board(demo("DEMO-7", nil)), agents: map[string][]Agent{"DEMO-7": {impl}}, scores: scores,
			yes:     yesTo("op:comment", "only:comment", "op:send", "pick:comment:DEMO-7", "pick:send:session-impl-07", "on:send:session-impl-07:DEMO-7"),
			choices: map[string]string{"val:send:session-impl-07:delivery": "aside"},
			bodies:  `{"items":[{"id":"comment:DEMO-7","body":"The handle stays."},{"id":"send:session-impl-07","body":"Please read my comment on DEMO-7."}]}`}
	}
	comment := `dispatch_comment {"body":"The handle stays.","issue":"DEMO-7"}`
	message := `dispatch_send_to_agent {"body":"Please read my comment on DEMO-7.","delivery":"aside","issue":"DEMO-7","session":"session-impl-07"}`
	reads := "after:send:session-impl-07:comment:DEMO-7"
	reports := "after:comment:DEMO-7:send:session-impl-07"
	for name, tc := range map[string]struct {
		scores map[string]float64
		want   []string
	}{
		"a message that points to the comment":     {map[string]float64{reads: 1}, []string{comment, message + " needs [0]"}},
		"a message the judgment is unsure of":      {map[string]float64{reads: 0.4}, []string{comment, message + " needs [0]"}},
		"a message that does not speak of it":      {map[string]float64{reads: 0.1}, []string{comment, message}},
		"a comment that says the message was sent": {map[string]float64{reports: 1}, []string{message, comment + " needs [0]"}},
		"two that speak of each other":             {map[string]float64{reads: 1, reports: 1}, []string{comment, message + " needs [0]"}},
	} {
		got := changes(t, source(tc.scores), Request{Words: "comment on DEMO-7 that the handle stays and tell its implementer to read my comment", Project: "DEMO"})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}

// Words that speak of something the plan leaves out are left out too, with a line that says why,
// and so are the words that speak of those; an unsure judgment holds them back. Words that do not
// speak of it stay.
func TestWordsThatSpeakOfWhatIsLeftOutAreLeftOut(t *testing.T) {
	t.Parallel()
	closed := func(i *Issue) { i.Status = "done" }
	impl := Agent{ID: "session-impl-05", Title: "Implementer of DEMO-5", Role: "implementer", Issues: []string{"DEMO-5"}}
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	reviewer := Agent{ID: "session-review-18", Title: "Reviewer of DEMO-18", Role: "reviewer", Issues: []string{"DEMO-18"}}
	bodies := `{"items":[{"id":"comment:DEMO-5","body":"This is P1 now."},{"id":"comment:DEMO-18","body":"The tests wait."},` +
		`{"id":"send:session-impl-05","body":"Please read my comment."},{"id":"send:session-triage-01","body":"It is P1 now."},{"id":"send:session-review-18","body":"Please read my comment."}]}`
	shut := "DEMO-5 is closed, so its priority cannot change"
	for name, tc := range map[string]struct {
		source scripted
		words  string
		plan   string
		line   string
		not    string
	}{
		"a comment that reports a change of a closed issue": {scripted{issues: board(demo("DEMO-5", closed)),
			yes:     yesTo("op:priority", "only:priority", "op:comment", "only:comment", "pick:comment:DEMO-5"),
			choices: map[string]string{"priority:DEMO-5": "1"}, scores: map[string]float64{"gone:comment:DEMO-5:L1": 1}},
			"make DEMO-5 P1 and comment that it is P1 now", shut + ". Should I reopen it first?",
			"Left out: the comment on DEMO-5, since its words speak of what is left out: " + shut, ""},
		"a comment the judgment is unsure of": {scripted{issues: board(demo("DEMO-5", closed)),
			yes:     yesTo("op:priority", "only:priority", "op:comment", "only:comment", "pick:comment:DEMO-5"),
			choices: map[string]string{"priority:DEMO-5": "1"}, scores: map[string]float64{"gone:comment:DEMO-5:L1": 0.4}},
			"make DEMO-5 P1 and comment that it is P1 now", shut + ". Should I reopen it first?",
			"Left out: the comment on DEMO-5, since its words speak of what is left out: " + shut, ""},
		"a comment that does not speak of it": {scripted{issues: board(demo("DEMO-5", closed)),
			yes:     yesTo("op:priority", "only:priority", "op:comment", "only:comment", "pick:comment:DEMO-5"),
			choices: map[string]string{"priority:DEMO-5": "1"}, scores: map[string]float64{"gone:comment:DEMO-5:L1": 0.1}},
			"make DEMO-5 P1 and comment that the fix ships friday", `dispatch_comment {"body":"This is P1 now.","issue":"DEMO-5"}`,
			"Left out: " + shut + " while closed", "Left out: the comment"},
		"a message that reports a value the bar was not sure of": {scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": {triage}},
			yes:     yesTo("op:priority", "only:priority", "op:send", "pick:send:session-triage-01"),
			choices: map[string]string{"priority:DEMO-6": "1"}, unsure: map[string]bool{"priority:DEMO-6": true},
			scores: map[string]float64{"gone:send:session-triage-01:L1": 1}},
			"make DEMO-6 P1 and tell the triage agent that it is P1 now", "I found nothing to change on DEMO-6. What should be different?",
			"Left out: the message to Triage agent, since its words speak of what is left out: I was not sure of the priority of DEMO-6", ""},
		"a message that speaks of a comment that is left out": {scripted{issues: board(demo("DEMO-5", closed)), agents: map[string][]Agent{"DEMO-5": {impl}},
			yes: yesTo("op:priority", "only:priority", "op:comment", "only:comment", "op:send", "pick:comment:DEMO-5", "pick:send:session-impl-05",
				"on:send:session-impl-05:DEMO-5", "after:send:session-impl-05:comment:DEMO-5"),
			choices: map[string]string{"priority:DEMO-5": "1"}, scores: map[string]float64{"gone:comment:DEMO-5:L1": 1}},
			"make DEMO-5 P1, comment that it is P1 now and tell its implementer to read my comment", shut + ". Should I reopen it first?",
			"Left out: the message to Implementer of DEMO-5, since its words speak of the comment on DEMO-5, which is left out", ""},
		"a message that speaks of a comment the bar was not sure of": {scripted{issues: board(demo("DEMO-18", nil)), agents: map[string][]Agent{"DEMO-18": {reviewer}},
			yes:    yesTo("op:comment", "only:comment", "op:send", "pick:send:session-review-18", "on:send:session-review-18:DEMO-18"),
			scores: map[string]float64{"pick:comment:DEMO-18": 0.4, "gone:send:session-review-18:L1": 1}},
			"comment on DEMO-18 that the tests wait and tell its reviewer to read my comment", "I found nothing to change on DEMO-18. What should be different?",
			"Left out: the message to Reviewer of DEMO-18, since its words speak of what is left out: the comment on DEMO-18, since I was not sure that you asked for it", ""},
		"a message that reports what the bar cannot do": {scripted{issues: board(demo("DEMO-9", nil)), agents: map[string][]Agent{"": {triage}},
			yes:    yesTo("beyond", "op:send", "pick:send:session-triage-01"),
			scores: map[string]float64{"gone:send:session-triage-01:L1": 1}},
			"delete DEMO-9 and tell the triage agent that it is gone", "I found nothing to change on DEMO-9. What should be different?",
			"Left out: the message to Triage agent, since its words speak of what is left out: the part of the request that asks a person a question, writes a spec or another document, deletes something or runs something, which I cannot do yet", ""},
	} {
		var notes []string
		tc.source.notes, tc.source.bodies = &notes, bodies
		got := changes(t, tc.source, Request{Words: tc.words, Project: "DEMO"})
		if len(got) != 1 || got[0] != tc.plan {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.plan)
		}
		if !slices.Contains(notes, tc.line) || tc.not != "" && noted(notes, tc.not) {
			t.Errorf("%s: notes = %q; want the line %q and no line %q", name, notes, tc.line, tc.not)
		}
	}
}

// The bar reads the agents on at most agentIssuesRead issues, and says so only when the request asks
// to message the agents on the others.
func TestNoLineLeavesOutTheAgentsOfIssuesThatAMessageDoesNotGoTo(t *testing.T) {
	t.Parallel()
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	issues := []Issue{}
	var keys []string
	for n := 1; n <= 22; n++ {
		issues = append(issues, demo(fmt.Sprintf("DEMO-%d", n), nil))
		keys = append(keys, fmt.Sprintf("DEMO-%d", n))
	}
	for name, tc := range map[string]struct {
		unread float64
		line   bool
	}{
		"a message to an agent named by its role": {0.1, false},
		"a message to the agents on the issues":   {1, true},
		"an unsure judgment":                      {0.4, true},
	} {
		var notes []string
		source := scripted{issues: board(issues...), agents: map[string][]Agent{"": {triage}}, notes: &notes,
			yes: yesTo("op:send", "pick:send:session-triage-01"), scores: map[string]float64{"unread": tc.unread},
			choices: map[string]string{"val:send:session-triage-01:delivery": "aside"}, bodies: `{"items":[{"id":"send:session-triage-01","body":"They are done."}]}`}
		got := calls(t, source, Request{Words: "tell the triage agent that " + strings.Join(keys, ", ") + " are done", Project: "DEMO"})
		if !slices.Equal(got, []string{`dispatch_send_to_agent {"body":"They are done.","delivery":"aside","session":"session-triage-01"}`}) {
			t.Errorf("%s: plan = %q; want the message to the triage agent", name, got)
		}
		if noted(notes, "Left out: messages to the agents on DEMO-21 and DEMO-22") != tc.line {
			t.Errorf("%s: notes = %q; want the line about DEMO-21 and DEMO-22: %t", name, notes, tc.line)
		}
	}
}

type recording struct {
	scripted
	batches *[][]string
}

func (r recording) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*r.batches = append(*r.batches, slices.Sorted(maps.Keys(questions)))
	return r.scripted.Decide(ctx, state, questions)
}

// With hundreds of agents, the bar weighs those whose title, role or id share the request's rarer
// words first, a decision batch at a time, and the whole list only when none of those is picked; so
// the agent the request names is picked among many of similar names, and none is lost.
func TestManyAgentsAreWeighedABatchAtATimeTheClosestFirst(t *testing.T) {
	t.Parallel()
	roster := func(alike int, title string, other ...Agent) []Agent {
		var agents []Agent
		for n := 1; n <= alike; n++ {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-%03d", n), Title: fmt.Sprintf(title, n), Role: "reviewer", State: "live"})
		}
		for n := len(agents) + 1; n <= 500-len(other); n++ {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-%03d", n), Title: fmt.Sprintf("Reviewer of DEMO-%d", n), Role: "reviewer", State: "live"})
		}
		return append(agents, other...)
	}
	writer := Agent{ID: "session-writer", Title: "Release notes writer", Role: "writer", State: "live"}
	pager := Agent{ID: "session-pager", Title: "Pager duty", State: "live"}
	for name, tc := range map[string]struct {
		agents   []Agent
		words    string
		pick     string
		picks    int
		weighed  bool
		allAsked bool
	}{
		"a title that shares the request's rarer words": {roster(0, "", writer), "tell the release notes writer that DEMO-3 is out", writer.ID, 1, false, false},
		"a title that shares none of them":              {roster(0, "", pager), "tell the on-call agent that DEMO-3 is out", pager.ID, 14, false, true},
		"more close titles than one look holds":         {roster(100, "Export reviewer %d"), "tell the export reviewer of the billing service that DEMO-3 is out", "session-095", 13, false, true},
		"the one it picks among the closest":            {roster(100, "Export reviewer %d"), "tell the export reviewer 12 that DEMO-3 is out", "session-012", 2, true, false},
	} {
		var notes []string
		var batches [][]string
		source := recording{scripted{issues: board(demo("DEMO-3", nil)), agents: map[string][]Agent{"": tc.agents}, notes: &notes,
			// The deployment calls its on-call agent "Pager duty", and the judgment says so.
			yes: yesTo("op:send", "pick:send:"+tc.pick, "role:send:"+tc.pick), choices: map[string]string{"val:send:" + tc.pick + ":delivery": "aside"},
			bodies: `{"items":[{"id":"send:` + tc.pick + `","body":"DEMO-3 is out."}]}`}, &batches}
		got := calls(t, source, Request{Words: tc.words, Project: "DEMO"})
		if !slices.Equal(got, []string{`dispatch_send_to_agent {"body":"DEMO-3 is out.","delivery":"aside","session":"` + tc.pick + `"}`}) {
			t.Errorf("%s: plan = %q; want the message to %s", name, got, tc.pick)
		}
		picks, asked := 0, map[string]bool{}
		for _, batch := range batches {
			if len(batch) > batchSize+1 {
				t.Errorf("%s: a decision of %d questions; want at most a batch", name, len(batch))
			}
			if slices.ContainsFunc(batch, func(id string) bool { return strings.HasPrefix(id, "pick:send:") }) {
				picks++
			}
			for _, id := range batch {
				asked[id] = true
			}
		}
		if picks != tc.picks || (len(asked) >= 500) != tc.allAsked {
			t.Errorf("%s: %d pick decisions over %d questions; want %d, and the whole list weighed: %t", name, picks, len(asked), tc.picks, tc.allAsked)
		}
		if noted(notes, "Weighed only the 80 of 500 agents closest to your words") != tc.weighed {
			t.Errorf("%s: notes = %q; want the line that only the closest were weighed: %t", name, notes, tc.weighed)
		}
	}
}

// An agent that the issue's role holders replaced is not offered, even though the whole list of
// agents still holds it; one that works on another of the request's issues still is.
func TestAReplacedAgentIsNotOfferedFromTheWholeList(t *testing.T) {
	t.Parallel()
	old := Agent{ID: "session-old", Title: "reviewer", Role: "reviewer", State: "live"}
	current := Agent{ID: "session-new", Title: "reviewer", Role: "reviewer", State: "live"}
	replaced := Agent{ID: old.ID, Title: old.Title, Role: old.Role, Issues: []string{"DEMO-3"}, Replaced: true}
	holder := Agent{ID: current.ID, Title: current.Title, Role: current.Role, Issues: []string{"DEMO-3"}}
	for name, tc := range map[string]struct {
		agents  map[string][]Agent
		words   string
		offered bool
	}{
		"replaced on the request's issue": {map[string][]Agent{"DEMO-3": {replaced, holder}, "": {old, current}},
			"tell the reviewer of DEMO-3 to rebase", false},
		"replaced there, but working on another of its issues": {map[string][]Agent{"DEMO-3": {replaced, holder},
			"DEMO-4": {{ID: old.ID, Title: old.Title, Role: old.Role, Issues: []string{"DEMO-4"}}}, "": {old, current}},
			"tell the reviewers of DEMO-3 and DEMO-4 to rebase", true},
	} {
		var batches [][]string
		source := recording{scripted{issues: board(demo("DEMO-3", nil), demo("DEMO-4", nil)), agents: tc.agents,
			yes:     yesTo("op:send", "pick:send:session-new", "on:send:session-new:DEMO-3"),
			choices: map[string]string{"val:send:session-new:delivery": "aside"},
			bodies:  `{"items":[{"id":"send:session-new","body":"Rebase."}]}`}, &batches}
		got := calls(t, source, Request{Words: tc.words, Project: "DEMO"})
		if !slices.Equal(got, []string{`dispatch_send_to_agent {"body":"Rebase.","delivery":"aside","issue":"DEMO-3","session":"session-new"}`}) {
			t.Errorf("%s: plan = %q; want the message to the current reviewer", name, got)
		}
		asked := slices.ContainsFunc(batches, func(batch []string) bool { return slices.Contains(batch, "pick:send:session-old") })
		if asked != tc.offered {
			t.Errorf("%s: the replaced reviewer was offered: %t; want %t", name, asked, tc.offered)
		}
	}
}

// Past maxNeedQuestions questions of what waits for what, the bar asks none of them: every comment
// and message waits for every change row and for each comment or message before it.
func TestPastTheQuestionLimitEachItemWaitsForEveryRow(t *testing.T) {
	t.Parallel()
	var issues []Issue
	var keys, items []string
	yes := []string{"op:priority", "only:priority", "op:comment", "only:comment"}
	choices := map[string]string{}
	for n := 1; n <= 12; n++ {
		key := fmt.Sprintf("DEMO-%d", n)
		issues, keys = append(issues, demo(key, nil)), append(keys, key)
		yes = append(yes, "pick:comment:"+key)
		choices["priority:"+key] = "1"
		items = append(items, `{"id":"comment:`+key+`","body":"This is P1 now."}`)
	}
	var batches [][]string
	source := recording{scripted{issues: board(issues...), yes: yesTo(yes...), choices: choices,
		bodies: `{"items":[` + strings.Join(items, ",") + `]}`}, &batches}
	got := changes(t, source, Request{Words: "make " + strings.Join(keys, ", ") + " P1 and comment on each that it is P1 now", Project: "DEMO"})
	if len(got) != 24 {
		t.Fatalf("plan = %q; want 12 priority changes and 12 comments", got)
	}
	for at := range 12 {
		var waits []string
		for row := range 12 + at {
			waits = append(waits, strconv.Itoa(row))
		}
		if want := "needs [" + strings.Join(waits, ",") + "]"; !strings.HasSuffix(got[12+at], want) {
			t.Errorf("comment %d is %q; want it to wait for every row before it: %s", at+1, got[12+at], want)
		}
	}
	for _, batch := range batches {
		if slices.ContainsFunc(batch, func(id string) bool { return strings.HasPrefix(id, "needs:") || strings.HasPrefix(id, "after:") }) {
			t.Errorf("a decision asked what waits for what past the limit: %q", batch)
		}
	}
}

// A comment is weighed only against the rows and left-out parts it may speak of, so nine issues that
// each get a comment, the first one closed, stay under the question limit and keep eight comments.
// Past the limit an item waits for every row and item before it, and is left out only when a
// judgment of its own says that it speaks of what is left out.
func TestEachCommentIsWeighedAgainstWhatItMaySpeakOf(t *testing.T) {
	t.Parallel()
	closed := func(i *Issue) { i.Status = "done" }
	for name, tc := range map[string]struct {
		count   int
		follows []string
		judged  bool
		line    string
	}{
		"nine issues, the first one closed": {9, nil, true,
			"Left out: the comment on DEMO-1, since its words speak of what is left out: DEMO-1 is closed, so its priority cannot change"},
		"twelve issues, past the limit": {12, nil, false,
			"Left out: the comment on DEMO-1, since its words speak of a part of your request that is left out"},
		"twelve issues, one comment that speaks of the comment left out": {12, []string{"comment:DEMO-5"}, false,
			"Left out: the comment on DEMO-1, since its words speak of a part of your request that is left out"},
	} {
		var issues []Issue
		var keys, items []string
		yes := []string{"op:priority", "only:priority", "op:comment", "only:comment", "gone:comment:DEMO-1:L1", "gone:comment:DEMO-1"}
		choices := map[string]string{}
		for n := 1; n <= tc.count; n++ {
			key := fmt.Sprintf("DEMO-%d", n)
			if n == 1 {
				issues = append(issues, demo(key, closed))
			} else {
				issues = append(issues, demo(key, nil))
			}
			keys = append(keys, key)
			yes = append(yes, "pick:comment:"+key)
			choices["priority:"+key] = "1"
			items = append(items, `{"id":"comment:`+key+`","body":"This is P1 now."}`)
		}
		for _, id := range tc.follows {
			yes = append(yes, "follows:"+id)
		}
		var notes []string
		var batches [][]string
		source := recording{scripted{issues: board(issues...), yes: yesTo(yes...), choices: choices, notes: &notes,
			bodies: `{"items":[` + strings.Join(items, ",") + `]}`}, &batches}
		got := changes(t, source, Request{Words: "make " + strings.Join(keys, ", ") + " P1 and comment on each that it is P1 now", Project: "DEMO"})
		fields := tc.count - 1
		if want := fields - len(tc.follows); len(got) != fields+want {
			t.Fatalf("%s: plan = %q; want %d priority changes and %d comments", name, got, fields, want)
		}
		comments := got[fields:]
		if !slices.Contains(notes, tc.line) {
			t.Errorf("%s: notes = %q; want the line %q", name, notes, tc.line)
		}
		for _, id := range tc.follows {
			line := "Left out: the " + strings.Replace(id, "comment:", "comment on ", 1) + ", since its words speak of the comment on DEMO-1, which is left out"
			if !slices.Contains(notes, line) {
				t.Errorf("%s: notes = %q; want the line %q", name, notes, line)
			}
		}
		if dropped := slices.DeleteFunc(slices.Clone(notes), func(note string) bool { return !strings.HasPrefix(note, "Left out: the comment on") }); len(dropped) != 1+len(tc.follows) {
			t.Errorf("%s: lines %q; want no other comment left out", name, dropped)
		}
		asked := 0
		for _, batch := range batches {
			for _, id := range batch {
				if strings.HasPrefix(id, "needs:") || strings.HasPrefix(id, "after:") || strings.HasPrefix(id, "gone:") {
					asked++
				}
				if strings.HasPrefix(id, "needs:comment:DEMO-3:") {
					t.Errorf("%s: asked %s; want the comment on DEMO-3 weighed only against what it may speak of", name, id)
				}
			}
		}
		if tc.judged {
			if asked == 0 || asked > maxNeedQuestions {
				t.Errorf("%s: %d questions of what waits for what; want some, and at most %d", name, asked, maxNeedQuestions)
			}
			for at, row := range comments {
				if want := fmt.Sprintf("needs [%d]", at); !strings.HasSuffix(row, want) {
					t.Errorf("%s: comment %q; want it to wait only for the priority change of its own issue: %s", name, row, want)
				}
			}
			continue
		}
		for at, row := range comments {
			var waits []string
			for before := range fields + at {
				waits = append(waits, strconv.Itoa(before))
			}
			if want := "needs [" + strings.Join(waits, ",") + "]"; !strings.HasSuffix(row, want) {
				t.Errorf("%s: comment %q; want it to wait for every row before it: %s", name, row, want)
			}
		}
	}
}

// Where comments wait for each other in a ring, only the ring is cut: the comment on DEMO-1 waits for
// the one on DEMO-2, and DEMO-2 and DEMO-3 wait for each other, so DEMO-2 goes first and DEMO-1 still
// waits for it. When the comment on DEMO-3 is left out, the comments that speak of it, at once or
// through another, are left out too, wherever the ring was cut.
func TestARingOfWaitsIsCutOnlyInsideTheRing(t *testing.T) {
	t.Parallel()
	within(t, 5*time.Second, func() { ringOfWaits(t) })
}

func ringOfWaits(t *testing.T) {
	closed := func(i *Issue) { i.Status = "done" }
	yes := []string{"op:comment", "only:comment", "pick:comment:DEMO-1", "pick:comment:DEMO-2", "pick:comment:DEMO-3",
		"after:comment:DEMO-1:comment:DEMO-2", "after:comment:DEMO-2:comment:DEMO-3", "after:comment:DEMO-3:comment:DEMO-2"}
	bodies := `{"items":[{"id":"comment:DEMO-1","body":"See DEMO-2."},{"id":"comment:DEMO-2","body":"This goes with DEMO-3."},{"id":"comment:DEMO-3","body":"This goes with DEMO-2."}]}`
	got := changes(t, scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", nil)), yes: yesTo(yes...), bodies: bodies},
		Request{Words: "comment on DEMO-1, DEMO-2 and DEMO-3 that they go together", Project: "DEMO"})
	want := []string{`dispatch_comment {"body":"This goes with DEMO-3.","issue":"DEMO-2"}`,
		`dispatch_comment {"body":"See DEMO-2.","issue":"DEMO-1"} needs [0]`,
		`dispatch_comment {"body":"This goes with DEMO-2.","issue":"DEMO-3"} needs [0]`}
	if !slices.Equal(got, want) {
		t.Errorf("a ring beside a comment outside it: plan = %q; want %q", got, want)
	}
	var notes []string
	source := scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", closed)), notes: &notes, bodies: bodies,
		yes: yesTo(append(yes, "op:priority", "only:priority", "gone:comment:DEMO-3:L1")...), choices: map[string]string{"priority:DEMO-3": "1"}}
	got = changes(t, source, Request{Words: "make DEMO-3 P1 and comment on DEMO-1, DEMO-2 and DEMO-3 that they go together", Project: "DEMO"})
	if want := "DEMO-3 is closed, so its priority cannot change. Should I reopen it first?"; !slices.Equal(got, []string{want}) {
		t.Errorf("the comment on DEMO-3 left out: plan = %q; want %q", got, want)
	}
	for _, line := range []string{
		"Left out: the comment on DEMO-3, since its words speak of what is left out: DEMO-3 is closed, so its priority cannot change",
		"Left out: the comment on DEMO-2, since its words speak of the comment on DEMO-3, which is left out",
		"Left out: the comment on DEMO-1, since its words speak of the comment on DEMO-2, which is left out",
	} {
		if !slices.Contains(notes, line) {
			t.Errorf("the comment on DEMO-3 left out: notes = %q; want the line %q", notes, line)
		}
	}
}

// Past one batch of agents, a request for a reviewer and an implementer gets both, even when the
// narrowed list holds only the implementers; when the bar finds no second agent, a line says so; and
// a request for one agent does not weigh the others.
func TestARequestForTwoAgentsGetsBothPastOneBatch(t *testing.T) {
	t.Parallel()
	roster := func(reviewers, implementers int) map[string][]Agent {
		var agents []Agent
		for n := 1; n <= reviewers; n++ {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-rev-%02d", n), Title: fmt.Sprintf("Reviewer %d", n), Role: "reviewer", State: "live"})
		}
		for n := 1; n <= implementers; n++ {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-impl-%02d", n), Title: fmt.Sprintf("Implementer %d", n), Role: "implementer", State: "live"})
		}
		return map[string][]Agent{"": agents}
	}
	both := "tell the reviewer and the implementer that the build is green"
	implementer := `dispatch_send_to_agent {"body":"The build is green.","delivery":"aside","session":"session-impl-04"}`
	// The same words to two agents that work on no issue are one row, a broadcast.
	pair := `dispatch_send_to_agent {"body":"The build is green.","delivery":"aside","sessions":["session-impl-04","session-rev-07"]}`
	for name, tc := range map[string]struct {
		agents  map[string][]Agent
		words   string
		yes     []string
		want    []string
		line    string
		weighed bool
	}{
		"50 agents":                {roster(30, 20), both, []string{"pick:send:session-rev-07", "another"}, []string{pair}, "", true},
		"35 agents":                {roster(21, 14), both, []string{"pick:send:session-rev-07"}, []string{pair}, "", true},
		"50 agents, no second one": {roster(30, 20), both, []string{"another"}, []string{implementer}, "Left out: a message to another agent beside Implementer 4, since I found no such agent", true},
		"50 agents, one asked for": {roster(30, 20), "tell the implementer that the build is green", nil, []string{implementer}, "", false},
	} {
		var notes []string
		var batches [][]string
		yes := append([]string{"op:send", "pick:send:session-impl-04"}, tc.yes...)
		source := recording{scripted{issues: board(demo("DEMO-3", nil)), agents: tc.agents, notes: &notes, yes: yesTo(yes...),
			choices: map[string]string{"val:send:session-rev-07:delivery": "aside", "val:send:session-impl-04:delivery": "aside"},
			bodies:  `{"items":[{"id":"send:session-rev-07","body":"The build is green."},{"id":"send:session-impl-04","body":"The build is green."}]}`}, &batches}
		if got := calls(t, source, Request{Words: tc.words, Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		if tc.line != "" && !slices.Contains(notes, tc.line) {
			t.Errorf("%s: notes = %q; want the line %q", name, notes, tc.line)
		}
		if tc.line == "" && noted(notes, "Left out:") {
			t.Errorf("%s: notes = %q; want no line that leaves something out", name, notes)
		}
		weighed := slices.ContainsFunc(batches, func(batch []string) bool { return slices.Contains(batch, "pick:send:session-rev-07") })
		if weighed != tc.weighed {
			t.Errorf("%s: the reviewers were weighed: %t; want %t", name, weighed, tc.weighed)
		}
	}
}

// A restricted member's comment is a comment on an issue, so the rule that a message reaches an
// agent only on an issue never touches it.
func TestARestrictedMembersCommentIsPlanned(t *testing.T) {
	t.Parallel()
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	var notes []string
	source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": {triage}}, notes: &notes,
		yes:    yesTo("op:comment", "only:comment", "pick:comment:DEMO-6"),
		bodies: `{"items":[{"id":"comment:DEMO-6","body":"The schedule slipped."}]}`}
	want := []string{`dispatch_comment {"body":"The schedule slipped.","issue":"DEMO-6"}`}
	got := calls(t, source, Request{Words: "comment on DEMO-6 that the schedule slipped", Project: "DEMO", Restricted: true})
	if !slices.Equal(got, want) {
		t.Errorf("plan = %q; want %q; notes = %q", got, want, notes)
	}
}

// A restricted member sends a message to an agent only on an issue. When the bar can find no issue
// for the message, it leaves out that message alone, with a line, and keeps the rest of the plan;
// for everyone else the message is planned with no issue.
func TestAMessageWithNoIssueIsLeftOutAloneForARestrictedMember(t *testing.T) {
	t.Parallel()
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	for name, tc := range map[string]struct {
		restricted bool
		want       []string
		line       bool
	}{
		"a restricted member": {true, []string{`dispatch_issue_update {"issue":"DEMO-6","priority":1}`}, true},
		"a full member": {false, []string{`dispatch_issue_update {"issue":"DEMO-6","priority":1}`,
			`dispatch_send_to_agent {"body":"DEMO-6 is P1 now.","delivery":"aside","session":"session-triage-01"}`}, false},
	} {
		var notes []string
		source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": {triage}}, notes: &notes,
			yes:     yesTo("op:priority", "only:priority", "op:send", "pick:send:session-triage-01"),
			choices: map[string]string{"priority:DEMO-6": "1", "val:send:session-triage-01:delivery": "aside"},
			bodies:  `{"items":[{"id":"send:session-triage-01","body":"DEMO-6 is P1 now."}]}`}
		got := calls(t, source, Request{Words: "make DEMO-6 P1 and tell the triage agent", Project: "DEMO", Restricted: tc.restricted})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		line := "Left out: the message to Triage agent, since I could not tell which issue it goes on, and you send a message to an agent only on an issue"
		if slices.Contains(notes, line) != tc.line {
			t.Errorf("%s: notes = %q; want the line %q: %t", name, notes, line, tc.line)
		}
	}
}

// The same words to several agents that work on no issue are one row: a broadcast. Words on an
// issue stay one row for each agent, since each is posted on that issue.
func TestTheSameWordsToSeveralAgentsAreOneBroadcastRow(t *testing.T) {
	t.Parallel()
	const body = "The deploy is frozen until monday."
	bodies := `{"items":[{"id":"send:ses-ops-a","body":"` + body + `"},{"id":"send:ses-ops-b","body":"` + body + `"}]}`
	for name, tc := range map[string]struct {
		issues []string
		yes    []string
		ways   map[string]string
		want   []string
	}{
		"agents on no issue": {nil, nil, nil, []string{
			`dispatch_send_to_agent {"body":"` + body + `","delivery":"aside","sessions":["ses-ops-a","ses-ops-b"]}`}},
		// One send carries one delivery, so words the person asked to reach one agent as a BTW and
		// another as a steer stay two rows: a BTW never reaches an agent as a steer.
		"one agent is steered": {nil, nil, map[string]string{"val:send:ses-ops-a:delivery": "btw", "val:send:ses-ops-b:delivery": "steer"}, []string{
			`dispatch_send_to_agent {"body":"` + body + `","delivery":"btw","session":"ses-ops-a"}`,
			`dispatch_send_to_agent {"body":"` + body + `","delivery":"steer","session":"ses-ops-b"}`}},
		"agents on an issue": {[]string{"DEMO-6"}, []string{"on:send:ses-ops-a:DEMO-6", "on:send:ses-ops-b:DEMO-6"}, nil, []string{
			`dispatch_send_to_agent {"body":"` + body + `","delivery":"aside","issue":"DEMO-6","session":"ses-ops-a"}`,
			`dispatch_send_to_agent {"body":"` + body + `","delivery":"aside","issue":"DEMO-6","session":"ses-ops-b"}`}},
	} {
		var notes []string
		ways := map[string]string{"val:send:ses-ops-a:delivery": "aside", "val:send:ses-ops-b:delivery": "aside"}
		maps.Copy(ways, tc.ways)
		agents := []Agent{
			{ID: "ses-ops-a", Title: "Deploy watcher", Role: "deploy", State: "live", Issues: tc.issues},
			{ID: "ses-ops-b", Title: "Release runner", Role: "release", State: "live", Issues: tc.issues},
		}
		source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": agents}, notes: &notes, bodies: bodies,
			yes:     yesTo(append([]string{"op:send", "only:send", "pick:send:ses-ops-a", "pick:send:ses-ops-b"}, tc.yes...)...),
			choices: ways}
		got := calls(t, source, Request{Words: "tell the deploy watcher and the release runner on DEMO-6 that the deploy is frozen", Project: "DEMO"})
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		line := "Planned one message to 2 agents at once"
		if slices.Contains(notes, line) != (len(tc.want) == 1) {
			t.Errorf("%s: notes = %q; want the line %q: %t", name, notes, line, len(tc.want) == 1)
		}
	}
}

// Several messages that go out as one broadcast share one row, so a message of the group can no
// longer wait for another of the same group, and the rows after the group move up with it.
func TestABroadcastRowWaitsForNoMemberOfItself(t *testing.T) {
	t.Parallel()
	const body = "The deploy is frozen until monday."
	agents := []Agent{
		{ID: "ses-ops-a", Title: "Deploy watcher", Role: "deploy", State: "live"},
		{ID: "ses-ops-b", Title: "Release runner", Role: "release", State: "live"},
	}
	source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": agents},
		yes: yesTo("op:priority", "only:priority", "op:send", "pick:send:ses-ops-a", "pick:send:ses-ops-b",
			"after:send:ses-ops-b:send:ses-ops-a", "needs:send:ses-ops-a:DEMO-6", "needs:send:ses-ops-b:DEMO-6"),
		choices: map[string]string{"priority:DEMO-6": "1",
			"val:send:ses-ops-a:delivery": "aside", "val:send:ses-ops-b:delivery": "aside"},
		bodies: `{"items":[{"id":"send:ses-ops-a","body":"` + body + `"},{"id":"send:ses-ops-b","body":"` + body + `"}]}`}
	outcome, err := Plan(t.Context(), source, Request{
		Words: "make DEMO-6 P1 and tell the deploy watcher and the release runner that the deploy is frozen", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		t.Fatalf("the bar asked %q; want a plan", outcome.Question)
	}
	for at, change := range outcome.Proposal.Changes {
		if slices.Contains(change.Needs, at) {
			t.Errorf("row %d waits for itself: %v", at, change.Needs)
		}
		for _, need := range change.Needs {
			if need < 0 || need >= len(outcome.Proposal.Changes) {
				t.Errorf("row %d waits for row %d, which the plan does not have", at, need)
			}
		}
	}
}

// Past the limit on the questions that weigh the items against each other, each item waits for
// every item before it. Those items still go out as one broadcast, which waits for none of them.
func TestManyAgentsPastTheQuestionLimitAreStillOneBroadcastRow(t *testing.T) {
	t.Parallel()
	const body = "The deploy is frozen until monday."
	var agents []Agent
	var items []string
	picks := []string{"op:send"}
	ways := map[string]string{}
	for n := 1; n <= 12; n++ {
		id := fmt.Sprintf("ses-ops-%02d", n)
		agents = append(agents, Agent{ID: id, Title: fmt.Sprintf("Deploy watcher %d", n), Role: "deploy", State: "live"})
		items = append(items, fmt.Sprintf(`{"id":"send:%s","body":"%s"}`, id, body))
		picks = append(picks, "pick:send:"+id)
		ways["val:send:"+id+":delivery"] = "aside"
	}
	source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": agents},
		yes: yesTo(picks...), choices: ways, bodies: `{"items":[` + strings.Join(items, ",") + `]}`}
	outcome, err := Plan(t.Context(), source, Request{Words: "tell every deploy watcher that the deploy is frozen", Project: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Proposal == nil {
		t.Fatalf("the bar asked %q; want a plan", outcome.Question)
	}
	if len(outcome.Proposal.Changes) != 1 {
		t.Fatalf("the plan has %d rows; want one broadcast row", len(outcome.Proposal.Changes))
	}
	if needs := outcome.Proposal.Changes[0].Needs; len(needs) != 0 {
		t.Errorf("the only row waits for %v; there is nothing before it", needs)
	}
}

// A line that says the bar found nothing to comment on, or no agent to message, names nothing the
// plan would have done, so a comment beside it is not held back for speaking of it.
func TestACommentStaysBesideALineThatFoundNoAgent(t *testing.T) {
	t.Parallel()
	var notes []string
	source := scripted{issues: board(demo("DEMO-3", nil)), agents: map[string][]Agent{"": {}}, notes: &notes,
		yes:    yesTo("op:comment", "only:comment", "pick:comment:DEMO-3", "op:send"),
		scores: map[string]float64{"gone:comment:DEMO-3:L1": 1},
		bodies: `{"items":[{"id":"comment:DEMO-3","body":"The back-links ship friday."}]}`}
	want := []string{`dispatch_comment {"body":"The back-links ship friday.","issue":"DEMO-3"}`}
	got := calls(t, source, Request{Words: "comment on DEMO-3 that the back-links ship friday and tell bob about it", Project: "DEMO"})
	if !slices.Equal(got, want) {
		t.Errorf("plan = %q; want %q; notes = %q", got, want, notes)
	}
}

// A request that names a role reaches the agent that holds it. An agent that only works on the
// issue is not that one, so the bar says it found no such agent instead of messaging another; a
// deployment that calls its on-call agent something else is read by the judgment, not by the word.
func TestAMessageForARoleNobodyHoldsIsLeftOutWithALine(t *testing.T) {
	t.Parallel()
	worker := Agent{ID: "ses-board-01", Title: "Board worker", Role: "board", State: "live", Issues: []string{"DEMO-6"}}
	for name, tc := range map[string]struct {
		is   bool
		want []string
		line bool
	}{
		"the agent is not the architect": {false, []string{"I found nothing to change on DEMO-6. What should be different?"}, true},
		"the deployment calls it that":   {true, []string{`dispatch_send_to_agent {"body":"The schedule slipped.","delivery":"aside","issue":"DEMO-6","session":"ses-board-01"}`}, false},
	} {
		var notes []string
		picks := []string{"op:send", "pick:send:ses-board-01", "on:send:ses-board-01:DEMO-6"}
		if tc.is {
			picks = append(picks, "role:send:ses-board-01")
		}
		source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": {worker}}, notes: &notes,
			yes: yesTo(picks...), choices: map[string]string{"val:send:ses-board-01:delivery": "aside"},
			bodies: `{"items":[{"id":"send:ses-board-01","body":"The schedule slipped."}]}`}
		got := calls(t, source, Request{Words: "tell the architect of DEMO-6 that the schedule slipped", Project: "DEMO"})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		line := "Left out: the message to Board worker, since I found no agent that is the architect"
		if slices.Contains(notes, line) != tc.line {
			t.Errorf("%s: notes = %q; want the line %q: %t", name, notes, line, tc.line)
		}
	}
}

// When the search of the issues could not look everywhere, the bar says so and never tells the
// person that no issue fits as though it had read them all.
func TestAnIncompleteSearchIsSaidAndNeverReadsAsNoSuchIssue(t *testing.T) {
	t.Parallel()
	var many []Issue
	for number := 1; number <= 60; number++ {
		many = append(many, demo(fmt.Sprintf("DEMO-%d", number), nil))
	}
	for name, incomplete := range map[string]bool{"the search could look everywhere": false, "the search could not look everywhere": true} {
		var notes []string
		source := scripted{issues: board(many...), total: len(many), notes: &notes, searchIncomplete: incomplete,
			yes: yesTo("op:priority")}
		got := calls(t, source, Request{Words: "make the ferry ramp issue P1", Project: "DEMO"})
		step := strings.Join(notes, "\n")
		if strings.Contains(step, "could not look everywhere") != incomplete {
			t.Errorf("%s: the step lines say %q; want them to say \"could not look everywhere\": %t", name, step, incomplete)
		}
		asked := strings.Join(got, "\n")
		if strings.Contains(asked, "could not look everywhere") != incomplete {
			t.Errorf("%s: the bar asked %q; want the question to say \"could not look everywhere\": %t", name, asked, incomplete)
		}
	}
}

// A restricted member's message is left out whenever the bar can name no issue for it: when the
// agent works on none, so that the plan asks no question at all, and when it works on issues but
// none of them is the one the request means.
func TestAMessageToAnAgentWithNoIssueIsLeftOutWithNoQuestionAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		issues []string
		words  string
		asks   string
	}{
		"the agent works on no issue": {nil, "tell the triage agent that the export is frozen", "Which issue do you mean?"},
		"no issue of the agent is meant": {[]string{"DEMO-6", "DEMO-7"}, "tell the triage agent that the export is frozen, as DEMO-6 and DEMO-7 say",
			"I found nothing to change on DEMO-6 and DEMO-7. What should be different?"},
	} {
		triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live", Issues: tc.issues}
		var notes []string
		source := scripted{issues: board(demo("DEMO-6", nil), demo("DEMO-7", nil)), agents: map[string][]Agent{"": {triage}}, notes: &notes,
			yes:     yesTo("op:send", "only:send", "pick:send:session-triage-01"),
			choices: map[string]string{"val:send:session-triage-01:delivery": "aside"},
			bodies:  `{"items":[{"id":"send:session-triage-01","body":"The export is frozen."}]}`}
		want := []string{tc.asks}
		if got := calls(t, source, Request{Words: tc.words, Project: "DEMO", Restricted: true}); !slices.Equal(got, want) {
			t.Errorf("%s: plan = %q; want %q, since the member may message an agent only on an issue", name, got, want)
		}
		line := "Left out: the message to Triage agent, since I could not tell which issue it goes on, and you send a message to an agent only on an issue"
		if !slices.Contains(notes, line) {
			t.Errorf("%s: notes = %q; want the line %q", name, notes, line)
		}
	}
}

// Words the request directs at somebody are never dropped in silence: when the message question
// says no but the request still tells somebody something, the bar looks for the agent all the same,
// and says when it finds none.
func TestWordsForSomebodyAreNeverDroppedInSilence(t *testing.T) {
	t.Parallel()
	reviewer := Agent{ID: "session-review-12", Title: "Reviewer of DEMO-12", Role: "reviewer", Issues: []string{"DEMO-12"}}
	bodies := `{"items":[{"id":"comment:DEMO-12","body":"The export is frozen."},{"id":"send:session-review-12","body":"Please stop reviewing this for now."}]}`
	for name, tc := range map[string]struct {
		agents map[string][]Agent
		told   float64
		yes    []string
		want   []string
		line   string
	}{
		"the message question says no, the told question yes": {map[string][]Agent{"DEMO-12": {reviewer}}, 1,
			[]string{"pick:comment:DEMO-12", "pick:send:session-review-12", "on:send:session-review-12:DEMO-12"},
			[]string{`dispatch_comment {"body":"The export is frozen.","issue":"DEMO-12"}`,
				`dispatch_send_to_agent {"body":"Please stop reviewing this for now.","delivery":"aside","issue":"DEMO-12","session":"session-review-12"}`}, ""},
		"no agent for those words": {nil, 1, []string{"pick:comment:DEMO-12"},
			[]string{`dispatch_comment {"body":"The export is frozen.","issue":"DEMO-12"}`}, "Left out: I found no agent to message"},
		"nobody is told": {map[string][]Agent{"DEMO-12": {reviewer}}, 0.1, []string{"pick:comment:DEMO-12"},
			[]string{`dispatch_comment {"body":"The export is frozen.","issue":"DEMO-12"}`}, ""},
	} {
		var notes []string
		source := scripted{issues: board(demo("DEMO-12", nil)), agents: tc.agents, notes: &notes, bodies: bodies,
			yes:     yesTo(append([]string{"op:comment", "only:comment"}, tc.yes...)...),
			scores:  map[string]float64{"told": tc.told},
			choices: map[string]string{"val:send:session-review-12:delivery": "aside"}}
		if got := calls(t, source, Request{Words: "comment on DEMO-12 that the export is frozen and tell its reviewer to stop", Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		if tc.line != "" && !slices.Contains(notes, tc.line) {
			t.Errorf("%s: notes = %q; want the line %q", name, notes, tc.line)
		}
		if tc.line == "" && noted(notes, "Left out: I found no agent") {
			t.Errorf("%s: notes = %q; want no line about a missing agent", name, notes)
		}
	}
}

// A comment or message whose words the request does not hold, because somebody would have to look
// them up first, is left out with a line that says so, or asked about when it is all that was
// asked for. The bar never turns the request into a question to the agent and never invents the
// facts.
func TestWordsThatMustBeLookedUpAreLeftOutWithALine(t *testing.T) {
	t.Parallel()
	triage := Agent{ID: "session-triage-01", Title: "Triage agent", Role: "triage", State: "live"}
	message := `dispatch_send_to_agent {"body":"These are in triage.","delivery":"aside","session":"session-triage-01"}`
	for name, tc := range map[string]struct {
		lookup  float64
		changes bool
		want    []string
		line    string
	}{
		"a message that must be looked up, on its own": {1, false,
			[]string{"I would have to look that up first, and I cannot look things up yet. What should the message to Triage agent say?"}, ""},
		"a clear judgment": {0.8, false,
			[]string{"I would have to look that up first, and I cannot look things up yet. What should the message to Triage agent say?"}, ""},
		// Words are left out only on a clear judgment: an unsure one left out messages whose words
		// the request gave, which is worse than sending them.
		"an unsure judgment": {0.4, false, []string{message}, ""},
		"beside another change": {1, true, []string{`dispatch_issue_update {"issue":"DEMO-6","priority":1}`},
			"Left out: the message to Triage agent, since I would have to look up what it says first; ask me that, then I can post it"},
		"words the request holds": {0.1, false, []string{message}, ""},
	} {
		var notes []string
		yes := []string{"op:send", "pick:send:session-triage-01"}
		words := "tell the triage agent which DEMO issues are still in triage"
		choices := map[string]string{"val:send:session-triage-01:delivery": "aside"}
		if tc.changes {
			yes = append(yes, "op:priority", "only:priority")
			words, choices["priority:DEMO-6"] = "make DEMO-6 P1 and "+words, "1"
		}
		source := scripted{issues: board(demo("DEMO-6", nil)), agents: map[string][]Agent{"": {triage}}, notes: &notes,
			yes: yesTo(yes...), choices: choices, scores: map[string]float64{"lookup:send:session-triage-01": tc.lookup},
			bodies: `{"items":[{"id":"send:session-triage-01","body":"These are in triage."}]}`}
		if got := changes(t, source, Request{Words: words, Project: "DEMO"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: plan = %q; want %q", name, got, tc.want)
		}
		if tc.line != "" && !slices.Contains(notes, tc.line) {
			t.Errorf("%s: notes = %q; want the line %q", name, notes, tc.line)
		}
	}
}
