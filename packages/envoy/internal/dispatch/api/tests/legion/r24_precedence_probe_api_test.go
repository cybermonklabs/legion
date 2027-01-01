//go:build testhooks

package legion_test

// R24Reconcile's end-to-end probe of candidate 14328913: a settled report gives a derived
// attestation of task build by test on the settlement pull request; then the project's proven
// daemon writes a named attestation of the same key through PUT pull-request-attestations, and
// GET /api/v2/issues/{key}/attestations is read. Expected outcomes come from INFRA-4843
// v-attest-pr and R24 ("a conflicting record is not a pass"), not from the candidate's code.

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func TestR24ProbeDaemonNamedWriteBesideDerivedAttestation(t *testing.T) {
	for _, c := range []struct {
		name       string
		otherPull  bool
		attempt    int
		entryDelta int64
		verdict    string
		wantPass   bool
	}{
		{"E0 control: no daemon write", false, 0, 0, "", true},
		{"E1 same pull, daemon fail at a newer entry", false, 1, 1, "fail", false},
		{"E2 same pull, daemon fail at the equal entry", false, 1, 0, "fail", false},
		{"E3 same pull, daemon read at a newer attempt", false, 2, 0, "read", false},
		{"E4 other pull, daemon fail at a newer entry", true, 1, 1, "fail", false},
		{"E5 same pull, daemon fail at an older entry", false, 1, -1, "fail", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			f.SelectSettlementAttestationPlan(t,
				map[string]any{"id": "build", "role": "implementer", "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}})
			const head = apitest.TaskWorkflowHead
			other := apitest.SettlementPull + 1
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, other, head, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, other)
			take := func(name string) string {
				t.Helper()
				slot := apitest.TaskSlotIn(t, f.Workflow(t), name)
				result := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+name,
					takeTaskApprovalFixture(t, f.TaskWorkflowRig, name, slot.Key, f.Team), http.StatusOK))
				return result.Attempt
			}
			work := take("build")
			producer := f.Worker(t, "session-probe-producer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, producer, head), producer, report.Facts{
				Summary: "Produced the work", Commit: head, Body: "{}",
			})
			check := take("test")
			worker := f.Worker(t, "session-probe-tester")
			binding := f.ConfirmAt(t, check, worker, head)
			f.PublishAt(t, head, nil, *apiMoveDelivery.NewCheckStateAtForTest(apiMoveDelivery.CheckStateAtFieldsForTest{
				Check: "proof", State: "yes", Version: 1,
			}))
			receipt := f.ReportFor(t, check, binding, worker, report.Facts{Summary: "Tested", Commit: head, Verdict: "pass", Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "pass")
			view := f.Workflow(t)
			review := apitest.TaskAttemptIn(t, view, check)
			author := apitest.TaskAttemptIn(t, view, work)
			before := apitest.ListedAttestations(t, f.Handler, "/api/v2", f.Issue.Key)
			if len(before) != 1 || before[0].Verdict != "pass" || before[0].PullRequest == nil || *before[0].PullRequest != apitest.SettlementPull {
				t.Fatalf("R24PROBE setup: want one derived pass on #%d, got %+v", apitest.SettlementPull, before)
			}
			if c.verdict != "" {
				pull := apitest.SettlementPull
				if c.otherPull {
					pull = other
				}
				path := fmt.Sprintf("/pull-request-attestations/1/build/test/1/%s/%d", apitest.SettlementRepo, pull)
				apitest.WantStatus(t, "the proven daemon writes a named attestation of the same key", f.Call(t, http.MethodPut, path, f.Daemon,
					map[string]any{
						"step": check, "entry": review.CheckSerial + c.entryDelta, "attempt": c.attempt, "verdict": c.verdict,
						"task_block_id": author.Definition.BlockID, "attester_block_id": review.Definition.BlockID,
						"source_head": head, "read_head": head, "report": receipt.HandoffID,
					}), http.StatusOK)
			}
			rows := apitest.ListedAttestations(t, f.Handler, "/api/v2", f.Issue.Key)
			gotPass := false
			var dump string
			for _, r := range rows {
				n := 0
				if r.PullRequest != nil {
					n = *r.PullRequest
				}
				dump += fmt.Sprintf(" [#%d %s attempt %d entry %d by %s/%s]", n, r.Verdict, r.Attempt, r.Entry, r.Writer.Kind, r.Writer.ID)
				if n == apitest.SettlementPull && r.Verdict == "pass" {
					gotPass = true
				}
			}
			t.Logf("R24PROBE case=%q check_serial=%d want_pass=%t got_pass=%t rows=%s", c.name, review.CheckSerial, c.wantPass, gotPass, dump)
			if gotPass != c.wantPass {
				t.Errorf("R24PROBE MISMATCH case=%q: #%d reads pass=%t, want pass=%t", c.name, apitest.SettlementPull, gotPass, c.wantPass)
			}
		})
	}
}
