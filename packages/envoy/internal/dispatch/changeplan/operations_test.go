package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	createIssue  = "POST /api/v2/issues"
	changeIssue  = "PATCH /api/v2/issues/{key}"
	readIssue    = "GET /api/v2/issues/{key}"
	resolveAsk   = "PUT /api/v2/asks/{id}/state state=resolved"
	retractAsk   = "PUT /api/v2/asks/{id}/state state=retracted"
	messageAgent = "POST /api/v2/agents/{session_id}/messages"
	stopTurn     = "POST /api/v2/agents/{session_id}/interrupts"
)

func testCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: createIssue, Method: "POST", Pattern: "/api/v2/issues", Group: "issues", Description: "Create an issue, a bearer naming its session in actor. It answers 201."},
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue (its title or status), a bearer naming its session in actor."},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: resolveAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Move an ask to a state.", Picks: map[string]any{"state": "resolved"}},
		{Name: retractAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Move an ask to a state.", Picks: map[string]any{"state": "retracted"}},
		{Name: messageAgent, Method: "POST", Pattern: "/api/v2/agents/{session_id}/messages", Group: "agents", Description: "Send an issue-less targeted message to a session."},
		{Name: stopTurn, Method: "POST", Pattern: "/api/v2/agents/{session_id}/interrupts", Group: "agents", Description: "Interrupt the turn a session is running now."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

type asked struct {
	state     json.RawMessage
	questions map[string]agentloop.Question
}

type judged struct {
	scripted
	answer func(call int, id string) agentloop.Decision
	asked  *[]asked
}

func (j judged) Decide(_ context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*j.asked = append(*j.asked, asked{state: state, questions: questions})
	found := map[string]agentloop.Decision{}
	for id := range questions {
		found[id] = j.answer(len(*j.asked), id)
	}
	return found, nil
}

func picked(choice string, likelihood float64) agentloop.Decision {
	return agentloop.Decision{Type: "choice", Choice: choice, Probabilities: map[string]float64{choice: likelihood}}
}

func yes() agentloop.Decision { return agentloop.Decision{Type: "noul", Noul: 0.9} }

func no() agentloop.Decision { return agentloop.Decision{Type: "noul", Noul: 0.1} }

func offered(t *testing.T, question agentloop.Question) []string {
	t.Helper()
	var options map[string]string
	if err := json.Unmarshal(question.Criteria, &options); err != nil {
		t.Fatalf("a choice offers no options: %v", err)
	}
	return slices.Sorted(maps.Keys(options))
}

func same(got []string, want ...string) bool {
	return slices.Equal(got, slices.Sorted(slices.Values(want)))
}

func choose(t *testing.T, answer func(call int, id string) agentloop.Decision, request Request) ([]string, []asked, error) {
	t.Helper()
	chosen, calls, err := chooseWhole(t, answer, request)
	return chosen.Operations, calls, err
}

func chooseWhole(t *testing.T, answer func(call int, id string) agentloop.Decision, request Request) (Choice, []asked, error) {
	t.Helper()
	var calls []asked
	chosen, err := ChooseOperations(t.Context(), judged{answer: answer, asked: &calls}, request, testCatalogue(t))
	return chosen, calls, err
}

func firstThen(group string, route agentloop.Decision) func(int, string) agentloop.Decision {
	return func(call int, id string) agentloop.Decision {
		switch {
		case call == 1 && id == "group":
			return picked(group, 0.9)
		case call == 1 && id == "instructs":
			return yes()
		case call == 1 && id == "count":
			return picked("1", 0.9)
		case call == 1:
			return no()
		case id == "route":
			return route
		}
		return picked(noRoute, 0.9)
	}
}

func TestAChangeChoosesItsRouteFromTheWritesOfItsGroup(t *testing.T) {
	t.Parallel()
	chosen, calls, err := choose(t, firstThen("issues", picked(changeIssue, 0.8)), Request{Words: "set DEMO-1 to done"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue}) {
		t.Fatalf("chosen = %v, %v; want the issue change", chosen, err)
	}
	if len(calls) != 2 {
		t.Fatalf("%d calls; want the group, then the route", len(calls))
	}
	first := calls[0].questions
	if got := offered(t, first["group"]); !same(got, "agents", "asks", "issues", noWrite) {
		t.Errorf("the group choice offers %v; want every group with a write and the explicit no-write answer", got)
	}
	for _, id := range []string{"instructs", "several", "rule:agent", "rule:suggest", "rule:feedback"} {
		if first[id].Type != "noul" {
			t.Errorf("the first call does not ask %s beside the group", id)
		}
	}
	if !strings.Contains(first["several"].Instructions, "one write and a question that the assistant answers") {
		t.Errorf("the several question counts every question as no second write: %q", first["several"].Instructions)
	}
	if got := offered(t, calls[1].questions["route"]); !same(got, createIssue, changeIssue, noRoute) {
		t.Errorf("the route choice offers %v; want the group's writes and the explicit none, and never a read", got)
	}
	if _, asked := calls[1].questions["next"]; asked {
		t.Error("the next write was asked although the words ask for one write")
	}
}

func TestWordsThatAskNoWriteChooseNoOperation(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(int, string) agentloop.Decision{
		"the group says no write": firstThen(noWrite, picked(changeIssue, 0.9)),
		"the words tell nothing": func(call int, id string) agentloop.Decision {
			if id == "instructs" {
				return no()
			}
			return firstThen("issues", picked(changeIssue, 0.9))(call, id)
		},
		"the route is none":          firstThen("issues", picked(noRoute, 0.9)),
		"the route is under 0.4":     firstThen("issues", picked(changeIssue, 0.39)),
		"the route has no certainty": firstThen("issues", agentloop.Decision{Choice: changeIssue}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chosen, _, err := choose(t, answer, Request{Words: "the export spec"})
			if err != nil || len(chosen) != 0 {
				t.Fatalf("chosen = %v, %v; want no operation", chosen, err)
			}
		})
	}
	chosen, _, err := choose(t, firstThen("issues", picked(changeIssue, 0.4)), Request{Words: "close it"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue}) {
		t.Fatalf("a route chosen at exactly 0.4 gave %v, %v; want it", chosen, err)
	}
}

func TestTwoWritesChooseTwoOperationsTheSecondAfterTheFirst(t *testing.T) {
	t.Parallel()
	answer := func(call int, id string) agentloop.Decision {
		switch {
		case call == 1 && id == "several":
			return yes()
		case call == 2 && id == "next":
			return picked("asks", 0.8)
		case call == 3 && id == "route":
			return picked(resolveAsk, 0.7)
		}
		return firstThen("issues", picked(changeIssue, 0.8))(call, id)
	}
	chosen, calls, err := choose(t, answer, Request{Words: "close DEMO-1 and resolve its ask"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, resolveAsk}) {
		t.Fatalf("chosen = %v, %v; want the change, then the ask's resolution", chosen, err)
	}
	if len(calls) != 3 {
		t.Fatalf("%d calls; want the group, the route with the next group, then the next route", len(calls))
	}
	if got := offered(t, calls[1].questions["next"]); !same(got, "agents", "asks", "issues", noRoute) {
		t.Errorf("the next group offers %v; want every group with a write and an explicit none", got)
	}
	third := calls[2].questions["route"]
	if got := offered(t, third); !same(got, resolveAsk, retractAsk, noRoute) {
		t.Errorf("the next route offers %v; want the next group's writes and none", got)
	}
	if !strings.Contains(third.Instructions, "Change an issue, a bearer") {
		t.Errorf("the next route does not name the write chosen first: %q", third.Instructions)
	}
	answer = func(call int, id string) agentloop.Decision {
		switch {
		case call == 1 && id == "several":
			return yes()
		case call == 2 && id == "next":
			return picked("issues", 0.8)
		case call == 3 && id == "route":
			return picked(createIssue, 0.7)
		}
		return firstThen("issues", picked(changeIssue, 0.8))(call, id)
	}
	chosen, calls, err = choose(t, answer, Request{Words: "close DEMO-1 and file its follow-up"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, createIssue}) {
		t.Fatalf("two writes of one group gave %v, %v; want both", chosen, err)
	}
	if got := offered(t, calls[2].questions["route"]); slices.Contains(got, changeIssue) {
		t.Errorf("the next route offers the route chosen first again: %v", got)
	}
}

func TestWordsOfTwoWritesKeepAFirstRouteUnderTheFloor(t *testing.T) {
	t.Parallel()
	answer := func(call int, id string) agentloop.Decision {
		if call == 1 && id == "several" {
			return yes()
		}
		return firstThen("issues", picked(changeIssue, 0.3))(call, id)
	}
	chosen, _, err := choose(t, answer, Request{Words: "set this to P1 and ask Robin whether it ships"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue}) {
		t.Fatalf("chosen = %v, %v; want the route under 0.4 kept, as the words ask for two writes", chosen, err)
	}
}

func TestTheNextWriteWeighsTheIssueGroupWhenTheBarPostsItOnAnIssue(t *testing.T) {
	t.Parallel()
	answer := func(rule bool, next, third string) func(int, string) agentloop.Decision {
		return func(call int, id string) agentloop.Decision {
			switch {
			case call == 1 && (id == "several" || id == "rule:feedback" && rule):
				return yes()
			case call == 2 && id == "next":
				return picked(next, 0.8)
			case call == 3 && id == "route":
				return picked(third, 0.7)
			}
			return firstThen("asks", picked(resolveAsk, 0.8))(call, id)
		}
	}
	chosen, calls, err := choose(t, answer(true, "agents", createIssue), Request{Words: "resolve this thread and reply that it is fixed"})
	if err != nil || !slices.Equal(chosen, []string{resolveAsk, createIssue}) {
		t.Fatalf("chosen = %v, %v; want the resolution, then the issue's write", chosen, err)
	}
	third := calls[2].questions["route"]
	if got := offered(t, third); !same(got, messageAgent, stopTurn, createIssue, changeIssue, noRoute) {
		t.Errorf("the next route offers %v; want the next group's writes and the issue group's", got)
	}
	if !strings.Contains(third.Instructions, "is a comment on that issue") {
		t.Errorf("the next route does not say the rule that put the issue group in it: %q", third.Instructions)
	}
	_, calls, err = choose(t, answer(true, "issues", createIssue), Request{Words: "resolve this thread and reply that it is fixed"})
	if got := offered(t, calls[2].questions["route"]); err != nil || !same(got, createIssue, changeIssue, noRoute) {
		t.Errorf("the next route of the issue group offers %v, %v; want its writes once", got, err)
	}
	_, calls, err = choose(t, answer(false, "agents", messageAgent), Request{Words: "resolve this thread and close it"})
	third = calls[2].questions["route"]
	if got := offered(t, third); err != nil || !same(got, messageAgent, stopTurn, noRoute) || strings.Contains(third.Instructions, "is a comment on that issue") {
		t.Errorf("with no rule the next route offers %v (%v) and says %q; want the next group's writes alone and no rule", got, err, third.Instructions)
	}
}

func TestAWriteTheBarPostsOnAnIssueWeighsTheIssueGroupAndSaysWhy(t *testing.T) {
	t.Parallel()
	answer := func(call int, id string) agentloop.Decision {
		if call == 1 && id == "rule:agent" {
			return yes()
		}
		return firstThen("agents", picked(messageAgent, 0.8))(call, id)
	}
	chosen, calls, err := choose(t, answer, Request{Words: "tell the agent on DEMO-4 to rebase"})
	if err != nil || !slices.Equal(chosen, []string{messageAgent}) {
		t.Fatalf("chosen = %v, %v", chosen, err)
	}
	route := calls[1].questions["route"]
	if got := offered(t, route); !same(got, createIssue, changeIssue, messageAgent, stopTurn, noRoute) {
		t.Errorf("the route offers %v; want the agents' writes and the issues' writes", got)
	}
	if !strings.Contains(route.Instructions, "is a message on the issue that the session works on, never a message to the session itself") ||
		strings.Contains(route.Instructions, "comment on the quote") {
		t.Errorf("the route says the rules of %q; want the agent rule alone", route.Instructions)
	}
}

func TestAMessageToTheSessionOfANamedIssueIsNeverOfferedTheMessageToTheSession(t *testing.T) {
	t.Parallel()
	answer := func(agent, onIssue, several bool, group, first, next, third string) func(int, string) agentloop.Decision {
		return func(call int, id string) agentloop.Decision {
			switch {
			case call == 1 && (id == "rule:agent" && agent || id == "session-on-issue" && onIssue || id == "several" && several):
				return yes()
			case call == 2 && id == "next":
				return picked(next, 0.8)
			case call == 3 && id == "route":
				return picked(third, 0.7)
			}
			return firstThen(group, picked(first, 0.8))(call, id)
		}
	}
	chosen, calls, err := choose(t, answer(true, true, false, "agents", changeIssue, "", ""), Request{Words: "tell the agent on DEMO-4 to rebase"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue}) {
		t.Fatalf("chosen = %v, %v", chosen, err)
	}
	if question := calls[0].questions["session-on-issue"]; !strings.Contains(question.Instructions, "work on an issue that `request` or `page` names") {
		t.Errorf("the first call asks %q; want whether the agent session works on a named issue", question.Instructions)
	}
	if got := offered(t, calls[1].questions["route"]); !same(got, stopTurn, createIssue, changeIssue, noRoute) {
		t.Errorf("a message to the session of a named issue offers %v; want the agent group's other writes and the issue group's", got)
	}
	for _, row := range []struct {
		name           string
		agent, onIssue bool
	}{{"a message to a session of no named issue", true, false}, {"no message to an agent", false, true}} {
		_, calls, err = choose(t, answer(row.agent, row.onIssue, false, "agents", messageAgent, "", ""), Request{Words: "message session ses_1: rebase"})
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got := offered(t, calls[1].questions["route"]); !slices.Contains(got, messageAgent) {
			t.Errorf("%s offers %v; want the message to the session", row.name, got)
		}
	}
	chosen, calls, err = choose(t, answer(true, true, true, "asks", resolveAsk, "agents", createIssue), Request{Words: "resolve the ask and tell the agent on DEMO-4 to rebase"})
	if err != nil || !slices.Equal(chosen, []string{resolveAsk, createIssue}) {
		t.Fatalf("two writes chose %v, %v", chosen, err)
	}
	if got := offered(t, calls[2].questions["route"]); !same(got, stopTurn, createIssue, changeIssue, noRoute) {
		t.Errorf("a next message to the session of a named issue offers %v; want the agent group's other writes and the issue group's", got)
	}
	_, calls, err = choose(t, answer(true, false, true, "asks", resolveAsk, "agents", messageAgent), Request{Words: "resolve the ask and message session ses_1"})
	if got := offered(t, calls[2].questions["route"]); err != nil || !same(got, messageAgent, stopTurn, createIssue, changeIssue, noRoute) {
		t.Errorf("a next message to a session of no named issue offers %v, %v; want the agent and issue groups' writes", got, err)
	}
	_, calls, err = choose(t, answer(true, true, true, "issues", changeIssue, "asks", resolveAsk), Request{Words: "tell the agent on DEMO-4 to rebase and resolve its ask"})
	if got := offered(t, calls[2].questions["route"]); err != nil || !same(got, resolveAsk, retractAsk, createIssue, noRoute) {
		t.Errorf("a next write of another group offers %v, %v; want that group's writes and the issue group's", got, err)
	}
	chosen, _, err = choose(t, answer(true, true, true, "agents", stopTurn, "issues", changeIssue), Request{Words: "stop the agent on DEMO-4 and tell it to rebase"})
	if err != nil || !slices.Equal(chosen, []string{stopTurn, changeIssue}) {
		t.Errorf("a stop and a message to the session of a named issue chose %v, %v; want the stop, then the issue's write", chosen, err)
	}
}

func TestANextGroupOfTheChosenRoutesOwnIsReadAsTheFirstAnswersGroup(t *testing.T) {
	t.Parallel()
	answer := func(first, next string) func(int, string) agentloop.Decision {
		return func(call int, id string) agentloop.Decision {
			switch {
			case call == 1 && id == "group":
				return agentloop.Decision{Choice: first, Probabilities: map[string]float64{first: 0.6, "issues": 0.3, "asks": 0.3}}
			case call == 1 && id == "several":
				return yes()
			case call == 2 && id == "next":
				return picked(next, 0.8)
			case call == 3 && id == "route":
				return picked(noRoute, 0.8)
			}
			return firstThen(first, picked(changeIssue, 0.8))(call, id)
		}
	}
	for _, row := range []struct {
		name, first, next string
		want              []string
	}{
		{"the route's own group, not the first answer's", "asks", "issues", []string{resolveAsk, retractAsk, noRoute}},
		{"a third group", "asks", "agents", []string{messageAgent, stopTurn, noRoute}},
		{"the first answer's group, also the route's", "issues", "issues", []string{createIssue, noRoute}},
	} {
		_, calls, err := choose(t, answer(row.first, row.next), Request{Words: "set DEMO-1 to P1 and resolve its ask"})
		if err != nil || len(calls) != 3 {
			t.Fatalf("%s: %d calls, %v; want the group, the route with the next group, then the next route", row.name, len(calls), err)
		}
		if got := offered(t, calls[2].questions["route"]); !same(got, row.want...) {
			t.Errorf("%s as the next group offers %v; want %v", row.name, got, row.want)
		}
	}
}

func TestWordsOfThreeWritesAskTheNextGroupAndItsRouteOnceMore(t *testing.T) {
	t.Parallel()
	answer := func(count string, later ...agentloop.Decision) func(int, string) agentloop.Decision {
		return func(call int, id string) agentloop.Decision {
			switch {
			case call == 1 && id == "several":
				return yes()
			case call == 1 && id == "count":
				return picked(count, 0.8)
			case call == 2 && id == "next":
				return picked("asks", 0.8)
			case call == 3 && id == "route":
				return picked(resolveAsk, 0.7)
			case call > 3 && call-4 < len(later):
				return later[call-4]
			case call > 3:
				return picked(noRoute, 0.8)
			}
			return firstThen("issues", picked(changeIssue, 0.8))(call, id)
		}
	}
	chosen, calls, err := choose(t, answer("3", picked("agents", 0.8), picked(messageAgent, 0.7)), Request{Words: "close DEMO-1, resolve its ask and message session ses_1"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, resolveAsk, messageAgent}) || len(calls) != 5 {
		t.Fatalf("three writes chose %v, %v in %d calls; want the change, the resolution, then the message, in 5 calls", chosen, err, len(calls))
	}
	if got := offered(t, calls[0].questions["count"]); !same(got, "0", "1", "2", "3", "4") || !strings.Contains(calls[0].questions["count"].Instructions, "How many different kinds of write") ||
		!strings.Contains(calls[0].questions["count"].Instructions, "Count kinds of write, not records") {
		t.Errorf("the first call asks the count of writes as %v, %q", got, calls[0].questions["count"].Instructions)
	}
	more := calls[3].questions["more"]
	if got := offered(t, more); !same(got, "agents", "asks", "issues", noRoute) {
		t.Errorf("the third group offers %v; want every group with a write and an explicit none", got)
	}
	for _, question := range []agentloop.Question{more, calls[4].questions["route"]} {
		if !strings.Contains(question.Instructions, "these writes: Change an issue, a bearer naming its session in actor.; Move an ask to a state. This one is state resolved.") {
			t.Errorf("a third write is asked beside %q; want both writes chosen before it", question.Instructions)
		}
	}
	for name, row := range map[string]struct {
		count string
		later []agentloop.Decision
		want  []string
		calls int
	}{
		"two writes":                       {"2", nil, []string{changeIssue, resolveAsk}, 3},
		"three writes and no third group":  {"3", []agentloop.Decision{picked(noRoute, 0.8)}, []string{changeIssue, resolveAsk}, 4},
		"three writes and no third route":  {"3", []agentloop.Decision{picked("agents", 0.8), picked(noRoute, 0.8)}, []string{changeIssue, resolveAsk}, 5},
		"three writes and a fourth group":  {"3", []agentloop.Decision{picked("agents", 0.8), picked(messageAgent, 0.7), picked("issues", 0.8)}, []string{changeIssue, resolveAsk, messageAgent}, 5},
		"four writes until none is chosen": {"4", []agentloop.Decision{picked("agents", 0.8), picked(messageAgent, 0.7), picked("issues", 0.8), picked(createIssue, 0.7), picked(noRoute, 0.8)}, []string{changeIssue, resolveAsk, messageAgent, createIssue}, 8},
	} {
		chosen, calls, err := choose(t, answer(row.count, row.later...), Request{Words: "close DEMO-1, resolve its ask and the rest"})
		if err != nil || !slices.Equal(chosen, row.want) || len(calls) != row.calls {
			t.Errorf("%s chose %v, %v in %d calls; want %v in %d calls", name, chosen, err, len(calls), row.want, row.calls)
		}
	}
	_, calls, err = choose(t, answer("4", picked("asks", 0.8), picked(retractAsk, 0.7), picked("issues", 0.8)), Request{Words: "close DEMO-1, resolve its ask, retract the other and file a follow-up"})
	if err != nil || len(calls) != 7 {
		t.Fatalf("%d calls, %v", len(calls), err)
	}
	if got := offered(t, calls[4].questions["route"]); !same(got, retractAsk, noRoute) {
		t.Errorf("a later route in the group of a chosen write offers %v; want the writes not chosen yet", got)
	}
	if got := offered(t, calls[6].questions["route"]); !same(got, createIssue, noRoute) {
		t.Errorf("a later route in the first write's group offers %v; want the writes not chosen yet", got)
	}
}

func TestWordsOfMoreWritesThanWereChosenGoToThePlannerWhenAWriteWasChosen(t *testing.T) {
	t.Parallel()
	answer := func(count, group string, several bool, route agentloop.Decision, later ...agentloop.Decision) func(int, string) agentloop.Decision {
		return func(call int, id string) agentloop.Decision {
			switch {
			case call == 1 && id == "count":
				return picked(count, 0.8)
			case call == 1 && id == "several":
				if several {
					return yes()
				}
				return no()
			case call == 2 && id == "next":
				return picked("asks", 0.8)
			case call > 2 && call-3 < len(later):
				return later[call-3]
			case call > 2:
				return picked(noRoute, 0.8)
			}
			return firstThen(group, route)(call, id)
		}
	}
	for name, row := range map[string]struct {
		answer  func(int, string) agentloop.Decision
		chosen  []string
		planner bool
		asked   int
	}{
		"three writes and two chosen":          {answer("3", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7), picked(noRoute, 0.8)), []string{changeIssue, resolveAsk}, true, 3},
		"three writes and three chosen":        {answer("3", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7), picked("agents", 0.8), picked(messageAgent, 0.7)), []string{changeIssue, resolveAsk, messageAgent}, false, 3},
		"two writes and two chosen":            {answer("2", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7)), []string{changeIssue, resolveAsk}, false, 2},
		"two writes and one chosen":            {answer("2", "issues", true, picked(changeIssue, 0.8)), []string{changeIssue}, true, 2},
		"one write and two chosen":             {answer("1", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7)), []string{changeIssue, resolveAsk}, false, 1},
		"one write and its route none":         {answer("1", "issues", false, picked(noRoute, 0.8)), nil, false, 1},
		"one write and its route under 0.4":    {answer("1", "issues", false, picked(changeIssue, 0.3)), nil, false, 1},
		"one write and the group no write":     {answer("1", noWrite, false, picked(changeIssue, 0.8)), nil, false, 1},
		"three writes and their route none":    {answer("3", "issues", true, picked(noRoute, 0.8)), nil, false, 3},
		"no write":                             {answer("0", noWrite, false, picked(changeIssue, 0.8)), nil, false, 0},
		"no write and a route chosen":          {answer("0", "issues", false, picked(changeIssue, 0.8)), []string{changeIssue}, false, 0},
		"four or more writes and three chosen": {answer("4", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7), picked("agents", 0.8), picked(messageAgent, 0.7), picked(noRoute, 0.8)), []string{changeIssue, resolveAsk, messageAgent}, true, 4},
		"four or more writes and four chosen":  {answer("4", "issues", true, picked(changeIssue, 0.8), picked(resolveAsk, 0.7), picked("agents", 0.8), picked(messageAgent, 0.7), picked("issues", 0.8), picked(createIssue, 0.7), picked(noRoute, 0.8)), []string{changeIssue, resolveAsk, messageAgent, createIssue}, false, 4},
	} {
		chosen, _, err := chooseWhole(t, row.answer, Request{Words: "close DEMO-1, resolve its ask and message session ses_1"})
		if err != nil || !slices.Equal(chosen.Operations, row.chosen) || chosen.Planner != row.planner || chosen.Asked != row.asked {
			t.Errorf("%s: chose %v, planner %t, %d counted, %v; want %v, planner %t, %d counted", name, chosen.Operations, chosen.Planner, chosen.Asked, err, row.chosen, row.planner, row.asked)
		}
	}
}

func TestTheGroupsTheFirstAnswerWeighsJoinTheRouteChoice(t *testing.T) {
	t.Parallel()
	answer := func(call int, id string) agentloop.Decision {
		if call == 1 && id == "group" {
			return agentloop.Decision{Choice: "agents", Probabilities: map[string]float64{"agents": 0.6, "issues": 0.1, "asks": 0.09, noWrite: 0.21}}
		}
		return firstThen("agents", picked(messageAgent, 0.8))(call, id)
	}
	_, calls, err := choose(t, answer, Request{Words: "have the agent on DEMO-4 look at it"})
	if err != nil {
		t.Fatal(err)
	}
	if got := offered(t, calls[1].questions["route"]); !same(got, createIssue, changeIssue, messageAgent, stopTurn, noRoute) {
		t.Errorf("the route offers %v; want the chosen group and each other group the answer gives at least 0.1", got)
	}
}

func TestAChoiceOutsideItsOptionsIsAskedAgainThenFaults(t *testing.T) {
	t.Parallel()
	chosen, calls, err := choose(t, firstThen("issues", picked("DELETE /api/v2/issues/{key}", 0.9)), Request{Words: "delete DEMO-1"})
	var fault ModelFault
	if !errors.As(err, &fault) || len(chosen) != 0 {
		t.Fatalf("chosen = %v, %v; want a model fault", chosen, err)
	}
	if len(calls) != 1+decisionTries {
		t.Errorf("%d calls; want the group and %d tries of the route", len(calls), decisionTries)
	}
}

func TestTheStateHoldsTheWholeRequestAndThePageInWords(t *testing.T) {
	t.Parallel()
	_, calls, err := choose(t, firstThen(noWrite, picked(noRoute, 0.9)), Request{
		Words: "and DEMO-2 too", Earlier: []Turn{{Words: "close DEMO-1"}}, Path: "/issues/DEMO-1/artifacts/spec-md", Issue: "DEMO-1", Block: "b7",
	})
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]string
	if err := json.Unmarshal(calls[0].state, &state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(state["request"], "close DEMO-1") || !strings.Contains(state["request"], "and DEMO-2 too") {
		t.Errorf("request = %q; want the earlier words and the latest", state["request"])
	}
	if state["page"] != "the document spec-md of issue DEMO-1, with its block b7 selected" {
		t.Errorf("page = %q", state["page"])
	}
}

func TestAnOperationIsSummedUpByItsFirstSentenceAndItsArm(t *testing.T) {
	t.Parallel()
	catalogue := testCatalogue(t)
	for name, want := range map[string]string{
		createIssue: "Create an issue, a bearer naming its session in actor.",
		changeIssue: "Change an issue, a bearer naming its session in actor.",
		retractAsk:  "Move an ask to a state. This one is state retracted.",
	} {
		operation, _ := catalogue.Named(name)
		if got := summary(operation); got != want {
			t.Errorf("summary of %s = %q; want %q", name, got, want)
		}
	}
	long := goingapi.Operation{Description: strings.Repeat("word ", 100) + "end."}
	if got := summary(long); !strings.HasSuffix(got, "word…") || len([]rune(got)) > summaryRunes+1 {
		t.Errorf("a long first sentence sums up as %q; want it cut at a word within %d runes", got, summaryRunes)
	}
}

func TestACatalogueWithNoWriteChoosesNothingWithoutAsking(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls []asked
	chosen, err := ChooseOperations(t.Context(), judged{answer: firstThen("issues", picked(readIssue, 0.9)), asked: &calls}, Request{Words: "close DEMO-1"}, catalogue)
	if err != nil || len(chosen.Operations) != 0 || chosen.Planner || len(calls) != 0 {
		t.Fatalf("chosen = %v, %v after %d calls; want nothing and no call", chosen, err, len(calls))
	}
}
