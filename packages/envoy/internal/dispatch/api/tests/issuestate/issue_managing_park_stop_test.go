//go:build testhooks

package issuestate_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAManagingParentsParkNotifiesTheOpenIssuesBeneathTheChildInOtherProjects is the remote
// witness of the managing parent's park (R35), which Dispatch commits as the child's move to
// backlog with status_role managing_parent. R36 holds the open issues beneath it in every
// project: each open issue beneath the parked child is notified with the park's cause, its own
// project's included, also beneath a closed child of the parked child's project, which is passed
// through. Dispatch infers no reach from a shared project (issue_stop_fanout.go, TREE option B), so
// the open issue of the parked child's own project is notified although that project's daemon also
// holds it by its own walk (daemon/internal/workflow TestAManagingParentsParkHoldsTheOpenIssuesBeneathTheChild).
func TestAManagingParentsParkNotifiesTheOpenIssuesBeneathTheChildInOtherProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, parent, "in_progress")
	localUnder := rig.IssueIn(t, apitest.BrokerTestProject, child, "in_progress")
	foreignUnder := rig.IssueIn(t, apitest.LegionOtherProject, child, "in_progress", "legion")
	closedLocal := rig.IssueIn(t, apitest.BrokerTestProject, child, "in_progress")
	foreignUnderClosed := rig.IssueIn(t, apitest.LegionOtherProject, closedLocal, "in_progress", "legion")
	rig.MoveAsPerson(t, closedLocal, "done")
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("premise: the rig holds stop notifications %+v before the park, want none", notices)
	}

	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	apitest.RequireTaken(t, "the managing parent parks its active child",
		architect.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"}), http.StatusOK)
	// The fact the daemons take: the child's own move to backlog by the proven architect session,
	// with status_role managing_parent.
	requireManagingParkHistory(t, rig, parent, child)

	want := []string{localUnder, foreignUnder, foreignUnderClosed}
	slices.Sort(want)
	notices := stopNotices(t, rig)
	if got := reachedBy(notices); !slices.Equal(got, want) {
		t.Fatalf("the park of %s notified %v, want exactly %v: every open issue beneath it, %s of its own project included, and not the closed %s, which is passed through",
			child, got, want, localUnder, closedLocal)
	}
	source := rig.LastSeqOf(t, child)
	for _, got := range notices {
		if got.by != child || got.cause != contracts.DispatchStopCauseBacklog || got.bySeq != source {
			t.Errorf("the notification on %s = by %q, cause %q, by_seq %d; want %s, %s, %d",
				got.issue, got.by, got.cause, got.bySeq, child, contracts.DispatchStopCauseBacklog, source)
		}
	}
}
