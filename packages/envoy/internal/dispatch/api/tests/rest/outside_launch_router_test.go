//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// TestOutsideLaunchRoutesAdmitOnlyTheRecordedExecutingDaemon: an outside team's attempt records
// the team's project as its executing project. The router admits that project's proven daemon
// on the launch's confirmation (PUT), retirement (DELETE) and the task's release, and the
// native handler decides in its transaction. The source issue's own daemon and a third
// project's daemon are refused on each route and change nothing. A repeated confirmation and a
// repeated retirement answer the same and change nothing more.
func TestOutsideLaunchRoutesAdmitOnlyTheRecordedExecutingDaemon(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"))
	// The fixture takes the task and confirms launch 1 as the executing team's daemon.
	held := testserver.TakeOutsideTaskForRecovery(t, source, "work")
	third, thirdRun := testserver.ActiveTaskTeam(t, source.RouteTour)
	if core.LegionProjectOfForTest(third.Issue.Key) == core.LegionProjectOfForTest(held.Taker.Issue.Key) ||
		core.LegionProjectOfForTest(held.Taker.Issue.Key) == core.LegionProjectOfForTest(source.Issue.Key) || thirdRun == held.Grant.TeamRun {
		t.Fatal("the test did not create three projects")
	}
	launch := "/runs/" + held.Grant.Attempt + "/launches/1"
	view, slot := held.Read(t)
	binding := report.Binding{
		TeamRun: held.Grant.TeamRun, Session: held.Worker.Token, BindingID: held.Binding,
		ReadinessRevision: slot.ReadinessRevision, Repository: "acme/source",
	}
	unchanged := func(what string, before legionkit.IssueWorkflowSnapshotForTest) {
		t.Helper()
		after := testserver.ReadDependencyWorkflow(t, source)
		if after.Revision != before.Revision || !reflect.DeepEqual(apitest.TaskAttemptIn(t, *after.TaskWorkflow, held.Grant.Attempt),
			apitest.TaskAttemptIn(t, *before.TaskWorkflow, held.Grant.Attempt)) {
			t.Fatalf("%s changed the outside attempt: revision %d to %d", what, before.Revision, after.Revision)
		}
	}
	refused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		apitest.WantCode(t, apitest.WantStatus(t, what, response, http.StatusForbidden), "RUN_REPORT_FORBIDDEN")
	}

	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "the executing daemon confirms its placed launch",
		source.Call(t, http.MethodPut, launch, held.Taker.Daemon, binding), http.StatusOK))
	view, _ = held.Read(t)
	again := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "the executing daemon repeats the same confirmation",
		source.Call(t, http.MethodPut, launch, held.Taker.Daemon, binding), http.StatusOK))
	if !reflect.DeepEqual(again, confirmed) {
		t.Fatalf("the repeated confirmation answered %+v, first %+v", again, confirmed)
	}
	unchanged("the repeated confirmation", view)

	refused("the source issue's own daemon cannot confirm the outside launch",
		source.Call(t, http.MethodPut, launch, source.Daemon, binding))
	refused("a third project's daemon cannot confirm the outside launch",
		source.Call(t, http.MethodPut, launch, third.Daemon, binding))
	refused("the source issue's own daemon cannot retire the outside launch",
		source.Call(t, http.MethodDelete, launch, source.Daemon, nil))
	refused("a third project's daemon cannot retire the outside launch",
		source.Call(t, http.MethodDelete, launch, third.Daemon, nil))
	unchanged("the refused confirmations and retirements", view)

	retired := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "the executing daemon retires its launch",
		source.Call(t, http.MethodDelete, launch, held.Taker.Daemon, nil), http.StatusOK))
	after := testserver.ReadDependencyWorkflow(t, source)
	got := apitest.TaskAttemptIn(t, *after.TaskWorkflow, held.Grant.Attempt)
	if len(got.Launches) != 1 || !got.Launches[0].Retired {
		t.Fatalf("the executing daemon's retirement left launches %+v", got.Launches)
	}
	replayed := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "the executing daemon repeats the same retirement",
		source.Call(t, http.MethodDelete, launch, held.Taker.Daemon, nil), http.StatusOK))
	if !reflect.DeepEqual(replayed, retired) {
		t.Fatalf("the repeated retirement answered %+v, first %+v", replayed, retired)
	}
	unchanged("the repeated retirement", after)

	release := "/tasks/" + held.Task + "/release/close"
	closeBody := map[string]any{"team_run": held.Grant.TeamRun, "attempt": held.Grant.Attempt}
	refused("a third project's daemon cannot close the outside team's custody",
		source.Call(t, http.MethodPost, release, third.Daemon, closeBody))
	unchanged("the refused close", after)
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "the executing daemon closes the custody of its retired launch",
		source.Call(t, http.MethodPost, release, held.Taker.Daemon, closeBody), http.StatusOK))
	if closed.ReleaseID == "" || closed.ClosedAt == nil || len(closed.Launches) != 0 {
		t.Fatalf("closing after the retirement answered %+v, want a release with no launch left to end", closed)
	}
}
