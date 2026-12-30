//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func closeRigOnALiveDefaultBranchCheck(t *testing.T) testserver.CloseRig {
	t.Helper()
	rig := testserver.NewCloseRig(t, "VCLI")
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
	rig.Verification(t, apitest.CloseDocumentCheck)
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.PassStands(t, "d1", model.PassStandsYes)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.AwaitSettledDocuments(t, rig.Database)
	return rig
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAVerifiedCloseAnInstallOvertakesReadsItsChecksAgain(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	rig := closeRigOnALiveDefaultBranchCheck(t)
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown))
	response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	docs.OnTransactionSchemaCheckForTest(nil)
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "d1")
	if checks.Load() < 2 {
		t.Fatalf("the close reached %d commits, want the close that the install overtook and the recorded refusal", checks.Load())
	}
	if records, closed := rig.CloseRecords(t), rig.Events(t, "issue.closed"); records != 1 || closed != 0 || rig.Status(t) == "done" {
		t.Fatalf("%d close answers and %d issue.closed events are stored, status %s; want one answer, no event and an open issue", records, closed, rig.Status(t))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAStatusCloseAnInstallOvertakesReadsItsChecksAgain(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	rig := closeRigOnALiveDefaultBranchCheck(t)
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown))
	response := closeCheckPatch(t, rig.Handler, rig.Issue, "done")
	docs.OnTransactionSchemaCheckForTest(nil)
	apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "d1")
	if checks.Load() == 0 {
		t.Fatal("the close reached no commit, so no install overtook it")
	}
	if closed := rig.Events(t, "issue.closed"); closed != 0 || rig.Status(t) == "done" {
		t.Fatalf("%d issue.closed events are stored, status %s; want none and an open issue", closed, rig.Status(t))
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedVerifiedCloseReadsGitHubOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.AwaitSettledDocuments(t, rig.Database)
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := rig.requestClose(t)
	docs.OnTransactionSchemaCheckForTest(nil)
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	if checks.Load() < 2 {
		t.Fatalf("the close reached %d commits, want a repeat after the first", checks.Load())
	}
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 1)
	if records, closed := rig.CloseRecords(t), rig.Events(t, "issue.closed"); records != 1 || closed != 1 {
		t.Fatalf("%d close answers and %d issue.closed events are stored, want one of each", records, closed)
	}
}
