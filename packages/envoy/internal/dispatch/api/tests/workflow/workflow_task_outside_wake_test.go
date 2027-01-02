//go:build testhooks

package workflow_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A daemon that holds a task for another project's issue reads nothing of that project on the bus, so
// each event of the source that can end or change the grant must wake the holder's own issue. Where
// the source turned private the holder is told too, by a wake that names only the holder's issue.
func TestEachChangeOfAnOutsideSourceWakesTheIssueThatHoldsItsTask(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hidden bool
		read   int
	}{
		{"both projects open", false, http.StatusOK},
		{"the source private", true, http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			source := testserver.NewTaskWorkflowRig(t)
			tour, project := source.RouteTour, core.LegionProjectOfForTest(source.Issue.Key)
			dropped, closed, freed := apitest.GraphTask("dropped"), apitest.GraphTask("closed"), apitest.GraphTask("freed")
			source.SetPlan(t, dropped, closed, freed)
			testserver.SetDefaultRepository(t, source.Handler, project, "acme/source")
			client := testserver.RunTaskDependencyOutbox(t, tour)

			type grant struct {
				testserver.TaskWorkflowRig
				team, attempt string
			}
			take := func(task string) grant {
				t.Helper()
				holder, team := testserver.ActiveTaskTeam(t, tour)
				taken := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task+" for an issue of another project",
					source.Call(t, http.MethodPost, "/tasks/"+task+"/take", holder.Daemon,
						apitest.OutsideTaskTakeBody(holder.Issue.Key, team, source.Revision(t, task), "acme/source", "implementer")), http.StatusOK))
				return grant{holder, team, taken.Attempt}
			}
			requireWoken := func(event int64, own bool, holders ...grant) {
				t.Helper()
				woken := map[string]string{}
				if own {
					woken[source.Issue.Key] = project
				}
				for _, holder := range holders {
					woken[holder.Issue.Key] = core.LegionProjectOfForTest(holder.Issue.Key)
				}
				testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), event, woken)
				for _, holder := range holders {
					wake, err := client.JS().GetLastMsg(testnatsstream.NotificationsStream,
						contracts.DispatchIssueSubject(woken[holder.Issue.Key], holder.Issue.Key, report.TaskDependencyChangedEvent))
					if err != nil {
						t.Fatalf("read the wake of %s: %v", holder.Issue.Key, err)
					}
					if bytes.Contains(wake.Data, []byte(source.Issue.Key)) {
						t.Errorf("the wake of %s names the source %s: %s", holder.Issue.Key, source.Issue.Key, wake.Data)
					}
				}
			}
			selectPlan := func(generation int, tasks ...map[string]any) int64 {
				t.Helper()
				before := apitest.EventHead(t, tour.Database)
				apitest.WantStatus(t, "select the source's next plan", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
					map[string]any{"source": "default", "generation": generation, "tasks": tasks}), http.StatusOK)
				return planEventAfter(t, tour, source.Issue.Key, before)
			}
			setStatus := func(status, kind string) int64 {
				t.Helper()
				before := apitest.EventHead(t, tour.Database)
				apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, status)
				return testserver.DependencyEventAfter(t, tour, source.Issue.Key, kind, before)
			}
			release := func(task, act string, by testserver.TourCaller, body map[string]any) (string, int64) {
				t.Helper()
				before := apitest.EventHead(t, tour.Database)
				released := apitest.DecodeBody[struct {
					ID string `json:"release_id"`
				}](t, apitest.WantStatus(t, act+" "+task, source.Call(t, http.MethodPost, "/tasks/"+task+"/release/"+act, by, body), http.StatusOK))
				return released.ID, testserver.DependencyEventAfter(t, tour, source.Issue.Key, report.TaskChangedEvent, before)
			}

			ofDropped, ofClosed, ofFreed := take("dropped"), take("closed"), take("freed")
			id, stopped := release("freed", "close", ofFreed.Daemon, map[string]any{"team_run": ofFreed.team, "attempt": ofFreed.attempt})
			requireWoken(stopped, false, ofDropped, ofClosed, ofFreed)
			_, opened := release("freed", "open", ofFreed.Daemon, map[string]any{"team_run": ofFreed.team, "release_id": id, "ended": []any{}})
			requireWoken(opened, false, ofDropped, ofClosed, ofFreed)

			if row.hidden {
				makeSightProjectPrivate(t, tour, project)
			}
			apitest.WantStatus(t, "the holder's daemon reads the source", source.Call(t, http.MethodGet, "/workflow", ofDropped.Daemon, nil), row.read)

			_, stopped = release("closed", "close", testserver.TourPerson("alice"), map[string]any{"team_run": ofClosed.team, "attempt": ofClosed.attempt})
			requireWoken(stopped, false, ofDropped, ofClosed)
			requireWoken(selectPlan(2, dropped, closed, freed, apitest.GraphTask("added")), true, ofDropped, ofClosed)
			requireWoken(selectPlan(3, closed, freed), true, ofDropped, ofClosed)
			slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "dropped")
			if !slot.Cancelled || slot.Attempt != ofDropped.attempt {
				t.Fatalf("the plan that leaves the held task out left its slot as %+v, want it cancelled and still naming the grant", slot)
			}
			requireWoken(setStatus("backlog", "issue.updated"), false, ofDropped, ofClosed)
			requireWoken(setStatus("done", "issue.closed"), false, ofDropped, ofClosed)
		})
	}
}

func TestAStopFromAboveAndASettledCheckWakeTheIssueThatHoldsATask(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	tour, project := source.RouteTour, core.LegionProjectOfForTest(source.Issue.Key)
	source.SetPlan(t, apitest.GraphTask("work"))
	testserver.SetDefaultRepository(t, source.Handler, project, "acme/source")
	holder, team := testserver.ActiveTaskTeam(t, tour)
	apitest.WantStatus(t, "take the source's task for an issue of another project", source.Call(t, http.MethodPost, "/tasks/work/take", holder.Daemon,
		apitest.OutsideTaskTakeBody(holder.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK)
	parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the source's parent",
		apitest.DispatchRequest(t, source.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The parent of the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "put the source below its parent", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"parent": parent.Key}), http.StatusOK)
	apitest.SetIssueStatus(t, source.Handler, parent.Key, "in_progress")
	client := testserver.RunTaskDependencyOutbox(t, tour)
	woken := map[string]string{holder.Issue.Key: core.LegionProjectOfForTest(holder.Issue.Key)}

	check := commitIssueEvent(t, tour, source.Issue.Key, model.CheckStateChangedEventType, model.CheckStatesActor,
		model.CheckStateChangedEventPayload{Issue: source.Issue.Key, Check: new("the-check"), State: new("yes")})
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), check.ID, woken)

	before := apitest.EventHead(t, tour.Database)
	apitest.SetIssueStatus(t, source.Handler, parent.Key, "backlog")
	stop := testserver.DependencyEventAfter(t, tour, source.Issue.Key, contracts.DispatchIssueStopped, before)
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), stop, woken)
}
