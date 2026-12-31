//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTaskCutoverDelegatedLaunchRequiresCurrentWorkerProof(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	other := rig.Worker(t, "session-fedcba9876543210")
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	otherBinding := rig.Confirm(t, rig.Take(t, "other", team), team, other)
	path := "/runs/" + attempt + "/launches/1?task=work"
	apitest.WantStatus(t, "the worker bound to that launch still reads with its own credential",
		rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	apitest.WantStatus(t, "a different worker credential cannot read this launch",
		rig.Call(t, http.MethodGet, path, other, nil), http.StatusForbidden)
	for _, tc := range []struct {
		name, team, worker, binding string
		want                        int
	}{
		{name: "missing proof", team: team, worker: worker.Token, want: http.StatusForbidden},
		{name: "another team run", team: uuid.NewString(), worker: worker.Token, binding: binding, want: http.StatusForbidden},
		{name: "another worker", team: team, worker: other.Token, binding: binding, want: http.StatusForbidden},
		{name: "another launch binding", team: team, worker: worker.Token, binding: otherBinding, want: http.StatusForbidden},
		{name: "exact team run and boot-authenticated worker", team: team, worker: worker.Token, binding: binding, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := rig.RequestFor(t, http.MethodGet, path, rig.Daemon, nil)
			request.Header.Set("X-Dispatch-Task-Team", tc.team)
			request.Header.Set("X-Dispatch-Task-Session", tc.worker)
			request.Header.Set("X-Dispatch-Task-Binding", tc.binding)
			apitest.WantStatus(t, tc.name, rig.Serve(request), tc.want)
		})
	}
}

// TestAReportedTaskLaunchCanNoLongerReceiveWork holds that a launch whose attempt holds an accepted
// report is no longer current: neither its bound worker nor the daemon delivering for that worker
// reads it as eligible.
func TestAReportedTaskLaunchCanNoLongerReceiveWork(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1?task=work"
	delivered := func() *httptest.ResponseRecorder {
		request := rig.RequestFor(t, http.MethodGet, path, rig.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Team", team)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return rig.Serve(request)
	}
	apitest.WantStatus(t, "the bound worker reads its launch before it reports", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	apitest.WantStatus(t, "the daemon delivers to the launch before it reports", delivered(), http.StatusOK)
	apitest.WantStatus(t, "accept the launch's report", rig.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	for _, read := range []struct {
		who      string
		response *httptest.ResponseRecorder
	}{
		{"the bound worker", rig.Call(t, http.MethodGet, path, worker, nil)},
		{"the daemon delivering for the bound worker", delivered()},
	} {
		if read.response.Code != http.StatusConflict || apitest.ResponseCode(t, read.response) != apicode.RunReportConflict.Name() {
			t.Errorf("%s read the reported launch: %d %s, want 409 %s", read.who, read.response.Code, read.response.Body.String(),
				apicode.RunReportConflict.Name())
		}
	}
}
