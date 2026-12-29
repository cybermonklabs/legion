package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestWorkflowNamesOnlyTheSelectedPlansImport(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	actor := tourPerson("alice")
	read := func(t *testing.T) map[string]json.RawMessage {
		t.Helper()
		return decodeBody[map[string]json.RawMessage](t, wantStatus(t, "read selected workflow",
			rig.call(t, http.MethodGet, "/workflow", actor, nil), http.StatusOK))
	}
	if before := read(t); before["imported_plan"] != nil {
		t.Fatalf("unimported workflow has imported_plan: %s", before["imported_plan"])
	}
	const instructions = "Use the pinned input."
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", instructions+"\n")
	importID, planID := uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": document.ID, "version": 1, "tasks": []map[string]any{
				{"id": "default", "role": "implementer", "text": instructions},
			}},
		"attempts": []any{},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 0)
	after := read(t)
	var plan struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(after["plan"], &plan); err != nil || plan.ID != planID {
		t.Fatalf("workflow selected %q, want imported plan %q: %v", plan.ID, planID, err)
	}
	var receipt struct {
		ImportID string `json:"import_id"`
		PlanID   string `json:"plan_id"`
	}
	value := after["imported_plan"]
	if err := json.Unmarshal(value, &receipt); err != nil || receipt.ImportID != importID || receipt.PlanID != planID {
		t.Fatalf("selected imported plan %s has the wrong import receipt: %s (%v)", planID, value, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil || len(fields) != 2 {
		t.Fatalf("expected only import_id and plan_id in provenance: %s (%v)", value, err)
	}
	for _, tc := range []struct {
		name string
		id   *string
	}{
		{name: "import_without_a_plan"},
		{name: "stale_import_of_a_different_plan", id: new(uuid.NewString())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tag, err := rig.database.Pool.Exec(t.Context(), `update workflow_task_imports set plan_id = $2::uuid where issue_key = $1`, rig.issue.Key, tc.id)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("set the historical import plan id: %v (%v)", tag, err)
			}
			stored := read(t)
			if err := json.Unmarshal(stored["plan"], &plan); err != nil || plan.ID != planID {
				t.Fatalf("changing only the import receipt changed the selected plan: %s (%v)", stored["plan"], err)
			}
			if got := stored["imported_plan"]; got != nil {
				t.Fatalf("a receipt outside the selected plan was projected: %s", got)
			}
		})
	}
}
