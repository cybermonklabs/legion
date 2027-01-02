//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type barMessage struct {
	Body   string      `json:"body"`
	Target string      `json:"target"`
	Author model.Actor `json:"author"`
}

func barMessagesSaying(t *testing.T, w testserver.CommandWitness, path, body string) []barMessage {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read "+path, res, http.StatusOK)
	var tree any
	if err := json.Unmarshal(res.Body.Bytes(), &tree); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var found []barMessage
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			if node["body"] == body && node["author"] != nil {
				raw, _ := json.Marshal(node)
				var message barMessage
				if err := json.Unmarshal(raw, &message); err != nil {
					t.Fatalf("a message of %s: %v", path, err)
				}
				found = append(found, message)
				return
			}
			for _, child := range node {
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(tree)
	return found
}

func requireBarsMessage(t *testing.T, found []barMessage, run, target string) {
	t.Helper()
	if len(found) != 1 {
		t.Fatalf("after approval the read holds %d such messages, want 1: %+v", len(found), found)
	}
	made := found[0]
	if made.Author.ID != apitest.CommandWitnessAlice || made.Author.Act == nil || made.Author.Act.Agent != model.ActAgentCommandBar || made.Author.Act.Run != run {
		t.Fatalf("the message's author is %q with the mark %+v, want %s with the command bar's mark of run %s", made.Author.ID, made.Author.Act, apitest.CommandWitnessAlice, run)
	}
	if target != "" && made.Target != target {
		t.Fatalf("the message goes to %q, want %q", made.Target, target)
	}
}

func TestACommandBarMessageIsWrittenOnApprovalAsThePersonWithTheBarsMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		send, read   func(issue string) string
	}{
		{"on an issue", "session:legion-ferry-1",
			func(issue string) string { return "/api/v2/issues/" + issue + "/messages" },
			func(issue string) string { return "/api/v1/issues/" + issue + "/messages" }},
		{"to a session on no issue", "",
			func(string) string { return "/api/v2/agents/legion-ferry-1/messages" },
			func(string) string { return "/api/v2/agents/legion-ferry-1/messages" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			body := "Keep the winter times, " + tc.name + "."
			sent := map[string]any{"body": body, "delivery": "aside"}
			if tc.target != "" {
				sent["target"] = tc.target
			}
			path, client := w.Propose(t, "Tell the agent to keep the winter times", apitest.CommandCall(t, http.MethodPost, tc.send(issue), sent))
			plan := w.ReadPlan(t, path)
			if len(plan.Rows) != 1 || plan.Rows[0].Class != "call" || plan.Rows[0].Undoable {
				t.Fatalf("the plan holds %+v, want one call row with no Undo", plan.Rows)
			}
			if before := barMessagesSaying(t, w, tc.read(issue), body); len(before) != 0 {
				t.Fatalf("before approval the read holds %+v", before)
			}
			apitest.RequireCommandStatus(t, "approve the message", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			requireBarsMessage(t, barMessagesSaying(t, w, tc.read(issue), body), plan.Run, tc.target)
		})
	}
}

func TestTheTypedWorkflowSendsAnIssuesMessageToTheSessionThatHoldsItsClaim(t *testing.T) {
	t.Parallel()
	const holder, other = "session-impl-02", "session-oncall-01"
	listener, _ := apitest.SessionsListener(t, `[{"session_id":"`+holder+`","title":"Implementer","last_seen":200},`+
		`{"session_id":"`+other+`","title":"On-call agent","last_seen":100}]`)
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), EnvoyURL: listener})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "let a session hold the issue's claim", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text),
		claimed_at = now() where key = $1`, issue, holder)
	const body = "Are you stuck on the bucket list?"
	var asked sync.Mutex
	var criteria []string
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:body"},
		Picks: map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/messages", "path:key": issue, "value:target": holder},
		Seen: func(request []byte) {
			asked.Lock()
			defer asked.Unlock()
			criteria = append(criteria, string(request))
		},
	}, `{"body":"`+body+`"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "tell the agent on " + issue + ": are you stuck on the bucket list?", Line: "do"})
	run := w.Reaches(t, path, "waiting")
	if run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run waits on %+v with the reply %q, want one row", run.Plan, w.Replies(t, path))
	}
	var call struct {
		Body map[string]any `json:"body"`
	}
	if err := json.Unmarshal(run.Plan.Rows[0].Arguments, &call); err != nil || call.Body["target"] != "session:"+holder {
		t.Fatalf("the row sends %s (%v), want it to go to session:%s alone", run.Plan.Rows[0].Arguments, err, holder)
	}
	asked.Lock()
	offered := strings.Join(criteria, "\n")
	asked.Unlock()
	if !strings.Contains(offered, holder+": Implementer, which holds the claim of "+issue) {
		t.Fatalf("the target was not offered with %s as the holder of %s's claim: %s", holder, issue, offered)
	}
	if strings.Contains(offered, other+": On-call agent, which holds the claim") {
		t.Fatalf("the target was offered with %s as a holder of the claim: %s", other, offered)
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	requireBarsMessage(t, barMessagesSaying(t, w, "/api/v1/issues/"+issue+"/messages", body), strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), "session:"+holder)
}

func TestThePlannerOffersTheSessionThatItsPersonNamesBeyondTheFirstTwoHundred(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, words, session string }{
		{"a session named by its title", "tell Harbour crew 250 on %s: check the timetable again", "ses-250"},
		{"the session that holds the issue's claim", "tell the agent on %s: check the timetable again", "ses-260"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := apitest.SessionsListener(t, harbourSessions(300))
			w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), EnvoyURL: listener})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			apitest.SeedExec(t, w.Db, "let a session hold the issue's claim", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', 'ses-260'),
				claimed_at = now() where key = $1`, issue)
			var asked sync.Mutex
			var criteria []string
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
				Yes:   []string{"instructs", "touch:body"},
				Picks: map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/messages", "path:key": issue, "value:target": tc.session},
				Seen: func(request []byte) {
					asked.Lock()
					defer asked.Unlock()
					criteria = append(criteria, string(request))
				},
			}, `{"body":"Check the timetable again."}`)
			path := w.Ask(t, going.GoingRunInputForTest{Words: fmt.Sprintf(tc.words, issue), Line: "do"})
			run := w.Reaches(t, path, "waiting")
			asked.Lock()
			offered := strings.Join(criteria, "\n")
			asked.Unlock()
			if !strings.Contains(offered, "ses-260: Harbour crew 260, which holds the claim of "+issue) {
				t.Errorf("the target was not offered with ses-260 as the holder of the claim of %s", issue)
			}
			var call struct {
				Body map[string]any `json:"body"`
			}
			if run.Plan == nil || len(run.Plan.Rows) != 1 || json.Unmarshal(run.Plan.Rows[0].Arguments, &call) != nil || call.Body["target"] != "session:"+tc.session {
				t.Fatalf("the run waits on %+v, want one row that sends the message to session:%s", run.Plan, tc.session)
			}
		})
	}
}

type rosterPlan struct {
	w        testserver.CommandWitness
	run      going.GoingRunWithPlanForTest
	calls    int
	last     int
	atParts  int
	asked    []string
	failed   []string
	answered []string
}

func planOnRoster(t *testing.T, sessions int, level string, picks map[string]string, faultOn string, spent int) rosterPlan {
	t.Helper()
	listener, _ := apitest.SessionsListener(t, harbourSessions(sessions))
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), EnvoyURL: listener})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	path := w.Ask(t, going.GoingRunInputForTest{Words: "tell Harbour crew 120 on " + issue + ": check the timetable again", Line: "do", Level: level})
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	if spent > 0 {
		apitest.SeedExec(t, w.Db, "spend calls of the run", `update going_runs set budget_used = jsonb_set(coalesce(budget_used, '{}'), '{calls}', to_jsonb($2::int))
			where id = $1::uuid`, id, spent)
	}
	all := map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/messages", "path:key": issue}
	maps.Copy(all, picks)
	counted := `select coalesce((budget_used->>'calls')::int, 0) from going_runs where id = $1::uuid`
	var (
		guard sync.Mutex
		plan  = rosterPlan{w: w}
	)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes: []string{"instructs", "touch:body"}, Picks: all, FaultOn: faultOn,
		Seen: func(body []byte) {
			var asked struct{ Questions map[string]json.RawMessage }
			if json.Unmarshal(body, &asked) != nil {
				return
			}
			calls := testserver.RunCount(t, w, counted, id)
			guard.Lock()
			defer guard.Unlock()
			if asked.Questions["value:target"] != nil {
				plan.last++
			}
			if asked.Questions["value:target#1"] != nil && plan.atParts == 0 {
				plan.atParts = calls
			}
			ids := slices.Sorted(maps.Keys(asked.Questions))
			for _, question := range ids {
				if faultOn != "" && strings.Contains(string(body), faultOn) {
					plan.failed = append(plan.failed, fmt.Sprintf("%d %s", calls, question))
				} else {
					plan.answered = append(plan.answered, fmt.Sprintf("%d %s", calls, question))
				}
			}
			plan.asked = append(plan.asked, fmt.Sprintf("%d: %s", calls, strings.Join(ids, " ")))
		},
	}, `{"body":"Check the timetable again."}`)
	plan.run = w.Settled(t, path)
	plan.calls = testserver.RunCount(t, w, counted, id)
	guard.Lock()
	defer guard.Unlock()
	return plan
}

func messageTarget(run going.GoingRunWithPlanForTest) string {
	var call struct {
		Body struct {
			Target string `json:"target"`
		} `json:"body"`
	}
	if run.Plan == nil || len(run.Plan.Rows) != 1 || json.Unmarshal(run.Plan.Rows[0].Arguments, &call) != nil {
		return ""
	}
	return call.Body.Target
}

func twoPartsName() map[string]string {
	picks := map[string]string{"value:target": "ses-120"}
	for n := range 20 {
		picks[fmt.Sprintf("value:target#%d", n+1)] = "ses-900"
	}
	return picks
}

func TestAFastPlanChoosesASessionOfARosterOfThousandsWithinItsCalls(t *testing.T) {
	t.Parallel()
	for _, sessions := range []int{1001, 3000} {
		for _, tc := range []struct {
			name  string
			picks map[string]string
			last  int
		}{
			{"one part names it", map[string]string{"value:target": "ses-120"}, 0},
			{"two parts name one", twoPartsName(), 1},
		} {
			t.Run(fmt.Sprintf("%d sessions, %s", sessions, tc.name), func(t *testing.T) {
				t.Parallel()
				plan := planOnRoster(t, sessions, "fast", tc.picks, "", 0)
				if plan.run.State != "waiting" || messageTarget(plan.run) != "session:ses-120" || plan.last != tc.last {
					t.Fatalf("a fast run on %d sessions is %s (%s) after %d calls and %d last questions, want a plan that messages session:ses-120 after %d; the decisions asked, each after the calls then counted:\n%s",
						sessions, plan.run.State, testserver.StopReason(plan.run), plan.calls, plan.last, tc.last, strings.Join(plan.asked, "\n"))
				}
			})
		}
	}
}

func TestALastQuestionAfterThePartsIsACallOfItsOwn(t *testing.T) {
	t.Parallel()
	one := planOnRoster(t, 1001, "standard", map[string]string{"value:target": "ses-120"}, "", 0)
	if one.run.State != "waiting" || messageTarget(one.run) != "session:ses-120" || one.last != 0 || one.atParts == 0 {
		t.Fatalf("where one part names the session, the run is %s with target %q after %d last questions, the parts asked after %d calls; want a plan to session:ses-120 and no last question",
			one.run.State, messageTarget(one.run), one.last, one.atParts)
	}
	limit := goingrun.LevelOf("standard").Calls
	for _, tc := range []struct {
		name    string
		spent   int
		last    int
		stopped bool
	}{
		{"with calls left", 0, 1, false},
		{"with one call left after the parts", limit - one.atParts - 1, 1, one.calls > one.atParts},
		{"with no call left after the parts", limit - one.atParts, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := planOnRoster(t, 1001, "standard", twoPartsName(), "", tc.spent)
			if plan.last != tc.last {
				t.Errorf("the run asked %d last questions, want %d; the decisions asked, each after the calls then counted:\n%s", plan.last, tc.last, strings.Join(plan.asked, "\n"))
			}
			if tc.stopped {
				testserver.RequireStoppedAtBound(t, plan.w, plan.run, "CALL_BUDGET")
				return
			}
			if plan.calls != one.calls+1+tc.spent || plan.run.State != "waiting" || messageTarget(plan.run) != "session:ses-120" {
				t.Errorf("the run is %s (%s) with target %q after %d calls, want a plan to session:ses-120 after %d, one more than where one part names it",
					plan.run.State, testserver.StopReason(plan.run), messageTarget(plan.run), plan.calls, one.calls+1+tc.spent)
			}
		})
	}
}

func TestAPartThatStaysFailedGivesNoChoiceOfTheOtherParts(t *testing.T) {
	t.Parallel()
	plan := planOnRoster(t, 3000, "standard", map[string]string{"value:target": "ses-120"}, `"ses-2900":`, 0)
	call := ""
	for _, asked := range plan.failed {
		at, question, _ := strings.Cut(asked, " ")
		if !strings.HasPrefix(question, "value:target#") {
			t.Fatalf("the request that failed asked %v, want parts of the roster alone", plan.failed)
		}
		call = at
	}
	if call == "" || !slices.Contains(plan.answered, call+" path:key") || !slices.ContainsFunc(plan.answered, func(asked string) bool { return strings.HasPrefix(asked, call+" value:target#") }) {
		t.Fatalf("the requests that failed asked %v and the answered ones %v, want a part of the roster failed beside the answered issue and other parts of its call", plan.failed, plan.answered)
	}
	if target := messageTarget(plan.run); target != "" || plan.last != 0 {
		t.Errorf("with the part of ses-2900 failing, the run is %s with target %q after %d last questions, want no session chosen", plan.run.State, target, plan.last)
	}
}
