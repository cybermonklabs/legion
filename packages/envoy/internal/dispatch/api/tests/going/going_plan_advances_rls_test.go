//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestACommandPlanGivesALimitedMemberNoStrategicPriority(t *testing.T) {
	t.Parallel()
	for kind, reads := range map[string]bool{"restricted": false, "full": true} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const goal = "goal-of-the-ferry"
			w := testserver.NewCommandWitness(t)
			apitest.CreateTestPriority(t, w.Bob, map[string]any{"id": goal, "title": "Run the ferry on time"}, "")
			under := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			bare := apitest.CreatedIssue(t, "the issue under no goal",
				apitest.CreateIssueUnder(t, w.Alice, apitest.CommandWitnessProject, "Ferry prices", "", nil)).Key
			apitest.RequireCommandStatus(t, "put the issue under the goal", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
				"/api/v2/issues/"+under, map[string]any{"advances": []string{goal}}, ""), http.StatusOK)
			testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, kind, apitest.CommandWitnessProject)

			requireStored := func(stage, title string, goals ...string) {
				t.Helper()
				response := apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/"+under, nil, "")
				apitest.RequireCommandStatus(t, "read the issue "+stage, response, http.StatusOK)
				issue := apitest.DecodeBody[model.Issue](t, response)
				var held []string
				for _, advance := range issue.Advances {
					held = append(held, advance.ID)
				}
				if issue.Title != title || !slices.Equal(held, goals) {
					t.Errorf("%s the issue is %q under %v, want %q under %v", stage, issue.Title, held, title, goals)
				}
			}
			change := func(issue, title string) agentwire.PlanChange {
				return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{
					"issue": issue, "title": title, "advances": []string{}})}
			}
			path, client := w.Propose(t, "Rename the ferry work", change(under, "Summer timetable"), change(bare, "Summer prices"))
			noteRunSources(t, w.Db, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
			plan := w.ReadPlan(t, path)
			type advances struct {
				IDs      []string `json:"ids"`
				Revision int64    `json:"revision"`
			}
			var shown [2]advances
			for row := range shown {
				var before struct {
					Advances *advances `json:"advances"`
				}
				if err := json.Unmarshal(plan.Rows[row].Before, &before); err != nil || before.Advances == nil {
					t.Fatalf("row %d shows no priorities before the change: %s, %v", row, plan.Rows[row].Before, err)
				}
				shown[row] = *before.Advances
			}
			if len(shown[1].IDs) != 0 || shown[1].Revision != 0 {
				t.Fatalf("the plan shows %+v for the issue under no goal, want none at revision 0", shown[1])
			}
			if reads {
				if !slices.Equal(shown[0].IDs, []string{goal}) || shown[0].Revision == 0 {
					t.Errorf("the plan shows a full member %+v, want %s and its revision", shown[0], goal)
				}
			} else if len(shown[0].IDs) != 0 || shown[0].Revision != 0 {
				t.Errorf("the plan shows a limited member %+v for the issue under a goal, want what it shows for one under none", shown[0])
			}

			reviewed := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
			apitest.RequireCommandStatus(t, "approve the plan", reviewed, http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
			if reads {
				requireStored("after the full member's change", "Summer timetable")
			} else {
				requireStored("after the limited member's change", "Summer timetable", goal)
			}
			undone := apitest.ReverseCommand(w.Alice, path)
			apitest.RequireCommandStatus(t, "undo the plan", undone, http.StatusOK)
			requireStored("after the undo", "Ferry timetable", goal)
			for answer, body := range map[string]string{
				"plan": string(apitest.CommandJSON(t, plan)), "review": reviewed.Body.String(), "undo": undone.Body.String(),
			} {
				if !reads && strings.Contains(body, goal) {
					t.Errorf("the %s names %s to a limited member: %s", answer, goal, body)
				}
			}
		})
	}
}

// noteRunSources stores the run as one that names the projects of all that it read. Only from that shape on does the
// policy of its plan admit a reader who sees fewer than every project, and a new run has an earlier shape.
func noteRunSources(t *testing.T, database *store.Store, run string) {
	t.Helper()
	apitest.SeedExec(t, database, "the run's shape", `update going_runs set shape = $2 where id = $1::uuid`, run, store.GoingRunShapeWithSources)
	for _, table := range []string{"going_plans", "going_plan_rows"} {
		apitest.SeedExec(t, database, "the keys of "+table, `update `+table+` set copied_project_keys = null where run_id = $1::uuid`, run)
	}
}
