//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestLegacyPlanWriteCannotReplaceSelectedTaskPlan(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	legacy := map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}
	original := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "record a step plan",
		rig.Call(t, http.MethodPut, path, rig.Daemon, legacy), http.StatusOK))

	taskID := uuid.NewString()
	apitest.WantStatus(t, "select a structured task plan before claiming plan custody",
		rig.Call(t, http.MethodPut, "/plans/"+taskID, rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK)
	snapshot := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != taskID || snapshot.PlanCustody != nil && snapshot.PlanCustody.Attempt != "" {
		t.Fatalf("fixture must hold the structured plan before custody: plan=%+v custody=%+v", snapshot.Plan, snapshot.PlanCustody)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			put := func(path string, body any) *http.Request {
				t.Helper()
				return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + path}}), testserver.TourRequest{As: rig.Daemon, Body: body}, "")
			}
			replayed := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "reuse the exact recorded legacy plan",
				rig.Serve(put(path, legacy)), http.StatusOK))
			if replayed.ID != original.ID {
				t.Fatalf("legacy replay returned %s, want %s", replayed.ID, original.ID)
			}
			newPath := "/plans/" + uuid.NewString()
			apitest.RequireRefused(t, rig.Serve(put(newPath, apitest.WithFields(legacy, map[string]any{"generation": 3}))),
				http.StatusBadRequest, "PLAN_INPUT")
		})
	}
	after := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan after legacy requests",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	before := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read current plan custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if before.Plan != nil || before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
		t.Fatalf("fixture must hold a plan attempt with nothing selected: %+v", before)
	}
	const oldSession, newSession = "session-architect", "session-architect-new"
	apitest.WantStatus(t, "replace the architect without releasing its team's plan attempt",
		rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": newSession}},
		}), http.StatusOK)
	body := map[string]any{"source": "default", "generation": 1, "plan_attempt": before.PlanCustody.Attempt,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work")}}
	apitest.WantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, body), http.StatusForbidden)
	apitest.WantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
			apitest.WithFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read after both refused relays",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "relay the current architect's plan for the same attempt", rig.Call(t, http.MethodPut, "/plans/"+id,
		rig.Daemon, apitest.WithFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and its original custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
	}
}

func TestGeneratedDefaultNeedsAnAttestationUnderHeldPlanCustody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, kind string
	}{
		{name: "implementer testing", role: "implementer", kind: "testing"},
		{name: "implementer reviewing", role: "implementer", kind: "review"},
		{name: "built-in reviewer", role: "reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.ActivateTaskTeam(t, rig)
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			if custody == nil || custody.Attempt == "" {
				t.Fatalf("fixture does not hold the plan task: %+v", custody)
			}
			work := map[string]any{"id": "implementer", "role": "implementer", "type": "implementation"}
			accept := map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}}
			body := map[string]any{"source": "default", "plan_group": "default", "generation": 1,
				"plan_attempt": custody.Attempt, "architect_session": "session-architect", "production_check_role": "",
				"tasks": []map[string]any{work, accept}}
			path := "/plans/" + uuid.NewString()
			denied := rig.Call(t, http.MethodPut, path, rig.Daemon, body)
			apitest.RequireRefused(t, denied, http.StatusBadRequest, "PLAN_INPUT")
			if !strings.Contains(denied.Body.String(), "no task checks implementer. Add a task whose attests names implementer.") {
				t.Fatalf("the refusal did not explain the generated plan's missing check: %s", denied.Body)
			}
			check := map[string]any{"id": "reviewer", "role": tc.role, "needs": []string{"implementer"}, "attests": []string{"implementer"}}
			tasks := []map[string]any{work, check}
			if tc.kind != "" {
				check["type"] = tc.kind
				tasks = append(tasks, apitest.GraphTester("check-the-checker", "reviewer"))
			}
			accept["needs"] = []string{"reviewer"}
			body["tasks"] = append(tasks, accept)
			apitest.WantStatus(t, "select the default with the named checker", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
		})
	}
}

func TestArchitectPlanSelectionAndRelayRefuseUncheckedWrites(t *testing.T) {
	t.Parallel()
	for _, relay := range []bool{false, true} {
		name := "architect_session"
		if relay {
			name = "daemon_relay"
		}
		t.Run(name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const work = ":::plan_task{#work}\nBuild the widget.\n:::\n"
			const review = "\n:::plan_task{#review}\nReview the widget.\n:::\n"
			const follow = "\n:::plan_task{#follow}\nBuild another widget.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", work, work+review, work+review+follow)
			team := testserver.ActivateTaskTeam(t, rig)
			architect := rig.Worker(t, "session-architect")
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("plan task has no current custody for the architect's team: %+v", custody)
			}
			path := "/plans/" + uuid.NewString()
			selectVersion := func(version int, tasks ...map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": version, "tasks": tasks}
				caller := architect
				if relay {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, path, caller, body)
			}
			build := map[string]any{"id": "work", "role": "implementer", "type": "implementation", "merges": false}
			check := map[string]any{"id": "review", "role": "repo-checker", "attests": []string{"work"}}
			more := map[string]any{"id": "follow", "role": "implementer", "type": "implementation", "merges": false}
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return *snapshot
			}
			logSnapshot := func(when string) workflowstore.TaskWorkflow {
				t.Helper()
				state := read()
				var graph, ready []string
				version := 0
				if state.Plan != nil {
					for _, task := range state.Plan.Tasks {
						graph = append(graph, fmt.Sprintf("%s:%s attests=%v", task.ID, task.Role, task.Attests))
					}
					if state.Plan.Document != nil {
						version = state.Plan.Document.Version
					}
				}
				for _, slot := range state.Tasks {
					if slot.Ready || slot.LaunchReady {
						ready = append(ready, slot.ID)
					}
				}
				t.Logf("%s version=%d plan-attempt=%s graph=%v ready-or-launchable=%v attempts=%d", when, version, custody.Attempt, graph, ready, len(state.Attempts))
				return state
			}
			requireUnchecked := func(task string, answer *httptest.ResponseRecorder) {
				t.Helper()
				apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
				if !strings.Contains(answer.Body.String(), "no task checks "+task+". Add a task whose attests names "+task+".") {
					t.Fatalf("refusal does not name unchecked task %s and what to add: %s", task, answer.Body)
				}
			}
			empty := logSnapshot("before first selection")
			requireUnchecked("work", selectVersion(1, build))
			producingCheck := apitest.WithFields(check, map[string]any{"type": "implementation"})
			unchecked := selectVersion(2, build, producingCheck)
			requireUnchecked("review", unchecked)
			if strings.Contains(unchecked.Body.String(), "no task checks work.") {
				t.Fatalf("the declared implementation task's attests did not count: %s", unchecked.Body)
			}
			if !relay {
				requireUnchecked("work", rig.Call(t, http.MethodPut, path, architect, map[string]any{
					"source": "default", "generation": 1, "tasks": []map[string]any{build},
				}))
			}
			first := logSnapshot("after first refusal")
			if first.Plan != nil || first.Revision != empty.Revision || len(first.Tasks) != 0 {
				t.Fatalf("refused first version changed the workflow: before %+v, after %+v", empty, first)
			}
			apitest.WantStatus(t, "select the version with a repository checker", selectVersion(2, build, check), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "work"), team)
			binding := rig.Confirm(t, attempt, team, rig.Worker(t, "session-running-plan-comparison"))
			readBinding := func() string {
				t.Helper()
				var saved string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
					where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt).Scan(&saved); err != nil {
					t.Fatal(err)
				}
				return saved
			}
			beforeBinding := readBinding()
			before := logSnapshot("before amendment")
			requireUnchecked("follow", selectVersion(3, build, check, more))
			after := logSnapshot("after amendment refusal")
			running := apitest.TaskAttemptIn(t, after, attempt)
			afterBinding := readBinding()
			if !reflect.DeepEqual(before.Plan, after.Plan) || before.Plan.Document.Version != 2 || before.Revision != after.Revision ||
				!running.Current || len(running.Launches) != 1 || beforeBinding != binding || afterBinding != binding ||
				len(after.Tasks) != len(before.Tasks) || len(after.Attempts) != len(before.Attempts) {
				t.Fatalf("refusal changed the selected plan, slots or running binding: before %+v, after %+v", before, after)
			}
			role := "architect"
			if relay {
				role = "planner"
			}
			checker := apitest.WithFields(check, map[string]any{"role": role, "attests": []string{"work", "follow"}})
			apitest.WantStatus(t, "select the version with the named checker", selectVersion(3, build, checker, more), http.StatusOK)
		})
	}
}

func TestNativePlanSizeEditKeepsTheRunningAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work size=\"45\"}\nBuild the widget.\n:::\n\n:::plan_task{#check}\nCheck the widget.\n:::\n")
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	team := testserver.ActivateTaskTeam(t, rig)
	architect := rig.Worker(t, "session-architect")
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and attempts",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	custody := read().PlanCustody
	if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
		t.Fatalf("the fixture must hold the plan task for team %s: %+v", team, custody)
	}
	planID := uuid.NewString()
	register := func(version int) {
		t.Helper()
		apitest.WantStatus(t, fmt.Sprintf("register plan version %d", version),
			rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
				"plan_attempt": custody.Attempt, "architect_session": architect.Token,
				"tasks": []map[string]any{
					{"id": "work", "role": "implementer", "type": "implementation", "merges": false},
					apitest.GraphTester("check", "work"),
				},
			}), http.StatusOK)
	}
	requireSelectedSize := func(state legionkit.IssueWorkflowSnapshotForTest, version int, size string) {
		t.Helper()
		plan := state.Plan
		if plan == nil || plan.ID != planID || plan.ArtifactID == nil || *plan.ArtifactID != doc.ID ||
			plan.Version == nil || *plan.Version != version {
			t.Fatalf("selected plan = %+v, want plan %s at version %d of %s", plan, planID, version, doc.ID)
		}
		saved := apitest.ReadVersionBlocks(t, rig.Handler, fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks", doc.ID, version))
		if saved.Number != version {
			t.Fatalf("read stored plan version %d, want %d", saved.Number, version)
		}
		apitest.RequireTaskAttribute(t, fmt.Sprintf("the stored plan at version %d", version), saved, "size",
			pmdoc.BlockAttributeMinutes, map[string]string{"work": size, "check": ""})
	}
	register(1)
	slot := apitest.TaskSlotIn(t, *read().TaskWorkflow, "work")
	attempt := testserver.TakeDispositionTask(t, rig, slot, team)
	worker := rig.Worker(t, "session-sized-plan-implementer")
	binding := rig.Confirm(t, attempt, team, worker)

	requireRunning := func(when string, state legionkit.IssueWorkflowSnapshotForTest) {
		t.Helper()
		held := apitest.TaskSlotIn(t, *state.TaskWorkflow, "work")
		running := apitest.TaskAttemptIn(t, *state.TaskWorkflow, attempt)
		if held.Key != slot.Key || held.Attempt != attempt || held.TeamRun != team || held.ClosedAt != nil || held.Cancelled ||
			!running.Current || running.TaskKey != slot.Key || running.TeamRun != team || running.PlanID != planID || running.PlanVersion != 1 {
			t.Fatalf("%s: slot %+v and attempt %+v, want the original slot %s with current attempt %s from plan version 1",
				when, held, running, slot.Key, attempt)
		}
		launch := running.LatestLaunch()
		if len(running.Launches) != 1 || launch.Number != 1 || launch.Session != worker.Token || launch.Retired || launch.EndedAt != nil {
			t.Fatalf("%s: launches = %+v, want only open launch 1 for worker %s", when, running.Launches, worker.Token)
		}
		saved, err := workflowstore.ReadRunLaunch(t.Context(), rig.Database.Pool, rig.Issue.Key, attempt, 1)
		if err != nil || saved.BindingID != binding {
			t.Fatalf("%s: stored binding = %s, error = %v, want binding %s", when, saved.BindingID, err, binding)
		}
	}
	before := read()
	requireSelectedSize(before, 1, "45")
	requireRunning("before the size edit", before)

	edit := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + doc.ID + "/edits",
	}}), testserver.TourRequest{As: architect, Body: map[string]any{
		"ops": []map[string]any{{"op": "retype", "block": "work", "type": "plan_task", "attributes": map[string]any{"size": 90}}},
	}}, "")
	apitest.WantStatus(t, "change only the running task's size", rig.Serve(edit), http.StatusOK)
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	register(2)

	after := read()
	requireSelectedSize(after, 2, "90")
	requireRunning("after registering the size edit", after)
	if !reflect.DeepEqual(before.Plan.Tasks, after.Plan.Tasks) || len(after.Attempts) != len(before.Attempts) {
		t.Fatalf("registering the size edit changed the task definitions or added an attempt: tasks %+v to %+v, attempts %d to %d",
			before.Plan.Tasks, after.Plan.Tasks, len(before.Attempts), len(after.Attempts))
	}
}

// A child with its own architect holds its own plan: the daemon cannot relay the child's architect's
// version of the parent's plan, nor the parent's architect's version of the child's.
func TestANestedIssueAndItsParentEachChangeOnlyTheirOwnPlan(t *testing.T) {
	parent := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	child := parent
	child.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the nested issue",
		apitest.DispatchRequest(t, parent.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(parent.Issue.Key), "title": "The nested work", "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "nest the child under the parent", child.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
	const parentArchitect, childArchitect = "session-parent-architect", "session-child-architect"
	activate := func(rig testserver.TaskWorkflowRig, session string) string {
		t.Helper()
		apitest.WantStatus(t, "start "+rig.Issue.Key, rig.Call(t, http.MethodPatch, "", person,
			map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
		apitest.WantStatus(t, "publish the architect of "+rig.Issue.Key, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
			map[string]any{"holders": []map[string]any{{"role": "architect", "session": session}}}), http.StatusOK)
		state := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan task of "+rig.Issue.Key,
			rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
		if state.PlanCustody == nil || !state.PlanCustody.Ready {
			t.Fatalf("the plan task of %s is missing or unready: %+v", rig.Issue.Key, state.PlanCustody)
		}
		take := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the plan task of "+rig.Issue.Key,
			rig.Call(t, http.MethodPost, "/tasks/@plan/take", rig.Daemon,
				apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK))
		return take.Attempt
	}
	parentAttempt, childAttempt := activate(parent, parentArchitect), activate(child, childArchitect)
	relay := func(rig testserver.TaskWorkflowRig, attempt, session string, generation int, tasks ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": generation, "plan_attempt": attempt, "architect_session": session, "tasks": tasks,
		})
	}
	f, g, h := apitest.GraphTask("f"), apitest.GraphTask("g"), apitest.GraphTask("h", "f")
	f["child_issue"] = child.Issue.Key
	f1, f2 := apitest.GraphTask("f1"), apitest.GraphTask("f2")
	parentCheck, childCheck := apitest.GraphTester("check", "g", "h"), apitest.GraphTester("check", "f1", "f2")
	apitest.WantStatus(t, "the parent's architect selects its plan", relay(parent, parentAttempt, parentArchitect, 1, f, g, h, parentCheck), http.StatusOK)
	apitest.WantStatus(t, "the child's architect selects its plan", relay(child, childAttempt, childArchitect, 1, f1, f2, childCheck), http.StatusOK)
	selected := func(rig testserver.TaskWorkflowRig) string {
		t.Helper()
		state := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan of "+rig.Issue.Key,
			rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
		if state.Plan == nil {
			t.Fatalf("%s has no selected plan", rig.Issue.Key)
		}
		return state.Plan.ID
	}
	parentPlan, childPlan := selected(parent), selected(child)
	changedH := apitest.WithFields(h, map[string]any{"role": "reviewer"})
	const refusal = "only the plan holder's current architect can write the plan"
	for _, tc := range []struct {
		name, want string
		response   *httptest.ResponseRecorder
	}{
		{"the child's architect changes task h of the parent's plan", refusal + ", so this version cannot change or remove task h of " + parent.Issue.Key,
			relay(parent, parentAttempt, childArchitect, 2, f, g, changedH, parentCheck)},
		{"the parent's architect removes task f1 of the child's plan", refusal + ", so this version cannot change or remove task f1 of " + child.Issue.Key,
			relay(child, childAttempt, parentArchitect, 2, f2, childCheck)},
		{"the child's architect gives the parent's plan unchanged", refusal, relay(parent, parentAttempt, childArchitect, 2, f, g, h, parentCheck)},
	} {
		apitest.RequireRefused(t, tc.response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if _, text := testserver.RefusalOf(t, tc.response); text != tc.want {
			t.Fatalf("%s: the refusal says %q, want %q", tc.name, text, tc.want)
		}
	}
	if selected(parent) != parentPlan || selected(child) != childPlan {
		t.Fatal("a refused version replaced a selected plan")
	}
	apitest.WantStatus(t, "the parent's own architect changes task h", relay(parent, parentAttempt, parentArchitect, 2, f, g, changedH, parentCheck), http.StatusOK)
	apitest.WantStatus(t, "the child's own architect removes task f1", relay(child, childAttempt, childArchitect, 2, f2, apitest.GraphTester("check", "f2")), http.StatusOK)
	if selected(parent) == parentPlan || selected(child) == childPlan {
		t.Fatal("the own architects' versions were not selected")
	}
}

func TestUnselectedTaskPlanWriteStillRefusesDependencyCycle(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	a := testserver.NewDependencyPlanIssue(t, tour, "work")
	b := testserver.NewDependencyPlanIssue(t, tour, "work")
	active := uuid.NewString()
	apitest.WantStatus(t, "select an independent newer plan", tour.Serve(a.Selection(t, active, 2, apitest.GraphTask("work"))), http.StatusOK)
	apitest.WantStatus(t, "select B's wait on A", tour.Serve(b.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", a.Need("work")))), http.StatusOK)

	apitest.WantStatus(t, "an independent plan can be recorded at an older generation",
		tour.Serve(a.Selection(t, uuid.NewString(), 1, apitest.GraphTask("work"))), http.StatusOK)
	id := uuid.NewString()
	response := tour.Serve(a.Selection(t, id, 1, apitest.GraphTask("work", b.Need("work"))))
	apitest.WantStatus(t, "refuse the older plan that would form A to B to A", response, http.StatusBadRequest)
	if code, _ := testserver.RefusalOf(t, response); code != "PLAN_INPUT" {
		t.Fatalf("cycle returned %s, want PLAN_INPUT", code)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), tour.Database.Pool, a.Issue.Key, id); err != nil || found {
		t.Fatalf("refused plan was stored: found=%t plan=%+v err=%v", found, plan, err)
	}
	a.AssertSelected(t, active)
}

func TestFixedPlanOnlyTheDefaultWorkTextCanChange(t *testing.T) {
	for _, group := range []string{"default", "owner-alone"} {
		t.Run(group, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			path := "/plans/" + uuid.NewString()
			tasks := []map[string]any{
				{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
			}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPut, path, rig.Daemon, body)
			}
			seed := map[string]any{"source": "default", "generation": 1, "plan_group": group, "tasks": tasks}
			apitest.WantStatus(t, "record the fixed plan from the issue's assigned group", put(seed), http.StatusOK)
			read := func() *workflowstore.Plan {
				t.Helper()
				p, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil || p == nil || p.Group != group || len(p.Tasks) != 2 {
					t.Fatalf("read the selected fixed plan: %+v (%v)", p, err)
				}
				return p
			}
			held := read()
			writeDoc := func(name, work, acceptance string, definitions []map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, name,
					":::plan_task{#implementer role=\"implementer\"}\n"+work+"\n:::\n\n"+
						":::plan_task{#acceptance role=\"acceptance\"}\n"+acceptance+"\n:::\n")
				return put(apitest.WithFields(seed, map[string]any{
					"source": "owner", "artifact_id": doc.ID, "version": 1, "tasks": definitions,
				}))
			}
			apitest.WantStatus(t, "acceptance text is not the default work", writeDoc("wrong.md", "", "Accept without evidence.", tasks), http.StatusBadRequest)
			structural := []map[string]any{apitest.WithFields(tasks[0], map[string]any{"merges": false}), tasks[1]}
			apitest.WantStatus(t, "the assigned plan structure cannot change", writeDoc("graph.md", "Refine implementation.", "", structural), http.StatusBadRequest)
			if after := read(); after.Document != nil || after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() {
				t.Fatalf("a refused edit replaced selected work: %+v", after)
			}
			apitest.WantStatus(t, "revise the default work's text", writeDoc("work.md", "Refine implementation.", "", tasks), http.StatusOK)
			after := read()
			if after.Document == nil || after.Tasks[0].Text != "Refine implementation." || after.Tasks[1].Text != "" ||
				after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() || after.Tasks[1].TaskKey() != held.Tasks[1].TaskKey() {
				t.Fatalf("reloading the edit did not keep the fixed task identities: %+v", after)
			}
		})
	}
}

// While the implementer's task runs, the owner selects a version that changes that task and then a
// version that adds a task needing it. Neither version ends or starts a step of the running task:
// its attempt stays current with the definition it was granted, its one launch stays bound, and the
// added task cannot start while the task it needs runs.
func TestVersionsThatChangeAndAddTasksEndOrStartNoStepOfTheRunningTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const firstText, changedText, followText = "Build the widget.", "Build the widget and its manual.", "Document the widget."
	document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work}\n"+firstText+"\n:::\n",
		":::plan_task{#work}\n"+changedText+"\n:::\n",
		":::plan_task{#work}\n"+changedText+"\n:::\n\n:::plan_task{#follow}\n"+followText+"\n:::\n")
	plan := "/plans/" + uuid.NewString()
	work := func(agent, model, text string) map[string]any {
		return map[string]any{"id": "work", "role": "implementer", "agent": agent, "model": model, "text": text}
	}
	selectVersion := func(n int, tasks ...map[string]any) {
		t.Helper()
		selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select a plan version", rig.Call(t, http.MethodPut, plan, rig.Daemon,
			map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": n, "tasks": tasks}), http.StatusOK))
		if selected.Version == nil || *selected.Version != n {
			t.Fatalf("the selected plan = %+v, want version %d", selected, n)
		}
	}
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	selectVersion(1, work("impl-a", "model-a", firstText))
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "work"), team)
	worker := rig.Worker(t, "session-running-work")
	rig.Confirm(t, attempt, team, worker)
	requireUntouched := func(when string) {
		t.Helper()
		now := read()
		running := apitest.TaskAttemptIn(t, now, attempt)
		launch := running.LatestLaunch()
		definition := running.Definition
		if apitest.TaskSlotIn(t, now, "work").Attempt != attempt || !running.Current ||
			definition.Agent != "impl-a" || definition.Model != "model-a" || definition.Text != firstText {
			t.Fatalf("%s the running task holds attempt %s, current=%t, agent %q, model %q, text %q; want attempt %s current with version 1's task",
				when, apitest.TaskSlotIn(t, now, "work").Attempt, running.Current, definition.Agent, definition.Model, definition.Text, attempt)
		}
		if len(now.Attempts) != 1 || len(running.Launches) != 1 || launch == nil || launch.Retired || launch.EndedAt != nil || launch.Session != worker.Token {
			t.Fatalf("%s the workflow holds attempts %+v and launches %+v; want the one attempt with its one launch bound to %s",
				when, now.Attempts, running.Launches, worker.Token)
		}
	}

	selectVersion(2, work("impl-b", "model-b", changedText))
	requireUntouched("after the version that changes the running task")
	selectVersion(3, work("impl-b", "model-b", changedText), map[string]any{"id": "follow", "role": "implementer", "text": followText, "needs": []string{"work"}})
	requireUntouched("after the version that adds a task needing it")
	follow := apitest.TaskSlotIn(t, read(), "follow")
	if follow.Ready || follow.Attempt != "" {
		t.Fatalf("the added task is ready=%t with attempt %q while the task it needs runs, want it waiting", follow.Ready, follow.Attempt)
	}
	apitest.WantStatus(t, "the added task cannot start while the task it needs runs", rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(follow.Key)+"/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), max(follow.ReadinessRevision, 1))), http.StatusConflict)
	requireUntouched("after the refused take of the added task")
}

func TestAnEditCannotDropTheLastCheckOfATaskRecordedAsAnImplementation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		relay    bool
		roleType string
	}{{false, "implementation"}, {true, "implementation"}, {false, "testing"}, {true, "testing"}} {
		name := "architect_session"
		if tc.relay {
			name = "daemon_relay"
		}
		relay := tc.relay
		t.Run(name+"/"+tc.roleType, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const text = ":::plan_task{#gen}\nGenerate the client.\n:::\n\n:::plan_task{#review}\nReview the client.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", text, text+"\nRevised once.\n", text+"\nRevised twice.\n")
			team := testserver.ActivateTaskTeam(t, rig)
			architect := rig.Worker(t, "session-architect")
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			path := "/plans/" + uuid.NewString()
			selectVersion := func(version int, tasks ...map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": version, "tasks": tasks}
				caller := architect
				if relay {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, path, caller, body)
			}
			gen := map[string]any{"id": "gen", "role": "client-generator"}
			review := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"gen"}, "attests": []string{"gen"}}
			unchecked := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"gen"}}
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return *snapshot
			}
			apitest.WantStatus(t, "select the repository-role task with its checker", selectVersion(1, gen, review), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "gen"), team)
			worker := rig.Worker(t, "session-client-generator")
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm the launch with the type the repository role resolved to", rig.Call(t, http.MethodPut,
				"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
					"team_run": team, "session": worker.Token, "binding_id": binding, "role_type": tc.roleType,
					"readiness_revision": rig.LaunchRevision(t, attempt),
				}), http.StatusOK)
			if got := apitest.TaskAttemptIn(t, read(), attempt); got.RoleType != tc.roleType {
				t.Fatalf("the launch recorded type %q, want %s", got.RoleType, tc.roleType)
			}
			if tc.roleType != "implementation" {
				apitest.WantStatus(t, "drop the check of a task recorded as "+tc.roleType, selectVersion(2, gen, unchecked), http.StatusOK)
				if version := read().Plan.Document.Version; version != 2 {
					t.Fatalf("the accepted edit left version %d selected, want 2", version)
				}
				return
			}
			requireRefusedEdit := func(when string, version int) {
				t.Helper()
				before := read()
				answer := selectVersion(version, gen, unchecked)
				apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
				if !strings.Contains(answer.Body.String(), "no task checks gen. Add a task whose attests names gen.") {
					t.Fatalf("%s: the refusal does not name gen and what to add: %s", when, answer.Body)
				}
				after := read()
				if !reflect.DeepEqual(before.Plan, after.Plan) || after.Plan.Document.Version != 1 || before.Revision != after.Revision ||
					!reflect.DeepEqual(apitest.TaskAttemptIn(t, before, attempt), apitest.TaskAttemptIn(t, after, attempt)) {
					t.Fatalf("%s: the refused edit changed the selection or the attempt: before %+v, after %+v", when, before, after)
				}
			}
			requireRefusedEdit("while gen runs", 2)
			apitest.WantStatus(t, "gen reports its commit", rig.Submit(t, attempt, binding, worker,
				report.Facts{Summary: "Generated the client", Commit: apitest.TaskWorkflowHead}), http.StatusOK)
			if got := apitest.TaskAttemptIn(t, read(), attempt); got.Report == nil {
				t.Fatalf("gen's report was not kept: %+v", got)
			}
			requireRefusedEdit("after gen reports", 3)
		})
	}
}
