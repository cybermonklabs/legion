package api

import (
	"net/http"
	"slices"
	"testing"
)

func TestV2ProjectPatchDoesNotWriteRankOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "RANK")

	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]any{"rank_order": "board_rank_alone", "gated_steps": []string{"spec"}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch gated_steps and rank_order: status=%d body=%s", response.Code, response.Body.String())
	}
	if project := decodeBody[projectV2](t, response); project.RankOrder != "priority_first" || !slices.Equal(project.GatedSteps, []string{"spec"}) {
		t.Errorf("patch answered rank_order %q and gated_steps %v, want priority_first and [spec]", project.RankOrder, project.GatedSteps)
	}

	response = dispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]string{"rank_order": "board_rank_alone"}, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
		t.Errorf("patch rank_order alone: status=%d body=%s, want 400 INVALID_PROJECT", response.Code, response.Body.String())
	}
	if updates := projectUpdates(t, database, "RANK"); updates != 1 {
		t.Errorf("patches appended %d project.updated events, want one for gated_steps", updates)
	}
	var stored *string
	var steps []string
	if err := database.Pool.QueryRow(t.Context(), `select rank_order, gated_steps from projects where key = 'RANK'`).Scan(&stored, &steps); err != nil {
		t.Fatal(err)
	}
	if stored != nil || !slices.Equal(steps, []string{"spec"}) {
		t.Errorf("stored rank_order is %v and gated_steps is %v, want null and [spec]", stored, steps)
	}
}
