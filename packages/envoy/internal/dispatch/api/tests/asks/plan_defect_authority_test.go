//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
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

//nolint:paralleltest // each build installs its process-wide manifest.
func TestAPlanSelectsTheDefectItsDocumentNamesAcrossTheBuildsThatStageIt(t *testing.T) {
	built := pmdoc.BuiltSchemaVersion()
	install := func(t *testing.T, manifest []byte) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
	}
	setUp := func(t *testing.T, project string) (rig testserver.CloseRig, receipt string) {
		t.Helper()
		rig = testserver.NewCloseRig(t, project)
		rig.ProtectedMerge(t, 70)
		return rig, rig.SeedDefect(t)
	}
	text := func(receipt, words string) string {
		return fmt.Sprintf(":::plan_task{#repair fixes_defect=%q}\n%s\n:::\n", receipt, words)
	}
	requireSelected := func(t *testing.T, rig testserver.CloseRig, planID, artifactID string, version int, receipt string) {
		t.Helper()
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.Issue + "/plans/" + planID}})
		apitest.WantStatus(t, "select the plan", rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: map[string]any{
			"source": "owner", "generation": 1, "artifact_id": artifactID, "version": version, "tasks": []any{apitest.CloseTask("repair", nil)},
		}}, "")), http.StatusOK)
		read := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/workflow"}})
		selected := apitest.DecodeBody[struct {
			Plan *model.PlanRecord `json:"plan"`
		}](t, apitest.WantStatus(t, "read the selected plan", rig.Serve(rig.Request(t, read, testserver.TourRequest{As: testserver.TourPerson("alice")}, "")), http.StatusOK)).Plan
		if selected == nil || selected.ArtifactID == nil || *selected.ArtifactID != artifactID || selected.Version == nil || *selected.Version != version ||
			len(selected.Tasks) != 1 || selected.Tasks[0].FixesDefect != receipt {
			t.Fatalf("the selected plan is %+v, want version %d of document %s with the defect %s", selected, version, artifactID, receipt)
		}
	}

	t.Run("a plan the build before this one stored stays selectable", func(t *testing.T) {
		rig, receipt := setUp(t, "VCLR")
		install(t, pmdoctest.BeforeLinkedImagesManifest(t))
		stored := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue, "plan.md", text(receipt, "Repair the recorded defect."))
		install(t, apitest.ManifestAsOf(t, built))
		planID := uuid.NewString()
		requireSelected(t, rig, planID, stored.ID, 1, receipt)
		apitest.EditToVersion(t, rig.Handler, stored.ID, 2, map[string]any{"op": "replace", "find": "Repair the recorded defect.", "with": "Repair the recorded defect and test it."})
		requireSelected(t, rig, uuid.NewString(), stored.ID, 2, receipt)
	})
	t.Run("a plan that newly names a defect waits for the next build", func(t *testing.T) {
		rig, receipt := setUp(t, "VCLS")
		install(t, apitest.ManifestAsOf(t, built))
		apitest.ExpectRefusal(t, "this build storing a plan that names a defect",
			apitest.IssueDocumentUpload(t, rig.Handler, rig.Issue, "plan.md", text(receipt, "Repair the recorded defect.")), http.StatusBadRequest, "INVALID_MARKDOWN",
			`this Dispatch build reads attribute "fixes_defect" of typed block "plan_task" but cannot write it yet`,
			fmt.Sprintf("once Dispatch serves block schema version %d", built+1))
		install(t, apitest.ManifestAsOf(t, built+1))
		stored := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue, "plan.md", text(receipt, "Repair the recorded defect."))
		requireSelected(t, rig, uuid.NewString(), stored.ID, 1, receipt)
	})
}
