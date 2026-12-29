package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAuthoredTaskRegistrationBindsTheSelectedDocument(t *testing.T) {
	const build = `:::plan_task{#build role="implementer" agent="deep" model="sonnet" merges="false"}
Build the change.
:::
`
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any, []map[string]any)
	}{
		{name: "exact"},
		{name: "role", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[0]["role"] = "tester" }},
		{name: "agent", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[0]["agent"] = "sonic" }},
		{name: "model", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[0]["model"] = "opus" }},
		{name: "needs", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[1]["needs"] = []string{} }},
		{name: "attests", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[1]["attests"] = []string{} }},
		{name: "omitted task", mutate: func(body map[string]any, tasks []map[string]any) { body["tasks"] = tasks[:1] }},
		{name: "positional steps", mutate: func(_ map[string]any, tasks []map[string]any) { tasks[1]["steps"] = []string{"testing"} }},
		{name: "unknown version", mutate: func(body map[string]any, _ []map[string]any) { body["version"] = 3 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", build)
			ref := "dispatch://" + rig.issue.Key + "/artifact/" + doc.Slug + "#b-build"
			selected := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "plan.md", build+
				"\n:::plan_task{#verify role=\"reviewer\" needs=\""+ref+"\" attests=\""+ref+"\" merges=\"false\"}\nVerify the change.\n:::\n")
			if selected.Artifact.ID != doc.ID || selected.Version.Number != 2 {
				t.Fatalf("want the second version of the same authored plan: %+v", selected)
			}
			awaitSettled(t, rig.database, doc.ID)
			id := uuid.NewString()
			tasks := []map[string]any{
				{"id": "build", "role": "implementer", "agent": "deep", "model": "sonnet", "needs": []string{}, "merges": false},
				{"id": "verify", "role": "reviewer", "needs": []string{"build"}, "attests": []string{"build"}, "merges": false},
			}
			body := map[string]any{"source": "owner", "generation": 1, "artifact_id": doc.ID,
				"version": 2, "plan_group": "owner", "tasks": tasks}
			if tc.mutate != nil {
				tc.mutate(body, tasks)
			}
			answer := rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, body)
			read := func() issueWorkflowSnapshot {
				return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected native work",
					rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK))
			}
			if tc.mutate == nil {
				registered := decodeBody[model.PlanRecord](t, wantStatus(t, "select the exact structured document", answer, http.StatusOK))
				if registered.ID != id || len(registered.Tasks) != 2 || registered.Tasks[0].Needs == nil || *registered.Tasks[0].Needs == nil ||
					len(*registered.Tasks[0].Needs) != 0 {
					t.Fatalf("registration did not return an empty needs array on the independent task: %s", answer.Body)
				}
				read := read()
				if read.Plan == nil || read.Plan.ID != id || len(read.Plan.Tasks) != 2 || read.Plan.Tasks[0].BlockID == "" || read.Plan.Tasks[1].BlockID == "" {
					t.Fatalf("selected plan does not bind both authored blocks: %+v", read.Plan)
				}
				if needs := read.Plan.Tasks[0].Needs; needs == nil || *needs == nil || len(*needs) != 0 {
					t.Fatalf("workflow did not return an empty needs array on the independent task: %+v", read.Plan.Tasks[0])
				}
				return
			}
			requireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
			if read := read(); read.Plan != nil && read.Plan.ID == id {
				t.Fatalf("refused structured input nevertheless selected plan %s", id)
			}
		})
	}
}

func TestNativePlanRegistrationRefusesInventedRoleAndNeeds(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md",
		":::plan_task{#prepare}\nPrepare the input.\n:::\n\n"+
			":::plan_task{#work}\nDo the work.\n:::\n")
	awaitSettled(t, rig.database, doc.ID)
	id := uuid.NewString()
	answer := rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
		"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": doc.ID, "version": 1,
		"tasks": []map[string]any{
			{"id": "prepare", "role": "implementer", "needs": []string{}},
			{"id": "work", "role": "implementer", "needs": []string{"prepare"}},
		},
	})
	requireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
	requireNoNativePlanRecorded(t, rig, id)
}

func TestNativePlanRegistrationRequiresAuthoritativeRoleType(t *testing.T) {
	const role = "project-builder"
	const typeless = ":::plan_role{#project-builder}\nBuild using the project's checklist.\n:::\n\n"
	const typed = ":::plan_role{#project-builder type=\"implementation\"}\nBuild using the project's checklist.\n:::\n\n"
	for _, tc := range []struct {
		name, roleBlock, supplied, wantType string
		refuse                             bool
	}{
		{name: "undefined_implementation", supplied: "implementation", refuse: true},
		{name: "undefined_joining", supplied: "joining", refuse: true},
		{name: "typeless_implementation", roleBlock: typeless, supplied: "implementation", refuse: true},
		{name: "typeless_joining", roleBlock: typeless, supplied: "joining", refuse: true},
		{name: "undefined_omitted"},
		{name: "typeless_omitted", roleBlock: typeless},
		{name: "defined_omitted", roleBlock: typed, wantType: "implementation"},
		{name: "defined_matching", roleBlock: typed, supplied: "implementation", wantType: "implementation"},
		{name: "defined_conflicting", roleBlock: typed, supplied: "joining", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", tc.roleBlock+
				":::plan_task{#work role=\""+role+"\" merges=\"false\"}\nBuild the change.\n:::\n")
			awaitSettled(t, rig.database, doc.ID)
			task := map[string]any{"id": "work", "role": role, "needs": []string{}, "merges": false}
			if tc.supplied != "" {
				task["type"] = tc.supplied
			}
			id := uuid.NewString()
			answer := rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
				"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": doc.ID, "version": 1,
				"tasks": []map[string]any{task},
			})
			if tc.refuse {
				requireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
				requireNoNativePlanRecorded(t, rig, id)
				return
			}
			got := decodeBody[model.PlanRecord](t, wantStatus(t, "select the task with its authoritative type", answer, http.StatusOK))
			if got.ID != id || len(got.Tasks) != 1 || got.Tasks[0].Role != role || got.Tasks[0].Type != tc.wantType ||
				got.Tasks[0].BlockID == "" {
				t.Fatalf("selection receipt = %+v, want one authored %s task with type %q", got, role, tc.wantType)
			}
		})
	}
}

func requireNoNativePlanRecorded(t *testing.T, rig taskWorkflowRig, id string) {
	t.Helper()
	after := readNativePlanWorkflow(t, rig)
	if after.Plan != nil || len(after.Tasks) != 0 {
		t.Errorf("refused native input selected a plan or runnable slots: plan=%+v tasks=%+v", after.Plan, after.Tasks)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.database.Pool, rig.issue.Key, id); err != nil || found {
		t.Errorf("refused native input stored plan %s: found=%t plan=%+v err=%v", id, found, plan, err)
	}
	if events := planEventsOf(t, rig.database, rig.issue.Key); len(events) != 0 {
		t.Errorf("refused native input wrote %d plan events, want zero", len(events))
	}
}
