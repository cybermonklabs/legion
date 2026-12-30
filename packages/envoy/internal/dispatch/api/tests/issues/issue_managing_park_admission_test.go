//go:build testhooks

// issue_managing_park_admission_test.go holds the admission half of the managing parent's park
// (INFRA-3570 R35): the grant reads the child's status as the write's own transaction locked it,
// so a child still waiting in todo is not its architect's to park, and a child that ran once and
// was sent back to todo is waiting again rather than still running. The Legion start history
// (legion.ChildStartHistory) answers the other question — whether the child ever started — and
// these tests hold it apart from the permission: the requeued child reads started there and is
// refused here.
package issues_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
			for _, route := range testserver.ChildStatusRoutes {
				t.Run(route.Name, func(t *testing.T) {
					waiting := rig.Issue(t, nil, parent, "todo")
					before := childStatusSnapshotOf(t, rig, waiting, parent)
					waitingBefore := childStatusAndSeq(t, rig, waiting)
					refused := route.Write(t, rig, architect, waiting, "backlog", false)
					waitingAfter := childStatusAndSeq(t, rig, waiting)
					requireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED",
						"only a person or the project's controller can move it to backlog")
					requireChildStatusUnchanged(t, rig, before, waiting, parent)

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
			patch := testserver.ChildStatusRoutes[1]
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

					before := childStatusSnapshotOf(t, rig, child, parent)
					requireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "backlog", false),
						"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller can move it to backlog")
					requireChildStatusUnchanged(t, rig, before, child, parent)

					active := rig.Issue(t, nil, parent, "in_progress")
					apitest.RequireTaken(t, "the same architect parks an active child under the same parent",
						patch.Write(t, rig, architect, active, "backlog", false), http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, active, "backlog", parent)
				})
			}
		})
	}
}
