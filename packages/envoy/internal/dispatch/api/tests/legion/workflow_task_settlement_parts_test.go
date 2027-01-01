//go:build testhooks

package legion_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func TestATaskIsDecidedRightWhenASettleStopsBetweenItsHeads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		owe     bool
		between string
	}{
		{"under the mark of a new Verification version", true, "waiting"},
		{"with no mark", false, "pass"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			var basis *string
			settle := func(ctx context.Context, state, reason string) (int, error) {
				var heads []apidelivery.HeadStatesForTest
				for index, head := range []string{apitest.TaskWorkflowHead, strings.Repeat("b2", 20)} {
					checks := []string{"functional-proof", "second-proof"}
					var states []apidelivery.CheckStateAtForTest
					for _, check := range checks {
						states = append(states, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: check, State: state, Reason: reason, Version: 1}))
					}
					heads = append(heads, *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{
						Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{apitest.SettlementPull + index}, Checks: checks, States: states,
					}))
				}
				settled, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0,
					*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{
						Artifact: &f.Issue.Document, BasisOwed: basis, PullScopeOwed: f.ScopeMarks(t), Heads: heads,
					}))
				return apidelivery.CheckStatesSettledEventsForTest(&settled), err
			}
			if _, err := settle(t.Context(), "no", "no_result"); err != nil {
				t.Fatal(err)
			}
			receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "waiting")
			if row.owe {
				if err := f.Database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
					where issue_key = $1 returning basis_owed::text`, f.Issue.Key).Scan(&basis); err != nil {
					t.Fatal(err)
				}
			}

			*core.CheckStatesSchedulePartForTest(apidelivery.CheckStatesSettlerScheduleForTest(f.Settler)) = 1
			stopped, stop := context.WithCancel(t.Context())
			defer stop()
			*core.CheckStatesHooksAfterPartForTest(apidelivery.CheckStatesSettlerHooksForTest(f.Settler)) = func(string) { stop() }
			if events, err := settle(stopped, "yes", ""); err == nil || events != 2 {
				t.Fatalf("the settle that stopped wrote %d events, %v; want the two of its first head, and an error", events, err)
			}
			f.RequireStoredDecision(t, receipt.ID, row.between)
			if events, err := settle(t.Context(), "yes", ""); err != nil || events != 2 {
				t.Fatalf("the next settle wrote %d events, %v; want the two of the other head", events, err)
			}
			f.RequireStoredDecision(t, receipt.ID, "pass")
			if workflow := f.Workflow(t); len(workflow.Attempts) != 1 || !workflow.Attempts[0].PassStands {
				t.Fatalf("the test does not pass once every head is settled: %+v", workflow.Attempts)
			}
		})
	}
}
