package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestLegacyPlanWriteCannotReplaceSelectedTaskPlan(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	legacy := map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}
	original := decodeBody[model.PlanRecord](t, wantStatus(t, "record a step plan",
		rig.call(t, http.MethodPut, path, rig.daemon, legacy), http.StatusOK))

	taskID := uuid.NewString()
	wantStatus(t, "select a structured task plan before claiming plan custody",
		rig.call(t, http.MethodPut, "/plans/"+taskID, rig.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK)
	snapshot := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected plan and custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != taskID || snapshot.PlanCustody != nil && snapshot.PlanCustody.Attempt != "" {
		t.Fatalf("fixture must hold the structured plan before custody: plan=%+v custody=%+v", snapshot.Plan, snapshot.PlanCustody)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			put := func(path string, body any) *http.Request {
				t.Helper()
				return rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + path}}, tourRequest{As: rig.daemon, Body: body}, "")
			}
			replayed := decodeBody[model.PlanRecord](t, wantStatus(t, "reuse the exact recorded legacy plan",
				rig.serve(put(path, legacy)), http.StatusOK))
			if replayed.ID != original.ID {
				t.Fatalf("legacy replay returned %s, want %s", replayed.ID, original.ID)
			}
			newPath := "/plans/" + uuid.NewString()
			requireRefused(t, rig.serve(put(newPath, withFields(legacy, map[string]any{"generation": 3}))),
				http.StatusBadRequest, "PLAN_INPUT")
		})
	}
	after := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the plan after legacy requests",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	activateTaskTeam(t, rig)
	before := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read current plan custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if before.Plan != nil || before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
		t.Fatalf("fixture must hold a plan attempt with nothing selected: %+v", before)
	}
	const oldSession, newSession = "session-architect", "session-architect-new"
	wantStatus(t, "replace the architect without releasing its team's plan attempt",
		rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": newSession}},
		}), http.StatusOK)
	body := map[string]any{"source": "default", "generation": 1, "plan_attempt": before.PlanCustody.Attempt,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	wantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, body), http.StatusForbidden)
	wantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
			withFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read after both refused relays",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	wantStatus(t, "relay the current architect's plan for the same attempt", rig.call(t, http.MethodPut, "/plans/"+id,
		rig.daemon, withFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected plan and its original custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
	}
}

func TestUnselectedTaskPlanWriteStillRefusesDependencyCycle(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	a := newDependencyPlanIssue(t, tour, "work")
	b := newDependencyPlanIssue(t, tour, "work")
	active := uuid.NewString()
	wantStatus(t, "select an independent newer plan", tour.serve(a.selection(t, active, 2, graphTask("work"))), http.StatusOK)
	wantStatus(t, "select B's wait on A", tour.serve(b.selection(t, uuid.NewString(), 2, graphTask("work", a.need("work")))), http.StatusOK)

	wantStatus(t, "an independent plan can be recorded at an older generation",
		tour.serve(a.selection(t, uuid.NewString(), 1, graphTask("work"))), http.StatusOK)
	id := uuid.NewString()
	response := tour.serve(a.selection(t, id, 1, graphTask("work", b.need("work"))))
	wantStatus(t, "refuse the older plan that would form A to B to A", response, http.StatusBadRequest)
	if code, _ := refusalOf(t, response); code != "PLAN_INPUT" {
		t.Fatalf("cycle returned %s, want PLAN_INPUT", code)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), tour.database.Pool, a.issue.Key, id); err != nil || found {
		t.Fatalf("refused plan was stored: found=%t plan=%+v err=%v", found, plan, err)
	}
	a.assertSelected(t, active)
}

func TestFixedPlanOnlyTheDefaultWorkTextCanChange(t *testing.T) {
	for _, group := range []string{"default", "owner-alone"} {
		t.Run(group, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			path := "/plans/" + uuid.NewString()
			tasks := []map[string]any{
				{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
			}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPut, path, rig.daemon, body)
			}
			seed := map[string]any{"source": "default", "generation": 1, "plan_group": group, "tasks": tasks}
			wantStatus(t, "record the fixed plan from the issue's assigned group", put(seed), http.StatusOK)
			read := func() *workflowstore.Plan {
				t.Helper()
				p, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
				if err != nil || p == nil || p.Group != group || len(p.Tasks) != 2 {
					t.Fatalf("read the selected fixed plan: %+v (%v)", p, err)
				}
				return p
			}
			held := read()
			writeDoc := func(name, work, acceptance string, definitions []map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				doc := seedPlanWithStagedAttributes(t, rig.handler, rig.issue.Key, name,
					":::plan_task{#implementer role=\"implementer\"}\n"+work+"\n:::\n\n"+
						":::plan_task{#acceptance role=\"acceptance\"}\n"+acceptance+"\n:::\n")
				return put(withFields(seed, map[string]any{
					"source": "owner", "artifact_id": doc.ID, "version": 1, "tasks": definitions,
				}))
			}
			wantStatus(t, "acceptance text is not the default work", writeDoc("wrong.md", "", "Accept without evidence.", tasks), http.StatusBadRequest)
			structural := []map[string]any{withFields(tasks[0], map[string]any{"merges": false}), tasks[1]}
			wantStatus(t, "the assigned plan structure cannot change", writeDoc("graph.md", "Refine implementation.", "", structural), http.StatusBadRequest)
			if after := read(); after.Document != nil || after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() {
				t.Fatalf("a refused edit replaced selected work: %+v", after)
			}
			wantStatus(t, "revise the default work's text", writeDoc("work.md", "Refine implementation.", "", tasks), http.StatusOK)
			after := read()
			if after.Document == nil || after.Tasks[0].Text != "Refine implementation." || after.Tasks[1].Text != "" ||
				after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() || after.Tasks[1].TaskKey() != held.Tasks[1].TaskKey() {
				t.Fatalf("reloading the edit did not keep the fixed task identities: %+v", after)
			}
		})
	}
}
