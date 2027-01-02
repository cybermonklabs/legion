//go:build testhooks

// issue_managing_park_admission_test.go holds the admission half of the managing parent's park
// (INFRA-3570 R35): the grant reads the child's status as the write's own transaction locked it,
// so a child still waiting in todo is not its architect's to park, and a child that ran once and
// was sent back to todo is waiting again rather than still running. The Legion start history
// (legion.ChildStartHistory) answers the other question — whether the child ever started — and
// these tests hold it apart from the permission: the requeued child reads started there and is
// refused here. The close route takes the same unadmitted child when the request gives a reason,
// and TestTheManagingParentCancelsAChildWaitingInTodoAndKeepsItsAdmission holds that half.
package closes_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// requireStartedInTheLegionHistory fails unless Dispatch's Legion start history says the child has
// already started, which is what makes the refusal beside it worth measuring: the history grants
// where the permission refuses.
func requireStartedInTheLegionHistory(t *testing.T, rig *testserver.LegionStatusRig, child string) {
	t.Helper()
	started, _, err := legion.ChildStartHistory(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, child, model.IssueStatusesInFlight)
	if err != nil {
		t.Fatalf("read the start history of %s: %v", child, err)
	}
	if !started {
		t.Fatalf("%s reads unstarted in the Legion start history, so this case does not hold a past start", child)
	}
}

// childStatusAndSeq is the child's status and sequence as Dispatch holds them, in the
// `<status>/<sequence>` shape the park comparison's measurements are recorded in.
func childStatusAndSeq(t *testing.T, rig *testserver.LegionStatusRig, key string) string {
	t.Helper()
	var status string
	var seq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status, last_seq from issues where key = $1`, key).Scan(&status, &seq); err != nil {
		t.Fatalf("read the status of %s: %v", key, err)
	}
	return fmt.Sprintf("%s/%d", status, seq)
}

// parentHold is what Dispatch holds of an admitted parent while a child closes: its issue row
// without the four fields any new event of it moves, its sequence, and the types of its events
// after the sequence since. A child's status change appends child.status to its parent.
type parentHold struct {
	row    string
	seq    int64
	events []string
}

func parentHoldOf(t *testing.T, rig *testserver.LegionStatusRig, key string, since int64) parentHold {
	t.Helper()
	var hold parentHold
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select (to_jsonb(i) - 'last_seq' - 'updated_at' - 'last_event_at' - 'last_event_at_seq')::text, i.last_seq,
			coalesce((select array_agg(e.type order by e.seq) from events e where e.issue_key = i.key and e.seq > $2), '{}')
		from issues i where i.key = $1`, key, since).Scan(&hold.row, &hold.seq, &hold.events); err != nil {
		t.Fatalf("read the parent %s: %v", key, err)
	}
	return hold
}

// requireParentHeld fails unless the parent's row is as before and the events written to it since
// are exactly want, in order.
func requireParentHeld(t *testing.T, rig *testserver.LegionStatusRig, key string, before parentHold, want ...string) {
	t.Helper()
	after := parentHoldOf(t, rig, key, before.seq)
	if after.row != before.row || !slices.Equal(after.events, want) {
		t.Fatalf("the parent %s moved: row %s and events %v after %d, want row %s and events %v",
			key, after.row, after.events, before.seq, before.row, want)
	}
}

// TestManagingParentCannotParkAnUnadmittedChild is the refusal the park permission exists to keep:
// a child waiting in todo holds no admission, so its managing architect cannot park it, in a
// project the parent-status rule lists and in one it does not. Each case parks an active child
// under the same parent through the same route and credential right afterwards, so a refusal that
// came from a rig refusing everything would be caught here.
func TestManagingParentCannotParkAnUnadmittedChild(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			for _, route := range issuestatetest.ChildStatusRoutes {
				t.Run(route.Name, func(t *testing.T) {
					waiting := rig.Issue(t, nil, parent, "todo")
					before := issuestatetest.ChildStatusSnapshotOf(t, rig, waiting, parent)
					waitingBefore := childStatusAndSeq(t, rig, waiting)
					refused := route.Write(t, rig, architect, waiting, "backlog", false)
					waitingAfter := childStatusAndSeq(t, rig, waiting)
					issuestatetest.RequireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED",
						"only a person or the project's controller can move it to backlog")
					issuestatetest.RequireChildStatusUnchanged(t, rig, before, waiting, parent)

					active := rig.Issue(t, nil, parent, "in_progress")
					activeBefore := childStatusAndSeq(t, rig, active)
					taken := route.Write(t, rig, architect, active, "backlog", false)
					activeAfter := childStatusAndSeq(t, rig, active)
					t.Logf("MANAGING_PARK_ADMISSION_COMPARISON listed=%t proven_sessions=true parent=%s principal=%s route=%s "+
						"waiting=%s wait_http=%d wait_code=%s wait_before=%s wait_after=%s active=%s active_http=%d active_before=%s active_after=%s",
						len(project.Serving.ParentStatusRuleProjects) > 0, parent, apitest.ChildStatusArchitect, route.Name,
						waiting, refused.Code, apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code, waitingBefore, waitingAfter,
						active, taken.Code, activeBefore, activeAfter)
					apitest.RequireTaken(t, "the same architect parks an active child under the same parent", taken, http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, active, "backlog", parent)
				})
			}
		})
	}
}

// TestTheManagingParentCancelsAChildWaitingInTodoAndKeepsItsAdmission is the close route's half of
// the unadmitted child: the park above is refused, and a close request with a reason is not. The
// child reached its parent by a person's reparent, so the former parent's request is refused first.
// The current parent's request without a reason is a verified close, which the child's missing
// delivery stops; neither changes an issue or an event. With a reason the child is done, its close
// is a cancellation that carries the reason, the parent's own close no longer counts it as an open
// child, and a dependent stays blocked, as a cancellation delivers nothing. The parent's admission
// slot is the daemon's; what Dispatch holds of it is the parent's own row, which the cancellation
// leaves as it was: the one event it writes to the parent is the child's status change.
func TestTheManagingParentCancelsAChildWaitingInTodoAndKeepsItsAdmission(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	apitest.EnablePlannedBlockerDelivery(t, rig.Database)
	const formerArchitect = "ses-former-parent-architect"
	former := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, former, testserver.ArchitectOf(formerArchitect))
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	waiting := rig.Issue(t, nil, former, "todo")
	apitest.RequireTaken(t, "a person moves the waiting child to another parent",
		rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+waiting, map[string]any{"parent": parent}), http.StatusOK)
	dependent := rig.Issue(t, []string{"legion"}, "", "todo")
	apitest.RequireTaken(t, "a person makes the dependent wait on the child",
		rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{"blocked_by": []string{waiting}}), http.StatusOK)
	testserver.RequireListedEligibility(t, rig.Handler, "with "+waiting+" waiting in todo", dependent, false, []string{waiting})

	managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	path := "/api/v2/issues/" + waiting + "/close"
	const reason = "The parent no longer needs this work."
	request := func(reason string) map[string]any {
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, waiting)}
		if reason != "" {
			body["reason"] = reason
		}
		return body
	}
	keys := []string{waiting, parent, former}
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, keys...)
	testserver.WantCloseError(t, rig.ProvenSession(t, formerArchitect).Send(t, http.MethodPost, path, request(reason)), apicode.CloseCallerForbidden)
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, request("")), apicode.CloseDeliveryMissing)
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, keys...)
	openChildren := func() []string {
		t.Helper()
		read := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close of "+parent,
			rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+parent+"/close", nil), http.StatusOK))
		for _, blocker := range read.Blockers {
			if blocker.Rule == apicode.CloseChildOpen.Name() {
				return blocker.Keys
			}
		}
		return nil
	}
	if open := openChildren(); !slices.Equal(open, []string{waiting}) {
		t.Fatalf("premise: the close of %s counts the open children %v, want %s", parent, open, waiting)
	}

	parentBefore := parentHoldOf(t, rig, parent, 0)
	record := testserver.WantClosed(t, managing.Send(t, http.MethodPost, path, request(reason)), core.CloseOutcomeClosedForTest)
	if record.Reason != reason || record.Actor.ID != apitest.ChildStatusArchitect {
		t.Fatalf("the cancellation answered %+v, want the reason %q of %s", record, reason, apitest.ChildStatusArchitect)
	}
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, waiting, "done", parent)
	mark := apitest.NewestEventPayload[map[string]any](t, rig.Database, "issue.closed", waiting)["close"].(map[string]any)
	if mark["disposition"] != model.IssueCloseCancelled || mark["reason"] != reason || mark["request_id"] != record.RequestID {
		t.Fatalf("the close event of %s marks %v, want a cancellation by request %s with %q", waiting, mark, record.RequestID, reason)
	}
	state := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "read the close of "+waiting, state, http.StatusOK)
	if read := apitest.DecodeBody[map[string]any](t, state); read["state"] != "closed" || read["disposition"] != model.IssueCloseCancelled ||
		read["close_request_id"] != record.RequestID {
		t.Fatalf("the close read of %s is %+v, want closed as a cancellation by request %s", waiting, read, record.RequestID)
	}
	testserver.RequireListedEligibility(t, rig.Handler, "with "+waiting+" cancelled", dependent, false, []string{waiting})
	if open := openChildren(); len(open) != 0 {
		t.Fatalf("the close of %s counts the open children %v after %s was cancelled, want none", parent, open, waiting)
	}
	requireParentHeld(t, rig, parent, parentBefore, "child.status")
}

// TestManagingParentCannotParkAChildRequeuedAfterItStarted is the past-start trap written down: a
// child that ran and went back to todo reads started in the Legion start history, so a permission
// taken from that history would still park it. The permission reads the child's current status, so
// both requeues — the architect's own permitted resume, and a person sending the child back — are
// refused, while the active child beside them is still parked.
func TestManagingParentCannotParkAChildRequeuedAfterItStarted(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			patch := issuestatetest.ChildStatusRoutes[1]
			for _, requeue := range []struct {
				name string
				send func(t *testing.T, child string)
			}{
				{name: "the architect resumes its own park", send: func(t *testing.T, child string) {
					apitest.RequireTaken(t, "the managing architect parks its active child",
						patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
					apitest.RequireTaken(t, "the managing architect resumes the park it made",
						patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
				}},
				{name: "a person sends the child back to todo", send: func(t *testing.T, child string) {
					testserver.SetChildStatusAsPerson(t, rig, child, "todo")
				}},
			} {
				t.Run(requeue.name, func(t *testing.T) {
					child := rig.Issue(t, nil, parent, "in_progress")
					requeue.send(t, child)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", parent)
					requireStartedInTheLegionHistory(t, rig, child)

					before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
					issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "backlog", false),
						"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller can move it to backlog")
					issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)

					active := rig.Issue(t, nil, parent, "in_progress")
					apitest.RequireTaken(t, "the same architect parks an active child under the same parent",
						patch.Write(t, rig, architect, active, "backlog", false), http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, active, "backlog", parent)
				})
			}
		})
	}
}
