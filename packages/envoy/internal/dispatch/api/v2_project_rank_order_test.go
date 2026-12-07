package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// A v2 project PATCH that names rank_order changes nothing by it, as the release before answers
// it: beside gated_steps it writes the steps alone and answers no rank_order member, and alone it
// names no field the route writes and is 400 INVALID_PROJECT. The one project.updated appended is
// the steps', and the column keeps what it held.
func TestV2ProjectPatchNamingRankOrderChangesNothingByIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "RANK")

	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/RANK",
		map[string]any{"rank_order": "board_rank_alone", "gated_steps": []string{"spec"}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch gated_steps and rank_order: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := decodeBody[map[string]json.RawMessage](t, response)
	var steps []string
	if err := json.Unmarshal(answer["gated_steps"], &steps); err != nil || !slices.Equal(steps, []string{"spec"}) {
		t.Errorf("patch answered gated_steps %s, want [spec]", answer["gated_steps"])
	}
	if got, carried := answer["rank_order"]; carried {
		t.Errorf("patch answered rank_order %s, want no such member", got)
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
	if err := database.Pool.QueryRow(t.Context(), `select rank_order, gated_steps from projects where key = 'RANK'`).Scan(&stored, &steps); err != nil {
		t.Fatal(err)
	}
	if stored != nil || !slices.Equal(steps, []string{"spec"}) {
		t.Errorf("stored rank_order is %v and gated_steps is %v, want null and [spec]", stored, steps)
	}
}
