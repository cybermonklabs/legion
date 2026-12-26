package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestTaskCutoverDelegatedLaunchRequiresCurrentWorkerProof(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.worker(t, "session-0123456789abcdef")
	other := rig.worker(t, "session-fedcba9876543210")
	attempt := rig.take(t, "work", team)
	binding := rig.confirm(t, attempt, team, worker)
	otherBinding := rig.confirm(t, rig.take(t, "other", team), team, other)
	path := "/runs/" + attempt + "/launches/1?task=work"
	wantStatus(t, "the worker bound to that launch still reads with its own credential",
		rig.call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	wantStatus(t, "a different worker credential cannot read this launch",
		rig.call(t, http.MethodGet, path, other, nil), http.StatusForbidden)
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
			request := rig.requestFor(t, http.MethodGet, path, rig.daemon, nil)
			request.Header.Set("X-Dispatch-Task-Team", tc.team)
			request.Header.Set("X-Dispatch-Task-Session", tc.worker)
			request.Header.Set("X-Dispatch-Task-Binding", tc.binding)
			wantStatus(t, tc.name, rig.serve(request), tc.want)
		})
	}
}
