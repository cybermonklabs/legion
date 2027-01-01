//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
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
func TestATokensCloseAnInstallOvertakesNamesItsPersonAndTokenOnce(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	rig := testserver.NewCloseRig(t, "VCPT")
	rig.ProtectedMerge(t, 70)
	token := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	act := &model.ActorAct{TokenID: apitest.PersonalTokenID(t, rig.Database, token), TokenName: "probe", Scopes: []string{model.ScopePerson}}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.AwaitSettledDocuments(t, rig.Database)
	revision := rig.Revision(t)
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown))
	response := rig.Close(t, testserver.TourBearer(token), uuid.NewString(), revision)
	docs.OnTransactionSchemaCheckForTest(nil)
	record := testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	if checks.Load() < 2 {
		t.Fatalf("the close reached %d commits, want a repeat after the first", checks.Load())
	}
	if want := (core.IssueCloseActorForTest{Kind: "user", ID: "alice"}); record.Actor != want {
		t.Errorf("the close answered actor %+v, want %+v", record.Actor, want)
	}
	if mark := rig.ClosedMark(t); mark == nil || mark.Actor.Kind != "user" || mark.Actor.ID != "alice" || !reflect.DeepEqual(mark.Actor.Act, act) {
		t.Errorf("the issue.closed marks %+v, want user alice with act %+v", mark, act)
	}
	if records, closed := rig.CloseRecords(t), rig.Events(t, "issue.closed"); records != 1 || closed != 1 {
		t.Errorf("%d close answers and %d issue.closed events are stored, want one of each", records, closed)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASweepAnInstallOvertakesTakesAStoredAskStateOutOnce(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	documents, handler, database, served := testserver.BrowserDocumentServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SWEEP", "Swept across an install", apitest.CloseDecision)
	if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
		t.Fatalf("settle the spec: %v", err)
	}
	decision := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	stored := apitest.StoredUpdateCount(t, database, issue.PrimaryArtifactID)
	apitest.WriteBrowserDocument(t, documents, issue.PrimaryArtifactID, strings.Replace(apitest.CloseDecision, `multiple="false"`, `multiple="false" state="open"`, 1))
	apitest.AwaitStoredUpdates(t, database, issue.PrimaryArtifactID, stored+1)
	apitest.SeedExec(t, database, "resolve the ask in its row alone", `
		update asks set state = 'resolved', resolution = '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-01-01T00:00:00Z"}'
		where id = $1`, decision)
	apitest.SeedExec(t, database, "close the issue in its row alone", `update issues set status = 'done', closed_at = now() where key = $1`, issue.Key)
	sweep := func() int64 {
		t.Helper()
		const updates = `select count(*) from doc_updates where artifact_id = $1`
		before := apitest.CountRows(t, database, updates, issue.PrimaryArtifactID)
		if err := api.ServerAskUsesForTest(served).SweepClosed(t.Context(), asking.ClosedIssue{Key: issue.Key, Hold: issuekit.HoldClosedIssueForTest(issue.Key)}, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("the sweep: %v", err)
		}
		return apitest.CountRows(t, database, updates, issue.PrimaryArtifactID) - before
	}
	checks := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown))
	written := sweep()
	docs.OnTransactionSchemaCheckForTest(nil)
	if checks.Load() < 2 {
		t.Fatalf("the sweep reached %d commits, want a repeat after the first", checks.Load())
	}
	if written != 1 {
		t.Errorf("the overtaken sweep stored %d updates of the document, want 1", written)
	}
	if again := sweep(); again != 0 {
		t.Errorf("a second sweep stored %d updates, want none", again)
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

// An issue state write that an install overtakes at its commit closes the issue and its child once,
// with one message for its reason, and asks GitHub nothing that its first attempt had asked.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedIssueStateCloseStoresOnceAndReadsGitHubOnce(t *testing.T) {
	write := func(t *testing.T, installs ...pmdoc.BlockSchema) (reads, commits int) {
		t.Helper()
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
		github := apitest.NewCheckRunsFake()
		handler, database, served := closeCheckRunsServed(t, github.Serve, nil)
		head := strings.Repeat("c", 40)
		issues := mergedAtOneHead(t, handler, database, head)
		issue := issues[0]
		github.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
		testserver.AwaitBackgroundWrites(t, served)
		testserver.AwaitSettledDocuments(t, database)
		before := github.AllReads()
		checks := apitest.InstallAtDirectCommit(t, installs...)
		response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue),
			map[string]any{"state": "done", "reason": "Delivered.", "include_children": true}, "alice")
		docs.OnTransactionSchemaCheckForTest(nil)
		requireIssueStateAnswer(t, response, issue, "done")
		requireIssueStateReason(t, database, issue, "Delivered.", "alice")
		for _, issue := range issues {
			if closed := apitest.IssueEventCount(t, database, issue, "issue.closed"); closed != 1 {
				t.Errorf("the state write stored %d issue.closed events of %s, want one", closed, issue)
			}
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
	if reads != 2 || repeatedReads != reads {
		t.Errorf("the overtaken write read %d GitHub check-run pages and the undisturbed one %d, want one for each issue in both", repeatedReads, reads)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestACloseJudgesItsChecksOnceForEachRunOfItsWrite(t *testing.T) {
	const inputs = "left join check_result_supersessions supersession on supersession.later_result_id = result.id"
	for _, write := range []struct {
		name  string
		close func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder
	}{
		{"the status of an issue edit", func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
			return closeCheckPatch(t, handler, issue, "done")
		}},
		{"the state with a reason", func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue),
				map[string]any{"state": "done", "reason": "Delivered."}, "alice")
		}},
	} {
		judged := func(t *testing.T, installs bool) (reads int) {
			t.Helper()
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			installed := pmdoctest.CalloutKindCreatableSince(t, 1)
			github, sent := apitest.NewCheckRunsFake(), &storetest.SentStatements{}
			var install atomic.Bool
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: func(w http.ResponseWriter, r *http.Request) {
					if install.CompareAndSwap(true, false) {
						if err := pmdoc.Install(installed); err != nil {
							t.Errorf("install while the close reads its checks: %v", err)
						}
					}
					github.Serve(w, r)
				}})
			options.StagedCI = true
			options.Store = storetest.SentStore(t, storetest.Open(t), sent)
			options.Identity = apitest.HeaderIdentity(options.Store)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with its check passed").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			github.Set(apitest.CloseCheckStoredMerge(t, database, issue), apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
			testserver.AwaitBackgroundWrites(t, served)
			testserver.AwaitSettledDocuments(t, database)
			from := sent.StatementCount()
			install.Store(installs)
			if response := write.close(t, handler, issue); response.Code != http.StatusOK {
				t.Fatalf("the close = %d %s, want 200", response.Code, response.Body.String())
			}
			if install.Load() {
				t.Fatal("the close read no check run from GitHub, so no install overtook it")
			}
			for _, statement := range sent.StatementsSince(from) {
				if strings.Contains(statement.SQL, inputs) {
					reads++
				}
			}
			return reads
		}
		t.Run(write.name, func(t *testing.T) {
			var undisturbed, overtaken int
			t.Run("no install", func(t *testing.T) { undisturbed = judged(t, false) })
			t.Run("an install while it reads its checks", func(t *testing.T) { overtaken = judged(t, true) })
			if undisturbed == 0 || overtaken != undisturbed+1 {
				t.Errorf("the overtaken close read the inputs of its checks %d times and the undisturbed one %d, want one time more for its second run", overtaken, undisturbed)
			}
		})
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

//nolint:paralleltest // it installs a process-wide block schema.
func TestAStatesReasonAnInstallOvertakesIsJudgedAgain(t *testing.T) {
	const reason = ":::ask{#q-reason}\nA newly waiting question.\n:::\n"
	put := func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]any{"state": "in_progress", "reason": reason}, "alice")
	}
	t.Run("a reason that the installed schema refuses", func(t *testing.T) {
		waiting := pmdoctest.BothWaitingSchema("poll")
		pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
		issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A reason refused", "Plain spec.").Key
		before := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1`, issue)
		checks := apitest.InstallAtDirectCommit(t, waiting)
		response := put(t, handler, issue)
		docs.OnTransactionSchemaCheckForTest(nil)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "DECISION_BLOCK_IN_BODY" {
			t.Fatalf("the state write = %d %s, want the installed schema's refusal of its reason", response.Code, response.Body.String())
		}
		if checks.Load() == 0 {
			t.Fatal("the state write reached no commit, so no install overtook it")
		}
		messages := apitest.CountRows(t, database, `select count(*) from messages where issue_key = $1`, issue)
		if after := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1`, issue); messages != 0 || after != before {
			t.Fatalf("the refused state write left %d messages and %d events, want none and %d", messages, after, before)
		}
	})
	t.Run("a reason that the installed schema takes", func(t *testing.T) {
		ordinary := pmdoctest.WaitingCopySchema("poll")
		pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
		tour := testserver.NewRouteTour(t)
		issue := tour.Issue(t).Key
		attempts := 0
		*api.ServerDecodedWriteSteppedForTest(tour.Served) = func() {
			if attempts++; attempts == 1 {
				if err := pmdoc.Install(ordinary); err != nil {
					t.Errorf("install the schema whose ask waits on nobody: %v", err)
				}
			}
		}
		response := put(t, tour.Handler, issue)
		*api.ServerDecodedWriteSteppedForTest(tour.Served) = nil
		requireIssueStateAnswer(t, response, issue, "in_progress")
		if attempts != 2 {
			t.Fatalf("the state write was judged %d times, want 2", attempts)
		}
		if stored := apitest.CountRows(t, tour.Database, `select count(*) from messages where issue_key = $1 and body like '%A newly waiting question.%'`, issue); stored != 1 {
			t.Fatalf("%d messages hold the reason, want 1", stored)
		}
	})
}
