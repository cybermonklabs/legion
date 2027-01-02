//go:build testhooks

package workflow_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestStandaloneTestingPlacementsReadOneSnapshotAcrossTake(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "late", "role": "tester", "attests": []string{"work"}})
	const head = apitest.TaskWorkflowHead
	producer := f.Worker(t, "session-snapshot-producer")
	work := f.Take(t, "work", f.Team)
	f.ReportFor(t, work, f.ConfirmRevision(t, work, producer, head), producer,
		report.Facts{Summary: "Produced pull-free work", Commit: head, Body: "{}"})
	attempt := f.Take(t, "test", f.Team)
	f.ConfirmRevision(t, attempt, f.Worker(t, "session-snapshot-tester"), head)

	gate := storetest.NewStatementGate()
	api.ServerDepsForTest(f.Served).Store = storetest.TracedStore(t, f.Database, gate)
	var late string
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select attempt::text, input_attempt::text, attests from workflow_task_attempt_inputs")
	}, func(context.Context, *pgx.Conn) {
		late = f.Take(t, "late", f.Team)
	})
	defer func() {
		if failure := recover(); failure != nil {
			t.Errorf("workflow read panicked after signed Take committed attempt %q between queries: %v", late, failure)
		}
	}()
	view, err := legionkit.Of(f.Served.Server).ReadIssueWorkflowFor(t.Context(), f.Issue.Key, nil)
	if err != nil {
		t.Fatal(err)
	}
	if late == "" {
		t.Fatal("the signed Take did not run at the attempt/input boundary")
	}
	placements := view.TaskWorkflow.StandaloneTestingPlacements()
	if len(placements) != 1 || placements[0].Repository != apitest.SettlementRepo ||
		placements[0].Revision != head || placements[0].PullRequest != 0 || view.TaskWorkflow.Attempt(late) != nil {
		t.Fatalf("the read must keep only the prior pull-free placement, got %+v", placements)
	}
	fresh := apitest.TaskAttemptIn(t, f.Workflow(t), late)
	if len(fresh.Inputs) != 1 || fresh.Inputs[0] != (report.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("the next snapshot did not see the signed Take and input: %+v", fresh)
	}
}
