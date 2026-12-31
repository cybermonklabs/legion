//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestTaskBriefBackfillsSameSelectedVersion(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", `:::plan_role{#prober type="testing" model="fixture-unavailable"}
Check the error response.
:::

:::plan_task{#audit role="prober" docs="[&#x22;docs/first.md&#x22;,&#x22;docs/second.md&#x22;]"}
Probe the stored revision.

Skills: using-dispatch
:::

:::plan_task{#inspect role="inspector"}
Inspect the stored payload.
:::
`)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	planID := uuid.NewString()
	audit := workflowstore.PlanTask{
		ID: "audit", BlockID: document.RefKey + "#audit@1", Role: "prober", Type: "testing",
		Agent: "probe-team", Model: "fixture-unavailable", Guidance: model.PlanTaskGuidance{Skills: "Stored skill guidance."},
	}
	inspect := workflowstore.PlanTask{ID: "inspect", BlockID: document.RefKey + "#inspect@1", Role: "inspector", Type: "testing"}
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
		plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: planID, Issue: rig.Issue.Key, Source: new("owner"), Project: &project, Generation: new(int64(1)),
			Document: workflowstore.PlanDocument{ArtifactID: document.ID, Version: 1}, Tasks: []workflowstore.PlanTask{audit, inspect},
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + project}, time.Now())
		if err != nil {
			return err
		}
		return workflowstore.SyncTaskPlan(ctx, tx, rig.Issue.Key, nil, &plan, nil)
	}); err != nil {
		t.Fatalf("record an earlier selected plan: %v", err)
	}

	readPlan := func() model.PlanRecord {
		t.Helper()
		return apitest.DecodeBody[struct {
			Plan model.PlanRecord `json:"plan"`
		}](t, apitest.WantStatus(t, "read selected task instructions", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).Plan
	}
	before := readPlan()
	if len(before.Tasks) != 2 || before.Tasks[0].Text != "" || before.Tasks[0].RolePrompt != nil {
		t.Fatalf("earlier plan = %+v, want both tasks and no audit text or prompt", before)
	}
	replay := func(inspectRole string) {
		t.Helper()
		apitest.WantStatus(t, "replay the same selected document version", rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{
				{"id": "audit", "block_id": audit.BlockID, "role": "prober", "type": "testing", "agent": "probe-team", "model": "fixture-unavailable"},
				{"id": "inspect", "block_id": inspect.BlockID, "role": inspectRole, "type": "testing"},
			},
		}), http.StatusOK)
	}

	replay("inspector")
	after := readPlan()
	if len(after.Tasks) != 2 || after.Version == nil || *after.Version != 1 {
		t.Fatalf("replayed plan = %+v, want both tasks from version 1", after)
	}
	got := after.Tasks[0]
	if got.BlockID != audit.BlockID || got.Role != "prober" || got.Model != "fixture-unavailable" || got.Agent != "probe-team" ||
		got.Text != "Probe the stored revision.\n\nSkills: using-dispatch" || got.Guidance.Skills != "Stored skill guidance." ||
		got.Guidance.Docs != "docs/first.md\ndocs/second.md" || got.RolePrompt == nil || *got.RolePrompt != "Check the error response." {
		t.Fatalf("replayed audit = %+v, want retained identity and skills with selected text, docs and prompt", got)
	}

	replay("prober")
	rebuilt := readPlan()
	if len(rebuilt.Tasks) != 2 {
		t.Fatalf("replayed plan = %+v, want both selected tasks", rebuilt)
	}
	wrongRole := rebuilt.Tasks[1]
	if wrongRole.Role != "inspector" || wrongRole.RolePrompt != nil || wrongRole.Text != "Inspect the stored payload." {
		t.Fatalf("replayed inspection = %+v, want its stored role and selected text without the prober prompt", wrongRole)
	}
}
