//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAnArchitectsOwnDocumentSelectionBeforeCustodyRecordsItsSelector holds that, before a team takes the plan task,
// the architect that owns the plan and selects it through its own login with tasks_from_document is the plan's
// verified selector: plan_selection_receipts and the authorized event log name it.
func TestAnArchitectsOwnDocumentSelectionBeforeCustodyRecordsItsSelector(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, rig testserver.TaskWorkflowRig) {
		t.Helper()
		apitest.WantStatus(t, "start "+rig.Issue.Key+" as a Legion issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
	}
	for _, tc := range []struct {
		name, childHolder, selector string
		running                     bool
	}{
		{name: "the running child's own architect", running: true, childHolder: relayChildArchitect, selector: relayChildArchitect},
		{name: "the parent's architect of a parked child", selector: relayParentArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := newRelayTree(t)
			start(t, tree.parent)
			publishRelayArchitect(t, tree.parent, relayParentArchitect)
			if tc.running {
				start(t, tree.child)
			}
			if tc.childHolder != "" {
				publishRelayArchitect(t, tree.child, tc.childHolder)
			}
			testserver.AwaitSettled(t, tree.child.Database, tree.artifact)
			architect := tree.child.Worker(t, tc.selector)
			before := apitest.EventHead(t, tree.child.Database)
			response := tree.child.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), architect, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": tree.artifact, "version": 1, "tasks": nil, "tasks_from_document": true,
			})
			tree.requireChildSelector(t, response, before, tc.selector)
		})
	}
}
