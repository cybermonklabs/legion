//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestV2ProjectPatchNamingRankOrderChangesNothingByIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "RANK")
	apitest.StoreRankOrder(t, database, "RANK", "priority_first")

	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]any{"rank_order": "board_rank_alone", "gated_steps": []string{"spec"}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch gated_steps and rank_order: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var steps []string
	if err := json.Unmarshal(answer["gated_steps"], &steps); err != nil || !slices.Equal(steps, []string{"spec"}) {
		t.Errorf("patch answered gated_steps %s, want [spec]", answer["gated_steps"])
	}
	if got, carried := answer["rank_order"]; carried {
		t.Errorf("patch answered rank_order %s, want no such member", got)
	}

	response = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]string{"rank_order": "board_rank_alone"}, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PROJECT" {
		t.Errorf("patch rank_order alone: status=%d body=%s, want 400 INVALID_PROJECT", response.Code, response.Body.String())
	}
	if updates := apitest.ProjectUpdates(t, database, "RANK"); updates != 1 {
		t.Errorf("patches appended %d project.updated events, want one for gated_steps", updates)
	}
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select rank_order from project_rank_orders where project_key = 'RANK'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "priority_first" {
		t.Errorf("stored rank order after the patches = %q, want the seeded priority_first", stored)
	}
}
