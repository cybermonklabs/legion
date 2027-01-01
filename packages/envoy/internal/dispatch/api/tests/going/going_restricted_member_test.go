//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testwait"
)

const carol = "carol@d.example"

func memberWitness(t *testing.T, kind string) (testserver.CommandWitness, string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	apitest.SeedExec(t, w.Db, "nobody has the issue", `update issues set assignee = null where key = $1`, issue)
	apitest.SeedExec(t, w.Db, "bob owns the project", `update projects set owner = $1 where key = $2`, apitest.CommandWitnessBob, apitest.CommandWitnessProject)
	testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), carol, "full", "")
	testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, kind, apitest.CommandWitnessProject)
	return w, issue
}

func TestARestrictedMemberWhoMayEditAnIssueGetsThePlanAFullMemberGets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		decisions   func(issue string) *apitest.ScriptedDecisions
		writes      string
		after       string
	}{
		{name: "a new status", words: "close %s",
			decisions: func(issue string) *apitest.ScriptedDecisions {
				return &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}
			}, after: `"done"`},
		{name: "the member as assignee", words: "assign %s to me",
			decisions: func(issue string) *apitest.ScriptedDecisions {
				return &apitest.ScriptedDecisions{Yes: []string{"op:assignee"}, Picks: map[string]string{"assignee:" + issue: apitest.CommandWitnessAlice}}
			}, after: apitest.CommandWitnessAlice},
		{name: "the project's owner as assignee", words: "assign %s to bob",
			decisions: func(issue string) *apitest.ScriptedDecisions {
				return &apitest.ScriptedDecisions{Yes: []string{"op:assignee"}, Picks: map[string]string{"assignee:" + issue: apitest.CommandWitnessBob}}
			}, after: apitest.CommandWitnessBob},
		{name: "a comment", words: "comment on %s that the ferry shipped on time",
			decisions: func(issue string) *apitest.ScriptedDecisions {
				return &apitest.ScriptedDecisions{Yes: []string{"instructs", "touch:body"},
					Picks: map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/comments", "path:key": issue}}
			}, writes: `{"body":"The ferry shipped on time."}`, after: "The ferry shipped on time."},
	} {
		for _, kind := range []string{"full", "restricted"} {
			t.Run(tc.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				w, issue := memberWitness(t, kind)
				testserver.StartChangePlanner(t, w.Server, tc.decisions(issue), tc.writes)
				path := w.Ask(t, going.GoingRunInputForTest{Words: strings.ReplaceAll(tc.words, "%s", issue), Line: "do"})
				run := testwait.Until(t, "the run to plan or answer", func() (going.GoingRunWithPlanForTest, bool) {
					res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
					apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
					run := apitest.DecodeBody[going.GoingRunWithPlanForTest](t, res)
					return run, run.State != "queued" && run.State != "working"
				})
				if run.State != "waiting" || run.Plan == nil || len(run.Plan.Rows) != 1 {
					t.Fatalf("a %s member's run is %s with plan %+v and reply %q; want it waiting on one row", kind, run.State, run.Plan, w.Replies(t, path))
				}
				if row := run.Plan.Rows[0]; !strings.Contains(string(row.After)+row.Says, tc.after) {
					t.Errorf("a %s member's row says %q after %s; want %s", kind, row.Says, row.After, tc.after)
				}
			})
		}
	}
	t.Run("a person whom the member may not list", func(t *testing.T) {
		t.Parallel()
		w, issue := memberWitness(t, "restricted")
		testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:assignee"},
			Picks: map[string]string{"assignee:" + issue: "unlisted"}}, "")
		path := w.Ask(t, going.GoingRunInputForTest{Words: "assign " + issue + " to carol", Line: "do"})
		if run := w.Reaches(t, path, "done"); run.Plan != nil {
			t.Fatalf("a restricted member's change for a person she may not list made a plan: %+v", run.Plan)
		}
		if got := w.Replies(t, path); !strings.Contains(got, "I cannot read every person for you") {
			t.Errorf("reply = %q, want it to say that not every person could be read for her", got)
		}
	})
	t.Run("a question", func(t *testing.T) {
		t.Parallel()
		w, issue := memberWitness(t, "restricted")
		c := w.Converse(t, w.Alice)
		given := c.Ask(t, "what is open in "+apitest.CommandWitnessProject, "One issue is open.", &apitest.ScriptedDecisions{})
		if !strings.Contains(given, issue) {
			t.Errorf("a restricted member's question gave the writer %q, without %s", given, issue)
		}
	})
}
