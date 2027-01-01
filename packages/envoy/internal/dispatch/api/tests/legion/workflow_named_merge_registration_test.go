//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAuthoredPlanKeepsAnExactMergeTarget(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	plan := fmt.Sprintf(`:::plan_task{#work role="implementer"}
Implement the change.
:::

:::plan_task{#deliver role="merger" merge_of="work"}
Merge the change.
:::

:::plan_task{#uses-work role="implementer" needs="dispatch://%s/artifact/plan-md#b-work"}
Start from the reported work.
:::

:::plan_task{#uses-delivery role="implementer" needs="dispatch://%s/artifact/plan-md#b-deliver"}
Start from protected delivery.
:::
`, rig.Issue.Key, rig.Issue.Key)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", plan)
	planID := uuid.NewString()
	selected := apitest.DecodeBody[struct {
		ID        string `json:"id"`
		MergeMode string `json:"merge_mode"`
		Tasks     []struct {
			ID      string   `json:"id"`
			MergeOf string   `json:"merge_of"`
			Needs   []string `json:"needs"`
		} `json:"tasks"`
	}](t, apitest.WantStatus(t, "select the plan with a named merge target",
		rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "merge_mode": "explicit",
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer"},
				{"id": "deliver", "role": "merger", "needs": []string{}, "merge_of": "work"},
				{"id": "uses-work", "role": "implementer", "needs": []string{"work"}},
				{"id": "uses-delivery", "role": "implementer", "needs": []string{"deliver"}},
			},
		}), http.StatusOK))
	if selected.ID != planID || selected.MergeMode != "explicit" || len(selected.Tasks) != 4 ||
		selected.Tasks[1].ID != "deliver" || selected.Tasks[1].MergeOf != "work" {
		t.Fatalf("selected plan = %+v, want an explicit deliver task targeting work", selected)
	}
	for index, edge := range []struct{ consumer, target string }{{"uses-work", "work"}, {"uses-delivery", "deliver"}} {
		task := selected.Tasks[index+2]
		if task.ID != edge.consumer || len(task.Needs) != 1 || task.Needs[0] != edge.target {
			t.Fatalf("selected consumer %+v, want %s needing [%s]", task, edge.consumer, edge.target)
		}
	}
}
