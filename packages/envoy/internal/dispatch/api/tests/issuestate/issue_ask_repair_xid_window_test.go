//go:build !race && testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowIssueAskRepairWithdrawal(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	f := newRepairFixtureOn(t, 20*time.Millisecond, tracer)
	spec, _ := xidSpec(1)
	issue := apitest.CreateInteractionIssue(t, f.Handler, xidProject, "Closed by an older release", spec+"\n"+apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"),
	}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	testserver.AwaitQuietDatabase(t, f.Database, false)

	report := measureIssueAskRepair(t, f, tracer, func(repair issuekit.IssueAskRepair) bool { return repair.Withdrawn == len(asks) })
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(3,
		"the write phase's two parts, split before the restored owner retake is prepared, and its COMMIT"))
}

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowIssueAskRepairRestoration(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	f := newRepairFixtureOn(t, 20*time.Millisecond, tracer)
	spec, _ := xidSpec(1)
	issue := apitest.CreateInteractionIssue(t, f.Handler, xidProject, "Reopened by an older release", spec+"\n"+apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"),
	}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", apitest.RepairActor("session-reopener"))
	testserver.AwaitQuietDatabase(t, f.Database, false)

	report := measureIssueAskRepair(t, f, tracer, func(repair issuekit.IssueAskRepair) bool { return repair.Restored == len(asks) })
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(3,
		"the write phase's two parts, split once before both block-state row locks are prepared, and its COMMIT"))
}

func measureIssueAskRepair(t *testing.T, f testserver.RepairFixture, tracer *xidwindowtest.XidTracer, repaired func(issuekit.IssueAskRepair) bool) *xidwindowtest.XidReport {
	t.Helper()
	var repair issuekit.IssueAskRepair
	var err error
	report := tracer.Measure(t, f.Database.Pool, func() {
		repair, err = testserver.RepairIssueAsks(xidwindowtest.MarkXid(context.Background()), f.Deps, nil)
	})
	if err != nil || !repaired(repair) {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the measured repair = %+v, %v", repair, err)
	}
	return report
}
