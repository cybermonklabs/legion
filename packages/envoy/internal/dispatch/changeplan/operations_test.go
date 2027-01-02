//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	createIssue  = "POST /api/v2/issues"
	changeIssue  = "PATCH /api/v2/issues/{key}"
	readIssue    = "GET /api/v2/issues/{key}"
	resolveAsk   = "PUT /api/v2/asks/{id}/state state=resolved"
	retractAsk   = "PUT /api/v2/asks/{id}/state state=retracted"
	messageAgent = "POST /api/v2/agents/{session_id}/messages"
	editByOps    = "POST /api/v2/artifacts/{id}/edits"
	editByBlocks = "POST /api/v2/artifacts/{id}/block-edits"
	issueDone    = "PUT /api/v2/issues/{key}/state state=done"
)

func testCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: createIssue, Method: "POST", Pattern: "/api/v2/issues", Group: "issues", Description: "Create an issue, a bearer naming its session in actor. It answers 201.",
			Row: "Create an issue", Example: "file a bug: the export times out"},
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue (its title or status), a bearer naming its session in actor.",
			Row: "Change", Example: "set DEMO-1 to P1"},
		{Name: readIssue, Method: "GET", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Read an issue."},
		{Name: issueDone, Method: "PUT", Pattern: "/api/v2/issues/{key}/state", Group: "issues", Description: "Move an issue to a state.", Picks: map[string]any{"state": "done"},
			Row: "Set the state of", Example: "mark this done", Same: changeIssue},
		{Name: resolveAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Move an ask to a state.", Picks: map[string]any{"state": "resolved"},
			Row: "Resolve", Example: "the ask about the budget is settled"},
		{Name: retractAsk, Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Group: "asks", Description: "Move an ask to a state.", Picks: map[string]any{"state": "retracted"},
			Row: "Withdraw", Example: "withdraw my question about the deadline"},
		{Name: messageAgent, Method: "POST", Pattern: "/api/v2/agents/{session_id}/messages", Group: "agents", Description: "Send an issue-less targeted message to a session."},
		{Name: editByOps, Method: "POST", Pattern: "/api/v2/artifacts/{id}/edits", Group: "artifacts", Description: "Apply a batch of edit ops to a document.", Row: "Edit", Edits: goingapi.EditOps},
		{Name: editByBlocks, Method: "POST", Pattern: "/api/v2/artifacts/{id}/block-edits", Group: "artifacts", Description: "Replace blocks of a document.", Row: "Edit", Edits: goingapi.EditBlocks},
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

func optionsOf(t *testing.T, question agentloop.Question) map[string]string {
	t.Helper()
	var options map[string]string
	if err := json.Unmarshal(question.Criteria, &options); err != nil {
		t.Fatalf("a choice offers no options: %v", err)
	}
	return options
}

func offered(t *testing.T, question agentloop.Question) []string {
	t.Helper()
	return slices.Sorted(maps.Keys(optionsOf(t, question)))
}

func same(got []string, want ...string) bool {
	return slices.Equal(got, slices.Sorted(slices.Values(want)))
}

func choose(t *testing.T, answer func(call int, id string) agentloop.Decision, request Request) ([]string, []asked, error) {
	t.Helper()
	var calls []asked
	chosen, err := ChooseOperations(t.Context(), judged{answer: answer, asked: &calls}, request, testCatalogue(t))
	return chosen, calls, err
}

func answering(first agentloop.Decision, later ...string) func(int, string) agentloop.Decision {
	return func(call int, id string) agentloop.Decision {
		switch {
		case call == 1 && id == "route":
			return first
		case call == 1:
			return no()
		case slices.Contains([]string{changeID(2), changeID(3), changeID(4)}, id) && int(id[len(id)-1]-'2') < len(later):
			return picked(later[id[len(id)-1]-'2'], 0.8)
		}
		return picked(none, 0.9)
	}
}

func TestOneChoiceHoldsEveryWriteAndNoWrite(t *testing.T) {
	t.Parallel()
	chosen, calls, err := choose(t, answering(picked(changeIssue, 0.8)), Request{Words: "set DEMO-1 to done"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue}) {
		t.Fatalf("chosen = %v, %v; want the issue change", chosen, err)
	}
	if len(calls) != 2 {
		t.Fatalf("%d calls; want the write, then one call that asks for every further change", len(calls))
	}
	first := calls[0].questions
	if ids := slices.Sorted(maps.Keys(first)); !slices.Equal(ids, []string{"route"}) {
		t.Errorf("the first call asks %v; want the write alone, and no gate beside it", ids)
	}
	if got := offered(t, first["route"]); !same(got, createIssue, changeIssue, resolveAsk, retractAsk, messageAgent, documentText, none) {
		t.Errorf("the choice offers %v; want every write but one that makes another's change, the text of a document once, and the explicit no-write answer, never a read", got)
	}
	route := first["route"].Instructions
	if !strings.Contains(route, "is a message on the issue that the session works on") || !strings.Contains(route, "is a comment on that issue") {
		t.Errorf("the choice does not say where a message to an agent and a comment on a document go: %q", route)
	}
}

func TestEachWriteIsOfferedAsWhatItDoesToWhichRecordWithAnExample(t *testing.T) {
	t.Parallel()
	_, calls, err := choose(t, answering(picked(none, 0.9)), Request{Words: "the export spec"})
	if err != nil {
		t.Fatal(err)
	}
	options := optionsOf(t, calls[0].questions["route"])
	for name, want := range map[string]string{
		createIssue:  "Create an issue. Create an issue, a bearer naming its session in actor. For example: “file a bug: the export times out”.",
		changeIssue:  "Change an issue. Change an issue, a bearer naming its session in actor. It also makes by itself each change of these writes: set the state of an issue to done. For example: “set DEMO-1 to P1”.",
		retractAsk:   "Withdraw an ask. Move an ask to a state. This one is state retracted. For example: “withdraw my question about the deadline”.",
		messageAgent: "Send an issue-less targeted message to a session.",
	} {
		if options[name] != want {
			t.Errorf("%s is offered as %q; want %q", name, options[name], want)
		}
	}
	if said := options[documentText]; !strings.Contains(said, "spec") || !strings.Contains(said, "For example:") {
		t.Errorf("the text of a document is offered as %q; want the documents it changes and an example", said)
	}
}

func beyondCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Row: "Change", Example: "set DEMO-1 to P1"},
		{Name: issueDone, Method: "PUT", Pattern: "/api/v2/issues/{key}/state", Group: "issues", Description: "Move an issue to a state, with a reason.",
			Picks: map[string]any{"state": "done"}, Row: "Set the state of", Example: "close DEMO-1 and everything under it", Same: changeIssue,
			Beyond: []string{"include_children", "include_parent", "unlink_children"},
			Words:  map[string]string{"include_children": "with its sub-issues", "include_parent": "with its parent", "unlink_children": "unlinking its sub-issues"}},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func TestAWriteThatMakesAnothersChangeIsOfferedOnlyForTheMembersItAloneCarries(t *testing.T) {
	t.Parallel()
	catalogue := beyondCatalogue(t)
	var calls []asked
	if _, err := ChooseOperations(t.Context(), judged{answer: answering(picked(none, 0.9)), asked: &calls}, Request{Words: "close DEMO-1"}, catalogue); err != nil {
		t.Fatal(err)
	}
	options := optionsOf(t, calls[0].questions["route"])
	want := "Set the state of an issue with its sub-issues, with its parent, or unlinking its sub-issues. Only for those: " +
		"“Change an issue” makes every other such change. This one is state done. For example: “close DEMO-1 and everything under it”."
	if said := options[issueDone]; said != want {
		t.Errorf("the write that also moves an issue's sub-issues is offered as %q; want %q", said, want)
	}
	want = "Change an issue. Change an issue. It also makes by itself each change of these writes: set the state of an issue to done. " +
		"For example: “set DEMO-1 to P1”."
	if said := options[changeIssue]; said != want {
		t.Errorf("the write that makes the others' changes is offered as %q; want %q", said, want)
	}
}

func TestAWriteChosenForTheMembersItAloneCarriesIsKeptOnlyWhenTheWordsAskForOne(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]string{"close DEMO-1": changeIssue, "close DEMO-1 and everything under it": issueDone} {
		var calls []asked
		answer := func(call int, id string) agentloop.Decision {
			switch {
			case id == "route":
				return picked(issueDone, 0.6)
			case id == "beyond:"+issueDone && words != "close DEMO-1":
				return yes()
			case strings.HasPrefix(id, "change:"):
				return picked(none, 0.9)
			}
			return no()
		}
		chosen, err := ChooseOperations(t.Context(), judged{answer: answer, asked: &calls}, Request{Words: words}, beyondCatalogue(t))
		if err != nil || !slices.Equal(chosen, []string{want}) {
			t.Errorf("%q: chosen = %v, %v; want %s", words, chosen, err, want)
			continue
		}
		if len(calls) != 3 {
			t.Errorf("%q: %d calls; want the choice, the further changes, then whether the words ask for a member only the chosen write carries", words, len(calls))
			continue
		}
		asked := calls[2].questions["beyond:"+issueDone].Instructions
		if !strings.Contains(asked, "set the state of an issue with its sub-issues, with its parent, or unlinking its sub-issues") {
			t.Errorf("%q: the second call asks %q; want the members only the chosen write carries, in their words", words, asked)
		}
	}
}

func TestWordsThatAskNoWriteChooseNoOperation(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(int, string) agentloop.Decision{
		"no write":                      answering(picked(none, 0.9)),
		"no write, then a later change": answering(picked(none, 0.9), changeIssue),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chosen, calls, err := choose(t, answer, Request{Words: "the export spec"})
			if err != nil || len(chosen) != 0 || len(calls) != 1 {
				t.Fatalf("chosen = %v, %v after %d calls; want no operation after one", chosen, err, len(calls))
			}
		})
	}
}

func TestEveryFurtherChangeUpToTheFourthIsAskedInOneSecondCall(t *testing.T) {
	t.Parallel()
	chosen, calls, err := choose(t, answering(picked(changeIssue, 0.8), resolveAsk, none), Request{Words: "close DEMO-1 and resolve its ask"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, resolveAsk}) {
		t.Fatalf("chosen = %v, %v; want the change, then the ask's resolution", chosen, err)
	}
	if len(calls) != 2 {
		t.Fatalf("%d calls; want the first change, then one call for every further change", len(calls))
	}
	if ids := slices.Sorted(maps.Keys(calls[1].questions)); !slices.Equal(ids, []string{changeID(2), changeID(3), changeID(4), furtherID}) {
		t.Errorf("the second call asks %v; want which write makes each change after the first, up to the fourth, and whether a write that none of them makes is asked for", ids)
	}
	second := calls[1].questions[changeID(2)]
	if got := offered(t, second); !same(got, createIssue, changeIssue, resolveAsk, retractAsk, messageAgent, documentText, none) {
		t.Errorf("the second change offers %v; want every write and an explicit none", got)
	}
	if said := optionsOf(t, second); !strings.HasPrefix(said[changeIssue], "The write chosen for change 1. Change an issue.") || said[none] != "None: `request` asks for fewer than 2 changes." {
		t.Errorf("the second change offers %q and %q; want the write chosen for the first change named by it, and none as fewer changes", said[changeIssue], said[none])
	}
	for number := 2; number <= maxWrites; number++ {
		asked := calls[1].questions[changeID(number)].Instructions
		if !strings.Contains(asked, "Change 1 is made by this write: Change an issue.") || !strings.Contains(asked, fmt.Sprintf("Which write makes change number %d?", number)) {
			t.Errorf("change %d does not name the write of the first and ask for its own: %q", number, asked)
		}
	}
	chosen, calls, err = choose(t, answering(picked(changeIssue, 0.8), createIssue, resolveAsk, retractAsk, messageAgent), Request{Words: "do five things"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, createIssue, resolveAsk, retractAsk}) || len(calls) != 2 {
		t.Fatalf("chosen = %v, %v after %d calls; want the writes of the first four changes after two calls", chosen, err, len(calls))
	}
	chosen, _, err = choose(t, answering(picked(changeIssue, 0.8), none, resolveAsk), Request{Words: "close DEMO-1 and resolve its ask"})
	if err != nil || !slices.Equal(chosen, []string{changeIssue, resolveAsk}) {
		t.Fatalf("chosen = %v, %v; want a later change that beats its own none kept after an earlier one that answered none", chosen, err)
	}
}

func TestAChangeThatAChosenWriteMakesIsNotChosenTwiceAndTheNextIsStillRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		later []string
		want  []string
		calls int
	}{
		"a second change of the same issue and a third write": {[]string{changeIssue, resolveAsk, none}, []string{changeIssue, resolveAsk}, 2},
		"a second change of the same issue alone":             {[]string{changeIssue, none}, []string{changeIssue}, 2},
		"no second change": {[]string{none}, []string{changeIssue}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chosen, calls, err := choose(t, answering(picked(changeIssue, 0.8), tc.later...), Request{Words: "assign DEMO-1 to me, start it, and resolve its ask"})
			if err != nil || !slices.Equal(chosen, tc.want) || len(calls) != tc.calls {
				t.Fatalf("chosen = %v, %v after %d calls; want %v after %d", chosen, err, len(calls), tc.want, tc.calls)
			}
		})
	}
}

func TestAFirstWriteCloseToNoWriteIsNoWrite(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		likelihood, none float64
		want             []string
	}{
		"close to no write":   {0.45, 0.44, nil},
		"well above no write": {0.7, 0.2, []string{createIssue}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := agentloop.Decision{Type: "choice", Choice: createIssue, Probabilities: map[string]float64{createIssue: tc.likelihood, none: tc.none}}
			chosen, _, err := choose(t, answering(first), Request{Words: "export times out"})
			if err != nil || !slices.Equal(chosen, tc.want) {
				t.Fatalf("chosen = %v, %v; want %v", chosen, err, tc.want)
			}
		})
	}
}

func TestTheTextOfADocumentIsOneCandidateWhoseWriteCodeChooses(t *testing.T) {
	t.Parallel()
	chosen, _, err := choose(t, answering(picked(documentText, 0.7)), Request{Words: "in the spec, replace weekly with daily", Page: going.Page{Issue: "DEMO-1"}})
	if err != nil || !slices.Equal(chosen, []string{editByOps}) {
		t.Fatalf("chosen = %v, %v; want the edit of a document by its ops", chosen, err)
	}
}

func TestAChoiceOutsideItsOptionsIsAskedAgainThenFaults(t *testing.T) {
	t.Parallel()
	outside := func(_ int, id string) agentloop.Decision {
		if id == "route" {
			return picked("DELETE /api/v2/issues/{key}", 0.9)
		}
		return no()
	}
	chosen, calls, err := choose(t, outside, Request{Words: "delete DEMO-1"})
	var fault ModelFault
	if !errors.As(err, &fault) || len(chosen) != 0 {
		t.Fatalf("chosen = %v, %v; want a model fault", chosen, err)
	}
	if len(calls) != decisionTries {
		t.Errorf("%d calls; want %d tries of the choice", len(calls), decisionTries)
	}
}

func TestTheStateHoldsTheWholeRequestAndThePageInWords(t *testing.T) {
	t.Parallel()
	_, calls, err := choose(t, answering(picked(none, 0.9)), Request{
		Words: "and DEMO-2 too", Earlier: []Turn{{Words: "close DEMO-1"}}, Page: going.Page{Path: "/issues/DEMO-1/artifacts/spec-md", Issue: "DEMO-1", Block: "b7"},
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
	chosen, err := ChooseOperations(t.Context(), judged{answer: answering(picked(readIssue, 0.9)), asked: &calls}, Request{Words: "close DEMO-1"}, catalogue)
	if err != nil || len(chosen) != 0 || len(calls) != 0 {
		t.Fatalf("chosen = %v, %v after %d calls; want nothing and no call", chosen, err, len(calls))
	}
}

func TestNearWritesThatShareTheLikelihoodAreWeighedTogetherAgainstNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		odds map[string]float64
		want []string
	}{
		"two near writes outweigh none":   {map[string]float64{none: 0.38, changeIssue: 0.35, createIssue: 0.27}, []string{changeIssue}},
		"none outweighs the writes":       {map[string]float64{none: 0.5, changeIssue: 0.3, createIssue: 0.2}, nil},
		"one write outweighs a weak none": {map[string]float64{none: 0.2, createIssue: 0.8}, []string{createIssue}},
	} {
		route := agentloop.Decision{Type: "choice", Choice: none, Probabilities: tc.odds}
		for option, p := range tc.odds {
			if p > tc.odds[route.Choice] {
				route.Choice = option
			}
		}
		chosen, _, err := choose(t, answering(route), Request{Words: "the export times out, set it so"})
		if err != nil || !slices.Equal(chosen, tc.want) {
			t.Errorf("%s: chosen = %v, %v; want %v", name, chosen, err, tc.want)
		}
	}
}

func TestANearEvenQuestionNamesEachWriteOnce(t *testing.T) {
	t.Parallel()
	const (
		setState = "PUT /api/v2/issues/{key}/state"
		setPhase = "PUT /api/v2/issues/{key}/phase"
	)
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change"},
		{Name: setState, Method: "PUT", Pattern: "/api/v2/issues/{key}/state", Group: "issues", Description: "Set the state of an issue.", Row: "Set the state of"},
		{Name: setPhase, Method: "PUT", Pattern: "/api/v2/issues/{key}/phase", Group: "issues", Description: "Set the phase of an issue.", Row: "Set the state of"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := scripted{choices: map[string]string{"route": changeIssue}, odds: map[string]map[string]float64{"change:2": {none: 0.5, setState: 0.25, setPhase: 0.2}}}
	_, _, further, err := chooseWrites(t.Context(), source, Request{Words: "move DEMO-1 on", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
	if asked, _ := further(func(string) bool { return false }, nil); err != nil || asked != "Should I also set the state of an issue, or is that all?" {
		t.Fatalf("asked %q, %v; want %q: two writes whose rows read the same are named once", asked, err, "Should I also set the state of an issue, or is that all?")
	}
}

func TestAFurtherChangeQuestionNamesASecondWriteOnlyWithAQuarterOfTheFirstsShare(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change"},
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "Comment on an issue.", Row: "Comment on"},
		{Name: reviewIssue, Method: "POST", Pattern: "/api/v2/issues/{key}/reviews", Group: "issues", Description: "Review an issue's change.", Row: "Review"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		odds map[string]float64
		want string
	}{
		{"a second write of almost no share", map[string]float64{none: 0.2, postComment: 0.2, reviewIssue: 0.004}, "Should I also comment on an issue, or is that all?"},
		{"a second write of 0.05 beside 0.31", map[string]float64{none: 0.4, postComment: 0.31, reviewIssue: 0.05}, "Should I also comment on an issue, or is that all?"},
		{"a second write of 0.07 beside 0.38", map[string]float64{none: 0.45, postComment: 0.38, reviewIssue: 0.07}, "Should I also comment on an issue, or is that all?"},
		{"two writes near each other", map[string]float64{none: 0.4, postComment: 0.2, reviewIssue: 0.15}, "Should I also comment on an issue or review an issue, or is that all?"},
	} {
		source := scripted{choices: map[string]string{"route": changeIssue}, odds: map[string]map[string]float64{"change:2": tc.odds}}
		_, _, further, err := chooseWrites(t.Context(), source, Request{Words: "set DEMO-1 to todo", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
		if asked, _ := further(func(string) bool { return false }, nil); err != nil || asked != tc.want {
			t.Errorf("%s: asked %q, %v; want %q: a second write is named only with a quarter of the first's share", tc.name, asked, err, tc.want)
		}
	}
}

func TestAWriteTheRequestMayStillAskForIsALineWhereThePlanWouldEndWithoutAWord(t *testing.T) {
	t.Parallel()
	const (
		postMessage = "POST /api/v2/issues/{key}/messages"
		claimIssue  = "PUT /api/v2/issues/{key}/claim"
	)
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change"},
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "Comment on an issue.", Row: "Comment on"},
		{Name: reviewIssue, Method: "POST", Pattern: "/api/v2/issues/{key}/reviews", Group: "issues", Description: "Review an issue's change.", Row: "Review"},
		{Name: postMessage, Method: "POST", Pattern: "/api/v2/issues/{key}/messages", Group: "issues", Description: "Message the agent of an issue.", Row: "Message the agent of"},
		{Name: claimIssue, Method: "PUT", Pattern: "/api/v2/issues/{key}/claim", Group: "issues", Description: "Claim an issue.", Row: "Claim"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dropped := map[string]float64{none: 0.73, postMessage: 0.08, reviewIssue: 0.07}
	every := map[string]map[string]float64{"change:2": {none: 0.1, changeIssue: 0.9}, "change:3": {none: 0.1, reviewIssue: 0.9}, "change:4": {none: 0.1, postMessage: 0.9}}
	for _, tc := range []struct {
		name     string
		odds     map[string]map[string]float64
		further  float64
		mute     bool
		question string
		line     string
	}{
		{"the shares of a message left out in silence", map[string]map[string]float64{"change:2": dropped}, 0.4, false, "", leftPart},
		{"a clear no", map[string]map[string]float64{"change:2": dropped}, 0.1, false, "", ""},
		{"nothing more nearly certain", map[string]map[string]float64{"change:2": {none: 0.92, postMessage: 0.05}}, 0.4, false, "", ""},
		{"near even, which asks", map[string]map[string]float64{"change:2": {none: 0.45, changeIssue: 0.30, reviewIssue: 0.10}}, 0.9, false,
			"Should I also change an issue or review an issue, or is that all?", ""},
		{"no answer, which is a doubt", map[string]map[string]float64{"change:2": dropped}, 0, true, "", leftPart},
		{"every place taken", every, 0.4, false, "", leftPart},
		{"every place taken and nothing else", every, 0.1, false, "", ""},
	} {
		odds := maps.Clone(tc.odds)
		odds[furtherID] = map[string]float64{"yes": tc.further, "no": 1 - tc.further}
		source := scripted{choices: map[string]string{"route": postComment}, odds: odds, mute: map[string]bool{furtherID: tc.mute}}
		_, _, further, err := chooseWrites(t.Context(), source, Request{Words: "comment that it shipped and ask the reviewer to check it", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
		if err != nil {
			t.Fatal(err)
		}
		if question, line := further(func(string) bool { return false }, nil); question != tc.question || line != tc.line {
			t.Errorf("%s: asked %q and said %q; want %q and %q: a write the request may still ask for is a line where the plan would end without a word", tc.name, question, line, tc.question, tc.line)
		}
	}
}

type besideRows struct {
	scripted
	chosen *[][]string
}

func (b besideRows) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	found, err := b.scripted.Decide(ctx, state, questions)
	if _, asked := questions[furtherID]; !asked || err != nil {
		return found, err
	}
	var seen struct {
		Chosen []string `json:"chosen"`
	}
	if err := json.Unmarshal(state, &seen); err != nil {
		return nil, err
	}
	*b.chosen = append(*b.chosen, seen.Chosen)
	yes := 0.02
	if len(seen.Chosen) < 2 {
		yes = 0.9
	}
	found[furtherID] = agentloop.Decision{Choice: "no", Probabilities: map[string]float64{"yes": yes, "no": 1 - yes}}
	return found, nil
}

func TestTheLastYesOrNoLooksBesideTheWritesTheRowsMake(t *testing.T) {
	t.Parallel()
	const postMessage = "POST /api/v2/issues/{key}/messages"
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: changeIssue, Method: "PATCH", Pattern: "/api/v2/issues/{key}", Group: "issues", Description: "Change an issue.", Kept: goingapi.KeptFields, Row: "Change"},
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Description: "Comment on an issue.", Row: "Comment on"},
		{Name: postMessage, Method: "POST", Pattern: "/api/v2/issues/{key}/messages", Group: "issues", Description: "Message the agent of an issue.", Row: "Message the agent of"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		made  []string
		heads int
		line  string
	}{
		{"every pick has its row", []string{postComment, postMessage}, 2, ""},
		{"the message has no row", []string{postComment}, 1, leftPart},
	} {
		chosen := &[][]string{}
		odds := map[string]map[string]float64{"change:2": {none: 0.05, postMessage: 0.95}, "change:3": {none: 0.95, changeIssue: 0.05}}
		source := besideRows{scripted: scripted{choices: map[string]string{"route": postComment}, odds: odds}, chosen: chosen}
		_, _, further, err := chooseWrites(t.Context(), source, Request{Words: "comment that it shipped and ask the agent to check it", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
		if err != nil {
			t.Fatal(err)
		}
		before := len(*chosen)
		question, line := further(func(string) bool { return false }, tc.made)
		besides := (*chosen)[before:]
		if question != "" || line != tc.line || len(besides) != 1 || len(besides[0]) != tc.heads {
			t.Errorf("%s: asked %q, said %q, and the yes or no looked beside %q; want no question, %q, and one yes or no beside the %d writes the rows make", tc.name, question, line, besides, tc.line, tc.heads)
		}
	}
}
