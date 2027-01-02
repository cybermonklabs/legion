//go:build testhooks

package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const relayParentArchitect, relayChildArchitect = "session-parent-architect", "session-child-architect"

const relayGrandparentArchitect = "session-grandparent-architect"

type relayTree struct {
	parent, child testserver.TaskWorkflowRig
	artifact      string
}

func newRelayTree(t *testing.T) relayTree {
	t.Helper()
	parent := testserver.NewTaskWorkflowRig(t)
	child := nestRelayIssue(t, parent)
	startRelayIssue(t, parent)
	return relayTree{parent: parent, child: child, artifact: uploadRelayPlan(t, child)}
}

func nestRelayIssue(t *testing.T, above testserver.TaskWorkflowRig) testserver.TaskWorkflowRig {
	t.Helper()
	nested := above
	nested.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the nested issue",
		apitest.DispatchRequest(t, above.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(above.Issue.Key), "title": "The nested work", "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "nest the parked issue under "+above.Issue.Key, nested.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"parent": above.Issue.Key}), http.StatusOK)
	return nested
}

func startRelayIssue(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	apitest.WantStatus(t, "start "+rig.Issue.Key+" as a Legion issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
}

func uploadRelayPlan(t *testing.T, rig testserver.TaskWorkflowRig) string {
	t.Helper()
	const authored = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n"
	return apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", authored)
}

func publishRelayArchitect(t *testing.T, rig testserver.TaskWorkflowRig, session string) {
	t.Helper()
	apitest.WantStatus(t, "publish the architect of "+rig.Issue.Key, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": session}}}), http.StatusOK)
}

func (tree relayTree) relayChildPlan(t *testing.T, relayed string) *httptest.ResponseRecorder {
	t.Helper()
	return callPlanRelay(t, tree.child, tree.child.Daemon, "/plans/"+uuid.NewString(), relayed, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": tree.artifact, "version": 1,
		"tasks": []map[string]any{apitest.GraphTask("work")},
	})
}

func (tree relayTree) childReceipts(t *testing.T) []string {
	t.Helper()
	var selectors []string
	if err := tree.child.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(receipt.selector_session order by receipt.event_id), '{}')
		from plan_selection_receipts receipt join events event on event.id = receipt.event_id
		where event.type = $1 and event.payload ->> 'issue' = $2`,
		model.PlanRecordedEventType, tree.child.Issue.Key).Scan(&selectors); err != nil {
		t.Fatalf("read the plan selection receipts of %s: %v", tree.child.Issue.Key, err)
	}
	return selectors
}

func (tree relayTree) requireNoChildSelection(t *testing.T, response *httptest.ResponseRecorder, relayed string) {
	t.Helper()
	apitest.RequireRefused(t, response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	if receipts := tree.childReceipts(t); len(receipts) != 0 {
		t.Fatalf("the refused relay of %s left plan selection receipts %v for %s", relayed, receipts, tree.child.Issue.Key)
	}
	if plan, err := workflowstore.NewestPlan(t.Context(), tree.child.Database.Pool, tree.child.Issue.Key); err != nil || plan != nil {
		t.Fatalf("the refused relay of %s stored a plan for %s: %+v (%v)", relayed, tree.child.Issue.Key, plan, err)
	}
	if events := apitest.PlanEventsOf(t, tree.child.Database, tree.child.Issue.Key); len(events) != 0 {
		t.Fatalf("the refused relay of %s logged %d plan events, which could name a selector_session, for %s", relayed, len(events), tree.child.Issue.Key)
	}
}

func (tree relayTree) requireChildSelector(t *testing.T, response *httptest.ResponseRecorder, before int64, want string) {
	t.Helper()
	apitest.WantStatus(t, "register the child's supplied plan", response, http.StatusOK)
	eventID := planEventAfter(t, tree.child.RouteTour, tree.child.Issue.Key, before)
	if got, found := apitest.AuthorizedPlanSelector(t, tree.child.Handler, tree.child.Database, before, eventID); !found || got != want {
		t.Fatalf("the authorized log names selector %q (present %t), want %q", got, found, want)
	}
	if receipts := tree.childReceipts(t); !slices.Equal(receipts, []string{want}) {
		t.Fatalf("the child's plan selection receipts are %v, want [%s]", receipts, want)
	}
}

func TestSuppliedPlanRelayCreditsTheParentsArchitectOnlyForAChildThatRunsNoArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, childHolder, relayed, selector string
		running                              bool
	}{
		{name: "the parent's architect plans a parked child", relayed: relayParentArchitect, selector: relayParentArchitect},
		{name: "the parent's architect plans a running child with no architect of its own", running: true,
			relayed: relayParentArchitect, selector: relayParentArchitect},
		{name: "the parent's architect cannot plan a running child with its own architect", running: true,
			childHolder: relayChildArchitect, relayed: relayParentArchitect},
		{name: "the running child's own architect plans it", running: true,
			childHolder: relayChildArchitect, relayed: relayChildArchitect, selector: relayChildArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := newRelayTree(t)
			publishRelayArchitect(t, tree.parent, relayParentArchitect)
			if tc.running {
				startRelayIssue(t, tree.child)
			}
			if tc.childHolder != "" {
				publishRelayArchitect(t, tree.child, tc.childHolder)
			}
			before := apitest.EventHead(t, tree.child.Database)
			response := tree.relayChildPlan(t, tc.relayed)
			if tc.selector == "" {
				tree.requireNoChildSelection(t, response, tc.relayed)
				return
			}
			tree.requireChildSelector(t, response, before, tc.selector)
		})
	}
}

func TestSuppliedPlanRelaySkipsTheStaleArchitectOfAParkedParent(t *testing.T) {
	t.Parallel()
	grandparent := testserver.NewTaskWorkflowRig(t)
	parent := nestRelayIssue(t, grandparent)
	child := nestRelayIssue(t, parent)
	startRelayIssue(t, grandparent)
	publishRelayArchitect(t, grandparent, relayGrandparentArchitect)
	startRelayIssue(t, parent)
	publishRelayArchitect(t, parent, relayParentArchitect)
	apitest.WantStatus(t, "park the parent while its architect's holder row stays", parent.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"status": "todo"}), http.StatusOK)
	tree := relayTree{parent: parent, child: child, artifact: uploadRelayPlan(t, child)}
	tree.requireNoChildSelection(t, tree.relayChildPlan(t, relayParentArchitect), relayParentArchitect)
	before := apitest.EventHead(t, child.Database)
	tree.requireChildSelector(t, tree.relayChildPlan(t, relayGrandparentArchitect), before, relayGrandparentArchitect)
}

func TestSuppliedPlanRelayReadsTheParentsArchitectUnderTheParentsOwnerLock(t *testing.T) {
	t.Parallel()
	const replacement = "session-parent-replacement"
	tree := newRelayTree(t)
	publishRelayArchitect(t, tree.parent, relayParentArchitect)
	ctx := t.Context()
	replacing, err := tree.child.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer replacing.Rollback(context.Background())
	if err := store.LockOwner(ctx, replacing, store.IssueOwner(tree.parent.Issue.Key)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- tree.relayChildPlan(t, relayParentArchitect) }()
	var early *httptest.ResponseRecorder
	testwait.Until(t, "the relayed plan write to wait behind the parent's owner lock, or to answer", func() (int, bool) {
		select {
		case early = <-answered:
			return 0, true
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, replacing)
		return waiting, err == nil && waiting > 0
	})
	if _, err := replacing.Exec(ctx, `update issue_role_session_holders set session = $3
		where issue_key = $1 and role = 'architect' and session = $2`, tree.parent.Issue.Key, relayParentArchitect, replacement); err != nil {
		t.Fatal(err)
	}
	if err := replacing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if early != nil {
		t.Fatalf("the relayed plan write answered HTTP %d with selection receipts %v while the replacement of the parent's architect held the parent's owner lock, so it can commit a receipt for the replaced architect %s",
			early.Code, tree.childReceipts(t), relayParentArchitect)
	}
	tree.requireNoChildSelection(t, apitest.AwaitResponse(t, answered), relayParentArchitect)
	before := apitest.EventHead(t, tree.child.Database)
	tree.requireChildSelector(t, tree.relayChildPlan(t, replacement), before, replacement)
}
