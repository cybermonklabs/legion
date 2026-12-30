//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestARefusedRepeatOfACommandRowKeepsNoEffectOfItsFirstAttempt(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	f := newCommandDocument(t)
	path, client := f.Propose(t, testserver.CommandDocumentWords, agentwire.PlanChange{Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": f.Issue, "artifact": f.Artifact, "quote": testserver.CommandDocumentQuote,
		"replace_with": testserver.CommandDocumentReplacement, "body": ":::ask{#q-install}\nA newly waiting question.\n:::\n",
	})})
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the suggestion's row", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	checks := apitest.InstallAtDirectCommit(t, waiting)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
	})
	if err != nil || answer.Status != http.StatusBadRequest || !strings.Contains(string(answer.Body), "DECISION_BLOCK_IN_BODY") {
		t.Fatalf("the row = %d %s, %v; want 400 DECISION_BLOCK_IN_BODY", answer.Status, answer.Body, err)
	}
	if checks.Load() == 0 {
		t.Fatal("the row reached no commit, so no install overtook it")
	}
	landings, err := goingplan.Landings(t.Context(), f.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 {
		t.Fatalf("landings = %+v (%v), want the refused row's", landings, err)
	}
	if landings[0].Answer.Status != http.StatusBadRequest || landings[0].Effect != nil {
		t.Fatalf("the refused row is recorded with status %d and effect %+v, want 400 and no effect", landings[0].Answer.Status, landings[0].Effect)
	}
	f.RequireSuggestions(t, 0, 0)
}
