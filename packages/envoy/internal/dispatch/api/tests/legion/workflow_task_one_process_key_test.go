//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestOneProcessKeyServesTwoOpenLaunchesAndCorrectsTheFirst keeps one worker process, with one
// session and one key, for launch 1 of task A and then launch 1 of task B while A's launch is open.
// Dispatch confirms B with the key that A's launch holds, and that key corrects A's returned report
// and reports B.
func TestOneProcessKeyServesTwoOpenLaunchesAndCorrectsTheFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-one-process")
	a := rig.Take(t, "a", team)
	bindingA, _ := confirmTaskKeyReportLaunch(t, rig, a, team, worker.Token, 1, worker)
	initial := report.Submission{Launch: 1, BindingID: bindingA, Facts: report.Facts{Summary: "Task A complete", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record A's report",
		rig.Serve(rig.ReportRequest(t, a, worker, initial, uuid.NewString())), http.StatusOK))
	if accepted.ID == "" || accepted.Status != report.Accepted {
		t.Fatalf("A has no accepted report: %+v", accepted)
	}

	b := rig.Take(t, "b", team)
	bindingB := uuid.NewString()
	plan := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: b}.PlanID(t)
	confirmed := rig.Call(t, http.MethodPut, "/runs/"+b+"/launches/1"+apitest.DurableReportBind, rig.Daemon, report.Binding{
		Session: worker.Token, TeamRun: team, BindingID: bindingB, ReadinessRevision: rig.LaunchRevision(t, b),
		WorkerKey: &worker.Broker.Jkt, TaskText: &report.TaskText{Text: "Build it.", PlanID: plan},
	})
	if confirmed.Code != http.StatusOK {
		t.Fatalf("B's launch with the key that A's open launch holds: status=%d body=%s, want 200", confirmed.Code, confirmed.Body)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
		where issue_key = $1 and session = $2 and worker_key_thumbprint = $3 and not retired`, rig.Issue.Key, worker.Token, worker.Broker.Jkt); got != 2 {
		t.Fatalf("%d open launches hold the process key, want A's and B's", got)
	}
	opened := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, "the process key reads B's task", rig.AgentTask(t, worker.Token, worker), http.StatusOK))
	if opened.Attempt != b || opened.Launch != 1 || opened.BindingID != bindingB {
		t.Fatalf("the process read %+v, want attempt %s launch 1 and binding %s", opened, b, bindingB)
	}

	returned, err := rig.Database.Pool.Exec(t.Context(), `update workflow_run_reports set state = 'returned', reason = 'the task needs a correction'
		where issue_key = $1 and run_id = $2 and id = $3 and launch = 1 and state = 'accepted'`, rig.Issue.Key, a, accepted.ID)
	if err != nil || returned.RowsAffected() != 1 {
		t.Fatalf("prepare A's returned receipt %s: %v (%d rows)", accepted.ID, err, returned.RowsAffected())
	}
	corrected := initial
	corrected.AfterReceipt, corrected.Summary = accepted.ID, "Task A corrected"
	if got := rig.Serve(rig.ReportRequest(t, a, worker, corrected, uuid.NewString())); got.Code != http.StatusOK {
		t.Fatalf("the process key corrects A while B's launch is open: status=%d body=%s, want 200", got.Code, got.Body)
	}
	if got := rig.Submit(t, b, bindingB, worker, report.Facts{Summary: "Task B complete", Commit: apitest.TaskWorkflowHead, Body: "{}"}); got.Code != http.StatusOK {
		t.Fatalf("the process key reports B: status=%d body=%s, want 200", got.Code, got.Body)
	}
}
