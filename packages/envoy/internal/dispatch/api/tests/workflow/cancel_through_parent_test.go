//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestCancellingAChildDoesNotFinishItsDelegatedTask(t *testing.T) {
	t.Parallel()
	child := testserver.NewTaskWorkflowRig(t)
	parent, cancel, _ := cancelThroughParent(t, child, "todo")
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("wait", "delegate"))

	cancel()
	view := testserver.ReadDependencyWorkflow(t, parent)
	slot := apitest.TaskSlotIn(t, *view.TaskWorkflow, "delegate")
	if slot.Child == nil || slot.Child.Issue != child.Issue.Key || slot.Child.Status != "done" ||
		slot.Child.Open || slot.ChildClosedSeq == nil {
		t.Fatalf("the cancelled child should still appear closed in the parent's slot: %+v", slot)
	}
	if slot.State != "waiting" || slot.DelegatedResult != nil {
		t.Errorf("cancellation finished the delegated task: state %q, result %+v; want waiting with no result", slot.State, slot.DelegatedResult)
	}
	if waiter := apitest.TaskSlotIn(t, *view.TaskWorkflow, "wait"); waiter.Ready || len(waiter.DependencyInputs) != 0 {
		t.Errorf("cancellation released the dependent task: %+v", waiter)
	}
}

func TestAClosedChildReopensOnlyForAnAuthorizedRequest(t *testing.T) {
	t.Parallel()
	const project = apitest.RuleProject
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		ParentStatusRuleProjects: []string{project}, DocumentClock: clocktest.Held(),
	})
	apitest.CreateTestProject(t, rig.Handler, project)
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	agent := testserver.NewBrokerCaller(t)
	controller, architect := apitest.LiveNamedToken(agent.Jkt), apitest.LiveNamedToken(agent.Jkt)
	controller.Session, architect.Session = uuid.NewString(), uuid.NewString()
	controller.Projects, architect.Projects = []string{project}, []string{project}
	rig.Broker.Says("the-controller", controller)
	rig.Broker.Says("the-architect", architect)
	rig.Broker.Says("the-daemon", testserver.LiveDaemonTokenOf(agent.Jkt, project))
	apitest.WantStatus(t, "publish the controller", rig.Serve(agent.Presenting(t, http.MethodPut,
		apitest.ControllerAPIPath(project), "the-daemon", map[string]any{"session": controller.Session, "revision": 1})), http.StatusOK)

	for _, parentStatus := range []string{"in_progress", "backlog", "done"} {
		for _, requester := range []string{"person", "the-controller", "the-architect"} {
			t.Run(parentStatus+"/"+requester, func(t *testing.T) {
				root := issues.File(t, "Root of the requested work", "in_progress", "")
				parent := issues.File(t, "Parent of the requested work", "in_progress", root)
				child := issues.File(t, "The child with completed work", "done", parent)
				sibling := issues.File(t, "Completed work beside the child", "done", parent)
				path := "/api/v2/issues/" + child
				apitest.WantStatus(t, "publish the parent's architect", rig.Serve(agent.Presenting(t, http.MethodPut,
					"/api/v2/issues/"+parent+"/role-holder-session-set", "the-daemon", map[string]any{
						"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Session}},
					})), http.StatusOK)
				if parentStatus != "in_progress" {
					apitest.SetIssueStatus(t, rig.Handler, parent, parentStatus)
				}
				rootStatus := "in_progress"
				if parentStatus == "done" {
					apitest.SetIssueStatus(t, rig.Handler, root, "done")
					rootStatus = "done"
				}

				revision := func(key string) int {
					t.Helper()
					return apitest.IssueLastSeq(t, rig.Database, key)
				}
				beforeChild, beforeParent, beforeRoot, beforeSibling := revision(child), revision(parent), revision(root), revision(sibling)
				requestID := uuid.NewString()
				reopen := func() *httptest.ResponseRecorder {
					t.Helper()
					body := map[string]any{"status": "todo"}
					var request *http.Request
					if requester == "person" {
						request = apitest.NewDispatchRequest(t, http.MethodPatch, path, body, "alice")
					} else {
						request = agent.Presenting(t, http.MethodPatch, path, requester, body)
					}
					request.Header.Set("Idempotency-Key", requestID)
					return rig.Serve(request)
				}
				if requester == "the-architect" {
					apitest.RequireRefused(t, reopen(), http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
					issues.RequireIssue(t, child, "done", parent)
					if revision(child) != beforeChild || revision(parent) != beforeParent || revision(root) != beforeRoot {
						t.Fatal("the refused request wrote to the child or its ancestors")
					}
				} else {
					apitest.WantStatus(t, "reopen the child", reopen(), http.StatusOK)
					issues.RequireIssue(t, child, "todo", parent)
					afterChild, afterParent, afterRoot := revision(child), revision(parent), revision(root)
					if afterChild <= beforeChild {
						t.Fatal("Dispatch did not record the child's reopen")
					}
					if parentStatus == "done" {
						if afterParent <= beforeParent || afterRoot <= beforeRoot {
							t.Fatal("Dispatch did not record both ancestors reopening")
						}
						rootStatus = "in_progress"
					}
					apitest.WantStatus(t, "replay the child's request", reopen(), http.StatusOK)
					if revision(child) != afterChild || revision(parent) != afterParent || revision(root) != afterRoot {
						t.Fatal("replaying the child's request wrote to the child or its ancestors")
					}
				}
				wantParent := parentStatus
				if parentStatus == "done" && requester != "the-architect" {
					wantParent = "in_progress"
				}
				issues.RequireIssue(t, parent, wantParent, root)
				issues.RequireIssue(t, root, rootStatus, "")
				issues.RequireIssue(t, sibling, "done", parent)
				if revision(sibling) != beforeSibling {
					t.Fatal("the child's request changed completed work beside it")
				}
			})
		}
	}
}
