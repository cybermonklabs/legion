//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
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
	if *checks == 0 {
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

//nolint:paralleltest // it installs a process-wide block schema.
func TestAReversalWhoseWriteInstallsOvertakeAnswersThatWritesRefusal(t *testing.T) {
	first, second := pmdoctest.WaitingCopySchema("poll"), pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, first)
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	applied := w.Issues(t)[0].Seq
	events := func() int64 {
		return apitest.CountRows(t, w.Db, `select count(*) from events where issue_key = $1 and seq > $2`, issue, applied)
	}
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-across-two-installs")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}

	apitest.InstallAtDirectCommit(t, second, first)
	refused := send()
	docs.OnTransactionSchemaCheckForTest(nil)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != apicode.DocServiceUnavailable.Name() {
		t.Fatalf("the overtaken reversal: HTTP %d %s, want 503 %s", refused.Code, refused.Body, apicode.DocServiceUnavailable.Name())
	}
	if got := events(); got != 0 {
		t.Fatalf("the refused reversal left %d events, want none", got)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")

	again := send()
	if again.Code != http.StatusOK || apitest.Replayed(again) {
		t.Fatalf("the same reversal sent again under its key: HTTP %d %s (replayed=%t), want 200 run", again.Code, again.Body, apitest.Replayed(again))
	}
	if got := events(); got != 1 {
		t.Errorf("both tries left %d events, want the one of the reversal", got)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}
