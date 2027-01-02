//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func reviewRunRow(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, step, at int) (agentwire.CallAnswer, error) {
	t.Helper()
	row := run.Rows[at]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err == nil {
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Kind: agentwire.StepTool,
			Body: apitest.CommandJSON(t, map[string]any{"call": map[string]any{"tool": row.Tool, "arguments": row.Arguments}, "result": "done"})}); err != nil {
			t.Fatalf("save the result of row %d: %v", at, err)
		}
	}
	return answer, err
}

func TestReviewASecondAcceptWhoseWordsSomeoneElseChangedAfterTheFirstLandedWaits(t *testing.T) {
	for name, other := range map[string]bool{"control: nobody else writes": false, "Bob changes the quoted words between the two": true} {
		t.Run(name, func(t *testing.T) {
			f := newCommandDocument(t)
			first := f.PostSuggestion(t, "North gate opens at eight.", "North gate opens at nine.")
			second := f.PostSuggestion(t, "Keep the tide notice here.", "Keep the tide notice at the end.")
			accept := func(id string) agentwire.PlanChange {
				return apitest.CommandCall(t, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]any{"state": "accepted"})
			}
			path, client := f.Propose(t, "Accept both suggestions on the harbour access plan.", accept(first), accept(second))
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve both accepts", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
			if answer, err := reviewRunRow(t, client, run, step, 0); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("the first accept answered %d %s, %v", answer.Status, answer.Body, err)
			}
			if other {
				edited := apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "the tide notice", "with": "BOTH notices of Bob"}}}, "")
				apitest.RequireCommandStatus(t, "Bob changes the quoted words", edited, http.StatusOK)
				t.Logf("after Bob's edit: %q", f.Document(t).Markdown)
			}
			answer, err := reviewRunRow(t, client, run, step+1, 1)
			after := f.Document(t).Markdown
			t.Logf("the second accept answered %d, %v; the document: %q", answer.Status, err, after)
			if !other {
				if err != nil || !strings.Contains(after, "Keep the tide notice at the end.") {
					t.Errorf("the control's second accept did not land")
				}
				return
			}
			if err == nil || !strings.Contains(after, "BOTH notices of Bob") {
				t.Errorf("the second accept went on with no new approval and replaced what Bob wrote after it; want %s", apicode.AgentRowWaits.FrameName())
			}
		})
	}
}

func TestReviewTwoBlockEditsOnOneDocumentLandOnOneApproval(t *testing.T) {
	f := newCommandDocument(t)
	edit := func(at int, words string) agentwire.PlanChange {
		return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/block-edits", map[string]any{
			"version": 1, "edits": []map[string]string{{"block": f.Blocks[at].ID, "markdown": words}}})
	}
	path, client := f.Propose(t, testserver.CommandDocumentWords, edit(1, "North gate opens at nine."), edit(3, "Keep the tide notice at the end."))
	plan := f.ReadPlan(t, path)
	t.Logf("%d rows", len(plan.Rows))
	if len(plan.Rows) != 2 {
		t.Skip("the plan holds both edits in one row")
	}
	apitest.RequireCommandStatus(t, "approve both edits", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
	for at := range 2 {
		answer, err := reviewRunRow(t, client, run, step+at, at)
		t.Logf("edit %d answered %d %s, %v", at, answer.Status, answer.Body, err)
	}
	for at, row := range f.ReadPlan(t, path).Rows {
		if row.State != "done" {
			t.Errorf("edit %d is %s, saying %q; want done", at, row.State, row.Reason)
		}
	}
}
