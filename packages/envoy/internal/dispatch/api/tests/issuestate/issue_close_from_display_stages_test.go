//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestAVerifiedCloseClosesFromEachActiveStageAndAMissingDeliveryKeepsItThere: Dispatch's verified
// close needs no display move. From in_progress, testing and needs_review alike, the daemon's
// close of current delivered work with its passing check closes the issue as verified: a protected
// merge with a passing code check, and document-only work whose approved check passes on the
// default branch. A close with its delivery missing is refused CLOSE_DELIVERY_MISSING: nothing
// merged, and document-only work whose standing pass is of an unapproved check. The issue stays
// open at the stage it was in, with no issue.closed event.
func TestAVerifiedCloseClosesFromEachActiveStageAndAMissingDeliveryKeepsItThere(t *testing.T) {
	t.Parallel()
	moveTo := func(t *testing.T, rig testserver.CloseRig, stage string) {
		t.Helper()
		apitest.RequireTaken(t, "a person moves "+rig.Issue+" to "+stage, closeCheckPatch(t, rig.Handler, rig.Issue, stage), http.StatusOK)
		if status := rig.Status(t); status != stage {
			t.Fatalf("premise: %s is %s, want %s", rig.Issue, status, stage)
		}
	}
	requireVerifiedClose := func(t *testing.T, rig testserver.CloseRig, stage string) {
		t.Helper()
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		if status := rig.Status(t); status != "done" {
			t.Fatalf("the verified close from %s left %s at %s, want done", stage, rig.Issue, status)
		}
		if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
			t.Fatalf("the close from %s marks %+v, want a verified close", stage, mark)
		}
	}
	for i, stage := range []string{"in_progress", "testing", "needs_review"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			t.Run("a protected merge with its passing check", func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, fmt.Sprintf("VDSM%d", i))
				moveTo(t, rig, stage)
				rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
				rig.ProtectedMerge(t, 70)
				rig.Record(t, "k1", "pass", apitest.HeadCommit)
				rig.PassStands(t, "k1", model.PassStandsYes)
				requireVerifiedClose(t, rig, stage)
			})
			t.Run("document-only work with its passing check", func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, fmt.Sprintf("VDSD%d", i))
				moveTo(t, rig, stage)
				apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
				rig.ApproveVerification(t, apitest.CloseDocumentCheck)
				rig.Record(t, "d1", "pass", apitest.MergeCommit)
				rig.PassStands(t, "d1", model.PassStandsYes)
				requireVerifiedClose(t, rig, stage)
			})
			requireStaysOpen := func(t *testing.T, rig testserver.CloseRig, names ...string) {
				t.Helper()
				testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, names...)
				if status := rig.Status(t); status != stage {
					t.Fatalf("the refused close left %s at %s, want it open at %s", rig.Issue, status, stage)
				}
				if closed := rig.Events(t, "issue.closed"); closed != 0 {
					t.Fatalf("the refused close wrote %d issue.closed events on %s, want none", closed, rig.Issue)
				}
			}
			t.Run("nothing delivered", func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, fmt.Sprintf("VDSN%d", i))
				moveTo(t, rig, stage)
				requireStaysOpen(t, rig, "default branch")
			})
			t.Run("document-only work whose standing pass is of no approved check", func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewCloseRig(t, fmt.Sprintf("VDSU%d", i))
				moveTo(t, rig, stage)
				apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
				rig.Verification(t, apitest.CloseDocumentCheck)
				rig.Record(t, "d1", "pass", apitest.MergeCommit)
				rig.PassStands(t, "d1", model.PassStandsYes)
				requireStaysOpen(t, rig, "no Verification check")
			})
		})
	}
}
