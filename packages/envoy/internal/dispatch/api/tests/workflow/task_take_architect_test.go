//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func taskTakesToldBy(t *testing.T, rig testserver.TaskWorkflowRig, session string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from events
		where issue_key = $1 and type = 'workflow.task.changed' and actor->>'id' = $2`, rig.Issue.Key, session)
}

func architectTake(t *testing.T, source testserver.TaskWorkflowRig, task string, architect testserver.TourCaller, request string) apitest.TaskTakeResult {
	t.Helper()
	return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the architect takes "+task,
		source.Call(t, http.MethodPost, "/tasks/"+task+"/take", architect, map[string]any{"request_id": request}), http.StatusOK))
}

func issueWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) legionkit.IssueWorkflowSnapshotForTest {
	t.Helper()
	return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow of "+rig.Issue.Key,
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
}

func TestAnArchitectTakesATaskOfAnotherIssueForItsOwnTeam(t *testing.T) {
	t.Parallel()
	source, taker, team, _ := testserver.ManualOutsideTask(t)
	architect := taker.Worker(t, "session-architect")
	request := uuid.NewString()
	grant := architectTake(t, source, "work", architect, request)
	after := issueWorkflow(t, source)
	if len(after.Attempts) != 1 || after.Attempts[0].ID != grant.Attempt || after.Attempts[0].TeamRun != team ||
		after.Attempts[0].TeamIssue != taker.Issue.Key || grant.TeamRun != team {
		t.Fatalf("the take granted %+v and stored %+v, want one attempt of team %s on %s", grant, after.Attempts, team, taker.Issue.Key)
	}
	for _, told := range []testserver.TaskWorkflowRig{source, taker} {
		if count := taskTakesToldBy(t, told, architect.Token); count != 1 {
			t.Errorf("%s was told %d times of the architect's take, want once", told.Issue.Key, count)
		}
	}
	for name, again := range map[string]string{"the same request": request, "another request": uuid.NewString()} {
		if repeated := architectTake(t, source, "work", architect, again); repeated != grant {
			t.Errorf("%s answered %+v, want the grant %+v that the team holds", name, repeated, grant)
		}
	}
	if repeated := issueWorkflow(t, source); repeated.Revision != after.Revision || len(repeated.Attempts) != 1 {
		t.Errorf("repeating the take moved the source from revision %d to %d with %d attempts", after.Revision, repeated.Revision, len(repeated.Attempts))
	}
	if count := taskTakesToldBy(t, taker, architect.Token); count != 1 {
		t.Errorf("repeating the take told the team's issue %d times, want once", count)
	}
}

func TestATakeRefusesASessionThatLeadsNoTeam(t *testing.T) {
	t.Parallel()
	source, taker, _, _ := testserver.ManualOutsideTask(t)
	architect := taker.Worker(t, "session-architect")
	take := func(rig testserver.TaskWorkflowRig, task string, as testserver.TourCaller, body map[string]any) func(*testing.T, int, string) string {
		return func(t *testing.T, status int, code string) string {
			t.Helper()
			response := rig.Call(t, http.MethodPost, "/tasks/"+task+"/take", as, apitest.WithFields(map[string]any{"request_id": uuid.NewString()}, body))
			said := response.Body.String()
			apitest.RequireRefused(t, response, status, code)
			return said
		}
	}
	take(source, "work", taker.Worker(t, "session-worker"), nil)(t, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	take(source, "work", source.Worker(t, "session-architect-elsewhere"), nil)(t, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	take(source, "absent", architect, nil)(t, http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	take(source, "work", architect, map[string]any{"request_id": "no-uuid"})(t, http.StatusBadRequest, "RUN_REPORT_INPUT")
	for name, value := range map[string]any{"team_run": uuid.NewString(), "team_issue": taker.Issue.Key, "readiness_revision": 1} {
		if said := take(source, "work", architect, map[string]any{name: value})(t, http.StatusBadRequest, "RUN_REPORT_INPUT"); !strings.Contains(said, "request_id alone") {
			t.Errorf("a take that names %s was refused with %s", name, said)
		}
	}
	if said := take(taker, "@plan", architect, nil)(t, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"); !strings.Contains(said, taker.Issue.Key) {
		t.Errorf("the take of a task of the architect's own issue was refused with %s", said)
	}
	apitest.WantStatus(t, "publish the replacement architect", taker.Call(t, http.MethodPut, "/role-holder-session-set", taker.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-replacement"}}}), http.StatusOK)
	take(source, "work", architect, nil)(t, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	replacement := taker.Worker(t, "session-replacement")
	apitest.SetIssueStatus(t, taker.Handler, taker.Issue.Key, "backlog")
	if said := take(source, "work", replacement, nil)(t, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"); !strings.Contains(said, "active") {
		t.Errorf("the take of a team whose issue is parked was refused with %s", said)
	}
	if state := source.Snapshot(t); len(state.Attempts) != 0 {
		t.Fatalf("the refused takes stored %+v", state.Attempts)
	}
}

func TestAnArchitectsTakeLeavesATaskThatAnotherTeamHolds(t *testing.T) {
	t.Parallel()
	source, _, _, takeByDaemon := testserver.ManualOutsideTask(t)
	held := takeByDaemon()
	other, _ := testserver.ActiveTaskTeam(t, source.RouteTour)
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/work/take", other.Worker(t, "session-architect"),
		map[string]any{"request_id": uuid.NewString()}), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if state := source.Snapshot(t); len(state.Attempts) != 1 || state.Attempts[0].ID != held {
		t.Fatalf("the refused take changed the holder %s: %+v", held, state.Attempts)
	}
}

func TestAnArchitectsFirstTakeAlsoTakesItsTeamsPlanTask(t *testing.T) {
	t.Parallel()
	for name, working := range map[string]bool{"a team on its default plan": true, "a team without a task yet": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, _, _, _ := testserver.ManualOutsideTask(t)
			issue := source.RouteTour.Issue(t)
			taker := testserver.TaskWorkflowRig{RouteTour: source.RouteTour, Issue: issue,
				Daemon: testserver.OutageByItsDaemon(t, source.RouteTour, core.LegionProjectOfForTest(issue.Key), nil).As}
			taker.SetPlan(t, map[string]any{"id": "own", "role": "implementer"}, map[string]any{"id": "next", "role": "implementer"})
			testserver.ActivateTaskTeamIssue(t, taker)
			run := ""
			if working {
				run = uuid.NewString()
				taker.Take(t, "own", run)
			}
			architect := taker.Worker(t, "session-architect")
			apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/absent/take", architect,
				map[string]any{"request_id": uuid.NewString()}), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
			if plan := issueWorkflow(t, taker).PlanCustody; plan == nil || plan.Attempt != "" || !plan.Ready {
				t.Fatalf("a refused take left the team's plan task %+v, want it free", plan)
			}

			request := uuid.NewString()
			grant := architectTake(t, source, "work", architect, request)
			if working && grant.TeamRun != run {
				t.Errorf("the take runs under %s, want the team's run %s", grant.TeamRun, run)
			}
			if plan := issueWorkflow(t, taker).PlanCustody; plan == nil || plan.Attempt == "" || plan.TeamRun != grant.TeamRun {
				t.Errorf("the take under run %s left the team's plan task %+v, want it held under that run", grant.TeamRun, plan)
			}
			if state := source.Snapshot(t); len(state.Attempts) != 1 || state.Attempts[0].ID != grant.Attempt {
				t.Errorf("the take granted %+v and stored %+v", grant, state.Attempts)
			}
			for _, again := range []string{request, uuid.NewString()} {
				if repeated := architectTake(t, source, "work", architect, again); repeated != grant {
					t.Errorf("the repeated take answered %+v, want the grant %+v that the team holds", repeated, grant)
				}
			}
			for _, told := range []testserver.TaskWorkflowRig{source, taker} {
				if count := taskTakesToldBy(t, told, architect.Token); count != 1 {
					t.Errorf("%s was told %d times of the architect's take, want once", told.Issue.Key, count)
				}
			}
			apitest.RequireRefused(t, taker.Call(t, http.MethodPost, "/tasks/next/take", taker.Daemon,
				apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), taker.Revision(t, "next"))), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
			taker.Take(t, "next", grant.TeamRun)
		})
	}
}
