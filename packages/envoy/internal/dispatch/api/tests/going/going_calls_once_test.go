//go:build testhooks

package going_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

type askedCalls struct {
	mu    sync.Mutex
	calls [][]string
	words []map[string]string
}

func (a *askedCalls) seen(body []byte) {
	var asked struct {
		Questions map[string]agentloop.Question
	}
	if json.Unmarshal(body, &asked) != nil {
		return
	}
	words := map[string]string{}
	for id, question := range asked.Questions {
		words[id] = question.Type + "\x00" + question.Instructions + "\x00" + string(question.Criteria)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, slices.Sorted(maps.Keys(asked.Questions)))
	a.words = append(a.words, words)
}

func (a *askedCalls) all() ([][]string, []map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls), slices.Clone(a.words)
}

func shownCalls(calls [][]string) string {
	lines := make([]string, len(calls))
	for at, call := range calls {
		lines[at] = strings.Join(call, " ")
	}
	return strings.Join(lines, "\n")
}

// TestARunOfTheBarDecidesEachQuestionOnceAndPlansBeforeItAnswers: the command bar reads the first
// line of the words, then a run of the same words on the same page starts. Every typed decision of
// the line and of the run is counted, at Fast and at Standard: the run takes the line's answers as
// its own and asks none of its questions again, the planner reads which changes the words ask for
// from them too, and a run whose words ask and change plans before it answers. Each call is named
// by a question that marks it, in order, and no question is asked in two calls: a question is its
// id and its words, since the line and the answer's reads each have a question asks of their own.
func TestARunOfTheBarDecidesEachQuestionOnceAndPlansBeforeItAnswers(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"fast", "standard"} {
		for _, tc := range []struct {
			name, words string
			yes         []string
			wants       string
			calls       map[string][]string
			rows        int
			replies     bool
		}{
			{"a pure change", "close %s", []string{"op:status"}, question.LineDo, map[string][]string{
				"fast":     {"wants", "route", "status:%s"},
				"standard": {"wants", "route", "status:%s"},
			}, 1, false},
			{"a pure question", "why is %s still open", []string{"asks"}, question.LineAsk, map[string][]string{
				"fast":     {"wants", "records", "ask_listing", "web_search", "answers:1"},
				"standard": {"wants", "records", "ask_listing", "web_search", "answers:1"},
			}, 0, true},
			{"words that ask and change", "why is %s still open, and close it", []string{"asks", "op:status"}, question.LineDo, map[string][]string{
				"fast":     {"wants", "route", "status:%s", "records", "answers:1"},
				"standard": {"wants", "route", "status:%s", "records", "ask_listing", "web_search", "answers:1"},
			}, 1, true},
		} {
			t.Run(level+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
				words := strings.ReplaceAll(tc.words, "%s", issue)
				var asked askedCalls
				writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
				testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: tc.yes, Seen: asked.seen,
					Picks: map[string]string{"status:" + issue: "done", "wants": tc.wants}}, "", testserver.AgentWrites(writer))
				page := &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}
				res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: words, Context: page}, "")
				apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
				line := apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res)
				if line.Line != tc.wants || !line.Decided {
					t.Fatalf("the first line is %+v, want %s, decided", line, tc.wants)
				}
				path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: line.Line, Level: level, Context: page})
				state := "waiting"
				if tc.rows == 0 {
					state = "done"
				}
				run := w.Reaches(t, path, state)
				rows := 0
				if run.Plan != nil {
					rows = len(run.Plan.Rows)
				}
				if rows != tc.rows || (w.Replies(t, path) != "") != tc.replies {
					t.Errorf("the run planned %d rows and replied %q, want %d rows and a reply %t", rows, w.Replies(t, path), tc.rows, tc.replies)
				}
				calls, texts := asked.all()
				var marks []string
				for _, mark := range tc.calls[level] {
					marks = append(marks, strings.ReplaceAll(mark, "%s", issue))
				}
				marked := len(calls) == len(marks) && slices.Contains(calls[0], "op:status")
				for number := range min(len(calls), len(marks)) {
					marked = marked && slices.Contains(calls[number], marks[number])
				}
				if !marked {
					t.Errorf("the line and the run made %d decisions, want %d: the line's one first and then one marked by each of %q in order:\n%s", len(calls), len(marks), marks, shownCalls(calls))
				}
				first := map[string]int{}
				for number, call := range calls {
					for _, id := range call {
						key := id + "\x00" + texts[number][id]
						if earlier, held := first[key]; held {
							t.Errorf("%s was asked in decision %d and again in decision %d:\n%s", id, earlier+1, number+1, shownCalls(calls))
							continue
						}
						first[key] = number
					}
				}
				t.Logf("%s, %s: %d decisions:\n%s", level, tc.name, len(calls), shownCalls(calls))
			})
		}
	}
}
