//go:build testhooks

package issues_test

import (
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestTheStepsOfAnIssueListThePlansTasks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	owner := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	defaults := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "Another run of steps"}, "alice").Key
	none := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "A third run of steps"}, "alice").Key
	daemon := apitest.DaemonSessionOf("LEG")

	apitest.PutPlanRecordOK(t, handler, owner, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 2,
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
		},
	})
	earlier := apitest.StartRun(t, handler, "LEG", owner, "earlier", "implementer", 1, 1, apitest.StepStart)
	implementing := apitest.StartRun(t, handler, "LEG", owner, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Minute))

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+owner+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the steps of %s: status=%d body=%s, want 200", owner, response.Code, response.Body.String())
	}
	want := []apitest.StepsTask{
		{Task: "a", Needs: &[]string{}, Planned: []string{"1 implementer running", "2 reviewer not started"}, Runs: []string{implementing}},
		{Task: "b", Needs: &[]string{"a"}, Planned: apitest.NotStarted("tester")},
		{Task: "earlier", Runs: []string{earlier}},
	}
	if got := apitest.StepsTasks(apitest.DecodeBody[model.IssueSteps](t, response)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the steps of %s =\n%+v\nwant\n%+v", owner, got, want)
	}
	body := response.Body.String()
	for _, member := range []string{`"task":"a","needs":[],`, `"task":"b","needs":["a"],"planned":[{"step":1,"name":"tester","state":"not started"}],"steps":[]}`, `"task":"earlier","needs":null,`} {
		if !strings.Contains(body, member) {
			t.Fatalf("the steps of %s answer %s, want it to hold %s", owner, body, member)
		}
	}

	apitest.PutPlanRecordOK(t, handler, defaults, uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+defaults+"/steps", nil, "alice")
	if got, want := apitest.StepsTasks(apitest.DecodeBody[model.IssueSteps](t, read)), []apitest.StepsTask{{Task: "default", Planned: apitest.NotStarted(apitest.DefaultStepLine...)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the steps of %s, whose plan node records no needs =\n%+v\nwant\n%+v", defaults, got, want)
	}
	if !strings.Contains(read.Body.String(), `"task":"default","needs":null,`) {
		t.Fatalf("the steps of %s answer %s, want the default task's needs null: its node recorded none", defaults, read.Body.String())
	}
	if body := read.Body.String(); !strings.HasSuffix(strings.TrimSpace(body), `],"steps":[]}]}`) {
		t.Fatalf("the steps of %s answer %s, want the default task's runs []: none of its steps ran", defaults, body)
	}

	later := apitest.StartRun(t, handler, "LEG", none, "y", "implementer", 1, 1, apitest.StepStart.Add(time.Minute))
	first := apitest.StartRun(t, handler, "LEG", none, "x", "implementer", 1, 1, apitest.StepStart)
	if got, want := apitest.StepsTasks(apitest.ReadSteps(t, handler, none)), []apitest.StepsTask{{Task: "x", Runs: []string{first}}, {Task: "y", Runs: []string{later}}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the steps of %s, which has no plan =\n%+v\nwant\n%+v", none, got, want)
	}
}

func TestAPlannedStepStandsWhereTheRunsOfItsOwnGenerationStand(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	node := func(generation int, steps ...string) {
		apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": daemon, "generation": generation, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": steps, "needs": []string{}}},
		})
	}
	ran := func(role string, place, generation, from int, result string) {
		id := apitest.StartRun(t, handler, "LEG", issue, "default", role, place, generation, apitest.At(from))
		end := map[string]any{"actor": daemon, "task": "default", "step": place, "kind": "step", "role": role,
			"generation": generation, "result": result, "ended_at": apitest.At(from + 5)}
		if result == "failed" {
			end["returned_to"] = 1
		}
		apitest.PutStepOK(t, handler, issue, id, end)
	}
	planned := func() []string {
		tasks := apitest.StepsTasks(apitest.ReadSteps(t, handler, issue))
		if len(tasks) == 0 {
			t.Fatalf("the steps of %s list no task", issue)
		}
		return tasks[0].Planned
	}

	node(1, "implementer", "reviewer")
	ran("implementer", 1, 1, 0, "passed")
	ran("reviewer", 2, 1, 10, "failed")
	ran("implementer", 1, 1, 20, "passed")
	ran("reviewer", 2, 1, 30, "passed")
	if got, want := planned(), []string{"1 implementer passed", "2 reviewer passed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps of run 1 = %q, want %q", got, want)
	}

	node(2, "implementer", "reviewer", "tester")
	apitest.StartRun(t, handler, "LEG", issue, "default", "implementer", 1, 2, apitest.At(60))
	if got, want := planned(), []string{"1 implementer running", "2 reviewer not started", "3 tester not started"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps of run 2 = %q, want %q: its steps stand where the records of run 2 stand", got, want)
	}
}

func TestAPlannedStepReadsOnlyItsOwnRunsAfterAVersionChangesItsSteps(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	daemon := apitest.DaemonSessionOf("LEG")
	planned := func(issue, stoppedRole string) []string {
		t.Helper()
		id, artifact := uuid.NewString(), uuid.NewString()
		version := func(number int, steps ...string) {
			apitest.PutPlanRecordOK(t, handler, issue, id, map[string]any{
				"actor": daemon, "generation": 1, "source": "owner", "artifact_id": artifact, "version": number,
				"tasks": []map[string]any{{"id": "a", "steps": steps, "needs": []string{}}},
			})
		}
		end := func(run, role string, place, minute int, result string) {
			apitest.PutStepOK(t, handler, issue, run, map[string]any{"actor": daemon, "task": "a", "step": place, "kind": "step",
				"role": role, "generation": 1, "result": result, "ended_at": apitest.At(minute)})
		}
		version(1, "implementer", "reviewer")
		end(apitest.StartRun(t, handler, "LEG", issue, "a", "implementer", 1, 1, apitest.At(0)), "implementer", 1, 5, "passed")
		end(apitest.StartRun(t, handler, "LEG", issue, "a", stoppedRole, 2, 1, apitest.At(10)), stoppedRole, 2, 15, "stopped")
		version(2, "implementer", "tester", "reviewer")
		tasks := apitest.StepsTasks(apitest.ReadSteps(t, handler, issue))
		if len(tasks) == 0 {
			t.Fatalf("the steps of %s list no task", issue)
		}
		return tasks[0].Planned
	}

	changed := testserver.CreateTestIssue(t, handler, "LEG", "A plan whose later version adds a tester")
	if got, want := planned(changed, "reviewer"), []string{"1 implementer passed", "2 tester not started", "3 reviewer not started"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps after version 2 = %q, want %q: the reviewer's run at place 2 is no run of the tester", got, want)
	}
	control := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "A plan whose tester was stopped"}, "alice").Key
	if got, want := planned(control, "tester"), []string{"1 implementer passed", "2 tester stopped", "3 reviewer not started"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps of the control = %q, want %q: a run of the tester at place 2 is the tester's", got, want)
	}
}

func TestAPlannedKeyedStepReadsTheRunsOfItsRole(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	daemon := apitest.DaemonSessionOf("LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A plan whose owner accepts the work")
	apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 1,
		"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
	})
	for place, role := range []string{"implementer", "acceptance"} {
		run := apitest.StartRun(t, handler, "LEG", issue, "a", role, place+1, 1, apitest.At(10*place))
		apitest.PutStepOK(t, handler, issue, run, map[string]any{"actor": daemon, "task": "a", "step": place + 1, "kind": "step",
			"role": role, "generation": 1, "result": "passed", "ended_at": apitest.At(10*place + 5)})
	}
	tasks := apitest.StepsTasks(apitest.ReadSteps(t, handler, issue))
	if len(tasks) == 0 {
		t.Fatalf("the steps of %s list no task", issue)
	}
	if got, want := tasks[0].Planned, []string{"1 implementer passed", "2 acceptance:owner passed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps = %q, want %q: the run of role acceptance at place 2 is the run of acceptance:owner", got, want)
	}
}

func TestAPlannedJoinIsEachOfItsStepsAtAPlaceOfItsOwn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	daemon := apitest.DaemonSessionOf("LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A plan whose tester and reviewer run together")
	apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester+reviewer", "acceptance:owner"}, "needs": []string{}}},
	})
	end := func(run, role string, place, minute int) {
		apitest.PutStepOK(t, handler, issue, run, map[string]any{"actor": daemon, "task": "default", "step": place, "kind": "step",
			"role": role, "generation": 1, "result": "passed", "ended_at": apitest.At(minute)})
	}
	end(apitest.StartRun(t, handler, "LEG", issue, "default", "implementer", 1, 1, apitest.At(0)), "implementer", 1, 5)
	apitest.StartRun(t, handler, "LEG", issue, "default", "tester", 2, 1, apitest.At(10))
	end(apitest.StartRun(t, handler, "LEG", issue, "default", "reviewer", 3, 1, apitest.At(10)), "reviewer", 3, 15)
	tasks := apitest.StepsTasks(apitest.ReadSteps(t, handler, issue))
	if len(tasks) == 0 {
		t.Fatalf("the steps of %s list no task", issue)
	}
	if got, want := tasks[0].Planned, []string{"1 implementer passed", "2 tester running", "3 reviewer passed", "4 acceptance:owner not started"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the planned steps = %q, want %q: each step of tester+reviewer at a place of its own", got, want)
	}
}

func TestAPlanWriteRecordsEachTasksNeeds(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	id := uuid.NewString()

	refused := apitest.PutPlanRecord(t, handler, issue, id, map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer"}, "needs": []string{"x"}}},
	})
	apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.PlanInput.V1Name(), "task a", `"x"`)
	if tasks := apitest.ReadSteps(t, handler, issue).Tasks; len(tasks) != 0 {
		t.Fatalf("a refused plan write left the tasks %+v, want none", tasks)
	}

	written := apitest.PutPlanRecordOK(t, handler, issue, id, map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
			{"id": "c", "steps": []string{"reviewer"}},
		},
	})
	if got, want := []*[]string{written.Tasks[0].Needs, written.Tasks[1].Needs, written.Tasks[2].Needs}, []*[]string{{}, {"a"}, nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the written plan's needs = %v, %v, %v, want &[], &[a], <nil>", written.Tasks[0].Needs, written.Tasks[1].Needs, written.Tasks[2].Needs)
	}
}

func TestTheStepsOfAParentNameTheBoundChildOnlyToAReaderWhoSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "A parent whose task runs in a child", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "The child that runs the task", map[string]any{"parent": parent})
	const daemonToken = "child-binding-daemon"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	apitest.RequireTaken(t, "write the parent's plan", rig.Send(t, daemonToken, http.MethodPut, "/api/v1/issues/"+parent+"/plans/"+uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject), "generation": 1, "source": "owner",
		"artifact_id": uuid.NewString(), "version": 1,
		"tasks": []map[string]any{
			{"id": "delegated", "role": "implementer", "child_issue": child, "needs": []string{}},
			{"id": "own", "role": "implementer", "needs": []string{}},
		},
	}), http.StatusOK)
	rig.MakePrivate(t)

	type boundTask struct {
		Task       string  `json:"task"`
		ChildIssue *string `json:"child_issue"`
	}
	for token, want := range map[string]map[string]string{
		apitest.NamingToken: {"delegated": child, "own": ""},
		apitest.ScopedToken: {"delegated": "", "own": ""},
	} {
		for _, path := range []string{"/api/v1/issues/" + parent + "/steps", "/api/v2/issues/" + parent + "/step-tasks"} {
			response := rig.Send(t, token, http.MethodGet, path, nil)
			apitest.RequireTaken(t, token+" reads "+path, response, http.StatusOK)
			read := apitest.DecodeBody[struct {
				Tasks []boundTask `json:"tasks"`
				Items []boundTask `json:"items"`
			}](t, response)
			got := map[string]string{}
			for _, task := range append(read.Tasks, read.Items...) {
				got[task.Task] = ""
				if task.ChildIssue != nil {
					got[task.Task] = *task.ChildIssue
				}
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s reads the child of each task of %s as %v, want %v", token, path, got, want)
			}
			if want["delegated"] == "" && strings.Contains(response.Body.String(), child) {
				t.Errorf("%s reads %s, which names the child %s it cannot see: %s", token, path, child, response.Body.String())
			}
		}
	}
}
