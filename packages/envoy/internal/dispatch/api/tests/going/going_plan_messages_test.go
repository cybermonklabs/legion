//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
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
