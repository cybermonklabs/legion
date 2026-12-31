//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // The fixture enables the staged workspace attribute for the document writer.
func TestADocumentBackedTaskPlanUsesItsStoredDefectAndWorkspace(t *testing.T) {
	rig := testserver.NewCloseRig(t, "VCLQ")
	rig.ProtectedMerge(t, 70)
	receipt := rig.SeedDefect(t)
	t.Cleanup(pmdoc.CreateStagedForTest())
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue, "plan.md", fmt.Sprintf(`:::plan_task{#repair role="implementer" workspace="worktree" fixes_defect="%s"}
Repair the recorded defect in the delivered work.
:::

:::plan_task{#unrelated role="implementer"}
Check inventory labels independently of the repair.
:::
`, receipt))
	planID := uuid.NewString()
	selectPlan := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.Issue + "/plans/" + planID}})
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
		"tasks": []any{apitest.CloseTask("repair", nil), apitest.CloseTask("unrelated", map[string]any{"fixes_defect": receipt})},
	}
	apitest.WantStatus(t, "select a stored plan with an authored defect", rig.Serve(rig.Request(t, selectPlan, testserver.TourRequest{As: rig.Daemon, Body: body}, "")), http.StatusOK)

	readWorkflow := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/workflow"}})
	selected := apitest.DecodeBody[struct {
		Plan *model.PlanRecord `json:"plan"`
	}](t, apitest.WantStatus(t, "read the selected authored plan", rig.Serve(rig.Request(t, readWorkflow, testserver.TourRequest{As: testserver.TourPerson("alice")}, "")), http.StatusOK)).Plan
	if selected == nil || selected.ID != planID || selected.ArtifactID == nil || *selected.ArtifactID != document.ID ||
		selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != 2 {
		t.Fatalf("selected plan = %+v, want plan %s with the two blocks of document %s version 1", selected, planID, document.ID)
	}
	repair, unrelated := selected.Tasks[0], selected.Tasks[1]
	if repair.ID != "repair" || repair.Workspace == nil || *repair.Workspace != "worktree" {
		t.Fatalf("the selected repair did not carry its authored worktree: %+v", repair)
	}
	if repair.FixesDefect != receipt {
		t.Errorf("selected repair fixes_defect = %q, want the stored defect receipt %s", repair.FixesDefect, receipt)
	}
	if unrelated.ID != "unrelated" || unrelated.FixesDefect != "" {
		t.Errorf("selected task %s fixes_defect = %q, want the unrelated block's absent defect", unrelated.ID, unrelated.FixesDefect)
	}
	if !t.Failed() {
		t.Logf("the selected repair carries authored defect %s and workspace worktree; the unrelated task claimed no defect", receipt)
	}
}
