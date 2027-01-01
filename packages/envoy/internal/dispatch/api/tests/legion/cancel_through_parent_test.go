//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func cancelThroughParent(t *testing.T, rig testserver.TaskWorkflowRig, status string) (parent testserver.TaskWorkflowRig, cancel, reopen func()) {
	t.Helper()
	person := testserver.TourPerson("alice")
	parent = rig
	parent.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the Legion parent",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "The parent of the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "attach the child to its parent", rig.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
	architect := rig.Worker(t, "session-cancelling-architect")
	apitest.WantStatus(t, "the daemon publishes the parent's proven architect",
		parent.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}},
		}), http.StatusOK)
	cancel = func() {
		t.Helper()
		apitest.WantStatus(t, "the parent's architect cancels the unfinished child", rig.Call(t, http.MethodPost, "/close", architect, map[string]any{
			"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key),
			"reason": "The parent no longer wants the work.",
		}), http.StatusOK)
		state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close", rig.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseCancelled || state.FoldedInto != "" {
			t.Fatalf("the close is %+v, want a cancellation that is not a fold", state)
		}
	}
	reopen = func() {
		t.Helper()
		apitest.WantStatus(t, "a person reopens the child", rig.Call(t, http.MethodPatch, "", person, map[string]any{"status": status}), http.StatusOK)
	}
	return parent, cancel, reopen
}
