//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type racingTake struct {
	name string
	rig  testserver.TaskWorkflowRig
	team string
	body map[string]any
}

func takesQueuedInOrder(t *testing.T, source testserver.TaskWorkflowRig, task string, takes ...racingTake) []*httptest.ResponseRecorder {
	t.Helper()
	hold := apitest.HoldKeyOwner(t, source.Database, source.Issue.Key)
	defer hold.Release()
	answers := make([]<-chan *httptest.ResponseRecorder, len(takes))
	for i, take := range takes {
		handler, pid := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(source.Served))
		answers[i] = apitest.StartResultRequest(handler, source.RequestFor(t, http.MethodPost, "/tasks/"+task+"/take", take.rig.Daemon, take.body))
		if early, answered := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answers[i]); answered {
			t.Fatalf("the take of %s answered %d %s before the source's owner lock was free", take.name, early.Code, early.Body)
		}
	}
	hold.Release()
	responses := make([]*httptest.ResponseRecorder, len(takes))
	for i, answered := range answers {
		responses[i] = testwait.Receive(t, "the answer to the take of "+takes[i].name, answered)
	}
	return responses
}

func takesAtOnce(t *testing.T, source testserver.TaskWorkflowRig, task string, takes ...racingTake) []*httptest.ResponseRecorder {
	t.Helper()
	start := make(chan struct{})
	answers := make([]chan *httptest.ResponseRecorder, len(takes))
	for i, take := range takes {
		request := source.RequestFor(t, http.MethodPost, "/tasks/"+task+"/take", take.rig.Daemon, take.body)
		answers[i] = make(chan *httptest.ResponseRecorder, 1)
		go func() {
			<-start
			answers[i] <- source.Serve(request)
		}()
	}
	close(start)
	responses := make([]*httptest.ResponseRecorder, len(takes))
	for i, answered := range answers {
		responses[i] = testwait.Receive(t, "the answer to the take of "+takes[i].name, answered)
	}
	return responses
}

func requireOneTakeHolds(t *testing.T, takes []racingTake, responses []*httptest.ResponseRecorder) (racingTake, apitest.TaskTakeResult) {
	t.Helper()
	winner := -1
	for i, response := range responses {
		if response.Code == http.StatusOK {
			if winner >= 0 {
				t.Fatalf("both %s and %s took the task: %s and %s", takes[winner].name, takes[i].name, responses[winner].Body, response.Body)
			}
			winner = i
		}
	}
	if winner < 0 {
		codes := make([]int, len(responses))
		for i, response := range responses {
			codes[i] = response.Code
		}
		t.Fatalf("no racing take holds the task: the takes answered %v", codes)
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, responses[winner])
	if grant.Attempt == "" || grant.TeamRun != takes[winner].team {
		t.Fatalf("the take of %s answered %+v, want an attempt for its team run %s", takes[winner].name, grant, takes[winner].team)
	}
	for i, response := range responses {
		if i == winner {
			continue
		}
		apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); !strings.Contains(refusal.Error, "held by team run "+grant.TeamRun) {
			t.Errorf("the refused take of %s answered %q, which does not name the holder's team run %s", takes[i].name, refusal.Error, grant.TeamRun)
		}
	}
	return takes[winner], grant
}

type issueLinks struct {
	project, parent, status string
	siblings                []string
}

func readIssueLinks(t *testing.T, rig testserver.TaskWorkflowRig) issueLinks {
	t.Helper()
	var links issueLinks
	var parent *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key, parent_key, status from issues where key = $1`,
		rig.Issue.Key).Scan(&links.project, &parent, &links.status); err != nil {
		t.Fatal(err)
	}
	if parent == nil {
		return links
	}
	links.parent = *parent
	rows, err := rig.Database.Pool.Query(t.Context(), `select key from issues where parent_key = $1`, links.parent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		links.siblings = append(links.siblings, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(links.siblings)
	return links
}

func requireLinksKept(t *testing.T, rig testserver.TaskWorkflowRig, want issueLinks) {
	t.Helper()
	got := readIssueLinks(t, rig)
	if got.project != want.project || got.parent != want.parent || got.status != want.status || !slices.Equal(got.siblings, want.siblings) {
		t.Fatalf("the take moved %s: project, parent, status and the parent's children were %+v, now %+v", rig.Issue.Key, want, got)
	}
}

func attachToNewParent(t *testing.T, rig testserver.TaskWorkflowRig) (string, string) {
	t.Helper()
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": project, "title": "The parent of the source work", "labels": []string{"legion"}, "force": true}, "alice"),
		http.StatusCreated))
	apitest.WantStatus(t, "file the source work under its parent", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"parent": parent.Key}), http.StatusOK)
	sibling := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create a sibling", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": project, "title": "Other work of the parent", "parent": parent.Key, "force": true}, "alice"),
		http.StatusCreated))
	return parent.Key, sibling.Key
}

func linksUnder(t *testing.T, rig testserver.TaskWorkflowRig, parent, sibling string) issueLinks {
	t.Helper()
	links := readIssueLinks(t, rig)
	children := []string{rig.Issue.Key, sibling}
	slices.Sort(children)
	if links.parent != parent || !slices.Equal(links.siblings, children) {
		t.Fatalf("%s is not under %s beside %s before the take: %+v", rig.Issue.Key, parent, sibling, links)
	}
	return links
}

func TestOutsideTakesOfChildWorkGrantOneTeamAndKeepItsProjectAndParent(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	parent, sibling := attachToNewParent(t, source)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	before := linksUnder(t, source, parent, sibling)
	first, firstTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	second, secondTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	if core.LegionProjectOfForTest(first.Issue.Key) == before.project || core.LegionProjectOfForTest(second.Issue.Key) == before.project {
		t.Fatalf("the taking teams %s and %s must be of other projects than %s", first.Issue.Key, second.Issue.Key, before.project)
	}
	revision := source.Revision(t, "work")
	takes := []racingTake{
		{name: "the first outside team", rig: first, team: firstTeam,
			body: apitest.OutsideTaskTakeBody(first.Issue.Key, firstTeam, revision, "acme/source", "implementer")},
		{name: "the second outside team", rig: second, team: secondTeam,
			body: apitest.OutsideTaskTakeBody(second.Issue.Key, secondTeam, revision, "acme/source", "implementer")},
	}
	holder, grant := requireOneTakeHolds(t, takes, takesQueuedInOrder(t, source, "work", takes...))
	if holder.team != firstTeam {
		t.Fatalf("the take queued first lost to %s", holder.name)
	}
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the child's workflow",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.Issue != source.Issue.Key || len(workflow.Attempts) != 1 || workflow.Attempts[0].ID != grant.Attempt ||
		workflow.Attempts[0].TeamIssue != first.Issue.Key || workflow.Attempts[0].TeamRun != firstTeam {
		t.Fatalf("the child's work has attempts %+v, want the one grant %+v of %s", workflow.Attempts, grant, first.Issue.Key)
	}
	requireLinksKept(t, source, before)
}

func TestAContributorsTakeAndTheSourceTeamsOwnTakeOfOneTaskGrantOneTeam(t *testing.T) {
	t.Parallel()
	for _, contributorFirst := range []bool{false, true} {
		name := "the source team queued first"
		if contributorFirst {
			name = "the contributor queued first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
			parent, sibling := attachToNewParent(t, source)
			sourceTeam := testserver.ActivateTaskTeam(t, source)
			plan := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source team's plan grant",
				source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			if plan == nil || plan.Attempt == "" || plan.TeamRun != sourceTeam {
				t.Fatalf("the source team holds no plan grant: %+v", plan)
			}
			apitest.WantStatus(t, "the source team selects its plan", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon, map[string]any{
				"source": "default", "generation": 1, "plan_attempt": plan.Attempt, "architect_session": "session-architect",
				"tasks": []map[string]any{{"id": "work", "role": "implementer"}, {"id": "unrelated", "role": "implementer"},
					apitest.GraphTester("check", "work", "unrelated")},
			}), http.StatusOK)
			before := linksUnder(t, source, parent, sibling)
			contributor, contributes := testserver.ActiveTaskTeam(t, source.RouteTour)
			revision := source.Revision(t, "work")
			takes := []racingTake{
				{name: "the source team", rig: source, team: sourceTeam, body: apitest.TakeTaskBody(sourceTeam, uuid.NewString(), revision)},
				{name: "the contributor", rig: contributor, team: contributes,
					body: apitest.OutsideTaskTakeBody(contributor.Issue.Key, contributes, revision, "acme/source", "implementer")},
			}
			if contributorFirst {
				slices.Reverse(takes)
			}
			holder, grant := requireOneTakeHolds(t, takes, takesQueuedInOrder(t, source, "work", takes...))
			if holder.team != takes[0].team {
				t.Fatalf("the take queued first lost to %s", holder.name)
			}
			held := false
			for _, task := range source.Snapshot(t).Tasks {
				held = held || task.ID == "work" && task.Attempt == grant.Attempt && task.TeamRun == holder.team
			}
			var attempts int
			if err := source.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1 and task_id = 'work'`,
				source.Issue.Key).Scan(&attempts); err != nil || attempts != 1 || !held {
				t.Fatalf("the task has %d attempts (%v), and %s's grant %+v holds it: %t; want the holder's one attempt", attempts, err, holder.name, grant, held)
			}
			requireLinksKept(t, source, before)
			unrelated := source.Take(t, "unrelated", sourceTeam)
			if unrelated == grant.Attempt {
				t.Fatalf("the unrelated task reused the raced attempt %s", grant.Attempt)
			}
			requireLinksKept(t, source, before)
		})
	}
}

func TestAHeldIndependentLaunchAndTwoTakersOfItsFirstTaskLeaveOneHolderInEachOrder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		first  int
		atOnce bool
	}{
		{name: "the independent launch queued first", first: 0},
		{name: "the first taker queued first", first: 1},
		{name: "the second taker queued first", first: 2},
		{name: "all three at once", atOnce: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
			source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			apitest.WantStatus(t, "queue the source for its own project's launch", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
				map[string]any{"labels_add": []string{"legion"}, "status": "todo"}), http.StatusOK)
			first, firstTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
			second, secondTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
			revision, sourceTeam := source.Revision(t, "work"), uuid.NewString()
			takes := []racingTake{
				{name: "the independent launch", rig: source, team: sourceTeam, body: apitest.TakeTaskBody(sourceTeam, uuid.NewString(), revision)},
				{name: "the first taker", rig: first, team: firstTeam,
					body: apitest.OutsideTaskTakeBody(first.Issue.Key, firstTeam, revision, "acme/source", "implementer")},
				{name: "the second taker", rig: second, team: secondTeam,
					body: apitest.OutsideTaskTakeBody(second.Issue.Key, secondTeam, revision, "acme/source", "implementer")},
			}
			var responses []*httptest.ResponseRecorder
			if test.atOnce {
				responses = takesAtOnce(t, source, "work", takes...)
			} else {
				takes = append([]racingTake{takes[test.first]}, slices.Delete(slices.Clone(takes), test.first, test.first+1)...)
				responses = takesQueuedInOrder(t, source, "work", takes...)
			}
			holder, grant := requireOneTakeHolds(t, takes, responses)
			if !test.atOnce && holder.team != takes[0].team {
				t.Fatalf("the take queued first lost to %s", holder.name)
			}
			launch := "/runs/" + grant.Attempt + "/launches/1"
			for i, take := range takes {
				if take.team != holder.team {
					apitest.RequireRefused(t, source.Call(t, http.MethodPut, launch, take.rig.Daemon, map[string]any{
						"team_run": take.team, "session": take.rig.Worker(t, fmt.Sprintf("session-refused-launch-%d", i)).Token, "binding_id": uuid.NewString(),
						"readiness_revision": source.LaunchRevision(t, grant.Attempt),
					}), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
				}
			}
			worker := holder.rig.Worker(t, "session-launch-holder")
			apitest.WantStatus(t, "the holder confirms its launch", source.Call(t, http.MethodPut, launch, holder.rig.Daemon, map[string]any{
				"team_run": holder.team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, grant.Attempt),
			}), http.StatusOK)
			apitest.WantStatus(t, "the holder's worker receives the task", source.Call(t, http.MethodGet, launch+"?task=work", worker, nil), http.StatusOK)
			after := source.Snapshot(t)
			if len(after.Tasks) != 1 || after.Tasks[0].Attempt != grant.Attempt || after.Tasks[0].TeamRun != holder.team || len(after.Attempts) != 1 ||
				len(after.Attempts[0].Launches) != 1 || after.Attempts[0].Launches[0].Session != worker.Token {
				t.Fatalf("the task's work is not %s's alone: tasks %+v, attempts %+v", holder.name, after.Tasks, after.Attempts)
			}
		})
	}
}
