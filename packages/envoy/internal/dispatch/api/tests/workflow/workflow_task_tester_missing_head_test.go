//go:build testhooks

package workflow_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	missingHeadRepo   = apitest.SettlementRepo
	missingHeadPull   = apitest.SettlementPull
	missingHeadLaunch = apitest.TaskWorkflowHead
	missingHeadActual = apitest.LifecycleNextHead
)

func TestBoundTesterWaitsForItsExactPullHead(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
			forgetMissingHead(t, f)
			observe := startSignedPullIntake(t, f.TaskWorkflowRig)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			claim := "Dispatch: " + f.Issue.Key
			observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, at, "opened", claim)
			checkSignedPullHead(t, f.TaskWorkflowRig, missingHeadRepo, missingHeadPull, repositoryID, pullID, "open", f.Issue.Key, true, false)
			f.SetPlan(t,
				map[string]any{"id": "work", "role": "implementer", "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}, "repository": missingHeadRepo, "pull_request": missingHeadPull},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			owner := registerMissingHeadArchitect(t, f)
			work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-implementer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, missingHeadLaunch), implementer,
				report.Facts{Summary: "Implemented the change", Commit: missingHeadLaunch, Body: "{}"})
			attempt, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, tester, missingHeadLaunch)
			confirmed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			placement := confirmed.LatestLaunch().Placement
			if placement == nil || placement.PullRequest != missingHeadPull || placement.RepositoryID != repositoryID || placement.PullID != pullID || placement.Revision != missingHeadLaunch {
				t.Fatalf("confirmed tester placement = %+v, want exact pull %d/%d at %s", placement, repositoryID, pullID, missingHeadLaunch)
			}
			testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
				apitest.CheckStatesBlock("our-check", apitest.CiCheckOrdinary+` branches="legion/work"`, "Test the bound pull.")+"\n"+
					apitest.CheckStatesBlock("other-check", apitest.CiCheckOrdinary+` branches="legion/other"`, "Test the other pull."))
			recordMissingHeadCheck(t, f, "our-check", "pass", missingHeadLaunch)
			settle := missingHeadSettler(t, f)
			requireMissingHeadCheck(t, settle(), missingHeadLaunch, missingHeadPull, "our-check", "yes")
			forgetMissingHead(t, f)

			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Tested the change", Body: "{}"}}
			submit := func(f testserver.TaskSettlementFixture, key string) report.Receipt {
				t.Helper()
				return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the tester report",
					f.Serve(f.ReportRequest(t, attempt, tester, submission, key)), http.StatusOK))
			}
			key := uuid.NewString()
			receipt := submit(f, key)
			if receipt.ID == "" || receipt.Status != report.Accepted || receipt.Commit != "" {
				t.Fatalf("tester receipt = %+v, want an accepted receipt with no reported commit", receipt)
			}
			requireWaiting := func(stage, head string) {
				t.Helper()
				view := f.Workflow(t)
				got := apitest.TaskAttemptIn(t, view, attempt)
				if got.TestedCommit == missingHeadLaunch {
					t.Fatal("bound tester report used the launch revision without a head for its pull")
				}
				next := apitest.TaskSlotIn(t, view, "next")
				if !got.Current || got.Report == nil || got.Report.ID != receipt.ID || got.TestedCommit != head || got.Decision != report.TaskWaiting || got.PassStands ||
					next.Ready || next.Attempt != "" || len(view.Attempts) != 2 || len(view.FailureRounds) != 0 {
					t.Fatalf("%s: test = %+v, dependent = %+v, attempts = %d, rounds = %+v; want the original report waiting with neither a dependent nor a failure round", stage, got, next, len(view.Attempts), view.FailureRounds)
				}
				requireMissingHeadNotice(t, f, owner.Token, receipt.ID)
			}
			requireWaiting("report with no stored pull head", "")
			assertReplay := func(key string) {
				t.Helper()
				if replay := submit(f, key); !reflect.DeepEqual(replay, receipt) {
					t.Fatalf("replayed report = %+v, want original receipt %+v", replay, receipt)
				}
			}
			assertReplay(key)
			requireWaiting("report replay", "")
			brokerProof, proven := f.BrokerAnswer(tester.Token)
			if !proven {
				t.Fatal("the tester's broker proof is missing")
			}
			f.RouteTour = testserver.NewRouteTourOnStore(t, storetest.SecondProcess(t, f.Database))
			f.BrokerSays(tester.Token, brokerProof)
			settle = missingHeadSettler(t, f)
			assertReplay(uuid.NewString())
			read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload the original receipt after restarting",
				f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+receipt.ID, tester, nil), http.StatusOK))
			if !reflect.DeepEqual(read, receipt) {
				t.Fatalf("reloaded report = %+v, want original receipt %+v", read, receipt)
			}
			sent, err := api.NoticeTesterWaitsForTest(t.Context(), *api.ServerDepsForTest(f.Served), time.Now().Add(11*time.Minute), time.Minute)
			if err != nil || sent != 0 {
				t.Fatalf("the restarted wait-notice sweep sent %d notices (%v), want none after the original notice", sent, err)
			}
			requireWaiting("report replay through a fresh Dispatch server", "")

			const otherPull = missingHeadPull + 1
			_, otherPullID := apitest.TestPullIDs(missingHeadRepo, otherPull)
			observe(missingHeadRepo, otherPull, repositoryID, otherPullID, at.Add(time.Second), "opened", claim, func(head map[string]any) {
				head["sha"], head["ref"] = missingHeadActual, "legion/other"
			})
			recordMissingHeadCheck(t, f, "other-check", verdict, missingHeadActual)
			state := "yes"
			if verdict == "fail" {
				state = "no"
			}
			requireMissingHeadCheck(t, settle(), missingHeadActual, otherPull, "other-check", state)
			requireWaiting("a result for another pull at the same commit", "")

			actual := func() {
				observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, at.Add(2*time.Second), "synchronize", claim,
					func(head map[string]any) { head["sha"] = missingHeadActual })
				requireStoredMissingHeadPull(t, f, repositoryID, pullID, missingHeadActual)
			}
			actual()
			set := settle()
			requireMissingHeadCheck(t, set, missingHeadActual, missingHeadPull, "our-check", "no")
			requireWaiting("only a result for this pull's earlier commit", missingHeadActual)

			recordMissingHeadCheck(t, f, "our-check", verdict, missingHeadActual)
			settle()
			serial := issueCheckSerial(t, f)
			requireDecided := func() {
				t.Helper()
				view := f.Workflow(t)
				got := apitest.TaskAttemptIn(t, view, attempt)
				next := apitest.TaskSlotIn(t, view, "next")
				passed := verdict == "pass"
				if got.Report == nil || got.Report.ID != receipt.ID || got.TestedCommit != missingHeadActual || got.CheckSerial != serial ||
					got.Decision != report.TaskDecision(verdict) || got.PassStands != passed || next.Ready != passed || next.Attempt != "" {
					t.Fatalf("test = %+v, dependent = %+v; want %s on the original receipt at %s and serial %d", got, next, verdict, missingHeadActual, serial)
				}
				if passed && len(view.FailureRounds) != 0 || !passed && (len(view.FailureRounds) != 1 ||
					!slices.Equal(view.FailureRounds[0].Reports, []string{receipt.ID}) || !slices.Equal(view.FailureRounds[0].Failed, []string{work})) {
					t.Fatalf("%s yielded failure rounds %+v", verdict, view.FailureRounds)
				}
				if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.Issue.Key, attempt); count != 1 {
					t.Fatalf("tester attempt has %d receipts, want one", count)
				}
				requireMissingHeadNotice(t, f, owner.Token, receipt.ID)
			}
			requireDecided()
			actual()
			settle()
			assertReplay(uuid.NewString())
			requireDecided()
		})
	}
}

func registerMissingHeadArchitect(t *testing.T, f testserver.TaskSettlementFixture) testserver.TourCaller {
	t.Helper()
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	return owner
}

func forgetMissingHead(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "lose the stored head after launch confirmation", `delete from pull_request_heads where repo = $1 and number = $2`, missingHeadRepo, missingHeadPull)
}

func requireStoredMissingHeadPull(t *testing.T, f testserver.TaskSettlementFixture, repositoryID, pullID int64, commit string) {
	t.Helper()
	head, err := workflowstore.ReadTaskPullHead(t.Context(), f.Database.Pool, missingHeadRepo, missingHeadPull)
	if err != nil || head.RepositoryID != repositoryID || head.PullRequestID != pullID || head.Head != commit {
		t.Fatalf("signed observation stored %+v (%v), want %d/%d at %s", head, err, repositoryID, pullID, commit)
	}
}

func requireMissingHeadNotice(t *testing.T, f testserver.TaskSettlementFixture, owner, receipt string) {
	t.Helper()
	count := 0
	for _, notice := range taskNoticeDeliveries(t, f) {
		if strings.Contains(notice.Body, receipt) && strings.Contains(notice.Body, "names no tested revision") {
			count++
			if notice.Target != "session:"+owner {
				t.Fatalf("no-head notice for %s targets %s, want session:%s", receipt, notice.Target, owner)
			}
		}
	}
	keyed := apitest.CountRows(t, f.Database, `select count(*) from delivery_intents where dedupe_id = $1`, "task-tester-wait:"+receipt)
	if count != 1 || keyed != 1 {
		t.Fatalf("receipt %s has %d owner no-head notices and %d keyed intents, want one of each", receipt, count, keyed)
	}
}

func missingHeadSettler(t *testing.T, f testserver.TaskSettlementFixture) func() []apitest.CheckStatesEvent {
	t.Helper()
	callers, err := f.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("bound tester settlement")
	if err != nil {
		t.Fatal(err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(f.Served), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	return func() []apitest.CheckStatesEvent { return testserver.SettleOwedBy(t, f.Database, settler) }
}

func recordMissingHeadCheck(t *testing.T, f testserver.TaskSettlementFixture, check, verdict, head string) {
	t.Helper()
	apitest.WantStatus(t, "record "+check+" at "+head, apitest.DispatchRequest(t, f.Handler, http.MethodPost,
		"/api/v1/issues/"+f.Issue.Key+"/results", apitest.ResultBody(check, verdict, head, nil), "alice"), http.StatusCreated)
}

func requireMissingHeadCheck(t *testing.T, events []apitest.CheckStatesEvent, head string, pull int, check, state string) {
	t.Helper()
	if !slices.ContainsFunc(events, func(event apitest.CheckStatesEvent) bool {
		return event.Payload.Head == head && event.Payload.Repo == missingHeadRepo && event.Check() == check && event.State() == state &&
			slices.Contains(event.Payload.PullRequests, pull)
	}) {
		t.Fatalf("settlement did not publish check %s=%s at %s#%d on %s: %+v", check, state, missingHeadRepo, pull, head, events)
	}
}

func TestTesterMissingPullHeadControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, unusableHead                                string
		wrongRepo, wrongPull, replaced, unbound, explicit bool
	}{
		{name: "malformed", unusableHead: "invalid-head"},
		{name: "zero", unusableHead: strings.Repeat("0", 40)},
		{name: "wrong_repository_id", wrongRepo: true},
		{name: "wrong_pull_id", wrongPull: true},
		{name: "wrong_pull_id_before_report", replaced: true},
		{name: "unbound", unbound: true},
		{name: "explicit_no_change", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			task := map[string]any{"id": "test", "role": "tester"}
			if !tc.unbound {
				task["repository"], task["pull_request"] = missingHeadRepo, missingHeadPull
			}
			f.SetPlan(t, task)
			owner := registerMissingHeadArchitect(t, f)
			attempt, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-tester")
			var binding string
			if tc.unbound {
				binding = f.ConfirmRevision(t, attempt, tester, missingHeadLaunch)
			} else {
				binding = f.ConfirmAt(t, attempt, tester, missingHeadLaunch)
			}
			repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
			confirmed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if placement := confirmed.LatestLaunch().Placement; placement == nil || placement.Revision != missingHeadLaunch ||
				tc.unbound && placement.PullRequest != 0 || !tc.unbound && (placement.PullRequest != missingHeadPull || placement.RepositoryID != repositoryID || placement.PullID != pullID) {
				t.Fatalf("invalid launch placement for %s: %+v", tc.name, placement)
			}
			switch {
			case tc.unusableHead != "":
				apitest.SeedExec(t, f.Database, "retain an unusable head on the exact pull after confirmation", `update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
					missingHeadRepo, missingHeadPull, tc.unusableHead)
			case tc.wrongRepo:
				forgetMissingHead(t, f)
				observe := startSignedPullIntake(t, f.TaskWorkflowRig)
				observe(missingHeadRepo, missingHeadPull, repositoryID+1, pullID, time.Now().UTC(), "opened", "Dispatch: "+f.Issue.Key)
				requireStoredMissingHeadPull(t, f, repositoryID+1, pullID, missingHeadLaunch)
			default:
				forgetMissingHead(t, f)
			}
			facts := report.Facts{Summary: "Tested the launch revision without changing it", Body: "{}"}
			if tc.explicit {
				facts.Commit = missingHeadLaunch
			}
			if tc.replaced {
				observe := startSignedPullIntake(t, f.TaskWorkflowRig)
				observe(missingHeadRepo, missingHeadPull, repositoryID, pullID+1, time.Now().UTC(), "opened", "Dispatch: "+f.Issue.Key)
				requireStoredMissingHeadPull(t, f, repositoryID, pullID+1, missingHeadLaunch)
				apitest.RequireRefused(t, f.Submit(t, attempt, binding, tester, facts), http.StatusConflict, apicode.RunReportConflict.Name())
				if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Report != nil {
					t.Fatalf("first report was retained on a replacement pull: %+v", got.Report)
				}
				return
			}
			receipt := f.ReportFor(t, attempt, binding, tester, facts)
			if tc.wrongPull {
				observe := startSignedPullIntake(t, f.TaskWorkflowRig)
				observe(missingHeadRepo, missingHeadPull, repositoryID, pullID+1, time.Now().UTC(), "opened", "Dispatch: "+f.Issue.Key)
				requireStoredMissingHeadPull(t, f, repositoryID, pullID+1, missingHeadLaunch)
				missingHeadSettler(t, f)()
				if replay := f.ReportFor(t, attempt, binding, tester, facts); !reflect.DeepEqual(replay, receipt) {
					t.Fatalf("a late observation for the wrong pull ID changed the receipt: %+v, want %+v", replay, receipt)
				}
			}
			got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskWaiting || !got.Current || got.PassStands {
				t.Fatalf("tester report = %+v, want the accepted receipt waiting for evidence", got)
			}
			if tc.unbound || tc.explicit {
				if got.TestedCommit != missingHeadLaunch || len(taskNoticeDeliveries(t, f)) != 0 {
					t.Fatalf("%s report has tested commit %q and notices %+v, want %s and no notice", tc.name, got.TestedCommit, taskNoticeDeliveries(t, f), missingHeadLaunch)
				}
				return
			}
			if got.TestedCommit != "" {
				t.Fatalf("%s report used tested commit %q without the exact usable pull head", tc.name, got.TestedCommit)
			}
			requireMissingHeadNotice(t, f, owner.Token, receipt.ID)
		})
	}
}
