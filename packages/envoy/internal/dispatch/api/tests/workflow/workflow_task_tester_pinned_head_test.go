//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testerSecondHead = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func TestTesterPinsFirstSignedPullHead(t *testing.T) {
	t.Parallel()
	f, observe, attempt, tester, binding := preparePinnedHeadTester(t)
	owner := registerMissingHeadArchitect(t, f)
	forgetMissingHead(t, f)
	facts := report.Facts{Summary: "Tester submitted the report", Body: "{}"}
	receipt := f.ReportFor(t, attempt, binding, tester, facts)
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, "")

	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	at := time.Now().UTC().Truncate(time.Second)
	see := func(head, before string, when time.Time) {
		observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, when, "synchronize", "Dispatch: "+f.Issue.Key, before,
			func(value map[string]any) { value["sha"] = head })
		requireStoredMissingHeadPull(t, f, repositoryID, pullID, head)
	}
	see(missingHeadActual, "", at)
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
	see(testerSecondHead, missingHeadActual, at.Add(2*time.Second))
	recordMissingHeadCheck(t, f, "our-check", "pass", testerSecondHead)
	settle := missingHeadSettler(t, f)
	requireMissingHeadCheck(t, settle(), testerSecondHead, missingHeadPull, "our-check", "yes")
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
	if next := apitest.TaskSlotIn(t, f.Workflow(t), "next"); next.Ready || next.Attempt != "" {
		t.Errorf("passing evidence from the later push opened a dependent: %+v", next)
	}
	if t.Failed() {
		return
	}

	recordMissingHeadCheck(t, f, "our-check", "pass", missingHeadActual)
	requireMissingHeadCheck(t, settle(), missingHeadActual, missingHeadPull, "our-check", "yes")
	requireStoredMissingHeadPull(t, f, repositoryID, pullID, testerSecondHead)
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskPass, missingHeadActual)
	if replay := f.ReportFor(t, attempt, binding, tester, facts); !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("report replay = %+v, want original receipt %+v", replay, receipt)
	}
	requireMissingHeadNotice(t, f, owner.Token, receipt.ID)
}

func TestTesterReportWaitsForAnInFlightPullHead(t *testing.T) {
	t.Parallel()
	f, _, attempt, tester, binding := preparePinnedHeadTester(t)
	forgetMissingHead(t, f)
	writer, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	at := time.Now().UTC()
	head := delivery.PullRequestHead{Repo: missingHeadRepo, Number: missingHeadPull,
		PullRepositoryID: repositoryID, PullRequestID: pullID, HeadSHA: missingHeadActual,
		HeadRef: "legion/work", VerifiedHeadRepository: missingHeadRepo, BaseRef: "main", State: "open", EventAt: &at}
	if _, err := delivery.RecordObservedTaskPullHead(t.Context(), writer, nil, head); err != nil {
		t.Fatal(err)
	}
	var headPID int32
	if err := writer.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&headPID); err != nil {
		t.Fatal(err)
	}
	input := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Tester submitted during a pull observation", Body: "{}"}}
	request := f.ReportRequest(t, attempt, tester, input, uuid.NewString())
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- f.Serve(request) }()
	testwait.Until(t, "the report route to wait for the accepted pull observation", func() (int32, bool) {
		select {
		case early := <-answer:
			t.Fatalf("report committed before the exact pull writer finished: HTTP %d: %s", early.Code, early.Body.String())
		default:
		}
		var pid int32
		if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))`, headPID).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report after the head commits",
		testwait.Receive(t, "the tester receipt", answer), http.StatusOK))
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
}

func TestTesterUsesTheRenamedAssignedPull(t *testing.T) {
	t.Parallel()
	f, observe, attempt, tester, binding := preparePinnedHeadTester(t)
	forgetMissingHead(t, f)
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	const renamed = "acme/widgets-pinned-rename"
	at := time.Now().UTC().Truncate(time.Second)
	observe(renamed, missingHeadPull, repositoryID, pullID, at, "synchronize", "Dispatch: "+f.Issue.Key, "",
		func(head map[string]any) { head["sha"] = missingHeadActual })
	got, err := workflowstore.ReadTaskPullHeadByID(t.Context(), f.Database.Pool, missingHeadRepo, missingHeadPull, repositoryID, pullID)
	if err != nil || got.Issue != f.Issue.Key || got.Repository != renamed || got.Head != missingHeadActual || got.RepositoryID != repositoryID || got.PullRequestID != pullID {
		t.Fatalf("signed rename did not store the same immutable pull identity: %+v, %v", got, err)
	}
	observe(missingHeadRepo, missingHeadPull, repositoryID+1, pullID+1, at.Add(time.Second), "opened", "Dispatch: "+f.Issue.Key, "",
		func(head map[string]any) { head["sha"], head["ref"] = missingHeadActual, "legion/replacement" })
	requireStoredMissingHeadPull(t, f, repositoryID+1, pullID+1, missingHeadActual)
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tester submitted after the rename", Body: "{}"})
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
	if t.Failed() {
		return
	}

	settle := missingHeadSettler(t, f)
	settle()
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
	recordMissingHeadCheck(t, f, "our-check", "pass", missingHeadActual)
	settle()
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskPass, missingHeadActual)
}

func TestTesterPinsOnlyAnAliasNewerThanIncompleteAssignmentEvidence(t *testing.T) {
	t.Parallel()
	f, observe, attempt, tester, binding := preparePinnedHeadTester(t)
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	at := time.Now().UTC().Truncate(time.Second)
	apitest.SeedExec(t, f.Database, "keep newer incomplete evidence at the assigned name",
		`update pull_request_heads set pull_repository_id = null, pull_request_id = null,
			head_sha = $3, event_at = $4, checked_at = $4 where repo = $1 and number = $2`,
		missingHeadRepo, missingHeadPull, strings.Repeat("0", 40), at)
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tester submitted without a usable head", Body: "{}"})
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, "")
	const alias = "acme/widgets-pinned-alias"
	see := func(head string, when time.Time) {
		t.Helper()
		observe(alias, missingHeadPull, repositoryID, pullID, when, "synchronize", "Dispatch: "+f.Issue.Key, "",
			func(value map[string]any) { value["sha"] = head })
		got, err := workflowstore.ReadTaskPullHeadByID(t.Context(), f.Database.Pool, alias, missingHeadPull, repositoryID, pullID)
		if err != nil || got.Head != head || got.Repository != alias {
			t.Fatalf("signed alias did not store the head at its own name: %+v, %v", got, err)
		}
	}
	see(missingHeadActual, at.Add(-time.Second))
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, "")
	see(testerSecondHead, at.Add(time.Second))
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, testerSecondHead)
}

func TestTesterPinsSignedConfirmationOfARefreshedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, signedRepo string }{
		{"unchanged_checks", missingHeadRepo},
		{"equivalent_alias", "acme/widgets-refreshed-alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, observe, attempt, tester, binding := preparePinnedHeadTester(t)
			forgetMissingHead(t, f)
			receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tester submitted before the head was recorded", Body: "{}"})
			repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
			at := time.Now().UTC().Truncate(time.Second)
			checkedAt := at.Add(time.Hour)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
				Repo: missingHeadRepo, Number: missingHeadPull, PullRepositoryID: repositoryID, PullRequestID: pullID,
				HeadSHA: missingHeadActual, HeadRef: "legion/work", VerifiedHeadRepository: missingHeadRepo,
				BaseRef: "main", BaseSHA: signedPullBase, State: "open", IssueKey: &f.Issue.Key, AttributionSource: "title_body",
				AttributionComplete: true, EventAt: &at, CheckedAt: &checkedAt,
			}); err != nil {
				t.Fatal(err)
			}
			recordMissingHeadCheck(t, f, "our-check", "pass", missingHeadActual)
			settle := missingHeadSettler(t, f)
			requireMissingHeadCheck(t, settle(), missingHeadActual, missingHeadPull, "our-check", "yes")
			checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, "")
			observe(tc.signedRepo, missingHeadPull, repositoryID, pullID, at, "synchronize", "Dispatch: "+f.Issue.Key, "",
				func(value map[string]any) { value["sha"] = missingHeadActual })
			current, err := workflowstore.ReadTaskPullHeadByID(t.Context(), f.Database.Pool, missingHeadRepo, missingHeadPull, repositoryID, pullID)
			if err != nil || current.Head != missingHeadActual || current.Repository != missingHeadRepo || current.Ambiguous {
				t.Fatalf("equivalent observation did not keep the refreshed head as the read's first spelling: %+v, %v", current, err)
			}
			if tc.signedRepo != missingHeadRepo {
				signed, err := workflowstore.ReadTaskPullHead(t.Context(), f.Database.Pool, tc.signedRepo, missingHeadPull)
				if err != nil || signed.Head != missingHeadActual || signed.RepositoryID != repositoryID || signed.PullRequestID != pullID {
					t.Fatalf("signed alias was not recorded: %+v, %v", signed, err)
				}
			}
			checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, missingHeadActual)
			settle()
			checkTesterPin(t, f, attempt, receipt.ID, report.TaskPass, missingHeadActual)
		})
	}
}

func TestTesterWithNameOnlyBindingWaitsForTestedCommit(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	owner := registerMissingHeadArchitect(t, f)
	worker := f.Worker(t, "session-old-tester")
	importID, planID, attempt, binding, team := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	place := report.Placement{Workspace: "issue", PlaceKey: "default/test", Repository: missingHeadRepo, Revision: missingHeadLaunch, PullRequest: missingHeadPull}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "test", "role": "tester"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "test", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "placement": place}}}},
	}
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 1)
	before := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if placement := before.LatestLaunch().Placement; placement == nil || placement.RepositoryID != 0 || placement.PullID != 0 {
		t.Fatalf("import did not keep the name-only binding: %+v", placement)
	}
	forgetMissingHead(t, f)
	repoID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	observe := startSignedPullIntake(t, f.TaskWorkflowRig)
	observe(missingHeadRepo, missingHeadPull, repoID, pullID+1, time.Now().UTC(), "opened", "Dispatch: "+f.Issue.Key,
		func(head map[string]any) { head["sha"] = missingHeadActual })
	requireStoredMissingHeadPull(t, f, repoID, pullID+1, missingHeadActual)
	observation, err := workflowstore.ReadTaskPullHead(t.Context(), f.Database.Pool, missingHeadRepo, missingHeadPull)
	if err != nil || observation.Issue != f.Issue.Key {
		t.Fatalf("the signed replacement pull was not attributed to the issue: %+v, %v", observation, err)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "An old launch finished", Body: "{}"})
	checkTesterPin(t, f, attempt, receipt.ID, report.TaskWaiting, "")
	checkTesterHeadNotice(t, f, owner.Token, receipt.ID, "explicit tested commit", "confirmed pull request with known identity")
}

func TestTesterMissingPullHeadNoticeExplainsWhatWillResumeIt(t *testing.T) {
	t.Parallel()
	for _, delayed := range []bool{false, true} {
		t.Run(fmt.Sprintf("delayed_%t", delayed), func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			f.SetPlan(t, map[string]any{"id": "test", "role": "tester", "repository": missingHeadRepo, "pull_request": missingHeadPull})
			var owner testserver.TourCaller
			if !delayed {
				owner = registerMissingHeadArchitect(t, f)
			}
			attempt, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, tester, missingHeadLaunch)
			forgetMissingHead(t, f)
			receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tester submitted the report", Body: "{}"})
			if delayed {
				owner = registerMissingHeadArchitect(t, f)
			}
			for _, sweep := range []bool{true, false} {
				want := 0
				if delayed && sweep {
					want = 1
				}
				sent, err := api.NoticeTesterWaitsForTest(t.Context(), *api.ServerDepsForTest(f.Served), time.Now().Add(11*time.Minute), time.Minute)
				if err != nil || sent != want {
					t.Fatalf("notice sweep sent %d (%v), want %d", sent, err, want)
				}
			}
			checkTesterHeadNotice(t, f, owner.Token, receipt.ID, fmt.Sprintf("%s#%d", missingHeadRepo, missingHeadPull), "when a signed GitHub event records a usable head for this pull request")
		})
	}
}

type signedTesterPullObservation func(string, int, int64, int64, time.Time, string, string, string, ...func(map[string]any))

func preparePinnedHeadTester(t *testing.T) (testserver.TaskSettlementFixture, signedTesterPullObservation, string, testserver.TourCaller, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	forgetMissingHead(t, f)
	observe := startSignedPullIntakeWithBefore(t, f.TaskWorkflowRig)
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, time.Now().UTC().Add(-time.Minute), "opened", "Dispatch: "+f.Issue.Key, "")
	f.SetPlan(t, map[string]any{"id": "test", "role": "tester", "repository": missingHeadRepo, "pull_request": missingHeadPull},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt, worker := f.Take(t, "test", f.Team), f.Worker(t, "session-pinned-tester")
	binding := f.ConfirmAt(t, attempt, worker, missingHeadLaunch)
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("our-check", apitest.CiCheckOrdinary+` branches="legion/work"`, "Test the assigned pull."))
	return f, observe, attempt, worker, binding
}

func checkTesterPin(t *testing.T, f testserver.TaskSettlementFixture, attemptID, receiptID string, decision report.TaskDecision, head string) {
	t.Helper()
	var storedHead string
	var storedDecision report.TaskDecision
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(tested_commit, ''), task_decision from workflow_run_reports where id = $1`, receiptID).Scan(&storedHead, &storedDecision); err != nil {
		t.Fatal(err)
	}
	view := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, view, attemptID)
	if a.Report == nil || a.Report.ID != receiptID || !a.Current || a.Decision != decision || a.TestedCommit != head || a.PassStands != (decision == report.TaskPass) ||
		len(view.Attempts) != 1 || len(view.FailureRounds) != 0 || storedHead != head || storedDecision != decision {
		t.Errorf("testing receipt at %q has decision %q, pass stands %t, durable head %q and decision %q, attempts %d and failure rounds %d; want %q at %q in workflow and store", a.TestedCommit, a.Decision, a.PassStands, storedHead, storedDecision, len(view.Attempts), len(view.FailureRounds), decision, head)
	}
}

func checkTesterHeadNotice(t *testing.T, f testserver.TaskSettlementFixture, owner, receipt string, words ...string) {
	t.Helper()
	var count int
	for _, notice := range taskNoticeDeliveries(t, f) {
		if !strings.Contains(notice.Body, receipt) {
			continue
		}
		count++
		if notice.Target != "session:"+owner {
			t.Errorf("the tester wait notice targets %s, want session:%s", notice.Target, owner)
		}
		for _, want := range words {
			if !strings.Contains(notice.Body, want) {
				t.Errorf("the tester wait notice omits %q: %s", want, notice.Body)
			}
		}
	}
	intents := apitest.CountRows(t, f.Database, `select count(*) from delivery_intents where dedupe_id = $1`, "task-tester-wait:"+receipt)
	if count != 1 || intents != 1 {
		t.Errorf("tester wait produced %d notices and %d keyed intents, want one of each", count, intents)
	}
}
