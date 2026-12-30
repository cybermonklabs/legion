//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goalOfTheFerry = "goal-of-the-ferry"

type planAdvances struct {
	IDs      []string `json:"ids"`
	Revision int64    `json:"revision"`
}

func readPlanAdvances(t *testing.T, value json.RawMessage) planAdvances {
	t.Helper()
	var body struct {
		Advances *planAdvances `json:"advances"`
	}
	if err := json.Unmarshal(value, &body); err != nil || body.Advances == nil {
		t.Fatalf("the value holds no priorities: %s, %v", value, err)
	}
	return *body.Advances
}

func issueUnderTheGoal(t *testing.T, w testserver.CommandWitness) model.Issue {
	t.Helper()
	apitest.CreateTestPriority(t, w.Bob, map[string]any{"id": goalOfTheFerry, "title": "Run the ferry on time"}, "")
	key := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.RequireCommandStatus(t, "put the issue under the goal", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+key, map[string]any{"advances": []string{goalOfTheFerry}}, ""), http.StatusOK)
	issue := requireIssueUnder(t, w, "at the start", key, "Ferry timetable", goalOfTheFerry)
	if issue.AdvancesRevision == 0 {
		t.Fatal("the issue under a goal has no revision of its priorities")
	}
	return issue
}

func requireIssueUnder(t *testing.T, w testserver.CommandWitness, stage, key, title string, goals ...string) model.Issue {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/"+key, nil, "")
	apitest.RequireCommandStatus(t, "read the issue "+stage, response, http.StatusOK)
	issue := apitest.DecodeBody[model.Issue](t, response)
	var held []string
	for _, advance := range issue.Advances {
		held = append(held, advance.ID)
	}
	if issue.Title != title || !slices.Equal(held, goals) {
		t.Errorf("%s the issue is %q under %v, want %q under %v", stage, issue.Title, held, title, goals)
	}
	return issue
}

func leaveTheGoal(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "title": "Summer timetable", "advances": []string{}})}
}

func seedAlice(t *testing.T, w testserver.CommandWitness, kind string) {
	t.Helper()
	testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, kind, apitest.CommandWitnessProject)
}

func TestACommandPlanReplacesAnIssuesPrioritiesAndItsUndoGivesThemBack(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	plan := w.ReadPlan(t, path)
	if before := readPlanAdvances(t, plan.Rows[0].Before); !slices.Equal(before.IDs, []string{goalOfTheFerry}) || before.Revision != issue.AdvancesRevision {
		t.Errorf("the plan shows %+v before the change, want %s at revision %d", before, goalOfTheFerry, issue.AdvancesRevision)
	}
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	requireIssueUnder(t, w, "after the change", issue.Key, "Summer timetable")
	apitest.RequireCommandStatus(t, "undo the plan", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	requireIssueUnder(t, w, "after the undo", issue.Key, "Ferry timetable", goalOfTheFerry)
}

func TestACommandPlanHoldsThePrioritiesThatItsPersonReads(t *testing.T) {
	t.Parallel()
	for kind, reads := range map[string]bool{"restricted": false, "full": true} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := issueUnderTheGoal(t, w)
			seedAlice(t, w, kind)
			created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "Rename the ferry work"}, "")
			apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
			run := apitest.DecodeBody[struct{ ID string }](t, created).ID
			client, request := testserver.E4Lease(t, w.Server, run)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the ferry work", Changes: []agentwire.PlanChange{leaveTheGoal(t, issue.Key)}}
			answer, err := client.Call(t.Context(), request)
			if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("propose the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			var plan agentwire.PlanAnswer
			if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != 1 {
				t.Fatalf("the plan has not one row: %s, %v", answer.Body, err)
			}
			var stored json.RawMessage
			if err := w.Db.Pool.QueryRow(t.Context(), `select shown->'before' from going_plan_rows where run_id = $1::uuid`, run).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			want := planAdvances{}
			if reads {
				want = planAdvances{IDs: []string{goalOfTheFerry}, Revision: issue.AdvancesRevision}
			}
			for place, value := range map[string]json.RawMessage{"answer": plan.Rows[0].Now, "stored plan": stored} {
				if held := readPlanAdvances(t, value); !slices.Equal(held.IDs, want.IDs) || held.Revision != want.Revision {
					t.Errorf("the %s of a %s member holds the priorities %+v, want %+v", place, kind, held, want)
				}
			}
		})
	}
}

func TestAnApprovedWriteStoresThePrioritiesThatItsPersonReads(t *testing.T) {
	t.Parallel()
	for kind, changed := range map[string][]string{"restricted": {"title"}, "full": {"title", "advances"}} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := issueUnderTheGoal(t, w)
			seedAlice(t, w, kind)
			var stored *goingplan.Effect
			approved := &core.GoingRouteMutation{Item: issue.Key, Fields: []string{"title", "advances"}, Sequence: &issue.LastSeq,
				Keep: func(_ context.Context, _ pgx.Tx, effect *goingplan.Effect, _ int) error {
					stored = effect
					return nil
				}}
			request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+issue.Key,
				map[string]any{"title": "Summer timetable", "advances": []string{}, "advances_revision": issue.AdvancesRevision}, "")
			request.AddCookie(w.AliceCookie)
			response := httptest.NewRecorder()
			w.Handler.ServeHTTP(response, request.WithContext(core.WithGoingMutationForTest(request.Context(), approved)))
			apitest.RequireCommandStatus(t, "write the approved row", response, http.StatusOK)
			if stored == nil || !slices.Equal(stored.Fields, changed) {
				t.Fatalf("the write of a %s member stores the effect %+v, want one on %v", kind, stored, changed)
			}
			if effect := string(apitest.CommandJSON(t, stored)); strings.Contains(effect, goalOfTheFerry) != (kind == "full") {
				t.Errorf("the write of a %s member stores the effect %s", kind, effect)
			}
		})
	}
}

func TestACommandPlanOfAMemberWhoBecameLimitedShowsNoPriorityAndItsUndoWritesNone(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	noteRunSources(t, w.Db, plan.Run)
	seedAlice(t, w, "restricted")

	row := w.ReadPlan(t, path).Rows[0]
	for place, value := range map[string]json.RawMessage{"before": row.Before, "after": row.After} {
		if held := readPlanAdvances(t, value); len(held.IDs) != 0 || held.Revision != 0 {
			t.Errorf("the plan shows a limited member the priorities %+v %s the change", held, place)
		}
	}
	response := apitest.ReverseCommand(w.Alice, path)
	apitest.RequireCommandStatus(t, "undo the plan", response, http.StatusOK)
	undone := map[string]bool{}
	for _, line := range apitest.DecodeBody[goingplan.Undo](t, response).Lines {
		for _, field := range line.Fields {
			undone[field.Field] = field.OK
		}
	}
	if want := map[string]bool{"title": true, "advances": false}; !maps.Equal(undone, want) {
		t.Errorf("the undo of a limited member reverses %v, want %v", undone, want)
	}
	requireIssueUnder(t, w, "after the undo", issue.Key, "Ferry timetable")
}

// noteRunSources finishes the keys of a run's plan as a run that names the projects of all that it read has them, for
// the policy of a plan with unfinished keys admits only a reader of every project. The run keeps its own shape, since a
// server leases no run of a later one.
func noteRunSources(t *testing.T, database *store.Store, run string) {
	t.Helper()
	apitest.SeedExec(t, database, "note the run's sources", `update going_runs set shape = $2 where id = $1::uuid`, run, store.GoingRunShapeWithSources)
	for _, table := range []string{"going_plans", "going_plan_rows", "going_plan_landings", "going_run_steps", "going_run_events"} {
		apitest.SeedExec(t, database, "the keys of "+table, `update `+table+` set copied_project_keys = null where run_id = $1::uuid`, run)
	}
	apitest.SeedExec(t, database, "give the run its shape back", `update going_runs set shape = $2 where id = $1::uuid`, run, goingrun.Shape)
}
