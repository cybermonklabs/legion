package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskBriefBackfillsSameSelectedVersion(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const authored = `:::plan_role{#prober type="testing" model="fixture-unavailable"}
Check the error response.
:::

:::plan_task{#audit role="prober" agent="probe-team" docs="[&#x22;docs/first.md&#x22;,&#x22;docs/second.md&#x22;]"}
Probe the stored revision.

Skills: using-dispatch
:::

:::plan_task{#inspect role="inspector"}
Inspect the stored payload.
:::
`
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", authored)
	project := legionProjectOf(rig.issue.Key)
	planID := uuid.NewString()
	audit := workflowstore.PlanTask{
		ID: "audit", BlockID: document.RefKey + "#audit@1", Role: "prober", Type: "testing",
		Agent: "probe-team", Model: "fixture-unavailable", Guidance: model.PlanTaskGuidance{Skills: "Stored skill guidance."},
	}
	inspect := workflowstore.PlanTask{ID: "inspect", BlockID: document.RefKey + "#inspect@1", Role: "inspector"}
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: planID, Issue: rig.issue.Key, Source: new("owner"), Project: &project, Generation: new(int64(1)),
			Document: workflowstore.PlanDocument{ArtifactID: document.ID, Version: 1}, Tasks: []workflowstore.PlanTask{audit, inspect},
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + project}, time.Now())
		if err != nil {
			return err
		}
		return workflowstore.SyncTaskPlan(ctx, tx, rig.issue.Key, nil, &plan, nil)
	}); err != nil {
		t.Fatalf("record an earlier selected plan: %v", err)
	}

	draft := strings.NewReplacer(
		"Check the error response.", "Check the unselected draft's error.",
		"Probe the stored revision.", "Probe the unselected draft.",
		"docs/second.md", "docs/draft.md",
	).Replace(authored)
	latest := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "plan.md", draft)
	if latest.Artifact.ID != document.ID || latest.Version.Number != 2 {
		t.Fatalf("want an unselected version 2 of %s, got %+v", document.ID, latest)
	}

	readPlan := func() model.PlanRecord {
		t.Helper()
		return decodeBody[struct {
			Plan model.PlanRecord `json:"plan"`
		}](t, wantStatus(t, "read selected task instructions", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)).Plan
	}
	before := readPlan()
	if len(before.Tasks) != 2 || before.Tasks[0].Text != "" || before.Tasks[0].RolePrompt != nil {
		t.Fatalf("earlier plan = %+v, want both tasks and no audit text or prompt", before)
	}
	replay := func(inspectRole string, status int) {
		t.Helper()
		wantStatus(t, "replay the same selected document version", rig.call(t, http.MethodPut, "/plans/"+planID, rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{
				{"id": "audit", "block_id": audit.BlockID, "role": "prober", "type": "testing", "agent": "probe-team", "model": "fixture-unavailable", "needs": []string{}},
				{"id": "inspect", "block_id": inspect.BlockID, "role": inspectRole, "needs": []string{}},
			},
		}), status)
	}

	replay("prober", http.StatusBadRequest)
	if refused := readPlan(); !reflect.DeepEqual(refused, before) {
		t.Fatalf("the refused replay changed the plan before backfill: before=%+v after=%+v", before, refused)
	}

	replay("inspector", http.StatusOK)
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

	replay("prober", http.StatusBadRequest)
	rebuilt := readPlan()
	if len(rebuilt.Tasks) != 2 {
		t.Fatalf("replayed plan = %+v, want both selected tasks", rebuilt)
	}
	if !reflect.DeepEqual(rebuilt.Tasks[0], got) {
		t.Errorf("the refused replay changed the audit task's evidence: before=%+v after=%+v", got, rebuilt.Tasks[0])
	}
	wrongRole := rebuilt.Tasks[1]
	if wrongRole.Role != "inspector" || wrongRole.RolePrompt != nil || wrongRole.Text != "Inspect the stored payload." {
		t.Fatalf("replayed inspection = %+v, want its stored role and selected text without the prober prompt", wrongRole)
	}
}
