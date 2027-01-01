//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readBridgeGateChecks(t *testing.T, served *api.ServerForTest, repo string, pr mergewindow.PullRequest) (checkkit.IssueCheckResultsForTest, error) {
	t.Helper()
	var body checkkit.IssueCheckResultsForTest
	var readErr error
	called := false
	view := mergebot.View{Bot: &mergebot.Bot{
		Modes: mergebot.Modes{repo: mergebot.ModePrint},
		Results: func(ctx context.Context, issue, head, _, _ string, _ int) (mergebot.IssueResults, error) {
			called = true
			body, _, readErr = api.ServerReadIssueChecksForTest(served, ctx, issue, head, false, apidelivery.NewCIGateForTest(repo, pr.Number), nil)
			return mergebot.IssueResults{Read: true}, readErr
		},
	}}
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", RequiredChecks: []string{mergebot.CIOKCheck}}
	if got := view.WouldTake(t.Context(), snapshot, pr); !called {
		t.Fatalf("merge window did not read the issue checks: would take=%+v", got)
	}
	return body, readErr
}

func legacyBridgeRun(sha string, held ...map[string]any) apitest.GitHubRoute {
	return apitest.GitHubRoute{
		Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			runs := []map[string]any{}
			if r.PathValue("sha") == sha {
				runs = append(runs, held...)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": runs, "total_count": len(runs)})
		},
	}
}

// An agent's result for a check that names a CI job is taken at a pull request head of the issue
// whatever the listener's record of that head holds, and it counts only once the listener settles
// a record in which the job did not run.
func TestAResultCountsOnlyAfterTheListenerSettlesAnAbsentJob(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &apitest.ListenerBridgeFixture{Commit: apitest.HeadCommit}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(apitest.HeadCommit, apitest.WithFields(apitest.CompletedRun(2, "other", "failure"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
		})))
	options.CiRecords = f
	options.StagedCI = true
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
	run := func(name, status, conclusion, app string) cirecord.Check {
		check := cirecord.Check{Name: name, Status: status, Conclusion: conclusion, AppID: app,
			StartedAt: apitest.CiRunStartedAt, ObservedAt: apitest.CiRunCompletedAt, CheckRunID: 3}
		if name == "other" {
			check.CheckRunID = 2
		}
		if status == checkkit.CiRunCompletedForTest {
			check.CompletedAt = apitest.CiRunCompletedAt
		}
		if app == contracts.GithubActionsAppID {
			check.SuiteID = "100"
		}
		return check
	}
	record := func(check *cirecord.Check, settled bool) cirecord.State {
		state := cirecord.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: apitest.HeadCommit, RunsWhole: true,
			Checks:     map[string]cirecord.Check{"other": run("other", "completed", "failure", contracts.GithubActionsAppID)},
			SuiteFacts: apitest.BridgeSuiteFacts()}
		if check != nil {
			state.Checks[check.Name] = *check
		}
		if settled {
			state.SettledHash = state.Hash()
		}
		return state
	}
	var (
		waiting = run("runme", "queued", "", contracts.GithubActionsAppID)
		failed  = run("runme", "completed", "failure", contracts.GithubActionsAppID)
		skipped = run("runme", "completed", "skipped", contracts.GithubActionsAppID)
		neutral = run("runme", "completed", "neutral", contracts.GithubActionsAppID)
		foreign = run("runme", "completed", "success", "42")
		unknown = run("runme", "completed", "success", "")
	)
	rawKeys := record(nil, true)
	rawKeys.HeadRecords = []cirecord.State{record(nil, true), record(nil, false)}
	taken := []struct {
		name  string
		state cirecord.State
		held  bool
		err   error
	}{
		{"no record", cirecord.State{}, false, nil},
		{"read failure", cirecord.State{}, false, errors.New("listener read interrupted")},
		{"overflow", cirecord.State{}, false, &cirecord.OverflowError{}},
		{"not settled", record(nil, false), true, nil},
		{"another raw key not settled", rawKeys, true, nil},
		{"pending", record(&waiting, false), true, nil},
		{"wrong app", record(&foreign, true), true, nil},
		{"unknown app", record(&unknown, true), true, nil},
	}
	for _, tc := range taken {
		f.Set(tc.state, tc.held, tc.err)
		if response := post(); response.Code != http.StatusCreated {
			t.Errorf("%s: %d %s; want the result taken at the pull request head", tc.name, response.Code, response.Body.String())
		}
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
		if check.PassStands.Answer == model.PassStandsYes {
			t.Errorf("%s: the result counts beside a record that shows no absent job: %+v", tc.name, check.PassStands)
		}
		if tc.name == "another raw key not settled" {
			var detail strings.Builder
			if check.CI != nil {
				detail.WriteString(check.CI.Detail)
			}
			for _, result := range check.Results {
				detail.WriteString(result.NotCounted)
			}
			if !strings.Contains(detail.String(), "verified settlement") {
				t.Errorf("an unsettled raw key left the result uncounted for %q, want its settlement to be unverified", detail.String())
			}
		}
	}
	f.Set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the verified absent job refused the tester: %d", response.Code)
	}
	if response := postNamed("ci-failed"); response.Code != http.StatusCreated {
		t.Errorf("an agent's result beside the job's failed run at H is kept: %d %s", response.Code, response.Body.String())
	}
	resultsAtHead := apitest.ReadResults(t, handler, issue.Key)
	if check := apitest.CheckOf(t, resultsAtHead, "fixture"); check.PassStands.Answer != model.PassStandsYes || len(check.Results) != len(taken)+1 ||
		slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
			return result.CommitSHA != apitest.HeadCommit || result.Role != "tester"
		}) {
		t.Errorf("the absent job must count each of the tester's passes at %s: standing=%+v results=%+v",
			apitest.HeadCommit, check.PassStands, check.Results)
	}
	if check := apitest.CheckOf(t, resultsAtHead, "ci-failed"); check.CI == nil || check.CI.State != "fail" ||
		check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the other check must keep its CI failure at H: ci=%+v standing=%+v", check.CI, check.PassStands)
	}
	f.Set(record(&skipped, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("the settled skipped-only job refused the tester: %d", response.Code)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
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
	withStatus := func(check *cirecord.Check, settled bool) cirecord.State {
		state := record(check, false)
		state.Statuses = map[string]cirecord.Status{"runme": {Context: "runme", State: "failure", CreatedAt: apitest.CiRunCompletedAt}}
		if settled {
			state.SettledHash = state.Hash()
		}
		return state
	}
	f.Set(withStatus(&waiting, false), true, nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-named status hid the running check in the listener record: %s", got)
	}
	f.Set(withStatus(&skipped, true), true, nil)
	if _, _, got := read(); got != model.PassStandsYes {
		t.Errorf("a failed commit status without the job displaced the tester's pass: %s", got)
	}
	f.Set(record(&skipped, true), true, nil)
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
	if _, err := database.Pool.Exec(t.Context(), `update document_blocks set text_sha256 = repeat('a', 64)
		where artifact_id = $1::uuid and block_id='fixture'`, check.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if a, b, c := read(); a != model.PassStandsYes || b != model.PassStandsYes || c != model.PassStandsYes {
		t.Errorf("a new digest at the unchanged check version must retain the absence result: %s, %s, %s", a, b, c)
	}
	for _, tc := range []struct {
		name  string
		state cirecord.State
		held  bool
		err   error
	}{
		{"no record", cirecord.State{}, false, nil},
		{"read failure", cirecord.State{}, false, errors.New("listener read interrupted")},
		{"overflow", cirecord.State{}, false, &cirecord.OverflowError{}},
		{"not settled", record(nil, false), true, nil},
		{"unsettled success", record(new(run("runme", "completed", "success", contracts.GithubActionsAppID)), false), true, nil},
		{"foreign app", record(&foreign, true), true, nil},
		{"missing app", record(&unknown, true), true, nil},
	} {
		f.Set(tc.state, tc.held, tc.err)
		a, b, c := read()
		if a == "yes" || b == "yes" || c == "yes" {
			t.Errorf("%s: results=%s settler=%s gate=%s; agent result must not count", tc.name, a, b, c)
		}
	}
	f.Set(record(nil, true), true, nil)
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
	f.Set(record(&failed, true), true, nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-head failed check in the listener record must beat the tester's pass: %s", got)
	}
	f.Set(record(&waiting, false), true, nil)
	if _, _, got := read(); got == model.PassStandsYes {
		t.Errorf("a same-head running check in the listener record must not count the tester's pass: %s", got)
	}
	f.Set(withStatus(&failed, true), true, nil)
	if _, _, got := read(); got != model.PassStandsNo {
		t.Errorf("a same-named status hid the failed check in the listener record: %s", got)
	}
	// R11a: an authorized agent's result beside a recorded run of the job is kept, and the run
	// keeps its authority over the check there until the cut.
	for _, tc := range []struct {
		name  string
		state cirecord.State
	}{
		{"failed", record(&failed, true)},
		{"neutral", record(&neutral, true)},
	} {
		f.Set(tc.state, true, nil)
		if response := post(); response.Code != http.StatusCreated {
			t.Errorf("%s: an agent's result beside a recorded run of the job: %d %s; want it kept", tc.name, response.Code, response.Body.String())
		}
		if a, b, c := read(); a != model.PassStandsNo || b != model.PassStandsNo || c != model.PassStandsNo {
			t.Errorf("%s: results=%s settler=%s gate=%s; the job's run must decide the check, not the kept pass", tc.name, a, b, c)
		}
	}
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
	f.Set(record(nil, true), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("an agent's result at an absent former head, beside the run that superseded the earlier fallback, is kept: %d %s",
			response.Code, response.Body.String())
	}
	named, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("an absent former head must not recover a superseded verdict: %+v, err=%v", named, err)
	}
	f.Set(cirecord.State{}, false, nil)
	named, _, err = api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, nil, nil)
	if err != nil || len(named.Checks) != 2 || named.Checks[0].CI == nil || named.Checks[0].CI.State != model.CIStateUnread || named.Checks[0].PassStands.Answer == model.PassStandsYes {
		t.Errorf("expiry must not recover a verdict or revive the old fallback: %+v, err=%v", named, err)
	}
}

func TestVerifiedCIAbsenceRecordsWithoutARolloutSetting(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &apitest.ListenerBridgeFixture{}
	state := cirecord.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: apitest.HeadCommit, RunsWhole: true}
	state.SettledHash = state.Hash()
	f.Set(state, true, nil)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
	issue := testserver.IssueInRepository(t, handler, "CIREADY", repo, "Record a result once the listener verifies job absence")
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	testserver.HoldRole(t, handler, issue.Key, "tester", "ses-tester")
	response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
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
			response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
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
	f := &apitest.ListenerBridgeFixture{BeforeRead: func(ctx context.Context) {
		first.Do(func() {
			entered <- true
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}
	state := cirecord.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: apitest.HeadCommit, RunsWhole: true}
	state.SettledHash = state.Hash()
	f.Set(state, true, nil)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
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
		testwait.Receive(t, "the original resolution to reach the listener", entered)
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

func TestASettledCIRunSupersedesTheFallbackPastListenerEviction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ source, conclusion, live, evicted, role string }{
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
			f := &apitest.ListenerBridgeFixture{}
			absent := settledBridgeFixture("")
			f.Set(absent, true, nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIEVICT", repo, "Keep CI authority after an old head leaves the bucket")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			post := func() *httptest.ResponseRecorder {
				return testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": row.role}))
			}
			if response := post(); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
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
				body, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, nil, nil)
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
				first := settledBridgeFixture(row.conclusion)
				f.Set(first, true, nil)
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
					if response.Code != http.StatusOK {
						t.Fatalf("a dry run beside a live Actions failure says the result is taken (R11a): %d %s", response.Code, response.Body.String())
					}
				}
				if got != row.live {
					t.Fatalf("before eviction, %s showed %q, want %q", row.source, got, row.live)
				}
				if row.source == "rerun" {
					conclusion, want := "failure", model.PassStandsNo
					if row.conclusion == "failure" {
						conclusion, want = "success", model.PassStandsYes
					}
					state := settledBridgeFixture(conclusion)
					run := state.Checks["runme"]
					run.CheckRunID++
					state.Checks["runme"] = run
					state.SettledHash = state.Hash()
					f.Set(state, true, nil)
					if got := settlerAt(); got != want {
						t.Fatalf("the %s rerun before eviction reads %q, want %q", conclusion, got, want)
					}
					f.Set(first, true, nil)
					stale := settlerAt()
					if response := post(); response.Code != http.StatusCreated {
						t.Fatalf("an agent's result beside the stale record's run of the job is kept: %d %s", response.Code, response.Body.String())
					}
					if kept := settlerAt(); kept != stale {
						t.Fatalf("the kept result changed the settled state beside the job's run: %q then %q", stale, kept)
					}
				}
			}
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
			f.Set(cirecord.State{}, false, nil)
			if named, settled := namedAt(), settlerAt(); named != row.evicted || settled != row.evicted {
				t.Errorf("after eviction: named=%q settled=%q, want %q", named, settled, row.evicted)
			}
			if row.conclusion != "" && row.source != "dry_run" {
				f.Set(absent, true, nil)
				named, settled := namedAt(), settlerAt()
				if response := post(); response.Code != http.StatusCreated {
					t.Errorf("an agent's result beside the earlier CI run is kept: %d %s", response.Code, response.Body.String())
				}
				if keptNamed, keptSettled := namedAt(), settlerAt(); keptNamed != named || keptSettled != settled {
					t.Errorf("a new sparse settlement let the kept result replace the earlier CI run: named %q then %q, settled %q then %q",
						named, keptNamed, settled, keptSettled)
				}
			}
		})
	}
}

func TestBranchOnlyEditPreservesFallbackAndItsCISupersession(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const attrs = `negative_control="Make the fixture fail." ci_check="runme"`
	f := &apitest.ListenerBridgeFixture{}
	absent := settledBridgeFixture("")
	f.Set(absent, true, nil)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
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
		return testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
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
	f.Set(settledBridgeFixture("failure"), true, nil)
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
	if _, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var outcome int16
	var run int64
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`,
		result.ID).Scan(&outcome, &run); err != nil || outcome != int16(checkkit.CiSupersededFailureForTest) || run != 23 {
		t.Errorf("the settler did not preserve the newer CI result across the branch edit: outcome=%d run=%d err=%v", outcome, run, err)
	}
	f.Set(absent, true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("an agent's result beside the older wording-equivalent CI marker is kept: %d %s", response.Code, response.Body.String())
	}
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`,
		result.ID).Scan(&outcome, &run); err != nil || outcome != int16(checkkit.CiSupersededFailureForTest) || run != 23 {
		t.Errorf("a result kept beside the CI marker changed the earlier result's supersession: outcome=%d run=%d err=%v", outcome, run, err)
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
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIFRESH", repo, "Fresh CI authority includes unseen historical versions")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, repo, 70, partRef); err != nil {
				t.Fatal(err)
			}
			owner := "/api/v1/issues/" + issue.Key
			apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("fixture", attrs))
			response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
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
						if _, err := database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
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
					// The words went back since, and the index holds the newest version.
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
				f.BeforeRead = insert
			} else {
				insert(t.Context())
				f.BeforeRead = func(context.Context) {}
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
			f.BeforeRead = func(context.Context) {}
			response = testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Errorf("a fresh agent result beside the historical CI marker is kept: %d %s", response.Code, response.Body.String())
			}
			if row.changed {
				return
			}
			if kept := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture"); kept.CI == nil ||
				kept.CI.State != model.CIStateUnread || kept.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("the kept result replaced the run of the equivalent historical marker: CI=%+v standing=%+v", kept.CI, kept.PassStands)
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
	owner, name, _ := strings.Cut(repo, "/")
	f := &apitest.ListenerBridgeFixture{Repository: repo}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(apitest.HeadCommit, apitest.CompletedRun(23, "ci", "success")))
	options.CiRecords = f
	options.StagedCI = true
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CIROLLUP", repo, "Record the check's own result when the whole-suite job ran")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="ci"`))
	testserver.HoldRole(t, handler, issue.Key, "tester", "ses-ci-rollup-tester")
	run := cirecord.Check{Name: "ci", CheckRunID: 23, Status: "completed", Conclusion: "success",
		AppID: contracts.GithubActionsAppID, SuiteID: "100", ObservedAt: apitest.CiRunCompletedAt}
	stateFor := func(run cirecord.Check) cirecord.State {
		return cirecord.State{Owner: owner, Repo: name, Number: "70", SHA: apitest.HeadCommit, RunsWhole: true,
			Checks: map[string]cirecord.Check{run.Name: run}, SuiteFacts: apitest.BridgeSuiteFacts()}
	}
	post := func() *httptest.ResponseRecorder {
		body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
			"actor": map[string]string{"kind": "session", "id": "ses-ci-rollup-tester"},
		})
		delete(body, "role")
		return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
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
	state := stateFor(run)
	state.SettledHash = state.Hash()
	f.Set(state, true, nil)
	success := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
	success.SuccessfulChecks = append(success.SuccessfulChecks, "ci")
	success.PassedChecks = append(success.PassedChecks, "ci")
	assertStanding(model.PassStandsNo, success)
	f.Set(stateFor(run), true, nil)
	if response := post(); response.Code != http.StatusCreated {
		t.Fatalf("record before listener settlement: %d %s; want the result taken", response.Code, response.Body.String())
	}
	if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture"); check.PassStands.Answer == model.PassStandsYes {
		t.Errorf("the result taken before the listener settled counts: standing=%+v", check.PassStands)
	}
	f.Set(state, true, nil)
	assertStanding(model.PassStandsYes, success)
	run.CheckRunID++
	run.Conclusion = "failure"
	state = stateFor(run)
	state.SettledHash = state.Hash()
	f.Set(state, true, nil)
	failed := gatePullRequest(issue.Key, apitest.HeadCommit, 70)
	failed.FailedChecks = []string{"ci"}
	assertStanding(model.PassStandsYes, failed)
}

func settledBridgeFixture(conclusion string) cirecord.State {
	state := cirecord.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: apitest.HeadCommit, RunsWhole: true}
	if conclusion != "" {
		state.Checks = map[string]cirecord.Check{"runme": {
			Name: "runme", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 23, Status: "completed", Conclusion: conclusion,
			StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt,
		}}
		state.SuiteFacts = apitest.BridgeSuiteFacts()
	}
	state.SettledHash = state.Hash()
	return state
}

func TestSkippedCIStillReadsSkippedBeforeAnyFallbackIsRecorded(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &apitest.ListenerBridgeFixture{}
	f.Set(settledBridgeFixture("skipped"), true, nil)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(apitest.HeadCommit, apitest.WithFields(apitest.CompletedRun(23, "runme", "skipped"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
		})))
	options.CiRecords = f
	options.StagedCI = true
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CISKIP", repo, "An ordinary check still has a skipped CI verdict")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
	if check.CI == nil || check.CI.Case != "skipped" {
		t.Errorf("result reader's CI: %+v; want skipped", check.CI)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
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
			listener := &apitest.ListenerBridgeFixture{}
			listener.Set(settledBridgeFixture(""), true, nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: listener, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIRO", repo, "Read-only access must not supersede a stored result")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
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
			listener.Set(settledBridgeFixture("failure"), true, nil)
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

			settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: listener, StagedCI: true})
			computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
			if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 1 || len((*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))) != 1 ||
				apidelivery.CheckStateAtCiCaseForTest(&(*apidelivery.HeadStatesStatesForTest(&apidelivery.CheckStatesComputedHeadsForTest(&computed)[0]))[0]) != apidelivery.CiCaseFailureForTest {
				t.Fatalf("trusted settler did not see the CI failure: %+v, err=%v", computed, err)
			}
			stored(int16(checkkit.CiSupersededFailureForTest), 23, true)
		})
	}
}

func TestSparseRetainedCIAtAMergedHeadReadsUnreadAfterEviction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, conclusion string
		mark             bool
	}{
		{"failure_sparse_only", "failure", false},
		{"success_sparse_only", "success", false},
		{"failure_with_marker", "failure", true},
		{"success_with_marker", "success", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIMERGE", repo, "Judge a final merged head after CI retention expires")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			if response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record at an absent job: %d %s", response.Code, response.Body.String())
			}
			if row.mark {
				f.Set(settledBridgeFixture(row.conclusion), true, nil)
				settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
				if _, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "merged", issue.Key)
			if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, apitest.HeadCommit, settledBridgeFixture("failure"), "settlement"); err != nil {
				t.Fatal(err)
			}
			if row.conclusion == "success" {
				rerun := settledBridgeFixture("success")
				run := rerun.Checks["runme"]
				run.CheckRunID++
				rerun.Checks["runme"] = run
				if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, apitest.HeadCommit, rerun, "settlement"); err != nil {
					t.Fatal(err)
				}
			}
			if _, held, err := delivery.MergedHeadCI(t.Context(), database.Pool, repo, apitest.HeadCommit); err != nil || !held {
				t.Fatalf("the fixture did not retain the final-head runs: held=%t err=%v", held, err)
			}
			f.Set(cirecord.State{}, false, nil)
			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
				t.Errorf("after expiry at the merged head: CI=%+v, standing=%+v; sparse %s history must prove no verdict", check.CI, check.PassStands, row.conclusion)
			}
		})
	}
}

func TestFallbackReadsEveryPullRequestSharingTheCommit(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	f := &apitest.ListenerBridgeFixture{}
	absent70 := settledBridgeFixture("")
	absent70.Checks = map[string]cirecord.Check{"other": {
		Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
		Status: "completed", Conclusion: "failure", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt,
	}}
	absent70.SuiteFacts = apitest.BridgeSuiteFacts()
	absent70.SettledHash = absent70.Hash()
	absent71 := settledBridgeFixture("")
	absent71.Number = "71"
	absent71.SettledHash = absent71.Hash()
	f.Set(absent70, true, nil)
	f.SetNumber("71", absent71)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		legacyBridgeRun(apitest.HeadCommit, apitest.WithFields(apitest.CompletedRun(2, "other", "failure"), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
		})))
	options.CiRecords = f
	options.StagedCI = true
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CISHARE", repo, "Read every pull request that held the commit")
	apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.WriteHeadOf(t, database, repo, 71, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.WriteHeadOf(t, database, repo, 71, issue.Key, apitest.PushOf(apitest.HeadCommit, apitest.NewHeadCommit, 1))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`)+
			apitest.CiCheckBlock("ci-failed", `negative_control="Make the other fail." ci_check="other"`))
	if response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
		t.Fatalf("record with both pull requests verified absent: %d %s", response.Code, response.Body.String())
	}
	before := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, apitest.HeadCommit), "fixture")
	if before.CI != nil || before.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("both verified absent records did not count the fallback at H: CI=%+v standing=%+v", before.CI, before.PassStands)
	}
	body, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
	if err != nil || len(body.Checks) != 2 || body.Checks[0].PassStands.Answer != model.PassStandsYes {
		t.Fatalf("gate did not count the verified absent fallback: %+v, err=%v", body.Checks, err)
	}
	settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
	computed, err := apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, head := range apidelivery.CheckStatesComputedHeadsForTest(&computed) {
		if apidelivery.HeadStatesHeadForTest(&head) == apitest.HeadCommit {
			found = true
			if (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0])) != model.PassStandsYes {
				t.Fatalf("settler did not count the verified absent fallback: %+v", (*apidelivery.HeadStatesStatesForTest(&head))[0])
			}
		}
	}
	if !found {
		t.Fatal("settler did not judge the shared commit H")
	}
	failed71 := settledBridgeFixture("failure")
	failed71.Number = "71"
	failed71.SettledHash = failed71.Hash()
	f.SetNumber("71", failed71)
	check := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, apitest.HeadCommit), "fixture")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("results read ignored former-head pull request #71's failure: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
	if err != nil || len(gate.Checks) != 2 || gate.Checks[0].CI == nil || gate.Checks[0].CI.State != model.CIStateFail || gate.Checks[0].PassStands.Answer != model.PassStandsNo {
		t.Errorf("gate ignored former-head pull request #71's failure: %+v, err=%v", gate.Checks, err)
	}
	computed, err = apidelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, head := range apidelivery.CheckStatesComputedHeadsForTest(&computed) {
		if apidelivery.HeadStatesHeadForTest(&head) == apitest.HeadCommit {
			found = true
			if (*apidelivery.CheckStateAtStateForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0])) != model.PassStandsNo || apidelivery.CheckStateAtCiCaseForTest(&(*apidelivery.HeadStatesStatesForTest(&head))[0]) != apidelivery.CiCaseFailureForTest {
				t.Errorf("settler ignored former-head pull request #71's failure: %+v", (*apidelivery.HeadStatesStatesForTest(&head))[0])
			}
		}
	}
	if !found {
		t.Fatal("settler did not judge the shared commit H")
	}
	ambiguous := settledBridgeFixture("success")
	first := ambiguous.Checks["runme"]
	first.CheckRunID, first.SuiteID, first.Conclusion = 31, "200", "failure"
	second := first
	second.CheckRunID, second.Conclusion = 32, "success"
	ambiguous.Checks = nil
	ambiguous.Runs = map[string][]cirecord.Check{"runme": {first, second}}
	ambiguous.SuiteFacts = map[string]cirecord.SuiteFacts{"200": {
		Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "200",
		Attempts: []cirecord.Attempt{{Number: 2, StartedAt: apitest.CiSuiteStartedAt}},
	}}
	ambiguous.SettledHash = ambiguous.Hash()
	missingSuite := settledBridgeFixture("success")
	missingSuite.Number = "71"
	run := missingSuite.Checks["runme"]
	run.SuiteID = "300"
	missingSuite.Checks["runme"] = run
	missingSuite.SuiteFacts = nil
	missingSuite.SettledHash = missingSuite.Hash()
	unsettledMissingSuite := missingSuite
	unsettledMissingSuite.SettledHash = ""
	for _, row := range []struct {
		name, fact string
		err        error
		current    cirecord.State
		former     cirecord.State
		missing    []any
		ambiguous  bool
	}{
		{name: "overflow", fact: "record overflowed", err: &cirecord.OverflowError{}},
		{name: "missing", fact: "no record"},
		{name: "unsettled", fact: "settlement not verified"},
		{name: "current ambiguity and former overflow", fact: "record overflowed", current: ambiguous, err: &cirecord.OverflowError{}},
		{name: "former-only attempts unrecorded", fact: "earlier attempts not recorded", former: ambiguous, ambiguous: true},
		{name: "former-only suite facts missing", fact: "suite facts missing", former: missingSuite, missing: []any{float64(300)}},
		{name: "former-only suite facts missing and unsettled", fact: "settlement not verified", former: unsettledMissingSuite, missing: []any{float64(300)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.Mu.Lock()
			f.State = absent70
			if row.current.SHA != "" {
				f.State = row.current
			}
			f.GapNumber, f.Gap = "71", row.err
			switch {
			case row.name == "unsettled":
				f.GapNumber = ""
				unsettled := absent71
				unsettled.SettledHash = ""
				f.ByNumber["71"] = unsettled
			case row.former.SHA != "":
				f.GapNumber = ""
				f.ByNumber["71"] = row.former
			}
			f.Mu.Unlock()
			logs := &logtest.Buffer{}
			gateDeps := (*api.ServerDepsForTest(served))
			gateDeps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			got, err := apidelivery.NewGateReader(gateDeps, nil).ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70)
			if err != nil || !got.Read || !slices.Contains(got.Failing, "fixture") ||
				slices.Contains(got.RecordUndecided, "fixture") == row.ambiguous {
				t.Fatalf("former-only %s gap: %+v (%v); want read, failing fixture and record_undecided=%t", row.name, got, err, !row.ambiguous)
			}
			var diagnostics []map[string]any
			for _, logged := range logtest.JSONLines(t, logs.String()) {
				if logged["msg"] == "dispatch: merge gate: the listener's CI record cannot decide a check" && logged["check_run"] == "runme" {
					diagnostics = append(diagnostics, logged)
				}
			}
			if len(diagnostics) != 1 {
				t.Fatalf("former-only gap diagnostic must occur once: %v", diagnostics)
			}
			line := diagnostics[0]
			pulls, _ := line["pull_requests"].([]any)
			missing, _ := line["missing_suites"].([]any)
			if line["level"] != "INFO" || line["head"] != apitest.HeadCommit || line["repo"] != repo || line["fact"] != row.fact ||
				!slices.Equal(pulls, []any{float64(70), float64(71)}) || !slices.Equal(missing, row.missing) {
				t.Errorf("former-only gap diagnostic has the wrong final provenance: %v; want PRs [70,71], fact %q, missing %v", line, row.fact, row.missing)
			}
		})
	}
	f.Mu.Lock()
	f.GapNumber, f.Gap = "", nil
	f.State = absent70
	f.Mu.Unlock()
	f.Mu.Lock()
	f.ErrNumber = "71"
	f.Mu.Unlock()
	check = apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, apitest.HeadCommit), "ci-failed")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("a former pull request's read error discarded the ordinary current-head decision: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	gate, err = readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
	if err != nil || len(gate.Checks) != 2 || gate.Checks[1].CI == nil || gate.Checks[1].CI.State != model.CIStateFail ||
		gate.Checks[1].PassStands.Answer != model.PassStandsNo {
		t.Errorf("a former pull request's read error discarded the ordinary gate decision: %+v, err=%v", gate.Checks, err)
	}
	if err != nil || len(gate.Checks) != 2 || gate.Checks[0].CI == nil || gate.Checks[0].CI.State != model.CIStateUnread ||
		gate.Checks[0].CI.Case != checkkit.CiCaseReadFailedForTest || gate.Checks[0].PassStands.Answer != model.PassStandsUnknown {
		t.Errorf("a former pull request's read error did not fail the fallback read: %+v, err=%v", gate.Checks, err)
	}
}

func TestLegacyListedRunSupersedesAnAbsentJobResult(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, row := range []struct {
		name, job, mapped, app, workflow, event string
		want                                    string
	}{
		{name: "counted failure", job: "runme", want: model.CIStateFail},
		{name: "wrong App", job: "runme", app: "57789", want: model.CIStateUnread},
		{name: "mapped wrong App", job: "old", mapped: "runme", app: "57789", want: model.CIStateUnread},
		{name: "excluded workflow", job: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "mapped excluded workflow", job: "old", mapped: "runme", workflow: ".github/workflows/other.yaml", want: model.CIStateUnread},
		{name: "excluded event", job: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "mapped excluded event", job: "old", mapped: "runme", event: "workflow_dispatch", want: model.CIStateUnread},
		{name: "whole-suite ci", job: "ci"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := &apitest.ListenerBridgeFixture{}
			record := settledBridgeFixture("")
			record.Checks = map[string]cirecord.Check{"other": {
				Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
				Status: "completed", Conclusion: "success", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt,
			}}
			record.SuiteFacts = apitest.BridgeSuiteFacts()
			facts := record.SuiteFacts["100"]
			if row.workflow != "" {
				facts.Path = row.workflow
			}
			if row.event != "" {
				facts.Event = row.event
			}
			record.SuiteFacts["100"] = facts
			record.SettledHash = record.Hash()
			f.Set(record, true, nil)
			run := func(id int64, name, conclusion string) map[string]any {
				return apitest.WithFields(apitest.CompletedRun(id, name, conclusion), map[string]any{
					"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
				})
			}
			listedName := row.job
			if row.mapped != "" {
				listedName = row.mapped
			}
			conclusion := "success"
			if row.want == model.CIStateFail {
				conclusion = "failure"
			}
			listed := run(3, listedName, conclusion)
			if row.app != "" {
				listed["app"] = map[string]any{"id": 57789, "slug": ciCodeQLAppSlug}
			}
			options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				legacyBridgeRun(apitest.HeadCommit, run(2, "other", "success"), listed))
			options.CiRecords, options.StagedCI = f, true
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
			workflows := map[string]string{}
			if row.workflow != "" {
				workflows[listedName] = apitest.CiWorkflowPath
			}
			mapping := map[string][]string{}
			if row.mapped != "" {
				mapping[row.job] = []string{row.mapped}
			}
			apitest.StoreCIChecksMapWith(t, database, repo, apitest.CiMapCommit, nil, nil, mapping, workflows)
			issue := testserver.IssueInRepository(t, handler, "CILIST", repo, "Preserve the listed evidence at a fallback head")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="`+row.job+`"`)+
					apitest.CiCheckBlock("ordinary", `negative_control="Make the other fail." ci_check="other"`))
			if response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record against the verified listener absence: %d %s", response.Code, response.Body.String())
			}
			apitest.ReadResults(t, handler, issue.Key)
			before := len(github.Requests())
			answer := apitest.ReadResults(t, handler, issue.Key)
			check := apitest.CheckOf(t, answer, "fixture")
			switch row.want {
			case model.CIStateFail:
				if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:3" || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("the already-listed failure lost to the stale absent record: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			case model.CIStateUnread:
				if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Result != "" || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("the listing's absence veto lost to the stale bucket: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
			default:
				if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the whole-suite listing displaced the verified fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
				}
				settler := *apidelivery.NewCheckStatesSettlerForTest2(apidelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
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
			if row.event == "" && (ordinary.CI == nil || ordinary.CI.State != model.CIStatePass || ordinary.PassStands.Answer != model.PassStandsYes) {
				t.Errorf("the other listed job did not keep its pass: CI=%+v standing=%+v", ordinary.CI, ordinary.PassStands)
			}
			listings := 0
			for _, request := range github.Requests()[before:] {
				if request.Method == http.MethodGet && strings.HasSuffix(request.Path, "/commits/"+apitest.HeadCommit+"/check-runs") {
					listings++
				}
			}
			if listings != 1 {
				t.Errorf("both checks listed their shared head %d times, want one", listings)
			}
			if asked := apitest.CiReadWholeSHA(t, database, repo, 70); asked != "" {
				t.Errorf("a run in an already-known suite asked for a whole read of %s", asked)
			}
		})
	}
}

func TestAnEarlierBuildsVerifiedSettlementStandsBesideAHiddenRun(t *testing.T) {
	t.Parallel()
	const record = `{
		"owner":"acme","repo":"widgets","number":"70","sha":"0123456789abcdef0123456789abcdef01234567","runs_whole":true,"webhook":true,
		"checks":{"test":{"name":"test","check_run_id":102,"app_id":"15368","suite_id":"502","status":"completed","conclusion":"success","started_at":"2026-12-18T22:00:00Z"}},
		"runs":{"test":[{"name":"test","check_run_id":101,"app_id":"15368","suite_id":"501","status":"completed","conclusion":"failure","started_at":"2026-12-18T21:00:00Z"}]},
		"suites":{"501":{"id":"501","app_id":"15368","status":"completed","conclusion":"failure"},"502":{"id":"502","app_id":"15368","status":"completed","conclusion":"success"}},
		"generation":3,"settled_emitted":true,"settled_hash":"a677e1c5d245c118c7f2838c0c682792d5088f4e1700933ce8d8863c3dd75d1f"
	}`
	read := func() cirecord.State {
		var state cirecord.State
		if err := json.Unmarshal([]byte(record), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	state := read()
	if state.Hash() == state.SettledHash {
		t.Fatal("the record hashes as the earlier build hashed it, so its standing does not depend on the earlier snapshot")
	}
	if !checkkit.VerifiedCIRecordForTest(&state) {
		t.Error("the settlement that the earlier build verified lost its standing")
	}
	for name, edit := range map[string]func(*cirecord.State){
		"a changed result": func(st *cirecord.State) {
			run := st.Checks["test"]
			run.Conclusion = "failure"
			st.Checks["test"] = run
		},
		"an incomplete run list": func(st *cirecord.State) { st.RunsWhole = false },
		"an overflowed record":   func(st *cirecord.State) { st.Overflowed = true },
	} {
		state := read()
		edit(&state)
		if checkkit.VerifiedCIRecordForTest(&state) {
			t.Errorf("%s kept the earlier verification", name)
		}
	}
}

// An agent's result taken beside a failed run of the check's CI job is stored with that run, so it
// never decides the check after the listener loses the run and settles again without it, whether
// or not the settler marked the result before the loss.
func TestAResultKeptBesideARunNeverDecidesAfterTheListenerLosesTheRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle bool
	}{{"settled before the loss", true}, {"lost before the settler ran", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture("failure"), true, nil)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIKEPT", repo, "Keep the run's authority")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			settler := *apiMoveDelivery.NewCheckStatesSettlerForTest2(apiMoveDelivery.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
			named := func() (string, string) {
				t.Helper()
				body, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, nil, nil)
				if err != nil || len(body.Checks) != 1 {
					t.Fatalf("named read: %+v %v", body, err)
				}
				ci := ""
				if body.Checks[0].CI != nil {
					ci = body.Checks[0].CI.State
				}
				return body.Checks[0].PassStands.Answer, ci
			}
			response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record beside the failed run: %d %s", response.Code, response.Body.String())
			}
			if answer, ci := named(); answer != model.PassStandsNo {
				t.Fatalf("beside the failed run the check reads %s (CI %s), want no", answer, ci)
			}
			var marked int16
			var run int64
			if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where check_issue_key = $1`,
				issue.Key).Scan(&marked, &run); err != nil || marked != int16(checkkit.CiSupersededFailureForTest) || run != 23 {
				t.Errorf("the result is stored with outcome=%d run=%d (err=%v), want the job's failed run 23", marked, run, err)
			}
			if row.settle {
				if _, err := apiMoveDelivery.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			f.Set(cirecord.State{}, false, nil)
			if answer, ci := named(); answer == model.PassStandsYes {
				t.Errorf("after the listener lost the run: %s (CI %s)", answer, ci)
			}
			f.Set(settledBridgeFixture(""), true, nil)
			if answer, ci := named(); answer == model.PassStandsYes {
				t.Errorf("after a sparse settlement without the run the kept pass decides the check: %s (CI %s)", answer, ci)
			}
			if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture"); check.PassStands.Answer == model.PassStandsYes {
				t.Errorf("after a sparse settlement without the run the results read counts the kept pass: %+v", check.PassStands)
			}
		})
	}
}
