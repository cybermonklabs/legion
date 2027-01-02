//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestReviewAQuestionThatOpensOnTheSecondIssueMakesItsCloseWait(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"after_a_comment_on_another_issue", "after_the_close_of_another_issue"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			var made struct{ Key string }
			if err := json.Unmarshal(changedSinceWrite(t, w, "create the second issue", http.MethodPost, "/api/v2/issues",
				map[string]any{"project": apitest.CommandWitnessProject, "title": "Pier work"}, http.StatusCreated), &made); err != nil || made.Key == "" {
				t.Fatalf("the second issue has no key: %v", err)
			}
			second := made.Key
			ask := func(question string) {
				changedSinceWrite(t, w, "ask on the second issue", http.MethodPost, "/api/v2/issues/"+second+"/asks",
					map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated)
			}
			ask("Is the pier open?")
			closes := func(issue string) agentwire.PlanChange {
				return apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"})
			}
			earlier := closes(first)
			if name == "after_a_comment_on_another_issue" {
				earlier = apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+first+"/comments", map[string]any{"body": "The ferry work is finished."})
			}
			path, client := w.Propose(t, "finish the ferry work and close the pier work", earlier, closes(second))
			shown := w.ReadPlan(t, path)
			if len(shown.Rows) != 2 || shown.Rows[1].Also != "Also withdraws 1 open question." {
				t.Fatalf("control: the plan shows %+v", shown.Rows)
			}
			apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, shown, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0, 1})
			call := func(at int) (agentwire.CallAnswer, error) {
				row := run.Rows[at]
				return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step + at, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			}
			if answer, err := call(0); err != nil || answer.Status >= 300 {
				t.Fatalf("the earlier row answered %d %s, %v, want it written", answer.Status, answer.Body, err)
			}
			ask("Is the ramp repaired?")
			answer, err := call(1)
			var read struct{ Status string }
			if err := json.Unmarshal(changedSinceWrite(t, w, "read the second issue", http.MethodGet, "/api/v2/issues/"+second, nil, http.StatusOK), &read); err != nil {
				t.Fatal(err)
			}
			if read.Status == "done" {
				t.Fatalf("the close answered %d, %v, and the second issue is done: a question that opened after the approval was withdrawn and no row said so", answer.Status, err)
			}
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
		})
	}
}
