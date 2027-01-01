//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestTaskCutoverImportedPlanKeepsRunningWhenAnEquivalentSelectionIsRefused(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	team := uuid.NewString()
	worker := rig.Worker(t, "session-running-implementer")
	importID, planID, running := uuid.NewString(), uuid.NewString(), uuid.NewString()
	tasks := []map[string]any{
		{"id": "build", "role": "implementer", "merges": false},
		{"id": "docs", "role": "implementer", "merges": false},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan":      map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
		"attempts": []map[string]any{{"id": running, "task": "build", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/build"}}}}},
	}), importID, planID, 1)
	testserver.ActivateTaskTeamRun(t, rig, team)
	type workflow struct {
		Plan     model.PlanRecord  `json:"plan"`
		Attempts []json.RawMessage `json:"attempts"`
		Slots    []json.RawMessage `json:"tasks"`
		Revision int64             `json:"revision"`
	}
	read := func() workflow {
		t.Helper()
		return apitest.DecodeBody[workflow](t, apitest.WantStatus(t, "read the imported workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := read()
	if before.Plan.ID != planID || len(before.Plan.Tasks) != 2 {
		t.Fatalf("the fixture did not keep the imported plan %s: %+v", planID, before.Plan)
	}
	fresh := uuid.NewString()
	selection := map[string]any{"source": "default", "generation": 1, "tasks": tasks}
	apitest.WantStatus(t, "the daemon's equivalent new plan once the plan task has a holder",
		rig.Call(t, http.MethodPut, "/plans/"+fresh, rig.Daemon, selection), http.StatusForbidden)
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused selection changed the imported workflow: before %+v, after %+v", before, after)
	}
	var stored bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_nodes where kind = 'plan' and id = $1)`,
		fresh).Scan(&stored); err != nil || stored {
		t.Fatalf("the refused selection stored plan %s: %t, %v", fresh, stored, err)
	}
	next := rig.Take(t, "docs", team)
	now := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.Workflow(t)
	if build, docs := apitest.TaskSlotIn(t, now, "build"), apitest.TaskSlotIn(t, now, "docs"); build.Attempt != running || docs.Attempt != next ||
		len(apitest.TaskAttemptIn(t, now, running).Launches) != 1 {
		t.Fatalf("the imported plan did not keep its running attempt %s beside the next task %s: %+v, %+v", running, next, build, docs)
	}
	holder := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan holder",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if holder == nil || holder.Attempt == "" {
		t.Fatalf("the plan task has no holder: %+v", holder)
	}
	relay := apitest.WithFields(selection, map[string]any{"plan_attempt": holder.Attempt, "architect_session": "session-architect"})
	apitest.WantStatus(t, "the plan holder replays the existing imported plan",
		rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, relay), http.StatusOK)
	apitest.WantStatus(t, "the plan holder selects the tasks with an attestation",
		rig.Call(t, http.MethodPut, "/plans/"+fresh, rig.Daemon,
			apitest.WithFields(relay, map[string]any{"tasks": append(tasks, apitest.GraphTester("check", "build", "docs"))})), http.StatusOK)
}

func TestTaskCutoverUnattestedImportsGainNoCheckerAndAnAddedReviewerHoldsDelivery(t *testing.T) {
	requireNoChecker := func(t *testing.T, rig testserver.TaskWorkflowRig, imported ...string) {
		t.Helper()
		w := apitest.DecodeBody[struct {
			Plan  model.PlanRecord         `json:"plan"`
			Tasks []workflowstore.TaskSlot `json:"tasks"`
		}](t, apitest.WantStatus(t, "read the imported workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if len(w.Plan.Tasks) != len(imported) {
			t.Fatalf("the import selected tasks %+v, want exactly %v", w.Plan.Tasks, imported)
		}
		for _, task := range w.Plan.Tasks {
			if len(task.Attests) != 0 || !slices.Contains(imported, task.ID) {
				t.Fatalf("the import added or changed checking task %+v, want only %v with no attestation", task, imported)
			}
		}
		for _, slot := range w.Tasks {
			if !slices.Contains(imported, slot.ID) && slot.Role != "merger" && slot.Role != "retro" {
				t.Fatalf("the import added task %s with role %s beside %v", slot.ID, slot.Role, imported)
			}
		}
	}

	positional := testserver.NewTaskWorkflowRig(t)
	var reviewID string
	if err := positional.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'build', 2)::text)`,
		positional.Issue.Key).Scan(&reviewID); err != nil {
		t.Fatalf("derive the converted review task: %v", err)
	}
	reviewer := positional.Worker(t, "session-converted-reviewer")
	importID, planID, reviewing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, positional.Call(t, http.MethodPut, "/workflow/import", positional.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "build", "role": "implementer", "type": "implementation", "merges": false},
			{"id": reviewID, "role": "reviewer", "type": "review", "needs": []string{"build"}, "merges": false},
		}},
		"attempts": []map[string]any{{"id": reviewing, "task": reviewID, "legacy_task": "build", "legacy_place": 2,
			"team_run": uuid.NewString(), "current": true, "launches": []map[string]any{{"number": 1, "session": reviewer.Token,
				"binding_id": uuid.NewString(), "placement": map[string]any{"workspace": "issue", "place_key": "default/" + reviewID}}}}},
	}), importID, planID, 1)
	requireNoChecker(t, positional, "build", reviewID)

	f := testserver.NewTaskSettlementFixture(t)
	const work = ":::plan_task{#work}\nImplement the change.\n:::\n"
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", work)
	implementer := f.Worker(t, "session-imported-implementer")
	importID, planID, implementing, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "block_id": doc.RefKey + "#work@1", "role": "implementer", "merges": true}}},
		"attempts": []map[string]any{{"id": implementing, "task": "work", "team_run": f.Team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": implementer.Token, "agent_key": implementer.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": f.Issue.Key, "repository": apitest.SettlementRepo,
					"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead}}}}},
	}), importID, planID, 1)
	requireNoChecker(t, f.TaskWorkflowRig, "work")

	if uploaded := testserver.UploadIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", work+"\n:::plan_task{#review}\nReview the change.\n:::\n"); uploaded.ID != doc.ID {
		t.Fatalf("the review went to document %s, want %s", uploaded.ID, doc.ID)
	}
	testserver.AwaitSettled(t, f.Database, doc.ID)
	revised := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "a later version adds an independent reviewer",
		f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 2, "tasks": []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
			}}), http.StatusOK))
	if len(revised.Tasks) != 2 || revised.Tasks[0].BlockID != doc.RefKey+"#work@1" || !slices.Equal(revised.Tasks[1].Attests, []string{"work"}) {
		t.Fatalf("the later version did not keep the imported work and add its reviewer: %+v", revised)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	f.ReportFor(t, implementing, binding, implementer, report.Facts{Summary: "The change is ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	reported := f.Workflow(t)
	if !apitest.TaskSlotIn(t, reported, "review").Ready {
		t.Fatalf("the implementer's pass did not open the added review: %+v", reported.Tasks)
	}
	for _, slot := range generatedRoleSlots(reported, "work", "review") {
		if slot.Ready {
			t.Fatalf("generated task %s became ready before the added review", slot.Key)
		}
	}
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	added := f.Worker(t, "session-added-reviewer")
	f.ReportReview(t, review, f.ConfirmAt(t, review, added, apitest.TaskWorkflowHead), added, "pass")
	standing := f.Workflow(t)
	if pass := apitest.TaskAttemptIn(t, standing, review); !pass.PassStands || !slices.Contains(pass.Independent, apitest.TaskSlotIn(t, standing, "work").Key) {
		t.Fatalf("the added review did not stand as the imported work's independent pass: %+v", pass)
	}
	merger := slices.IndexFunc(generatedRoleSlots(standing, "work", "review"), func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "merger" && slot.Ready
	})
	if merger < 0 {
		t.Fatalf("the standing review left no ready merger: %+v", generatedRoleSlots(standing, "work", "review"))
	}
}
