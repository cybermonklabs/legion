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
)

var launchEndQueries = map[string]string{report.LaunchCancelled: "?cancel=true", report.LaunchSealed: "?downgrade=true",
	report.CheckoutMismatch: "?result=checkout_mismatch"}

func launchEnd(attempt, number, state, binding string) issueAct {
	path := "/runs/" + attempt + "/launches/" + number
	act := issueAct{
		old:      actForm{method: http.MethodDelete, path: path + launchEndQueries[state]},
		internal: actForm{method: http.MethodPost, path: path + "/end", body: map[string]any{"state": state}},
	}
	if binding != "" {
		act.old.headers, act.internal.body["binding_id"] = map[string]string{"X-Dispatch-Task-Binding": binding}, binding
	}
	return act
}

func (f taskActs) misplaced(t *testing.T, task string) boundLaunch {
	t.Helper()
	launch := boundLaunch{attempt: f.Take(t, task, f.Team), binding: uuid.NewString()}
	apitest.WantStatus(t, "confirm the placement of "+task, f.Call(t, http.MethodPut, "/runs/"+launch.attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "binding_id": launch.binding, "agent_key": task, "repository": apitest.SettlementRepo,
		"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, launch.attempt),
	}), http.StatusOK)
	return launch
}

func TestALaunchEndsTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	for _, state := range []string{report.LaunchRetired, report.LaunchCancelled, report.CheckoutMismatch, report.LaunchSealed} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			tasks := []string{"one", "two", "three", "four"}
			f := newTaskActs(t, append(tasks, "standing")...)
			daemon := daemonOfAStranger(t, f.RouteTour, f.Issue)
			for index, task := range tasks {
				var launch boundLaunch
				binding := ""
				switch state {
				case report.CheckoutMismatch:
					launch = f.misplaced(t, task)
					binding = launch.binding
				case report.LaunchSealed:
					launch.attempt = f.Take(t, task, f.Team)
				case report.LaunchCancelled:
					launch, _ = f.report(t, task)
				default:
					launch = f.launch(t, task)
				}
				end, sender := launchEnd(launch.attempt, "1", state, binding), f.Daemon
				if index > 1 {
					sender = daemon
				}
				if index == 0 {
					f.requireSameRefusals(t, end)
					for what, refused := range map[string]struct {
						act  issueAct
						code apicode.Code
					}{
						"a number that is none":     {launchEnd(launch.attempt, "one", state, binding), apicode.RunReportInput},
						"the launch 0":              {launchEnd(launch.attempt, "0", state, binding), apicode.RunReportInput},
						"a run that is no UUID":     {launchEnd("one", "1", state, binding), apicode.RunReportInput},
						"a run that does not exist": {launchEnd(uuid.NewString(), "1", report.LaunchRetired, ""), apicode.RunReportMissing},
						"a mismatch of another binding": {launchEnd(launch.attempt, "1", report.CheckoutMismatch, uuid.NewString()),
							map[bool]apicode.Code{true: apicode.RunReportMissing, false: apicode.RunReportConflict}[state == report.LaunchSealed]},
						"a mismatch of no binding": {launchEnd(launch.attempt, "1", report.CheckoutMismatch, ""),
							map[bool]apicode.Code{true: apicode.RunReportMissing, false: apicode.RunReportConflict}[state == report.LaunchSealed]},
					} {
						if code := f.requireSameRefusal(t, what, f.Issue.Key, refused.act, f.Daemon); code != refused.code.Name() {
							t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
						}
					}
				}
				f.requireWrittenOnce(t, "the end of "+task, index%2 == 1, end, sender)
			}
			if live := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches where issue_key = $1 and not retired`, f.Issue.Key); live != 0 {
				t.Errorf("%d launches can still report after each ended, want none", live)
			}
		})
	}
}

func TestALaunchWhoseReportStandsAnswersItAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := newTaskActs(t, "one", "two")
	launch, receipt := f.report(t, "one")
	for _, state := range []string{report.LaunchRetired, report.LaunchSealed} {
		f.requireWrittenOnce(t, state+" of a launch whose report stands", true, launchEnd(launch.attempt, "1", state, ""), f.Daemon)
		answer := apitest.DecodeBody[report.Retirement](t, f.send(t, true, f.Issue.Key, launchEnd(launch.attempt, "1", state, ""), f.Daemon))
		if answer.Receipt == nil || answer.Receipt.ID != receipt || answer.Retired {
			t.Errorf("%s of a launch whose report stands answered %+v, want report %s alone", state, answer, receipt)
		}
	}

	path := "/runs/" + launch.attempt + "/launches/1/end"
	for what, body := range map[string]map[string]any{
		"no state":                          {},
		"a state that is none":              {"state": "stopped"},
		"a retirement that names a binding": {"state": report.LaunchRetired, "binding_id": launch.binding},
	} {
		answer := f.send(t, true, f.Issue.Key, issueAct{internal: actForm{method: http.MethodPost, path: path, body: body}}, f.Daemon)
		if code, _ := testserver.RefusalOf(t, answer); code != apicode.InvalidInput.Name() {
			t.Errorf("%s answered %d %s, want the refusal %s", what, answer.Code, answer.Body, apicode.InvalidInput.Name())
		}
	}
}
