//go:build testhooks

package closes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
			apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "d1")
			if checks.Load() == 0 {
				t.Fatal("the close reached no commit, so no install overtook it")
			}
			if closed := rig.Events(t, "issue.closed"); closed != 0 || rig.Status(t) == "done" {
				t.Fatalf("%d issue.closed events are stored, status %s; want none and an open issue", closed, rig.Status(t))
			}
			if reasons := apitest.CountRows(t, rig.Database, `select count(*) from comments where issue_key = $1 and author->>'kind' <> 'system'`, rig.Issue); reasons != 0 {
				t.Fatalf("the refused close stored %d comments, want none", reasons)
			}
		})
	}
}

// An issue state write that an install overtakes at its commit closes the issue and its child once,
// with one message for its reason, and asks GitHub nothing that its first attempt had asked.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestARepeatedIssueStateCloseStoresOnceAndReadsGitHubOnce(t *testing.T) {
	write := func(t *testing.T, at stateAddress, installs ...pmdoc.BlockSchema) (reads, commits int) {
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
		response := apitest.DispatchRequest(t, handler, at.method, at.path(issue),
			map[string]any{"state": "done", "reason": "Delivered.", "include_children": true}, "alice")
		docs.OnTransactionSchemaCheckForTest(nil)
		at.requireAnswer(t, response, issue, "done")
		requireIssueStateReason(t, database, issue, "Delivered.", "alice")
		for _, issue := range issues {
			if closed := apitest.IssueEventCount(t, database, issue, "issue.closed"); closed != 1 {
				t.Errorf("the state write stored %d issue.closed events of %s, want one", closed, issue)
			}
		}
		return github.AllReads() - before, int(checks.Load())
	}
	for _, at := range stateAddresses {
		t.Run(at.name, func(t *testing.T) {
			var reads, commits, repeatedReads, repeatedCommits int
			t.Run("no install", func(t *testing.T) { reads, commits = write(t, at) })
			t.Run("an install at its commit", func(t *testing.T) {
				repeatedReads, repeatedCommits = write(t, at, pmdoctest.CalloutKindCreatableSince(t, 1))
			})
			if repeatedCommits <= commits {
				t.Fatalf("the overtaken write reached %d commits and the undisturbed one %d, want a repeat", repeatedCommits, commits)
			}
			if reads != 2 || repeatedReads != reads {
				t.Errorf("the overtaken write read %d GitHub check-run pages and the undisturbed one %d, want one for each issue in both", repeatedReads, reads)
			}
		})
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
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("by a change of the issue %t", changed), func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			testserver.AwaitSettledDocuments(t, rig.Database)
			request, revision := uuid.NewString(), rig.Revision(t)
			checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
			var response *httptest.ResponseRecorder
			if changed {
				response = closeByChange(t, rig.CloseRig, request, revision)
			} else {
				response = rig.Close(t, rig.Daemon, request, revision)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if changed {
				wantClosedByChange(t, rig.CloseRig, response, request)
			} else {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			}
			if checks.Load() < 2 {
				t.Fatalf("the close reached %d commits, want a repeat after the first", checks.Load())
			}
			rig.requireDelivered(t, attempt, true)
			rig.requireCompares(t, 1)
			if records, closed := rig.CloseRecords(t), rig.Events(t, "issue.closed"); records != 1 || closed != 1 {
				t.Fatalf("%d close answers and %d issue.closed events are stored, want one of each", records, closed)
			}
		})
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
		comments := apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue)
		if after := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1`, issue); comments != 0 || after != before {
			t.Fatalf("the refused state write left %d comments and %d events, want none and %d", comments, after, before)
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
		if stored := apitest.CountRows(t, tour.Database, `select count(*) from comments where issue_key = $1 and body like '%A newly waiting question.%'`, issue); stored != 1 {
			t.Fatalf("%d comments hold the reason, want 1", stored)
		}
	})
}

type overtakenClose struct {
	Events, Owed []string
	Settlements  map[string]int
	States       map[string]string
	Updates      map[string]int
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestACloseThatASchemaInstallRepeatsMarksAndSettlesEachDocumentOnce(t *testing.T) {
	for name, route := range map[string]closeRoute{"PATCH": patchRoute, "the state route": stateRoute} {
		var want overtakenClose
		t.Run(name+", no install", func(t *testing.T) {
			want, _ = closeWithInstallsFrom(t, route, 0, 0)
			once := map[string]int{}
			for _, document := range want.Owed {
				once[document] = 1
			}
			if !slices.Contains(want.Owed, copyBlock) || slices.Contains(want.Owed, owesNothing) || !maps.Equal(want.Settlements, once) {
				t.Errorf("the close marked %q, and the documents settled %v times; want %q marked, %q not, and one settlement of each marked document",
					want.Owed, want.Settlements, copyBlock, owesNothing)
			}
			for document, state := range want.States {
				if state != string(asks.StateResolved) {
					t.Errorf("%s: the store shows %q after the settlements, want %s", document, state, asks.StateResolved)
				}
			}
		})
		overtaken := 0
		for at := 1; !t.Failed(); at++ {
			installed := 0
			for _, installs := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s, %d installs in a row from commit %d", name, installs, at), func(t *testing.T) {
					var got overtakenClose
					if got, installed = closeWithInstallsFrom(t, route, at, installs); !reflect.DeepEqual(got, want) {
						t.Errorf("the close left\n  %+v\nwant what a close with no install leaves\n  %+v", got, want)
					}
				})
				if installed == 0 {
					break
				}
			}
			if installed == 0 {
				break
			}
			overtaken++
		}
		if overtaken == 0 {
			t.Fatalf("%s: no install overtook the close", name)
		}
	}
}

func closeWithInstallsFrom(t *testing.T, route closeRoute, at, installs int) (left overtakenClose, installed int) {
	t.Helper()
	apitest.UseServedBlockSchema(t)
	settles := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, BrowserPeers: true, DocumentClock: settles})
	documents := deps.Docs.(*docs.Service)
	var mu sync.Mutex
	settlements := map[string]int{}
	documents.AfterSettleLockForTest(func(room string) {
		mu.Lock()
		defer mu.Unlock()
		settlements[room]++
	})
	rig := &closeRig{database: database, other: handler, second: documents, closing: documents, cases: map[string]string{}}
	rig.createDocuments(t, []string{questionBlock, copyBlock, copyOwed, newQuestionElsewhere, owesNothing})
	rig.write(t, question(mainQuestion, "Ship it?"), questionBlock)
	apitest.SettleIssue(t, documents, rig.issue)
	rig.write(t, question(mainQuestion, "Ship it?"), copyBlock)
	apitest.SettleIssue(t, documents, rig.issue)
	rig.typed(t, copyOwed, question(mainQuestion, "Ship it?"))
	rig.typed(t, newQuestionElsewhere, question(elsewhereQuestion, "Asked elsewhere?"))
	before := apitest.LatestIssueSeq(t, database, rig.issue)

	schemas, commits := []pmdoc.BlockSchema{
		pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs),
		apitest.SchemaWithAttribute(t, "check", "when", apitest.HideFromMarkdown),
	}[:installs], 0
	docs.OnTransactionSchemaCheckForTest(func() {
		if commits++; commits < at || installed == len(schemas) {
			return
		}
		if err := pmdoc.Install(schemas[installed]); err != nil {
			t.Errorf("install a schema at commit %d: %v", commits, err)
		}
		installed++
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	apitest.RequireTaken(t, "close the issue", route.send(t, handler, rig.issue, "done"), http.StatusOK)
	docs.OnTransactionSchemaCheckForTest(nil)
	if installed != 0 && (installed != installs || commits < at+installs) {
		t.Errorf("%d of %d installs overtook the close, and it reached %d commits, want each install to overtake a run and one more run after the last", installed, installs, commits)
	}

	for _, name := range slices.Sorted(maps.Keys(rig.cases)) {
		if apitest.DocumentOwesSettlement(t, database, rig.cases[name]) {
			left.Owed = append(left.Owed, name)
		}
	}
	mu.Lock()
	clear(settlements)
	mu.Unlock()
	apitest.AwaitSettledOn(t, "no document of the closed issue to owe a settlement", func() (int64, bool) {
		owing := apitest.CountRows(t, database, `select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])`, rig.documents)
		return owing, owing == 0
	}, settles)
	left.Events, left.Updates = slices.Sorted(slices.Values(rig.eventsAfter(t, before))), rig.updates(t)
	left.States = map[string]string{newQuestionElsewhere: rig.storedState(t, newQuestionElsewhere, elsewhereQuestion)}
	for _, name := range []string{questionBlock, copyBlock, copyOwed} {
		left.States[name] = rig.storedState(t, name, mainQuestion)
	}
	left.Settlements = map[string]int{}
	mu.Lock()
	defer mu.Unlock()
	for name, document := range rig.cases {
		if runs := settlements[document]; runs != 0 {
			left.Settlements[name] = runs
		}
	}
	return left, installed
}
