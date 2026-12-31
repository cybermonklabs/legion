//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	snapshot := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and custody",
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
	after := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan after legacy requests",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	before := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read current plan custody",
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
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	apitest.WantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, body), http.StatusForbidden)
	apitest.WantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
			apitest.WithFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read after both refused relays",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "relay the current architect's plan for the same attempt", rig.Call(t, http.MethodPut, "/plans/"+id,
		rig.Daemon, apitest.WithFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and its original custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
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
		state := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan task of "+rig.Issue.Key,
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
	apitest.WantStatus(t, "the parent's architect selects its plan", relay(parent, parentAttempt, parentArchitect, 1, f, g, h), http.StatusOK)
	apitest.WantStatus(t, "the child's architect selects its plan", relay(child, childAttempt, childArchitect, 1, f1, f2), http.StatusOK)
	selected := func(rig testserver.TaskWorkflowRig) string {
		t.Helper()
		state := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan of "+rig.Issue.Key,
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
			relay(parent, parentAttempt, childArchitect, 2, f, g, changedH)},
		{"the parent's architect removes task f1 of the child's plan", refusal + ", so this version cannot change or remove task f1 of " + child.Issue.Key,
			relay(child, childAttempt, parentArchitect, 2, f2)},
		{"the child's architect gives the parent's plan unchanged", refusal, relay(parent, parentAttempt, childArchitect, 2, f, g, h)},
	} {
		apitest.RequireRefused(t, tc.response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if _, text := testserver.RefusalOf(t, tc.response); text != tc.want {
			t.Fatalf("%s: the refusal says %q, want %q", tc.name, text, tc.want)
		}
	}
	if selected(parent) != parentPlan || selected(child) != childPlan {
		t.Fatal("a refused version replaced a selected plan")
	}
	apitest.WantStatus(t, "the parent's own architect changes task h", relay(parent, parentAttempt, parentArchitect, 2, f, g, changedH), http.StatusOK)
	apitest.WantStatus(t, "the child's own architect removes task f1", relay(child, childAttempt, childArchitect, 2, f2), http.StatusOK)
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
