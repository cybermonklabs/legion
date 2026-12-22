package api

import (
	"archive/zip"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	testReportRoute   = "/api/v2/projects/ACME/test-reports"
	testReportHead    = "1111111111111111111111111111111111111111"
	testReportMerge   = "2222222222222222222222222222222222222222"
	testReportStaging = "automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
)

type testReportRunFixture struct {
	Commit     string
	RunID      int64
	RunAttempt int
	RunKind    string
	Branch     string

	manual, unreadable, expired          bool
	noEventArtifact                      bool
	checkout                             string
	mode, artifactName                   string
	artifactRun                          int64
	artifactAttempt                      int
	attemptRepository, headRepository    int64
	attemptOwnerID, headOwnerID          int64
	repositoryID, ownerID                int64
	repositoryUnreadable                 bool
	attemptRun, jobRun                   int64
	attemptNumber, jobAttempt            int
	checkRunID                           int64
	workflow, tokenWorkflow, checkRunURL string
	tokenWorkflowBranch                  string
	jobHead, jobName                     string
	duplicateJob                         bool
	jobsStatus                           int
}

type testReportRig struct {
	*brokerTokenRig
	db     *store.Store
	caller *brokerCaller
	github *testReportGitHub
	tokens uint64
}

func (rig *testReportRig) refreshDefaultRepositoryIDs(t *testing.T) {
	t.Helper()
	specresults.RefreshDefaultRepositoryIDs(t.Context(), rig.db.Pool, rig.deps.GitHub, rig.served.log(),
		store.GitHubAuthorityChange{EveryRepository: true})
}

func newTestReportRig(t *testing.T) *testReportRig {
	t.Helper()
	return newTestReportRigWithDefault(t, true)
}

func newTestReportRigWithDefault(t *testing.T, configure bool) *testReportRig {
	t.Helper()
	github := newTestReportGitHub(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, githubAPIBase: github.url,
	})
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "ACME", "name": "ACME"}); response.Code != http.StatusCreated {
		t.Fatalf("create ACME: %d %s", response.Code, response.Body.String())
	}
	if configure {
		setDefaultRepository(t, rig.handler, "ACME", "acme/widgets")
	}
	return &testReportRig{brokerTokenRig: rig, db: rig.database, caller: newBrokerCaller(t), github: github}
}

func TestADefaultRepositoryPinRequiresConfirmationToFollowNameReuse(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			rig := newTestReportRigWithDefault(t, false)
			seedExec(t, rig.db, "legacy default repository", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
			run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic"}
			response := rig.post(t, run, nil)
			if response.Code != http.StatusConflict || gateRefusalOf(response).Code != "DEFAULT_REPOSITORY_IDS_NOT_RECORDED" {
				t.Fatalf("unpinned intake = %d %s, want 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED", response.Code, response.Body.String())
			}
			configure := func(repo any) {
				t.Helper()
				switch method {
				case http.MethodPut:
					setDefaultRepository(t, rig.handler, "ACME", repo)
				case http.MethodPatch:
					patchedDefaultRepository(t, "configure the default repository", patchDefaultRepositoryV2(t, rig.handler, "ACME", repo))
				}
			}
			configure("acme/widgets")
			reused := run
			reused.repositoryID, reused.attemptRepository, reused.headRepository = 45, 45, 45
			rig.github.run.Store(&reused)
			rig.refreshDefaultRepositoryIDs(t)
			response = rig.post(t, reused, nil)
			if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "REPOSITORY_NOT_THE_PROJECTS" {
				t.Fatalf("intake after the background fill = %d %s, want 403 REPOSITORY_NOT_THE_PROJECTS", response.Code, response.Body.String())
			}
			if response := rig.post(t, run, nil); response.Code != http.StatusCreated {
				t.Fatalf("intake from the pinned repository = %d %s, want 201", response.Code, response.Body.String())
			}
			rig.github.run.Store(&reused)
			configure("acme/widgets")
			if response := rig.post(t, reused, nil); response.Code != http.StatusCreated {
				t.Fatalf("intake after an explicit confirmation = %d %s, want 201", response.Code, response.Body.String())
			}
			configure(nil)
			if response := rig.post(t, reused, nil); response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "REPOSITORY_NOT_THE_PROJECTS" {
				t.Fatalf("intake when the default is cleared = %d %s, want 403 REPOSITORY_NOT_THE_PROJECTS", response.Code, response.Body.String())
			}
		})
	}
}

func (rig *testReportRig) seedStaging(t *testing.T, run testReportRunFixture, numbers ...int) {
	t.Helper()
	rig.seedStagingIn(t, "acme/widgets", run, numbers...)
}

func (rig *testReportRig) seedStagingIn(t *testing.T, repo string, run testReportRunFixture, numbers ...int) {
	t.Helper()
	members := make([]map[string]any, len(numbers))
	for i, number := range numbers {
		members[i] = map[string]any{"number": number, "head": run.Commit}
	}
	const id = "019404f0-0000-7000-8000-000000000001"
	seedExec(t, rig.db, "staging", `insert into merge_bot_stagings (repo,id,group_id,base_sha,members,sha,commits)
		values ($5,$1,$1,$2,$3,$4,'[]')`, id, testReportMerge, members, run.Commit, repo)
	seedExec(t, rig.db, "staging run", `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at,run)
		values ($4,$1,1,$2,'first',now(),$3)`, id, run.Branch, run.RunID, repo)
}

func (rig *testReportRig) post(t *testing.T, run testReportRunFixture, tests []testReportTest) *httptest.ResponseRecorder {
	t.Helper()
	if tests == nil {
		tests = []testReportTest{}
	}
	return rig.postInput(t, run, testReportInput{Repository: "acme/widgets", Commit: run.Commit, RunID: run.RunID,
		RunAttempt: run.RunAttempt, RunKind: run.RunKind, Tests: tests})
}

func TestATestReportIsTakenOnlyFromItsVerifiedRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		edit   func(*testReportRunFixture, *testReportInput)
		status int
		code   string
	}{
		{"verified pull request head", func(_ *testReportRunFixture, input *testReportInput) { input.Repository = "ACME/Widgets" }, 201, ""},
		{"original CI job is not the reusable publisher", func(run *testReportRunFixture, _ *testReportInput) {
			run.tokenWorkflow = ".github/workflows/ci.yaml"
		}, 409, "CHECK_NOT_THIS_JOBS"},
		{"publisher workflow on a different branch", func(run *testReportRunFixture, _ *testReportInput) {
			run.tokenWorkflow, run.tokenWorkflowBranch = ".github/workflows/test-report.yaml", "topic"
		}, 409, "CHECK_NOT_THIS_JOBS"},
		{"same repository name with another repository id", func(run *testReportRunFixture, _ *testReportInput) { run.attemptRepository = 45 }, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"reused repository name in both GitHub answers", func(run *testReportRunFixture, _ *testReportInput) {
			run.repositoryID, run.attemptRepository, run.headRepository = 45, 45, 45
		}, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"same repository ID with another owner", func(run *testReportRunFixture, _ *testReportInput) {
			run.ownerID = 12
		}, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"attempt alone names a different owner", func(run *testReportRunFixture, _ *testReportInput) {
			run.attemptOwnerID = 12
		}, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"attempt head alone names a different owner", func(run *testReportRunFixture, _ *testReportInput) {
			run.headOwnerID = 12
		}, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"fork head", func(run *testReportRunFixture, _ *testReportInput) { run.headRepository = 46 }, 403, "REPOSITORY_NOT_THE_PROJECTS"},
		{"pull request merge commit", func(_ *testReportRunFixture, input *testReportInput) { input.Commit = testReportMerge }, 403, "COMMIT_NOT_THE_RUNS"},
		{"request names another attempt", func(_ *testReportRunFixture, input *testReportInput) { input.RunAttempt++ }, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"GitHub returns another run", func(run *testReportRunFixture, _ *testReportInput) { run.attemptRun = 79 }, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"GitHub returns another attempt", func(run *testReportRunFixture, _ *testReportInput) { run.attemptNumber = 4 }, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"job of another run", func(run *testReportRunFixture, _ *testReportInput) { run.jobRun = 79 }, 409, "CHECK_NOT_THIS_JOBS"},
		{"job of another attempt", func(run *testReportRunFixture, _ *testReportInput) { run.jobAttempt = 4 }, 409, "CHECK_NOT_THIS_JOBS"},
		{"job does not name the check run", func(run *testReportRunFixture, _ *testReportInput) {
			run.checkRunURL = "https://api.github.test/repos/acme/widgets/check-runs/98"
		}, 409, "CHECK_NOT_THIS_JOBS"},
		{"two jobs name the check run", func(run *testReportRunFixture, _ *testReportInput) { run.duplicateJob = true }, 409, "CHECK_NOT_THIS_JOBS"},
		{"the matched job names another head", func(run *testReportRunFixture, _ *testReportInput) { run.jobHead = testReportMerge }, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"the matched job and check run differ in name", func(run *testReportRunFixture, _ *testReportInput) { run.jobName = "not-report" }, 409, "CHECK_NOT_THIS_JOBS"},
		{"the attempt's job listing is unavailable", func(run *testReportRunFixture, _ *testReportInput) { run.jobsStatus = http.StatusServiceUnavailable }, 503, "CHECK_RUN_UNREADABLE"},
		{"GitHub does not show the attempt's jobs", func(run *testReportRunFixture, _ *testReportInput) { run.jobsStatus = http.StatusNotFound }, 403, "CHECK_RUN_NOT_SHOWN"},
		{"token uses another workflow", func(run *testReportRunFixture, _ *testReportInput) { run.tokenWorkflow = ".github/workflows/lint.yaml" }, 409, "CHECK_NOT_THIS_JOBS"},
		{"run uses another workflow", func(run *testReportRunFixture, _ *testReportInput) { run.workflow = ".github/workflows/lint.yaml" }, 409, "CHECK_NOT_THIS_JOBS"},
		{"ordinary agent credential", nil, 403, "RESULTS_SCOPE_REQUIRED"},
		{"missing credential", nil, 401, ""},
		{"expired results credential", func(run *testReportRunFixture, _ *testReportInput) { run.expired = true }, 401, "BROKER_TOKEN_NOT_ACTIVE"},
		{"push is not a group", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "group", "some-push", "group"
		}, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"staging prefix without a staging record", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "group", testReportStaging, "group"
		}, 403, "CHECK_RUN_NOT_THE_RUNS"},
		{"main push", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "main", "main", "main"
		}, 201, ""},
		{"manual main lacks its event artifact", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "main", "main", "main"
			run.manual, run.noEventArtifact = true, true
		}, 503, "CHECK_RUN_UNREADABLE"},
		{"manual main without the required checkout", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "main", "main", "main"
			run.manual, run.mode = true, "full"
		}, 403, "COMMIT_NOT_THE_RUNS"},
		{"manual main checkout", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "main", "main", "main"
			run.manual, run.checkout, input.Commit = true, testReportMerge, testReportMerge
			run.mode = "full"
		}, 201, ""},
		{"manual main rejects the run commit in place of its checkout", func(run *testReportRunFixture, input *testReportInput) {
			run.RunKind, run.Branch, input.RunKind = "main", "main", "main"
			run.manual, run.checkout = true, testReportMerge
			run.mode = "full"
		}, 403, "COMMIT_NOT_THE_RUNS"},
		{"GitHub unreadable", func(run *testReportRunFixture, _ *testReportInput) { run.unreadable = true }, 503, "CHECK_RUN_UNREADABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newTestReportRig(t)
			run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic"}
			input := testReportInput{Repository: "acme/widgets", Commit: run.Commit, RunID: run.RunID,
				RunAttempt: run.RunAttempt, RunKind: run.RunKind, Tests: []testReportTest{}}
			var response *httptest.ResponseRecorder
			switch row.name {
			case "ordinary agent credential":
				named := liveNamedToken(rig.caller.jkt)
				named.Projects = []string{"ACME"}
				rig.broker.Says("ordinary-agent", named)
				response = rig.serve(rig.caller.presenting(t, http.MethodPost, testReportRoute, "ordinary-agent", input))
			case "missing credential":
				response = rig.serve(brokerRequest(t, http.MethodPost, testReportRoute, input, "", ""))
			default:
				row.edit(&run, &input)
				response = rig.postInput(t, run, input)
			}
			if response.Code != row.status || (row.code != "" && gateRefusalOf(response).Code != row.code) {
				t.Fatalf("POST = %d %s, want %d %s", response.Code, response.Body.String(), row.status, row.code)
			}
			var count int
			if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from test_reports`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if row.status != http.StatusCreated {
				if count != 0 {
					t.Fatalf("a refused report stored %d rows", count)
				}
				return
			}
			var repository, commit string
			var repositoryID, ownerID int64
			if err := rig.db.Pool.QueryRow(t.Context(), `select repository, repository_id, repository_owner_id, commit_sha from test_reports`).
				Scan(&repository, &repositoryID, &ownerID, &commit); err != nil {
				t.Fatal(err)
			}
			if count != 1 || repository != "acme/widgets" || repositoryID != 44 || ownerID != 11 || commit != input.Commit {
				t.Fatalf("stored %d rows, last identity %s/%d owned by %d at %s; want one acme/widgets/44 owned by 11 at %s",
					count, repository, repositoryID, ownerID, commit, input.Commit)
			}
		})
	}
}

func TestATestReportRefusesUndeclaredMembersAndNormalizesTestIDs(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic"}
	for _, row := range []struct{ extra, tests string }{
		{`,"job":"spoof"`, `[]`},
		{"", `[{"test_id":"//pkg:test","outcome":"pass","checks":[],"job":"spoof"}]`},
		{"", `[{"test_id":"//pkg:test","outcome":"pass","checks":[{"issue":"ACME-1","block":"k1","revision":1,"job":"spoof"}]}]`},
		{"", `[{"test_id":"//pkg:test","outcome":"success","checks":[]}]`},
		{"", `[{"test_id":"//pkg:test","outcome":"pass","checks":[{"issue":"ACME-1","block":"k1","revision":0}]}]`},
		{"", `[{"test_id":"//pkg:test","outcome":"pass","checks":[]},{"test_id":"@@//pkg:test","outcome":"fail","checks":[]}]`},
		{"", `[{"test_id":"//pkg:test","outcome":"pass","checks":[{"issue":"ACME-1","block":"k1","revision":1},{"issue":"ACME-1","block":"k1","revision":1}]}]`},
	} {
		body := fmt.Sprintf(`{"repository":"acme/widgets","commit":%q,"run_id":78,"run_attempt":3,"run_kind":"pull_request","tests":%s%s}`, run.Commit, row.tests, row.extra)
		response := rig.postInput(t, run, json.RawMessage(body))
		if response.Code != 400 || gateRefusalOf(response).Code != "RESULT_INPUT" {
			t.Errorf("POST %s = %d %s, want 400 RESULT_INPUT", body, response.Code, response.Body.String())
		}
	}
	response := rig.post(t, run, []testReportTest{{TestID: "@@//pkg:test", Outcome: "pass", Checks: []testReportCheck{{Issue: "ACME-999", Block: "missing", Revision: 1}}}})
	if response.Code != http.StatusCreated {
		t.Fatalf("POST = %d %s", response.Code, response.Body.String())
	}
	receipt := decodeBody[testReportReceipt](t, response)
	if len(receipt.Refused) != 1 || receipt.Refused[0].TestID != "//pkg:test" {
		t.Fatalf("refused bindings = %+v, want one naming //pkg:test", receipt.Refused)
	}
}

func TestAManualReportReadsOnlyItsAttemptsEventFields(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, artifactName, mode string
		artifactRun              int64
		artifactAttempt, status  int
		code                     string
		requestedCommit          string
	}{
		{name: "earlier attempt alone", artifactName: "event-fields-1", artifactAttempt: 1, mode: "full", status: 503, code: "CHECK_RUN_UNREADABLE"},
		{name: "run-level artifact alone", artifactName: "event-fields", artifactAttempt: 1, mode: "full", status: 503, code: "CHECK_RUN_UNREADABLE"},
		{name: "artifact body names the earlier attempt", artifactAttempt: 1, mode: "full", status: 403, code: "COMMIT_NOT_THE_RUNS"},
		{name: "artifact body names another run", artifactRun: 77, mode: "full", status: 403, code: "COMMIT_NOT_THE_RUNS"},
		{name: "artifact requests another commit", requestedCommit: testReportHead, mode: "full", status: 403, code: "COMMIT_NOT_THE_RUNS"},
		{name: "artifact body names no accepted mode", mode: "unknown", status: 403, code: "COMMIT_NOT_THE_RUNS"},
		{name: "matching full artifact", mode: "full", status: 201},
		{name: "matching labels artifact", mode: "labels", status: 201},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newTestReportRig(t)
			requestedCommit := row.requestedCommit
			if requestedCommit == "" {
				requestedCommit = testReportMerge
			}
			run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 2, RunKind: "main", Branch: "main",
				manual: true, checkout: requestedCommit, mode: row.mode, artifactName: row.artifactName,
				artifactRun: row.artifactRun, artifactAttempt: row.artifactAttempt}
			response := rig.postInput(t, run, testReportInput{Repository: "acme/widgets", Commit: testReportMerge,
				RunID: 78, RunAttempt: 2, RunKind: "main", Tests: []testReportTest{}})
			if response.Code != row.status || (row.code != "" && gateRefusalOf(response).Code != row.code) {
				t.Fatalf("POST = %d %s, want %d %s", response.Code, response.Body.String(), row.status, row.code)
			}
			var count int
			var mode string
			if err := rig.db.Pool.QueryRow(t.Context(), `select count(*), coalesce(max(dispatch_mode), '') from test_reports`).Scan(&count, &mode); err != nil {
				t.Fatal(err)
			}
			if row.status != http.StatusCreated {
				if count != 0 {
					t.Fatalf("a refused report stored %d rows", count)
				}
			} else if count != 1 || mode != row.mode {
				t.Fatalf("stored %d reports with mode %q, want one with mode %q", count, mode, row.mode)
			}
		})
	}
}

func TestAGroupTestReportRequiresTheExactStagingBinding(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "group", Branch: testReportStaging}
	rig.seedStagingIn(t, "Acme/Widgets", run, 56, 57)
	for _, wrong := range []testReportRunFixture{
		{Commit: testReportMerge, RunID: 78, RunAttempt: 3, RunKind: "group", Branch: testReportStaging},
		{Commit: testReportHead, RunID: 79, RunAttempt: 3, RunKind: "group", Branch: testReportStaging},
		{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "group", Branch: testReportStaging + "-other"},
	} {
		response := rig.post(t, wrong, nil)
		if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "CHECK_RUN_NOT_THE_RUNS" {
			t.Errorf("POST %+v = %d %s, want 403 CHECK_RUN_NOT_THE_RUNS", wrong, response.Code, response.Body.String())
		}
	}
	if response := rig.post(t, run, nil); response.Code != http.StatusCreated {
		t.Fatalf("POST with the exact staging binding = %d %s, want 201", response.Code, response.Body.String())
	}
	var count int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from test_reports`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("stored %d reports, want the one with the exact binding", count)
	}
}

type testReportGitHub struct {
	url             string
	run             atomic.Pointer[testReportRunFixture]
	repositoryReads atomic.Int64
}

func (run testReportRunFixture) event() (event, ref, sha string) {
	switch {
	case run.RunKind == "pull_request":
		return "pull_request", "refs/pull/56/merge", testReportMerge
	case run.manual:
		return "workflow_dispatch", "refs/heads/" + run.Branch, run.Commit
	default:
		return "push", "refs/heads/" + run.Branch, run.Commit
	}
}

func (rig *testReportRig) postInput(t *testing.T, run testReportRunFixture, input any) *httptest.ResponseRecorder {
	t.Helper()
	rig.tokens++
	// Check-run IDs identify immutable GitHub answers, even across reports of the same checkout.
	run.checkRunID = 96 + int64(rig.tokens)
	rig.github.run.Store(&run)
	token := fmt.Sprintf("test-report-%d", rig.tokens)
	rig.broker.Says(token, run.token(rig.caller.jkt, "ACME"))
	return rig.serve(rig.caller.presenting(t, http.MethodPost, testReportRoute, token, input))
}

func (run testReportRunFixture) token(jkt, project string) ciphertoken.Introspection {
	if run.expired {
		// The broker answers an expired access token as inactive, with no expiry or other claims.
		return ciphertoken.Introspection{}
	}
	const workflow = ".github/workflows/test-report.yaml"
	refWorkflow := run.tokenWorkflow
	if refWorkflow == "" {
		refWorkflow = workflow
	}
	workflowBranch := run.tokenWorkflowBranch
	if workflowBranch == "" {
		workflowBranch = "main"
	}
	answer := resultsOnlyToken(jkt, project)
	answer.CI.Repository = "acme/widgets"
	answer.Session = "ci-results:acme/widgets/" + refWorkflow
	answer.CI.WorkflowRef = "acme/widgets/" + refWorkflow + "@refs/heads/" + workflowBranch
	answer.CI.EventName, answer.CI.Ref, answer.CI.SHA = run.event()
	answer.CI.JobWorkflowSHA = testReportHead
	answer.CI.RunID = strconv.FormatInt(run.RunID, 10)
	answer.CI.RunAttempt = strconv.Itoa(run.RunAttempt)
	answer.CI.CheckRunID = strconv.FormatInt(run.checkRunID, 10)
	return answer
}

func newTestReportGitHub(t *testing.T) *testReportGitHub {
	t.Helper()
	g := &testReportGitHub{}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.mux(t).ServeHTTP})
	return g
}

func (g *testReportGitHub) mux(t *testing.T) *http.ServeMux {
	t.Helper()
	const repo = "/repos/acme/widgets"
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","checks":"read","actions":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	mux.HandleFunc("GET "+repo, func(w http.ResponseWriter, r *http.Request) {
		g.repositoryReads.Add(1)
		var id, ownerID int64 = 44, 11
		if run := g.run.Load(); run != nil {
			if run.repositoryUnreadable {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			id = testReportFixtureValue(run.repositoryID, id)
			ownerID = testReportFixtureValue(run.ownerID, ownerID)
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":"acme/widgets","default_branch":"main","owner":{"id":%d}}`, id, ownerID)
	})
	mux.HandleFunc("GET "+repo+"/actions/runs/{id}/attempts/{attempt}", func(w http.ResponseWriter, r *http.Request) {
		run := g.run.Load()
		if run == nil || r.PathValue("id") != strconv.FormatInt(run.RunID, 10) || r.PathValue("attempt") != strconv.Itoa(run.RunAttempt) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if run.unreadable {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		event, _, _ := run.event()
		workflow := run.workflow
		if workflow == "" {
			workflow = ".github/workflows/ci.yaml"
		}
		fmt.Fprintf(w, `{"id":%d,"run_attempt":%d,"event":%q,"path":%q,"head_branch":%q,"head_sha":%q,"repository":{"id":%d,"owner":{"id":%d}},"head_repository":{"id":%d,"owner":{"id":%d}}}`,
			testReportFixtureValue(run.attemptRun, run.RunID), testReportFixtureValue(run.attemptNumber, run.RunAttempt), event, workflow, run.Branch, run.Commit,
			testReportFixtureValue(run.attemptRepository, 44), testReportFixtureValue(run.attemptOwnerID, 11),
			testReportFixtureValue(run.headRepository, 44), testReportFixtureValue(run.headOwnerID, 11))
	})
	mux.HandleFunc("GET "+repo+"/check-runs/{check}", func(w http.ResponseWriter, r *http.Request) {
		run := g.run.Load()
		if run == nil || r.PathValue("check") != strconv.FormatInt(run.checkRunID, 10) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"name":"report","head_sha":%q,"status":"in_progress"}`, run.checkRunID, run.Commit)
	})
	mux.HandleFunc("GET "+repo+"/actions/runs/{id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		run := g.run.Load()
		if run == nil || r.PathValue("id") != strconv.FormatInt(run.RunID, 10) || r.PathValue("attempt") != strconv.Itoa(run.RunAttempt) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if run.jobsStatus != 0 {
			w.WriteHeader(run.jobsStatus)
			return
		}
		checkURL := fmt.Sprintf("https://api.github.test%s/check-runs/%d", repo, run.checkRunID)
		jobs := []map[string]any{{
			"id": run.checkRunID + 1, "name": "sibling", "head_sha": run.Commit, "status": "completed",
			"check_run_url": fmt.Sprintf("https://api.github.test%s/check-runs/%d", repo, run.checkRunID+2),
		}}
		if testReportFixtureValue(run.jobRun, run.RunID) == run.RunID && testReportFixtureValue(run.jobAttempt, run.RunAttempt) == run.RunAttempt {
			job := map[string]any{
				"id": run.checkRunID + 3, "name": cmp.Or(run.jobName, "report"),
				"head_sha": cmp.Or(run.jobHead, run.Commit), "status": "in_progress",
				"check_run_url": cmp.Or(run.checkRunURL, checkURL),
			}
			jobs = append(jobs, job)
			if run.duplicateJob {
				jobs = append(jobs, map[string]any{
					"id": run.checkRunID + 4, "name": "duplicate", "head_sha": run.Commit,
					"status": "in_progress", "check_run_url": checkURL,
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
	})
	mux.HandleFunc("GET "+repo+"/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		run := g.run.Load()
		if r.PathValue("id") != strconv.FormatInt(run.RunID, 10) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		artifactName := run.artifactName
		if artifactName == "" {
			artifactName = fmt.Sprintf("event-fields-%d", run.RunAttempt)
		}
		filter := r.URL.Query().Get("name")
		if run.noEventArtifact || (filter != "" && filter != artifactName) {
			fmt.Fprintln(w, `{"total_count":0,"artifacts":[]}`)
			return
		}
		zipped := testReportEventArtifact(t, run)
		fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":91,"name":%q,"size_in_bytes":%d,"digest":"sha256:%x","workflow_run":{"id":%d}}]}`,
			artifactName, len(zipped), sha256.Sum256(zipped), run.RunID)
	})
	mux.HandleFunc("GET "+repo+"/actions/artifacts/91/zip", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, githubtest.URL(r, "/storage/91"), http.StatusFound)
	})
	mux.HandleFunc("GET /storage/91", func(w http.ResponseWriter, r *http.Request) {
		w.Write(testReportEventArtifact(t, g.run.Load()))
	})
	return mux
}

func testReportEventArtifact(t *testing.T, run *testReportRunFixture) []byte {
	t.Helper()
	event, ref, sha := run.event()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.Create("event-fields.json")
	if err == nil {
		_, err = fmt.Fprintf(entry, `{"run_id":%d,"run_attempt":%d,"event":%q,"ref":%q,"sha":%q,"commit":%q,"mode":%q}`,
			testReportFixtureValue(run.artifactRun, run.RunID), testReportFixtureValue(run.artifactAttempt, run.RunAttempt),
			event, ref, sha, run.checkout, run.mode)
	}
	if err != nil {
		t.Error(err)
	}
	if err := writer.Close(); err != nil {
		t.Error(err)
	}
	return buffer.Bytes()
}

func testReportFixtureValue[T ~int | ~int64](value, fallback T) T {
	if value == 0 {
		return fallback
	}
	return value
}
