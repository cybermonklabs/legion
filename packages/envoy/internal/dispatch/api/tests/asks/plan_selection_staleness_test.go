//go:build testhooks

package asks_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// The gate reads the evidence of a carry in one transaction (readIssueWorkflow) and records the
// carry in another, under the issue lock (recordTaskCarry). A task plan's plan.recorded event has
// no owner, so a plan write between the two leaves the issue's last_seq, the workflow's Revision,
// where it was. Each plan row writes the plan between the read and the carry: the carry must
// refuse with RUN_REPORT_CONFLICT and record no carried head. The row without a plan write records
// the carry, so each refusal comes from the plan write.
//
// Red controls, in workflowstore/task_merge_evidence.go:
//   - SameSelectedTaskPlan compares only the plan's id, generation and document, the check before
//     this test: the row "a production check role set at the selected version" records a carry.
//   - SameSelectedTaskPlan answers true, which leaves the Revision compare alone: both plan rows
//     record a carry.
func TestTaskCarryRefusesAPlanWrittenAfterItsEvidence(t *testing.T) {
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, row := range []struct {
		name  string
		write func(t *testing.T, f testserver.TaskSettlementFixture, selected *workflowstore.Plan)
		check func(t *testing.T, prior, after *workflowstore.Plan)
	}{
		{name: "no plan write"},
		{
			name: "a newer plan selected",
			write: func(t *testing.T, f testserver.TaskSettlementFixture, _ *workflowstore.Plan) {
				apitest.WantStatus(t, "select generation 2 of the same work", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
					map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask()}}), http.StatusOK)
			},
			check: func(t *testing.T, prior, after *workflowstore.Plan) {
				if after == nil || after.ID == prior.ID || after.Generation != 2 {
					t.Fatalf("the selected plan after the write = %+v, want a plan other than %s at generation 2", after, prior.ID)
				}
			},
		},
		{
			name: "a production check role set at the selected version",
			write: func(t *testing.T, f testserver.TaskSettlementFixture, selected *workflowstore.Plan) {
				apitest.WantStatus(t, "set the production check role of the selected plan", f.Call(t, http.MethodPut, "/plans/"+selected.ID, f.Daemon,
					map[string]any{"source": "default", "generation": selected.Generation, "production_check_role": "tester",
						"tasks": []map[string]any{apitest.JoinedTask()}}), http.StatusOK)
			},
			check: func(t *testing.T, prior, after *workflowstore.Plan) {
				if after == nil || after.ID != prior.ID || after.Generation != prior.Generation || after.Document != nil || prior.Document != nil ||
					prior.ProductionCheckRole != "" || after.ProductionCheckRole != "tester" {
					t.Fatalf("the selected plan after the write = %+v, before it %+v; want the same id, generation and no document, "+
						"with the production check role tester set", after, prior)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo = mergewindowtest.Repo
			f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, "")
			joined := f.Take(t, "join", f.Team)
			worker := f.Worker(t, "session-joiner")
			receipt := f.ReportFor(t, joined, f.Confirm(t, joined, f.Team, worker), worker,
				report.Facts{Summary: "Joined work", Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull}})
			testserver.CloseReportedTask(t, f, "join", joined)
			testserver.WriteTaskCarryHead(t, f, repo, head, "")
			gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			evidence := testserver.JoinedCarryEvidence(t, gate, f.Issue.Key, receipt.ID)
			prior := delivery.TaskGateResultSnapshotForTest(&evidence)
			if prior == nil || !prior.Plan.TaskForm() {
				t.Fatalf("the gate's evidence of %s holds no selected task plan: %+v", f.Issue.Key, prior)
			}
			if row.write != nil {
				row.write(t, f, prior.Plan)
				after, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if after.TaskWorkflow.Revision != prior.Revision {
					t.Fatalf("the plan write moved %s from revision %d to %d, want it left: a task plan's plan.recorded has no owner",
						f.Issue.Key, prior.Revision, after.TaskWorkflow.Revision)
				}
				row.check(t, prior.Plan, after.TaskWorkflow.Plan)
			}
			err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), f.Issue.Key, repo, apitest.SettlementPull, h.Origin.SHA("main"), head, evidence, true)
			var exact, all int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) filter (where receipt_id = $2::uuid and head_sha = $3), count(*)
				from workflow_task_carried_heads where issue_key = $1`, f.Issue.Key, receipt.ID, head).Scan(&exact, &all); err != nil {
				t.Fatal(err)
			}
			if row.write == nil {
				if err != nil || exact != 1 || all != 1 {
					t.Fatalf("the carry of %s at %s without a plan write: err=%v, rows %d of %d, want no error and the one carried head",
						receipt.ID, head, err, exact, all)
				}
				return
			}
			var refusal *apicode.Refused
			if !errors.Is(err, core.ErrReportStaleForTest) || !errors.As(err, &refusal) || refusal.Code.Name() != "RUN_REPORT_CONFLICT" ||
				refusal.Code.Status() != http.StatusConflict || all != 0 {
				t.Fatalf("the carry of %s at %s after the plan write: err=%v, %d carried heads, want 409 RUN_REPORT_CONFLICT and none",
					receipt.ID, head, err, all)
			}
		})
	}
}
