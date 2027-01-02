//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

type bridgeRecord struct {
	mu         sync.Mutex
	head       cievents.Head
	err        error
	repository string
	beforeRead func(context.Context)
}

func (r *bridgeRecord) Set(head cievents.Head, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.head, r.err = head, err
}

func (r *bridgeRecord) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if sha != apitest.HeadCommit {
		return cievents.Head{}, nil
	}
	if strings.EqualFold(repo, "acme/gadgets") {
		return bridgeHead(true, bridgeRun(4, "runme", cievidence.RunInProgress, "", cichecks.GitHubActionsAppID)), nil
	}
	if !strings.EqualFold(repo, cmp.Or(r.repository, "acme/widgets")) {
		return cievents.Head{}, nil
	}
	if r.beforeRead != nil {
		r.beforeRead(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.head, r.err
}

const bridgeSuiteID = 100

func (r *bridgeRecord) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	heads := make([]cievents.Head, len(refs))
	for index, ref := range refs {
		head, err := r.Read(ctx, ref.Repo, ref.SHA)
		if err != nil {
			return nil, err
		}
		heads[index] = head
	}
	return heads, nil
}

func bridgeInstant(text string) time.Time {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		panic(err)
	}
	return at
}

func bridgeSuite(id int64, path, event string) cievents.Suite {
	return cievents.Suite{ID: id, AppID: cichecks.GitHubActionsAppID, Status: "completed", Conclusion: "success",
		LatestRuns: 1, NewestAttempt: 1, CompletedAttempt: 1, Current: true,
		Workflow: &cievents.Workflow{Path: path, Event: event, RunID: id,
			Attempts: []cievents.Attempt{{Number: 1, StartedAt: bridgeInstant(apitest.CiSuiteStartedAt), Completed: true}}}}
}

func bridgeRun(id int64, name string, status cievidence.RunStatus, conclusion cievidence.Conclusion, app int64) cievidence.CheckRun {
	run := cievidence.CheckRun{ID: id, Name: name, AppID: app, Status: status, Conclusion: conclusion,
		StartedAt: bridgeInstant(apitest.CiRunStartedAt)}
	if app == cichecks.GitHubActionsAppID {
		run.CheckSuiteID = bridgeSuiteID
	}
	if status == cievidence.RunCompleted {
		run.CompletedAt = bridgeInstant(apitest.CiRunCompletedAt)
	}
	return run
}

func bridgeHead(whole bool, runs ...cievidence.CheckRun) cievents.Head {
	suite := bridgeSuite(bridgeSuiteID, apitest.CiWorkflowPath, "pull_request")
	head := cievents.Head{Known: true, Generation: 1, Runs: runs}
	if !whole {
		suite.Status, suite.Conclusion, suite.CompletedAttempt, suite.Current = "in_progress", "", 0, false
		head.Missing = []cievents.Gap{{SuiteID: bridgeSuiteID, Reason: cievents.GapSuiteRunning}}
	}
	head.Suites = []cievents.Suite{suite}
	return head
}

func settledBridgeHead(conclusion cievidence.Conclusion) cievents.Head {
	if conclusion == "" {
		return bridgeHead(true)
	}
	return bridgeHead(true, bridgeRun(23, "runme", cievidence.RunCompleted, conclusion, cichecks.GitHubActionsAppID))
}

func readBridgeGateChecks(t *testing.T, served *api.ServerForTest, repo string, pr mergewindow.PullRequest) (checkkit.IssueCheckResultsForTest, error) {
	t.Helper()
	var body checkkit.IssueCheckResultsForTest
	var readErr error
	called := false
	view := mergebot.View{Bot: &mergebot.Bot{
		Modes: mergebot.Modes{repo: mergebot.ModePrint},
		Results: func(ctx context.Context, issue, head, _, _ string, _ int) (mergebot.IssueResults, error) {
			called = true
			body, _, readErr = api.ServerReadIssueChecksForTest(served, ctx, issue, head, apidelivery.NewCIGateForTest(repo, pr.Number))
			return mergebot.IssueResults{Read: true}, readErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", RequiredChecks: []string{mergebot.CIOKCheck}}
	if got := view.WouldTake(t.Context(), snapshot, pr, mergewindow.BaseHeads(snapshot)[pr.BaseRef]); !called {
		t.Fatalf("merge window did not read the issue checks: would take=%+v", got)
	}
	return body, readErr
}

func TestDispatchTakesAResultOnlyAfterTheRecordProvesAnAbsentJob(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &bridgeRecord{}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiEvidence = f
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CIREC", repo, "Record tests when the named job did not run")
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Break the published version." ci_check="runme"`)+
			apitest.CiCheckBlock("ci-failed", `negative_control="Break the readiness response." ci_check="other"`))
	testserver.HoldRole(t, handler, issue.Key, "tester", "ses-ci-tester")
	postNamed := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		body := apitest.ResultBody(name, "pass", apitest.HeadCommit, map[string]any{
			"actor":            map[string]string{"kind": "session", "id": "ses-ci-tester"},
			"surface":          "cli",
			"run":              "sh test-" + name + ".sh",
			"observed":         "The test passed on the checked-out commit.",
			"negative_control": "Changed the program's version and readiness output; the test failed on that commit.",
		})
		delete(body, "role")
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
		t.Logf("record: %d %s", response.Code, response.Body.String())
		return response
	}
	post := func() *httptest.ResponseRecorder { return postNamed("fixture") }
	const actions = cichecks.GitHubActionsAppID
	var (
		other   = bridgeRun(2, "other", cievidence.RunCompleted, "failure", actions)
		waiting = bridgeRun(3, "runme", cievidence.RunQueued, "", actions)
		failed  = bridgeRun(3, "runme", cievidence.RunCompleted, "failure", actions)
		skipped = bridgeRun(3, "runme", cievidence.RunCompleted, "skipped", actions)
		neutral = bridgeRun(3, "runme", cievidence.RunCompleted, "neutral", actions)
		success = bridgeRun(3, "runme", cievidence.RunCompleted, "success", actions)
		foreign = bridgeRun(3, "runme", cievidence.RunCompleted, "success", 42)
		unknown = bridgeRun(3, "runme", cievidence.RunCompleted, "success", 0)
	)
	record := func(whole bool, runs ...cievidence.CheckRun) cievents.Head {
		return bridgeHead(whole, append([]cievidence.CheckRun{other}, runs...)...)
	}
	for _, tc := range []struct {
		name string
		head cievents.Head
		err  error
	}{
		{"no record", cievents.Head{}, nil},
		{"read failure", cievents.Head{}, errors.New("the record's read was interrupted")},
		{"not settled", record(false), nil},
		{"pending", record(false, waiting), nil},
		{"failed", record(true, failed), nil},
		{"neutral", record(true, neutral), nil},
		{"wrong app", record(true, foreign), nil},
		{"unknown app", record(true, unknown), nil},
	} {
		f.Set(tc.head, tc.err)
		response := post()
		if code, detail := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" || detail == "" {
			t.Errorf("%s: %d %s; want 409 CHECK_PROVED_BY_CI with a reason", tc.name, response.Code, response.Body.String())
		}
	}
	f.Set(record(true), nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the verified absent job refused the tester: %d", response.Code)
	}
	if response := postNamed("ci-failed"); response.Code != http.StatusConflict {
		t.Errorf("the tester cannot replace the failed job at H: %d %s", response.Code, response.Body.String())
	}
	resultsAtHead := apitest.ReadResults(t, handler, issue.Key)
	if check := apitest.CheckOf(t, resultsAtHead, "fixture"); check.PassStands.Answer != model.PassStandsYes ||
		len(check.Results) != 1 || check.Results[0].CommitSHA != apitest.HeadCommit || check.Results[0].Role != "tester" {
		t.Errorf("the absent job must count the tester's pass at %s: standing=%+v results=%+v",
			apitest.HeadCommit, check.PassStands, check.Results)
	}
	if check := apitest.CheckOf(t, resultsAtHead, "ci-failed"); check.CI == nil || check.CI.State != "fail" ||
		check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the other check must keep its CI failure at H: ci=%+v standing=%+v", check.CI, check.PassStands)
	}
	f.Set(record(true, skipped), nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the settled skipped-only job refused the tester: %d", response.Code)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
	pr := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
	pr.FailedChecks = []string{"other"}
	read := func() (display string, settled string, gate string) {
		t.Helper()
		display = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands.Answer
		computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
		if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || len((*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))) != 2 {
			t.Fatalf("settler: %+v, err=%v", computed, err)
		}
		settled = (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0]))
		body, err := readBridgeGateChecks(t, served, repo, pr)
		if err != nil || len(body.Checks) != 2 {
			t.Fatalf("gate: %+v, err=%v", body, err)
		}
		gate = body.Checks[0].PassStands.Answer
		return
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("settled skipped run: results=%s settler=%s gate=%s; all must count the tester's pass", a, b, c)
	}
	withStatus := func(head cievents.Head) cievents.Head {
		head.Statuses = []cievidence.Status{{ID: 1, Context: "runme", State: cievidence.StateFailure, CreatedAt: bridgeInstant(apitest.CiRunCompletedAt)}}
		return head
	}
	f.Set(withStatus(record(false, waiting)), nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-named status hid the running check in the record: %s", got)
	}
	f.Set(withStatus(record(true, skipped)), nil)
	if _, _, got := read(); got != model.PassStandsYes {
		t.Errorf("a failed commit status without the job displaced the tester's pass: %s", got)
	}
	f.Set(record(true, skipped), nil)
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
	if _, err := database.Pool.Exec(t.Context(), `update document_blocks set text_sha256 = repeat('a', 64)
		where artifact_id = $1::uuid and block_id='fixture'`, check.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("a new digest at the unchanged check version must retain the absence result: %s, %s, %s", a, b, c)
	}
	for _, tc := range []struct {
		name string
		head cievents.Head
		err  error
	}{
		{"no record", cievents.Head{}, nil},
		{"read failure", cievents.Head{}, errors.New("the record's read was interrupted")},
		{"not settled", record(false), nil},
		{"unsettled success", record(false, success), nil},
		{"foreign app", record(true, foreign), nil},
		{"missing app", record(true, unknown), nil},
	} {
		f.Set(tc.head, tc.err)
		a, b, c := read()
		if a == "yes" || b == "yes" || c == "yes" {
			t.Errorf("%s: results=%s settler=%s gate=%s; agent result must not count", tc.name, a, b, c)
		}
	}
	f.Set(record(true), nil)
	apitest.WriteHead(t, database, "acme/gadgets", 71, apitest.HeadCommit, "open", issue.Key)
	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands
	if len(stands.Subjects) != 2 || stands.Answer == model.PassStandsYes {
		t.Errorf("a fallback must not apply to the other repository's head: %+v", stands)
	}
	computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
	if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 2 {
		t.Fatalf("settle both repository heads: %+v, err=%v", computed, err)
	}
	for _, head := range apidelivery.CheckStatesComputedHeadsForTest(&computed) {
		if apidelivery.HeadStatesRepoForTest(&head) == "acme/gadgets" && ((*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0])) == model.PassStandsYes || apidelivery.CheckStateAtCiCaseForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0]) != checkkit.CiCaseNotCompletedForTest) {
			t.Errorf("other repo's pending job: %+v; the fallback must not count here", (*apidelivery.HeadStatesStatesForTest(&head))[0])
		}
	}
	apitest.WriteHead(t, database, "acme/gadgets", 71, apitest.HeadCommit, "closed", issue.Key)
	f.Set(record(true, failed), nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-head failed check in the record must beat the tester's pass: %s", got)
	}
	f.Set(record(false, waiting), nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-head running check in the record must not count the tester's pass: %s", got)
	}
	f.Set(withStatus(record(true, failed)), nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-named status hid the failed check in the record: %s", got)
	}
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
	f.Set(record(true), nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Errorf("a verified absent former head revived a superseded fallback: %d", response.Code)
	}
	named, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("an absent former head must not recover a superseded verdict: %+v, err=%v", named, err)
	}
	f.Set(cievents.Head{}, nil)
	named, _, err = api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("expiry must not recover a verdict or revive the old fallback: %+v, err=%v", named, err)
	}
}

func TestVerifiedCIAbsenceRecordsWithoutARolloutSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &bridgeRecord{}
	f.Set(settledBridgeHead(""), nil)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
	issue := testserver.IssueInRepository(t, handler, "CIREADY", repo, "Record a result once the record verifies job absence")
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	testserver.HoldRole(t, handler, issue.Key, "tester", "ses-tester")
	response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("settled absent job: %d %s; want 201 without an absence-specific rollout setting", response.Code, response.Body.String())
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results
		where issue_key = $1 and ci_absent and commit_repo = $2 and commit_sha = $3`,
		issue.Key, repo, apitest.HeadCommit).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("stored %d fallback rows at the tested repository and commit, err=%v; want one", rows, err)
	}
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
	for _, state := range []string{"former", "merged"} {
		if state == "merged" {
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("merged", apitest.HeadCommit, 2))
		}
		if state == "former" {
			response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if response.Code != http.StatusCreated {
				t.Fatalf("verified absence at a %s head refused the tester: %d %s", state, response.Code, response.Body.String())
			}
		}
		check := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, apitest.HeadCommit), "fixture")
		if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("verified absence at a %s head lost the fallback: CI=%+v standing=%+v", state, check.CI, check.PassStands)
		}
	}
}

func TestOrdinaryResultRetryDoesNotKeepTheAbandonedCICommitRepository(t *testing.T) {
	t.Parallel()
	const repo, block = "acme/widgets", "retry"
	entered, release := make(chan bool, 1), make(chan struct{})
	var first sync.Once
	f := &bridgeRecord{beforeRead: func(ctx context.Context) {
		first.Do(func() {
			entered <- true
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}
	f.Set(settledBridgeHead(""), nil)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
	issue := testserver.IssueInRepository(t, handler, "CIREWORD", repo, "Reword a check while writing a result")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	const controls = `negative_control="Make the fixture fail."`
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock(block, controls+` ci_check="runme"`))
	writes := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		writes <- testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, nil))
	}()
	func() {
		defer close(release)
		testwait.Receive(t, "the original resolution to reach the record", entered)
		apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock(block, controls))
	}()
	response := testwait.Receive(t, "the result write to retry with the new check", writes)
	if response.Code != http.StatusCreated {
		t.Fatalf("write after removing ci_check: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	var commitRepo *string
	var fallback bool
	if err := database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).Scan(&commitRepo, &fallback); err != nil || commitRepo != nil || fallback {
		t.Errorf("the ordinary retry must discard the old CI repository and marker: repo=%v marker=%t err=%v", commitRepo, fallback, err)
	}
}

func TestASettledCIRunSupersedesTheFallbackOnceTheRecordHoldsNoRowOfTheHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ source, conclusion, live, unheld, role string }{
		{"readers", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"settler", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"dry_run", "failure", "", model.PassStandsUnknown, "tester"},
		{"settler", "success", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"rerun", "success", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"rerun", "failure", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"readers", "neutral", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"readers", "cancelled", model.PassStandsNo, model.PassStandsUnknown, "tester"},
		{"none", "", model.PassStandsYes, model.PassStandsUnknown, "tester"},
		{"implementer", "", model.PassStandsNo, model.PassStandsUnknown, "implementer"},
		{"reviewer", "", model.PassStandsYes, model.PassStandsUnknown, "reviewer"},
	} {
		t.Run(row.source+"_"+row.conclusion, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &bridgeRecord{}
			absent := settledBridgeHead("")
			f.Set(absent, nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
			issue := testserver.IssueInRepository(t, handler, "CIEVICT", repo, "Keep CI authority once the record holds no row of an old head")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			post := func() *httptest.ResponseRecorder {
				return testserver.RecordResultAsRole(t, handler, issue.Key, row.role, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			}
			if response := post(); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
			settlerAt := func() string {
				t.Helper()
				computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				for _, head := range apidelivery.CheckStatesComputedHeadsForTest(&computed) {
					if apidelivery.HeadStatesHeadForTest(&head) == apitest.HeadCommit && len((*apidelivery.HeadStatesStatesForTest(&head))) == 1 {
						return (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0]))
					}
				}
				t.Fatal("settler did not compute the tested head")
				return ""
			}
			namedAt := func() string {
				t.Helper()
				body, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, nil)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("named read of the tested head: %+v, err=%v", body, err)
				}
				return body.Checks[0].PassStands.Answer
			}
			gateAt := func(pr mergewindow.PullRequest) string {
				t.Helper()
				body, err := readBridgeGateChecks(t, served, repo, pr)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("gate read of the tested head: %+v, err=%v", body, err)
				}
				return body.Checks[0].PassStands.Answer
			}
			if row.conclusion == "" {
				live := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands.Answer
				gate := gateAt(gatePullRequest(issue.Key, apitest.HeadCommit, 70))
				if live != row.live || gate != row.live {
					t.Errorf("%s at the live absent job: results=%q gate=%q, want %q", row.role, live, gate, row.live)
				}
			}
			if row.conclusion != "" {
				first := settledBridgeHead(cievidence.Conclusion(row.conclusion))
				f.Set(first, nil)
				var got string
				switch row.source {
				case "readers":
					live := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands.Answer
					gate := gateAt(gatePullRequest(issue.Key, apitest.HeadCommit, 70))
					if live != row.live || gate != row.live {
						t.Errorf("live %s: results=%q gate=%q, want %q", row.conclusion, live, gate, row.live)
					}
					got = settlerAt()
				case "settler", "rerun":
					got = settlerAt()
				case "dry_run":
					response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results/dry-run",
						apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil), "alice")
					if response.Code != http.StatusConflict {
						t.Fatalf("dry run over a live Actions failure: %d %s", response.Code, response.Body.String())
					}
				}
				if got != row.live {
					t.Fatalf("while the record holds the head, %s showed %q, want %q", row.source, got, row.live)
				}
				if row.source == "rerun" {
					conclusion, want := cievidence.Conclusion("failure"), model.PassStandsNo
					if row.conclusion == "failure" {
						conclusion, want = "success", model.PassStandsYes
					}
					state := settledBridgeHead(conclusion)
					state.Runs[0].ID++
					f.Set(state, nil)
					if got := settlerAt(); got != want {
						t.Fatalf("the %s rerun reads %q, want %q", conclusion, got, want)
					}
					f.Set(first, nil)
					if response := post(); response.Code != http.StatusConflict {
						t.Fatalf("a stale result write must still refuse the fallback: %d %s", response.Code, response.Body.String())
					}
					settlerAt()
				}
			}
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
			f.Set(cievents.Head{}, nil)
			if named, settled := namedAt(), settlerAt(); named != row.unheld || settled != row.unheld {
				t.Errorf("with no row of the head: named=%q settled=%q, want %q", named, settled, row.unheld)
			}
			if row.conclusion != "" && row.source != "dry_run" {
				f.Set(absent, nil)
				if response := post(); response.Code != http.StatusConflict {
					t.Errorf("a record that lost the run cannot replace the earlier CI failure: %d %s", response.Code, response.Body.String())
				}
			}
		})
	}
}

func TestBranchOnlyEditPreservesFallbackAndItsCISupersession(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const attrs = `negative_control="Make the fixture fail." ci_check="runme"`
	f := &bridgeRecord{}
	absent := settledBridgeHead("")
	f.Set(absent, nil)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
	issue := testserver.IssueInRepository(t, handler, "CIWORDS", repo, "Keep CI authority through a branch-only edit")
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 70, HeadRef: partRef, HeadSHA: apitest.HeadCommit, BaseRef: "main",
		IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: "https://github.com/acme/widgets/pull/70",
	}); err != nil {
		t.Fatal(err)
	}
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("fixture", attrs))
	post := func() *httptest.ResponseRecorder {
		return testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
	}
	response := post()
	if response.Code != http.StatusCreated {
		t.Fatalf("record before the branch edit: %d %s", response.Code, response.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("fixture", attrs+wordsMovedBranch))
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
	if check.Version == result.CheckVersion || check.SHA256 == result.CheckSHA256 || check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("the fallback did not stand across the branch-only edit: %+v", check)
	}
	f.Set(settledBridgeHead("failure"), nil)
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
	if _, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var outcome int16
	var run int64
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`,
		result.ID).Scan(&outcome, &run); err != nil || outcome != int16(checkkit.CiSupersededFailureForTest) || run != 23 {
		t.Errorf("the settler did not preserve the newer CI result across the branch edit: outcome=%d run=%d err=%v", outcome, run, err)
	}
	f.Set(absent, nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Errorf("a record that lost the run must not hide the older wording-equivalent marker: %d %s", response.Code, response.Body.String())
	}
	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.CiCheckBlock("fixture", attrs+wordsMovedBranch), "builds", "starts", 1))
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("CI authority pinned to the previous wording must not refuse a result for new words: %d %s", response.Code, response.Body.String())
	}
}

func TestAFreshFallbackReadFindsUnloadedHistoricalCIMarkers(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const attrs = `negative_control="Make the fixture fail." ci_check="runme"`
	for _, row := range []struct {
		name               string
		changed, unindexed bool
		afterLoad          bool
	}{
		{name: "indexed equivalent"},
		{name: "unindexed equivalent", unindexed: true},
		{name: "different words", changed: true},
		{name: "historical version committed after result load", afterLoad: true},
		{name: "unindexed historical version committed after result load", afterLoad: true, unindexed: true},
		{name: "different historical words committed after result load", afterLoad: true, changed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := &bridgeRecord{}
			f.Set(settledBridgeHead(""), nil)
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
			issue := testserver.IssueInRepository(t, handler, "CIFRESH", repo, "Fresh CI authority includes unseen historical versions")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, repo, 70, partRef); err != nil {
				t.Fatal(err)
			}
			owner := "/api/v1/issues/" + issue.Key
			apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("fixture", attrs))
			response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if response.Code != http.StatusCreated {
				t.Fatalf("record initial fallback: %d %s", response.Code, response.Body.String())
			}
			original := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
			apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("fixture", attrs+wordsMovedBranch))
			current := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			markedText := ":::check{#fixture when=\"before_merge\" " + attrs + " branches=\"older\"}\nThe server builds at the head.\n:::"
			if row.changed {
				markedText = strings.Replace(markedText, "builds", "starts", 1)
			}
			var once sync.Once
			insert := func(ctx context.Context) {
				once.Do(func() {
					if _, err := database.Pool.Exec(ctx, `with version as (
						insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 3, $2) returning id
					) insert into artifact_version_forms (version_id, schema_version) select id, $3 from version`,
						current.ArtifactID, markedText, pmdoc.SchemaVersion()); err != nil {
						t.Fatal(err)
					}
					if !row.unindexed {
						if _, err := database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, kept_text)
							values ($1::uuid, 'fixture', 3, $2)`, current.ArtifactID, markedText); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := database.Pool.Exec(ctx, `insert into check_results
						(issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
						 role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded, ci_superseding_run_id)
						select issue_key, check_issue_key, check_artifact_id, check_block_id, 3, $2, role, commit_sha,
						       commit_repo, verdict, negative_control, actor, true, 2, 99
						from check_results where id = $1::uuid`, original.ID, refs.BlockTextSum(markedText)); err != nil {
						t.Fatal(err)
					}
					if !row.changed {
						return
					}
					if _, err := database.Pool.Exec(ctx, `with version as (
						insert into artifact_versions (artifact_id, number, markdown)
						select artifact_id, 4, markdown from artifact_versions where artifact_id = $1::uuid and number = 2 returning id
					) insert into artifact_version_forms (version_id, schema_version) select id, $2 from version`,
						current.ArtifactID, pmdoc.SchemaVersion()); err != nil {
						t.Fatal(err)
					}
					if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 4 where artifact_id = $1::uuid`,
						current.ArtifactID); err != nil {
						t.Fatal(err)
					}
				})
			}
			if row.afterLoad {
				f.beforeRead = insert
			} else {
				insert(t.Context())
				f.beforeRead = func(context.Context) {}
			}
			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if row.changed {
				if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("different historical words vetoed the current fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			} else if check.CI == nil || check.CI.State != model.CIStateUnread ||
				!strings.Contains(check.CI.Detail, "superseded the agent's result") || check.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("fresh historical marker did not veto the fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
			}
			f.beforeRead = func(context.Context) {}
			response = testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if row.changed {
				if response.Code != http.StatusCreated {
					t.Errorf("different historical words refused a fresh fallback: %d %s", response.Code, response.Body.String())
				}
			} else if response.Code != http.StatusConflict || strings.Contains(response.Body.String(), "BLOCK_INDEX_OWED") {
				t.Errorf("equivalent historical marker allowed a fresh fallback: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestLegionCIRunLeavesTheAgentResultInCharge(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"cybermonklabs/legion", "acme/widgets"} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			testCIRunLeavesTheAgentResultInCharge(t, repo)
		})
	}
}

func testCIRunLeavesTheAgentResultInCharge(t *testing.T, repo string) {
	t.Helper()
	f := &bridgeRecord{repository: repo}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiEvidence = f
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CIROLLUP", repo, "Record the check's own result when the whole-suite job ran")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="ci"`))
	testserver.HoldRole(t, handler, issue.Key, "tester", "ses-ci-rollup-tester")
	run := bridgeRun(23, "ci", cievidence.RunCompleted, "success", cichecks.GitHubActionsAppID)
	post := func() *httptest.ResponseRecorder {
		body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
			"actor": map[string]string{"kind": "session", "id": "ses-ci-rollup-tester"},
		})
		delete(body, "role")
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
	assertStanding := func(want string, pr mergewindow.PullRequest) {
		t.Helper()
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
		if check.PassStands.Answer != want {
			t.Errorf("results: standing=%+v, want %q", check.PassStands, want)
		}
		if want == model.PassStandsYes && (len(check.Results) != 1 || check.Results[0].Role != "tester" || check.Results[0].CommitSHA != apitest.HeadCommit) {
			t.Errorf("results: %+v, want the tester's result at %s", check.Results, apitest.HeadCommit)
		}
		computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
		if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || len((*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))) != 1 {
			t.Fatalf("settler: %+v, err=%v", computed, err)
		}
		if got := (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0])); got != want {
			t.Errorf("settler: got %q, want %q", got, want)
		}
		body, err := readBridgeGateChecks(t, served, repo, pr)
		if err != nil || len(body.Checks) != 1 {
			t.Fatalf("gate: %+v, err=%v", body, err)
		}
		if got := body.Checks[0].PassStands.Answer; got != want {
			t.Errorf("gate: got %q, want %q", got, want)
		}
	}
	f.Set(bridgeHead(false, run), nil)
	if response := post(); response.Code != http.StatusConflict {
		t.Fatalf("record before the suite's completion: %d %s", response.Code, response.Body.String())
	}
	f.Set(bridgeHead(true, run), nil)
	success := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
	success.SuccessfulChecks = append(success.SuccessfulChecks, "ci")
	success.PassedChecks = append(success.PassedChecks, "ci")
	assertStanding(model.PassStandsNo, success)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("record while the whole-suite job has a verified successful run: %d %s", response.Code, response.Body.String())
	}
	assertStanding(model.PassStandsYes, success)
	run.ID++
	run.Conclusion = "failure"
	f.Set(bridgeHead(true, run), nil)
	failed := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
	failed.FailedChecks = []string{"ci"}
	assertStanding(model.PassStandsYes, failed)
}

func TestSkippedCIStillReadsSkippedBeforeAnyFallbackIsRecorded(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &bridgeRecord{}
	f.Set(settledBridgeHead("skipped"), nil)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiEvidence = f
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CISKIP", repo, "An ordinary check still has a skipped CI verdict")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
	if check.CI == nil || check.CI.Case != "skipped" {
		t.Errorf("result reader's CI: %+v; want skipped", check.CI)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
	computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
	if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || len((*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))) != 1 {
		t.Fatalf("settler: %+v, err=%v", computed, err)
	}
	if got := apidelivery.CheckStateAtCiCaseForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0]); got != "skipped" {
		t.Errorf("settler classified the job %q; result reader says skipped", got)
	}
}

func TestReadOnlyResultsReportAFailureWithoutStoringSupersession(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			record := &bridgeRecord{}
			record.Set(settledBridgeHead(""), nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: record})
			issue := testserver.IssueInRepository(t, handler, "CIRO", repo, "Read-only access must not supersede a stored result")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if response.Code != http.StatusCreated {
				t.Fatalf("record agent result: %d %s", response.Code, response.Body.String())
			}
			resultID := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			token := apitest.MintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeRead, model.ScopePerson}).Token
			pool := database.Pool
			if _, err := pool.Exec(t.Context(), `delete from check_states_owed where issue_key = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
			stored := func(want int16, wantRun int64, wantOwed bool) {
				t.Helper()
				var marked int16
				var run int64
				var owed bool
				if err := pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id,
					exists(select 1 from check_states_owed where issue_key = $2)
					from check_results where id = $1::uuid`, resultID, issue.Key).Scan(&marked, &run, &owed); err != nil || marked != want || run != wantRun || owed != wantOwed {
					t.Errorf("stored supersession=%d, run=%d, owed=%t, err=%v; want %d, %d, %t", marked, run, owed, err, want, wantRun, wantOwed)
				}
			}
			stored(0, 0, false)
			record.Set(settledBridgeHead("failure"), nil)
			path := "/api/v1/issues/" + issue.Key + "/results"
			if version == "v2" {
				path = "/api/v2/issues/" + issue.Key + "/checks"
			}
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, apitest.BrokerRequest(t, http.MethodGet, path, nil, "Bearer "+token, ""))
			if out.Code != http.StatusOK {
				t.Fatalf("read-only %s: %d %s", version, out.Code, out.Body.String())
			}
			var ci *model.CheckCI
			var answer string
			if version == "v1" {
				check := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, out), "fixture")
				ci, answer = check.CI, check.PassStands.Answer
			} else {
				body := apitest.DecodeBody[checks.IssueChecksV2ForTest](t, out)
				if len(body.Items) != 1 || body.Items[0].BlockID != "fixture" {
					t.Fatalf("read-only checks: %+v", body.Items)
				}
				ci, answer = body.Items[0].CI, body.Items[0].PassStands.Answer
			}
			if ci == nil || ci.State != model.CIStateFail || answer != model.PassStandsNo {
				t.Errorf("read-only check: %+v, standing=%q; want the live CI failure", ci, answer)
			}
			stored(0, 0, false)
			writerCheck := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if writerCheck.CI == nil || writerCheck.CI.State != model.CIStateFail || writerCheck.PassStands.Answer != model.PassStandsNo {
				t.Errorf("writer GET did not show the live CI failure: %+v", writerCheck)
			}
			stored(0, 0, false)
			pr := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
			pr.FailedChecks = []string{"runme"}
			body, err := readBridgeGateChecks(t, served, repo, pr)
			if err != nil || len(body.Checks) != 1 || body.Checks[0].PassStands.Answer != model.PassStandsNo {
				t.Fatalf("the gate did not show the live CI failure: %+v, err=%v", body.Checks, err)
			}
			stored(0, 0, false)

			settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: record, Dispatch: deps.DispatchChecks})
			computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
			if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || len((*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))) != 1 ||
				apidelivery.CheckStateAtCiCaseForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0]) != apidelivery.CiCaseFailureForTest {
				t.Fatalf("trusted settler did not see the CI failure: %+v, err=%v", computed, err)
			}
			stored(int16(checkkit.CiSupersededFailureForTest), 23, true)
		})
	}
}

func TestAMergedHeadTheRecordHoldsNoRowOfReadsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, conclusion string
		mark             bool
	}{
		{"failure_no_marker", "failure", false},
		{"success_no_marker", "success", false},
		{"failure_with_marker", "failure", true},
		{"success_with_marker", "success", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &bridgeRecord{}
			f.Set(settledBridgeHead(""), nil)
			handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
			issue := testserver.IssueInRepository(t, handler, "CIMERGE", repo, "Judge a final merged head with no row of the CI record")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			if response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil)); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			if row.mark {
				f.Set(settledBridgeHead(cievidence.Conclusion(row.conclusion)), nil)
				settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
				if _, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "merged", issue.Key)
			f.Set(cievents.Head{}, nil)
			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("at a merged head with no row: CI=%+v, standing=%+v; want no verdict", check.CI, check.PassStands)
			}
		})
	}
}

func TestALaterRunOfTheNameVetoesTheAbsentJobResult(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, row := range []struct {
		name, job, mapped, workflow, event string
		app                                int64
		want                               string
	}{
		{name: "counted failure", job: "runme", want: model.CIStateFail},
		{name: "wrong App", job: "runme", app: ciCodeQLAppID, want: model.CIStateUnread},
		{name: "mapped wrong App", job: "old", mapped: "runme", app: ciCodeQLAppID, want: model.CIStateUnread},
		{name: "excluded workflow", job: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "mapped excluded workflow", job: "old", mapped: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "excluded event", job: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "mapped excluded event", job: "old", mapped: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "whole-suite ci", job: "ci"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			other := bridgeRun(2, "other", cievidence.RunCompleted, "success", cichecks.GitHubActionsAppID)
			f := &bridgeRecord{}
			f.Set(bridgeHead(true, other), nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiEvidence: f})
			ranName := cmp.Or(row.mapped, row.job)
			workflows, mapping := map[string]string{}, map[string][]string{}
			if row.workflow != "" {
				workflows[ranName] = apitest.CiWorkflowPath
			}
			if row.mapped != "" {
				mapping[row.job] = []string{row.mapped}
			}
			apitest.StoreCIChecksMapWith(t, database, repo, apitest.CiMapCommit, nil, nil, mapping, workflows)
			issue := testserver.IssueInRepository(t, handler, "CILATE", repo, "A later run of the name at a fallback head")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="`+row.job+`"`)+
					apitest.CiCheckBlock("ordinary", `negative_control="Make the other fail." ci_check="other"`))
			if response := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil)); response.Code != http.StatusCreated {
				t.Fatalf("record against the verified absence: %d %s", response.Code, response.Body.String())
			}
			conclusion := cievidence.Conclusion("success")
			if row.want == model.CIStateFail {
				conclusion = "failure"
			}
			const laterSuite = 300
			later := bridgeRun(3, ranName, cievidence.RunCompleted, conclusion, cmp.Or(row.app, cichecks.GitHubActionsAppID))
			head := bridgeHead(true, other, later)
			if row.app == 0 {
				head.Runs[1].CheckSuiteID = laterSuite
				head.Suites = append(head.Suites, bridgeSuite(laterSuite, cmp.Or(row.workflow, apitest.CiWorkflowPath), cmp.Or(row.event, "pull_request")))
			}
			f.Set(head, nil)

			answer := apitest.ReadResults(t, handler, issue.Key)
			check := apitest.CheckOf(t, answer, "fixture")
			switch row.want {
			case model.CIStateFail:
				if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:3" || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("the later failure lost to the agent's result: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			case model.CIStateUnread:
				if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Result != "" || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("a run that proves nothing under the name left the absence verified: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			default:
				if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the whole-suite run displaced the verified fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
				settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: f, Dispatch: deps.DispatchChecks})
				computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
				if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0])) != model.PassStandsYes {
					t.Errorf("whole-suite fallback at settlement: %+v (%v)", computed, err)
				}
				gate, err := apidelivery.NewGateReader((*api.ServerDepsForTest(served)), nil).ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70)
				if err != nil || !gate.Read || len(gate.Failing) != 0 {
					t.Errorf("whole-suite fallback at real gate: %+v (%v)", gate, err)
				}
			}
			ordinary := apitest.CheckOf(t, answer, "ordinary")
			if ordinary.CI == nil || ordinary.CI.State != model.CIStatePass || ordinary.PassStands.Answer != model.PassStandsYes {
				t.Errorf("the other job did not keep its pass: CI=%+v standing=%+v", ordinary.CI, ordinary.PassStands)
			}
		})
	}
}
