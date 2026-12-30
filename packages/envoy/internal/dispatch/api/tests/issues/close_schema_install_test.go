//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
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
	for _, write := range []struct {
		name  string
		close func(t *testing.T, rig testserver.CloseRig) *httptest.ResponseRecorder
	}{
		{"the status of an issue edit", func(t *testing.T, rig testserver.CloseRig) *httptest.ResponseRecorder {
			return closeCheckPatch(t, rig.Handler, rig.Issue, "done")
		}},
		{"the state with a reason", func(t *testing.T, rig testserver.CloseRig) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(rig.Issue),
				map[string]any{"state": "done", "reason": "Delivered."}, "alice")
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			apitest.UseServedBlockSchema(t)
			rig := closeRigOnALiveDefaultBranchCheck(t)
			checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown))
			response := write.close(t, rig)
			docs.OnTransactionSchemaCheckForTest(nil)
			apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "d1")
			if checks.Load() == 0 {
				t.Fatal("the close reached no commit, so no install overtook it")
			}
			if closed := rig.Events(t, "issue.closed"); closed != 0 || rig.Status(t) == "done" {
				t.Fatalf("%d issue.closed events are stored, status %s; want none and an open issue", closed, rig.Status(t))
			}
			if reasons := apitest.CountRows(t, rig.Database, `select count(*) from messages where issue_key = $1`, rig.Issue); reasons != 0 {
				t.Fatalf("the refused close stored %d messages, want none", reasons)
			}
		})
	}
}

// An issue state write that an install overtakes at its commit closes the issue once, with one
// message for its reason, and asks GitHub nothing that its first attempt had asked.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedIssueStateCloseStoresOnceAndReadsGitHubOnce(t *testing.T) {
	write := func(t *testing.T, installs ...pmdoc.BlockSchema) (reads, commits int) {
		t.Helper()
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
		github := apitest.NewCheckRunsFake()
		handler, database, served := closeCheckRunsServed(t, github.Serve, nil)
		issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with its check passed").Key
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		github.Set(apitest.CloseCheckStoredMerge(t, database, issue), apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
		testserver.AwaitBackgroundWrites(t, served)
		testserver.AwaitSettledDocuments(t, database)
		before := github.AllReads()
		checks := apitest.InstallAtDirectCommit(t, installs...)
		response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue),
			map[string]any{"state": "done", "reason": "Delivered."}, "alice")
		docs.OnTransactionSchemaCheckForTest(nil)
		requireIssueStateAnswer(t, response, issue, "done")
		requireIssueStateReason(t, database, issue, "Delivered.", "alice")
		if closed := apitest.IssueEventCount(t, database, issue, "issue.closed"); closed != 1 {
			t.Errorf("the state write stored %d issue.closed events, want one", closed)
		}
		return github.AllReads() - before, int(checks.Load())
	}
	var reads, commits, repeatedReads, repeatedCommits int
	t.Run("no install", func(t *testing.T) { reads, commits = write(t) })
	t.Run("an install at its commit", func(t *testing.T) {
		repeatedReads, repeatedCommits = write(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	})
	if repeatedCommits <= commits {
		t.Fatalf("the overtaken write reached %d commits and the undisturbed one %d, want a repeat", repeatedCommits, commits)
	}
	if reads == 0 || repeatedReads != reads {
		t.Errorf("the overtaken write read %d GitHub check-run pages and the undisturbed one %d, want the same number above none", repeatedReads, reads)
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
