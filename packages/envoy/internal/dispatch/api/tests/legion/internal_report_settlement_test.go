//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var reportedWork = report.Facts{Summary: "The work is done.", Commit: apitest.TaskWorkflowHead, Body: "{}"}

func (f taskActs) report(t *testing.T, task string) (boundLaunch, string) {
	t.Helper()
	launch := f.launch(t, task)
	return launch, f.ReportFor(t, launch.attempt, launch.binding, launch.worker, reportedWork).ID
}

func (f taskActs) stepReport(t *testing.T, worker string) (run, receipt string) {
	t.Helper()
	run = uuid.NewString()
	f.WriteStep(t, f.Issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(f.Issue.Key))))
	binding := report.Binding{Session: worker, Start: 1, BindingID: uuid.NewString()}
	apitest.WantStatus(t, "bind the run of "+worker, f.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
	return run, f.ReportFor(t, run, binding.BindingID, f.Worker(t, worker), reportedWork).ID
}

func settlement(run, receipt, state string, body map[string]any) issueAct {
	old := actForm{method: http.MethodPut, path: "/runs/" + run + "/report-applications/" + receipt}
	if state == report.Returned {
		old.path, old.body = "/runs/"+run+"/report-returns/"+receipt, body
	}
	return issueAct{old: old, internal: actForm{method: http.MethodPost, path: "/runs/" + run + "/reports/" + receipt + "/settle",
		body: apitest.WithFields(body, map[string]any{"state": state})}}
}

func TestAReportIsSettledTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	because := map[string]any{"reason": "The head moved after the report."}
	t.Run("applied", func(t *testing.T) {
		t.Parallel()
		f := newTaskActs(t, "one", "two", "three", "four")
		daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
		for index, task := range []string{"one", "two", "three", "four"} {
			launch, receipt := f.report(t, task)
			applied, sender := settlement(launch.attempt, receipt, report.Applied, nil), f.Daemon
			if index > 1 {
				sender = daemon
			}
			if index == 0 {
				f.requireSameRefusals(t, applied)
				for what, refused := range map[string]struct {
					act  issueAct
					code apicode.Code
				}{
					"a receipt that is no UUID": {settlement(launch.attempt, "one", report.Applied, nil), apicode.RunReportInput},
					"a run that is no UUID":     {settlement("one", receipt, report.Applied, nil), apicode.RunReportInput},
					"a receipt of no report":    {settlement(launch.attempt, uuid.NewString(), report.Applied, nil), apicode.RunReportMissing},
					"a run that does not exist": {settlement(uuid.NewString(), receipt, report.Applied, nil), apicode.RunReportMissing},
					"a return of no reason":     {settlement(launch.attempt, receipt, report.Returned, map[string]any{}), apicode.RunReportInput},
					"a return of a blank reason": {settlement(launch.attempt, receipt, report.Returned, map[string]any{"reason": " \n"}),
						apicode.RunReportInput},
				} {
					if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
						t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
					}
				}
			}
			f.requireWrittenOnce(t, "the application of "+task, index%2 == 1, applied, sender)
			if code := f.requireSameRefusal(t, "a return after the application", f.Issue.Key,
				settlement(launch.attempt, receipt, report.Returned, because), f.Daemon); code != apicode.RunReportConflict.Name() {
				t.Errorf("a return after the application was refused %s, want %s", code, apicode.RunReportConflict.Name())
			}
			if index != 0 {
				continue
			}
			for what, body := range map[string]map[string]any{
				"no state":                     {},
				"a state that is none":         {"state": "accepted"},
				"an application with a reason": {"state": report.Applied, "reason": "Because."},
			} {
				answer := f.send(t, true, f.Issue.Key, issueAct{internal: actForm{method: http.MethodPost, path: applied.internal.path, body: body}}, f.Daemon)
				if code, _ := testserver.RefusalOf(t, answer); code != apicode.InvalidInput.Name() {
					t.Errorf("%s answered %d %s, want the refusal %s", what, answer.Code, answer.Body, apicode.InvalidInput.Name())
				}
			}
		}
	})
	for _, order := range reportOrders {
		t.Run("returned, "+order.name, func(t *testing.T) {
			t.Parallel()
			f := newTaskActs(t)
			run, receipt := f.stepReport(t, "session-of-a-step")
			returned := settlement(run, receipt, report.Returned, because)
			f.requireSameRefusals(t, returned)
			f.requireWrittenOnce(t, "the return", order.first == core.InternalPrefix, returned, f.Daemon)
			for what, later := range map[string]issueAct{
				"an application after the return": settlement(run, receipt, report.Applied, nil),
				"a return with another reason":    settlement(run, receipt, report.Returned, map[string]any{"reason": "Another."}),
			} {
				if code := f.requireSameRefusal(t, what, f.Issue.Key, later, f.Daemon); code != apicode.RunReportConflict.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, apicode.RunReportConflict.Name())
				}
			}
		})
	}
}
