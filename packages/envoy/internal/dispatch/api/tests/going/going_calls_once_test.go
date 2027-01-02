//go:build testhooks

package going_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestARunTakesOnlyTheFirstLineItsOwnReaderRead: the command bar reads the first line of the words
// with one credential, and a run of the same words on the same page starts with another or the same.
// The run takes the line's answers, and asks the line's decision no more, only where the line is its
// reader's as a run is its asker's: the person at their own sign-in takes what they read at any sign-in
// of theirs, behind a front door too, and a personal token takes only what it read itself. Another
// person, another token, the person's token after their sign-in or their sign-in after a token ask the
// decision again.
func TestARunTakesOnlyTheFirstLineItsOwnReaderRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reads, asks string
		front, takes      bool
	}{
		{name: "the same sign-in", reads: "sign-in", asks: "sign-in", takes: true},
		{name: "another sign-in of the person", reads: "sign-in", asks: "another sign-in", takes: true},
		{name: "behind the front door", reads: "sign-in", asks: "sign-in", front: true, takes: true},
		{name: "the same personal token", reads: "token", asks: "token", takes: true},
		{name: "a personal token after the sign-in", reads: "sign-in", asks: "token"},
		{name: "the sign-in after a personal token", reads: "token", asks: "sign-in"},
		{name: "another personal token", reads: "token", asks: "another token"},
		{name: "another person", reads: "sign-in", asks: "bob"},
		{name: "another person behind the front door", reads: "sign-in", asks: "bob", front: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var w testserver.CommandWitness
			if tc.front {
				w = testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{})
			} else {
				w = testserver.NewCommandWitness(t)
			}
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
			words := "close " + issue
			var asked askedCalls
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Seen: asked.seen,
				Picks: map[string]string{"status:" + issue: "done", "wants": question.LineDo}}, "")
			tokens := map[string]string{}
			send := func(who, method, path string, body any) *httptest.ResponseRecorder {
				t.Helper()
				switch who {
				case "sign-in":
					return apitest.DispatchRequest(t, w.Alice, method, path, body, "")
				case "another sign-in":
					again, _ := signInAgain(t, w, apitest.CommandWitnessAlice)
					return apitest.DispatchRequest(t, again, method, path, body, "")
				case "bob":
					return apitest.DispatchRequest(t, w.Bob, method, path, body, "")
				}
				if tokens[who] == "" {
					tokens[who] = apitest.MintPersonalToken(t, w.Alice, "", "command bar "+who, nil).Token
				}
				return apitest.AgentRequest(t, w.Handler, method, path, body, tokens[who])
			}
			page := &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}
			res := send(tc.reads, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: words, Context: page})
			apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
			if line := apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res); line.Line != question.LineDo || !line.Decided {
				t.Fatalf("the first line is %+v, want do, decided", line)
			}
			res = send(tc.asks, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Line: question.LineDo, Level: "fast", Context: page})
			apitest.RequireCommandStatus(t, "start the run", res, http.StatusCreated)
			run := apitest.DecodeBody[struct{ ID string }](t, res).ID
			state := testwait.Until(t, "the run to plan", func() (string, bool) {
				var state string
				if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state, state == "waiting" || goingrun.Ended(state)
			})
			calls, _ := asked.all()
			lines := 0
			for _, call := range calls {
				if slices.Contains(call, "wants") {
					lines++
				}
			}
			t.Logf("the run is %s after %d decisions, %d of them the first line's:\n%s", state, len(calls), lines, shownCalls(calls))
			if state != "waiting" {
				t.Fatalf("the run is %s, want it waiting with its plan", state)
			}
			if want := map[bool]int{true: 1, false: 2}[tc.takes]; lines != want {
				t.Fatalf("a line read at %s and a run asked at %s asked the first line's decision %d times, want %d", tc.reads, tc.asks, lines, want)
			}
		})
	}
}
