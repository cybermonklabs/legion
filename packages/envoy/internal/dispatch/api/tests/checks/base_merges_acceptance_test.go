//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/basemerges"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestTheBaseMergesHoldTheAcceptanceOfAStepPlan records the architect's acceptance as a step. A step that failed after it is
// the newest, so the acceptance no longer stands.
func TestTheBaseMergesHoldTheAcceptanceOfAStepPlan(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	read := func() dispatchwire.List[basemerges.BaseMergeRecord] {
		t.Helper()
		return apitest.DecodeStrict[dispatchwire.List[basemerges.BaseMergeRecord]](t, apitest.WantStatus(t, "the base merges",
			apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/internal/issues/"+r.issue+"/base-merges", nil, "alice"), http.StatusOK))
	}
	if before := read(); before.Total != 0 || before.Items == nil {
		t.Fatalf("before the acceptance the records are %+v, want an empty list", before)
	}
	step := passOwnerAcceptance(t, r, head)
	want := basemerges.BaseMergeRecord{Record: "acceptance", Task: "a", Attempt: step, Base: "main", Commit: head, Head: head, LaterCommits: "none",
		PullRequest: basemerges.BaseMergePullRequest{Repository: mergewindowtest.Repo, Number: 70}}
	if got := read(); got.Total != 1 || len(got.Items) != 1 || got.Items[0] != want {
		t.Fatalf("the records are %+v, want %+v alone", got, want)
	}
	recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultFailed, head, apitest.At(16))
	if after := read(); after.Total != 0 {
		t.Errorf("after a failed acceptance the records are %+v, want none", after)
	}
}
