//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestLegionCIRunAloneDoesNotPassACheck(t *testing.T) {
	t.Parallel()
	const legion = "cybermonklabs/legion"
	const other = "acme/widgets"
	started := contracts.CIOKEvidenceEnd.Add(time.Hour)
	completed := started.Add(10 * time.Minute)
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{legion: true, other: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	rig := apitest.NewCIRecordRig(t)
	rig.Attach(database.Pool)
	for index, repo := range []string{legion, other} {
		issue := testserver.IssueInRepository(t, handler, fmt.Sprintf("CIJOB%d", index), repo, "Read a named CI job")
		apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
		runID := int64(1 + 10*index)
		rig.W().Head(
			cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: "ci", ID: runID, SuiteID: runID + 100,
				Conclusion: "success", StartedAt: started, CompletedAt: completed},
			cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: "lint", ID: runID + 1, SuiteID: runID + 100,
				Conclusion: "success", StartedAt: started, CompletedAt: completed},
		)
		const definition = `negative_control="Break the build." ci_check="ci"`
		response := apitest.UploadVerification(t, handler, issue.Key,
			apitest.CiCheckBlock("rollup", definition)+
				apitest.CiCheckBlock("scoped", definition+` ci_repo="`+repo+`"`))
		if response.Code != http.StatusCreated {
			t.Errorf("write checks naming ci in %s: status=%d %s, want 201", repo, response.Code, response.Body.String())
		} else {
			read := apitest.ReadResults(t, handler, issue.Key)
			for _, id := range []string{"rollup", "scoped"} {
				check := apitest.CheckOf(t, read, id)
				if check.CICheck != "ci" || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("%s/%s: job=%q standing=%+v, want no standing pass without an agent result", repo, id, check.CICheck, check.PassStands)
				}
			}
		}
		for _, job := range []string{"ci", "lint"} {
			block := ciOKCheckOf(issue.Key, job)
			derived := ciOKDerived(t, served, issue.Key, block)
			states, err := api.CheckStatesCIAtForTest(t.Context(), core.DepsCiEvidenceForTest(*api.ServerDepsForTest(served)), api.ServerDepsForTest(served).DispatchChecks, *core.NewCheckStateHeadForTest(core.CheckStateHeadFieldsForTest{
				Repo: repo, Sha: apitest.HeadCommit, Checks: []displaymodel.CheckBlock{block}, PullRequests: []core.CheckStatePullRequestForTest{*core.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70})},
			}))
			if err != nil {
				t.Fatal(err)
			}
			wantPass := job != "ci"
			if got := derived.Results; (len(got) == 1 && got[0].Verdict == "pass") != wantPass || (!wantPass && len(got) != 0) {
				t.Errorf("results read of %s/%s: %+v, want CI pass=%t", repo, job, got, wantPass)
			}
			if got := core.CheckStateCIResultOfForTest(states[block.BlockID]); (got != nil && got.Verdict == "pass") != wantPass || (!wantPass && got != nil) {
				t.Errorf("settler read of %s/%s: %+v, want CI pass=%t", repo, job, got, wantPass)
			}
		}
	}
}

func TestLegionCIRollupStaysWhenBrowserChecksSettle(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue", "project"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			handler, database, documents, settles := testserver.NewClosedSettlementHandler(t)
			const project = "ROLLCI"
			issue := testserver.IssueInRepository(t, handler, project, "cybermonklabs/legion", "Keep the named CI job when a browser edit settles")
			const words = `negative_control="Make the fixture fail."`
			seed := apitest.CiCheckBlock("rollup", words) + apitest.CiCheckBlock("other", words)
			var id string
			if owner == "issue" {
				id = apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", seed).Artifact.ID
			} else {
				id = testserver.CreateProjectDocument(t, handler, project, "Runbook", seed).ID
			}
			stored := apitest.StoredUpdateCount(t, database, id)
			apitest.WriteBrowserDocument(t, documents, id,
				apitest.CiCheckBlock("rollup", words+` ci_check="ci"`)+apitest.CiCheckBlock("other", words+` ci_check="lint"`))
			apitest.AwaitStoredUpdates(t, database, id, stored+1)
			apitest.SettleNow(t, documents, database, id, settles)
			after, err := documents.Text(t.Context(), id)
			if err != nil || !strings.Contains(after, `ci_check="ci"`) || !strings.Contains(after, `ci_check="lint"`) {
				t.Errorf("settled %s-owned document: %q, err=%v; want both named jobs kept", owner, after, err)
			}
		})
	}
}

func TestTheTesterAndReviewerRecordTheResultOfTheirCheckoutThroughDispatch(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	handler, database := testserver.ResultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	for i, role := range []string{"tester", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			issue := testserver.IssueInRepository(t, handler, fmt.Sprintf("CITEST%d", i), repo, "Record the "+role+"'s test")
			testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
				":::plan_task{#task steps=\"implementer "+role+" acceptance:owner\"}\nRecord the fixture check after implementing it.\n:::\n")
			const check = "fixture"
			const verification = ":::check{#fixture surface=\"cli\" run=\"sh check.sh\"}\nThe checked-out program is ready.\n:::\n"
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			session := "ses-" + role
			testserver.HoldRole(t, handler, issue.Key, role, session)
			checkout, git := resultGitFixture(t)
			if err := os.WriteFile(checkout+"/check.sh", []byte("test \"$(cat version)\" = ready\n"), 0600); err != nil {
				t.Fatal(err)
			}
			number := 70 + i
			run := func(value, want string) string {
				t.Helper()
				if err := os.WriteFile(checkout+"/version", []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
				git("add", "check.sh", "version")
				git("commit", "-qm", "Fixture is "+value)
				head := git("rev-parse", "HEAD")
				apitest.WriteHead(t, database, repo, number, head, "open", issue.Key)
				fixture := exec.CommandContext(t.Context(), "sh", "check.sh")
				fixture.Dir = checkout
				verdict := "pass"
				if err := fixture.Run(); err != nil {
					if status, ok := err.(*exec.ExitError); !ok || status.ExitCode() != 1 {
						t.Fatalf("run the fixture at %s: %v", head, err)
					}
					verdict = "fail"
				}
				if verdict != want {
					t.Fatalf("fixture at %s: %s, want %s", head, verdict, want)
				}
				args := []string{"result", "--issue", issue.Key, "--check", check, "--commit", head, "--verdict", verdict,
					"--observed", "The checked-out program answered " + value + ".",
					"--negative-control", "Change version from ready to broken; the shell assertion exits 1."}
				if verdict == "fail" {
					args = append(args, "--failed", "1")
				}
				if result := apitest.RunDispatchCLIAs(t, server.URL, session, args...); result.Code != 0 {
					t.Fatalf("dispatch result at %s: %s", head, result)
				}
				return head
			}
			headCommit := run("ready", "pass")
			first := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), check)
			if first.PassStands.Answer != "yes" || len(first.Results) != 1 || first.Results[0].Role != role || first.Results[0].CommitSHA != headCommit {
				t.Fatalf("pass at %s from %s: %+v / %+v", headCommit, role, first.PassStands, first.Results)
			}
			newHeadCommit := run("broken", "fail")
			second := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), check)
			if second.PassStands.Answer != "no" || len(second.Results) != 2 || second.Results[0].Role != role ||
				second.Results[0].CommitSHA != newHeadCommit || second.Results[0].Verdict != "fail" {
				t.Fatalf("failure at %s from %s replaced by an earlier pass or not recorded: %+v / %+v",
					newHeadCommit, role, second.PassStands, second.Results)
			}
		})
	}
}

func resultGitFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	checkout := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{
			"-c", "user.name=Dispatch fixture", "-c", "user.email=fixture@example.com",
			"-c", "commit.gpgsign=false",
		}, args...)...)
		cmd.Dir = checkout
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + checkout, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--object-format=sha1")
	return checkout, git
}

func TestAgentResultForAnAbsentJobIsBoundToItsRepository(t *testing.T) {
	t.Parallel()
	recordedRepo, otherRepo := "acme/widgets", "acme/other"
	key := core.CiHeadKeyOfForTest(recordedRepo, apitest.HeadCommit)
	pass := api.PlacedDerivedForTest(displaymodel.CheckResult{ID: "agent-pass", CommitSHA: apitest.HeadCommit, CommitRepo: &recordedRepo, CIAbsent: true, Verdict: "pass", Role: "tester"})
	check := displaymodel.CheckBlock{When: "before_merge", Results: []displaymodel.CheckResult{pass}}
	recorded := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: recordedRepo, Commit: apitest.HeadCommit}
	other := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: otherRepo, Commit: apitest.HeadCommit}
	for _, verdict := range []string{"pass", "fail"} {
		pass.Verdict = verdict
		check.Results[0] = pass
		want := model.PassStandsYes
		if verdict == "fail" {
			want = model.PassStandsNo
		}
		got := core.PassStandsOfForTest(check, *core.NewComparisonForTest(core.ComparisonFieldsForTest{
			Subjects: []core.HeadSubjectForTest{*core.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: recorded, Repo: recordedRepo}), *core.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: other, Repo: otherRepo})},
			Ci:       map[core.CiHeadKeyForTest]*model.CheckCI{key: nil},
		}))
		if len(got.Subjects) != 2 || got.Subjects[0].Answer != want || len(got.Subjects[0].Results) != 1 ||
			got.Subjects[1].Answer != model.PassStandsNo || len(got.Subjects[1].Results) != 0 {
			t.Errorf("recorded %s at H: %+v; only the recorded repository can use the result", verdict, got.Subjects)
		}
	}
	pass.Verdict = "pass"
	check.Results = []displaymodel.CheckResult{pass}
	other.Kind = model.CheckBasisNamed
	got := core.PassStandsOfForTest(check, *core.NewComparisonForTest(core.ComparisonFieldsForTest{Bases: []model.CheckBasis{other}}))
	if got.Answer == model.PassStandsYes || len(got.Results) != 0 {
		t.Errorf("named read of other repository at H: %+v; want no agent pass from %s", got, recordedRepo)
	}
	fail := api.PlacedDerivedForTest(displaymodel.CheckResult{ID: "ci-run:2", CommitSHA: apitest.HeadCommit, Verdict: "fail"})
	check.Results = append(check.Results, fail)
	other.Kind = model.CheckBasisPullRequest
	got = core.PassStandsOfForTest(check, *core.NewComparisonForTest(core.ComparisonFieldsForTest{Subjects: []core.HeadSubjectForTest{*core.NewHeadSubjectForTest(core.HeadSubjectFieldsForTest{Basis: other, Repo: otherRepo})}}))
	if len(got.Subjects) != 1 || got.Subjects[0].Answer != model.PassStandsNo || got.Subjects[0].Reason != model.PassSubjectReasonFail {
		t.Errorf("conflict from another repository replaced the CI failure: %+v", got)
	}
}

func TestEventCIRecordsAnAbsentJobOnlyAfterItsHeadSettles(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	const lintRun, lintSuite, realRun, realSuite = 21, 201, 22, 202
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/70", Handler: func(w http.ResponseWriter, _ *http.Request) {
			repoID, pullID := apitest.TestPullIDs(repo, 70)
			fmt.Fprintf(w, `{"id":%d,"number":70,"title":"Tidy the build","body":"","html_url":"https://github.com/acme/widgets/pull/70",
				"state":"open","merged":false,"updated_at":%q,"commits":1,
				"head":{"ref":"legion/work","sha":%q,"repo":{"id":%d,"full_name":"acme/widgets"}},
				"base":{"ref":"main","sha":%q,"repo":{"id":%d,"full_name":"acme/widgets"}}}`,
				pullID, time.Now().UTC().Format(time.RFC3339Nano), apitest.HeadCommit, repoID, apitest.BaseMergeCommit, repoID)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/70/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "commit history unavailable", http.StatusBadGateway)
		}})
	pageWaits := clocktest.New(time.Now())
	pageWaits.MoveAtEachArm(t)
	options.PageWaits = pageWaits
	logged := &logtest.Buffer{}
	options.Logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	rig := apitest.NewCIRecordRig(t)
	rig.Attach(database.Pool)
	issue := testserver.IssueInRepository(t, handler, "CIEVENT", repo, "Record the agent result only when the event record proves absence")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	post := func() *httptest.ResponseRecorder {
		return testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
	}
	requireRefusedWithoutWriting := func(when string) {
		t.Helper()
		response := post()
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
			t.Fatalf("%s: %d %s; want 409 CHECK_PROVED_BY_CI", when, response.Code, response.Body.String())
		}
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: stored %d results, err=%v; want no result", when, count, err)
		}
	}
	requireRefusedWithoutWriting("without an event record")
	rig.ActionsRun(repo, apitest.HeadCommit, "lint", lintRun, lintSuite, "in_progress", "", apitest.CiRunStartedAt, "")
	requireRefusedWithoutWriting("while the head's lint run is pending")
	rig.ActionsRun(repo, apitest.HeadCommit, "lint", lintRun, lintSuite, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	requireRefusedWithoutWriting("before the Actions suite's completion arrives")
	rig.WorkflowRun(repo, apitest.HeadCommit, lintSuite, apitest.CiWorkflowPath, "pull_request", lintSuite+1000, 1, apitest.CiAttemptStartedAt)
	response := post()
	if response.Code != http.StatusCreated {
		t.Fatalf("complete suite with no %s: %d %s; want 201", job, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.PassStands.Answer != model.PassStandsYes || len(check.Results) != 1 || check.Results[0].ID != id {
		t.Fatalf("verified absence did not count the agent result: standing=%+v results=%+v", check.PassStands, check.Results)
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("absent-job check publication")
	if err != nil {
		t.Fatal(err)
	}
	settler := api.NewCheckStatesSettlerForTest(deps, leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	published := apitest.EventsOfCheck(testserver.SettleOwedBy(t, database, settler), block, apitest.HeadCommit)
	if len(published) != 1 || published[0].Payload.Repo != repo || published[0].State() != model.PassStandsYes ||
		!slices.Equal(published[0].Payload.Results, []string{id}) {
		t.Fatalf("publication at the proven head: %+v; want yes with the original fallback %s", published, id)
	}
	if state, held := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, block); !held ||
		state.State != model.PassStandsYes || state.Reason != "" {
		t.Fatalf("stored publication at the proven head: %+v, held=%t; want yes", state, held)
	}
	t.Run("a failed lint read leaves the absent job unproven", func(t *testing.T) {
		recorded, err := deps.CiEvidence().Read(t.Context(), repo, apitest.HeadCommit)
		if err != nil || !core.EventAbsenceVerified(recorded) {
			t.Fatalf("the settled head is %+v, %v; want verified absence before losing the lint read", recorded, err)
		}
		recorded.Missing = append(recorded.Missing, cievents.Gap{
			SuiteID: lintSuite, Name: "lint", Reason: cievents.GapGone,
		})
		servedDeps := api.ServerDepsForTest(served)
		before := servedDeps.CIEvidence
		servedDeps.CIEvidence = &savedHeadReader{inner: deps.CiEvidence(), repo: repo, sha: apitest.HeadCommit, saved: &recorded}
		defer func() { servedDeps.CIEvidence = before }()
		sentBefore := len(github.Requests())
		for _, route := range testserver.CiReadsRoutes {
			check := route.Checks(t, handler, issue.Key)[block]
			if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != core.CiCaseReadFailedForTest ||
				check.PassStands.Answer != model.PassStandsUnknown {
				t.Fatalf("%s: the absence fallback reads CI=%+v, standing=%+v; want unread and unknown", route.Name, check.CI, check.PassStands)
			}
		}
		if sent := github.Requests()[sentBefore:]; len(sent) != 0 {
			t.Errorf("the reads of the stored lint gap sent GitHub requests: %+v", sent)
		}
	})

	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
		set attribution_source = 'commit_message', attribution_complete = false, attribution_whole_read_at = null
		where repo = $1 and number = 70`, repo); err != nil {
		t.Fatal(err)
	}
	const writer = "the writer that read #70 again"
	refreshed := len(github.Requests())
	if err := deps.Attributor.RefreshPullRequestHead(delivery.WithReadID(t.Context(), writer),
		deps.Store.Pool, deps.ResultsGitHubForAPI(), deps.Events, nil, repo, 70, time.Now()); err != nil {
		t.Fatalf("the writer's refresh of the unproven head: %v", err)
	}
	sent := github.Requests()[refreshed:]
	historyRead := false
	for _, request := range sent {
		if request.Method == http.MethodGet && request.Path == "/repos/acme/widgets/pulls/70/commits" {
			historyRead = true
			break
		}
	}
	if !historyRead {
		t.Fatalf("the writer did not refresh the unproven head through its failing commit history: %+v", sent)
	}
	for _, route := range testserver.CiReadsRoutes {
		before := len(github.Requests())
		checks, lines, logID := ciChecksLogged(t, route, handler, logged, issue.Key)
		check := checks[block]
		if asked := github.Requests()[before:]; len(asked) != 0 {
			t.Errorf("%s: the read of the unproven head asked GitHub %+v; want its stored facts alone", route.Name, asked)
		}
		requireCICauseOnceFor(t, lines, logID, causeWant{ciHistoryDependency, map[string]any{
			"repo": repo, "number": float64(70), "earlier_log_id": writer,
		}, ""}, block)
		if check.PassStands.Answer != model.PassStandsUnknown || len(check.PassStands.Subjects) != 1 {
			t.Fatalf("%s: fallback at the unproven head: %+v; want one unknown subject", route.Name, check.PassStands)
		}
		subject := check.PassStands.Subjects[0]
		if subject.Basis.Commit != apitest.HeadCommit || subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != 70 ||
			subject.Answer != model.PassStandsUnknown || subject.Reason != model.PassSubjectReasonReadFailed || len(subject.Results) != 0 {
			t.Errorf("%s: unproven fallback subject: %+v; want #70 unknown for read_failed with no standing result", route.Name, subject)
		}
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != core.CiCaseReadFailedForTest {
			t.Errorf("%s: unproven fallback CI: %+v; want unread for read_failed", route.Name, check.CI)
		}
		if len(check.Results) != 1 || check.Results[0].ID != id || check.Results[0].NotCounted == "" ||
			check.Results[0].CommitStands == nil || check.Results[0].CommitStands.Answer != model.CommitUnknown ||
			check.Results[0].CommitStands.Reason != model.ReasonReadFailed {
			t.Errorf("%s: stored fallback after the failed refresh: %+v; want the original result unknown for read_failed", route.Name, check.Results)
		}
	}
	var credited, resultRepo, failedBy string
	var complete, whole, failed, ciAbsent bool
	if err := database.Pool.QueryRow(t.Context(), `select head.issue_key, head.attribution_complete,
		head.attribution_whole_read_at is not null, coalesce(head.attribution_incomplete_cause, '') <> '',
		coalesce(head.attribution_incomplete_by, ''), result.ci_absent, coalesce(result.commit_repo, '')
		from pull_request_heads head cross join check_results result
		where head.repo = $1 and head.number = 70 and result.id = $2::uuid`, repo, id).
		Scan(&credited, &complete, &whole, &failed, &failedBy, &ciAbsent, &resultRepo); err != nil {
		t.Fatal(err)
	}
	if credited != issue.Key || complete || whole || !failed || failedBy != writer || !ciAbsent || resultRepo != repo {
		t.Errorf("head after failed history refresh: issue=%q complete=%t whole=%t failed=%t failed_by=%q; fallback absent=%t repo=%q; want retained unproven credit, the writer's failure stamp and the original repository-bound fallback",
			credited, complete, whole, failed, failedBy, ciAbsent, resultRepo)
	}
	apitest.SeedExec(t, database, "owe another check-state publication after attribution demotion", `select check_states_owe($1)`, issue.Key)
	testserver.SettleOwedBy(t, database, settler)
	if marks := apitest.MarksOf(t, database, issue.Key); marks != 0 {
		t.Fatalf("settlement after attribution demotion left %d marks, want none", marks)
	}
	if state, held := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, block); !held ||
		state.State != model.PassStandsYes || state.Reason != "" {
		t.Errorf("stored publication after attribution demotion: %+v, held=%t; want the original yes", state, held)
	}
	gate := &core.CiGate{}
	gateRead, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, core.NoCommitNamed, false, gate, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gateRead.Checks) != 1 || len(gateRead.Checks[0].PassStands.Subjects) != 1 {
		t.Fatalf("default comparison with a CI gate: %+v; want the unproven subject", gateRead.Checks)
	}
	gated := gateRead.Checks[0].PassStands
	if gated.Answer != model.PassStandsUnknown || gated.Subjects[0].Answer != model.PassStandsUnknown ||
		gated.Subjects[0].Reason != model.PassSubjectReasonReadFailed {
		t.Errorf("default comparison with a CI gate: %+v; want unknown for read_failed", gated)
	}
	if results, _ := api.GateResultsOfForTest(gateRead.Checks, []string{block}, true, gate.CiOKAbsent); !slices.Equal(results.Failing, []string{block}) {
		t.Errorf("merge check selection accepted the unproven fallback: %+v; want %s failing", results, block)
	}

	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
		set attribution_complete = true, attribution_whole_read_at = clock_timestamp(),
			attribution_incomplete_by = null, attribution_incomplete_cause = null, attribution_incomplete_at = null,
			read_failed_at = null
		where repo = $1 and number = 70`, repo); err != nil {
		t.Fatal(err)
	}
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.PassStands.Answer != model.PassStandsYes || len(check.Results) != 1 || check.Results[0].ID != id {
		t.Fatalf("restoring proof did not restore the original fallback: standing=%+v results=%+v", check.PassStands, check.Results)
	}

	pendingAt := apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Minute)
	rig.W().Runs(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: job, ID: 24, SuiteID: 204,
		Status: "in_progress", StartedAt: pendingAt})
	rig.W().Suite(cieventstest.Suite{Repo: repo, SHA: apitest.HeadCommit, ID: 204, Count: 1, StartedAt: pendingAt.Add(-time.Second)})
	if _, err := api.CheckStatesSettlerComputeForTest(settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.Case != core.CiCaseNotCompletedForTest || check.PassStands.Answer == model.PassStandsYes {
		t.Errorf("a pending run with completed suite must remain pending: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	var premature int16
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id = $1::uuid`, id).Scan(&premature); err != nil || premature != 0 {
		t.Errorf("pending run stored supersession %d (%v), want none", premature, err)
	}
	rig.W().Runs(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: job, ID: 24, SuiteID: 204,
		Conclusion: "skipped", StartedAt: pendingAt, CompletedAt: pendingAt.Add(time.Minute)})
	if _, err := api.CheckStatesSettlerComputeForTest(settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("a pending-to-skipped completion lost the valid fallback: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	if response := post(); response.Code != http.StatusCreated {
		t.Errorf("pending-to-skipped completion poisoned later fallback writes: %d %s", response.Code, response.Body.String())
	}
	later := apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Hour)
	rig.W().Head(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: job, ID: realRun, SuiteID: realSuite,
		Conclusion: "failure", StartedAt: later, CompletedAt: later.Add(time.Minute)})
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:22" || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("the later Actions failure did not supersede the agent result: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
	if _, err := api.CheckStatesSettlerComputeForTest(settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var marked int16
	var run int64
	err = database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results
		where id = $1::uuid and ci_absent and commit_repo = $2 and commit_sha = $3`, id, repo, apitest.HeadCommit).Scan(&marked, &run)
	if err != nil || marked != int16(core.CiSupersededFailureForTest) || run != realRun {
		t.Errorf("stored fallback supersession: outcome=%d, run=%d, err=%v; want the later Actions failure", marked, run, err)
	}
}

func TestLegacyResultsSelectCIAtAnUnprovenHead(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	const head = apitest.HeadCommit
	const checkRuns = "/repos/" + repo + "/commits/" + head + "/check-runs"
	listener := &apitest.ListenerBridgeFixture{}
	listener.Set(settledBridgeFixture("success"), true, nil)
	listed := apitest.WithFields(apitest.CompletedRun(23, job, "success"), map[string]any{
		"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
	})
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, legacyBridgeRun(head, listed))
	options.CiRecords, options.StagedCI = listener, true
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CILEGACY", repo, "Read CI at a head with unproven attribution")
	apitest.WriteHead(t, database, repo, 70, head, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	if ci := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block).CI; ci == nil || ci.Result != "ci-run:23" {
		t.Fatalf("legacy CI at the proven head: %+v; want the listed run ci-run:23", ci)
	}
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
		set attribution_source = 'commit_message', attribution_complete = false, attribution_whole_read_at = null
		where repo = $1 and number = 70`, repo); err != nil {
		t.Fatal(err)
	}
	t.Run("legacy", func(t *testing.T) {
		for _, route := range testserver.CiReadsRoutes {
			before := len(github.Requests())
			ci := route.Checks(t, handler, issue.Key)[block].CI
			if ci == nil || ci.State != model.CIStatePass || ci.Result != "ci-run:23" || ci.Commit != head {
				t.Errorf("%s: legacy CI at the unproven head: %+v; want the passing listed run ci-run:23 at %s", route.Name, ci, head)
			}
			if sent := github.Requests()[before:]; len(sent) != 1 || sent[0].Method != http.MethodGet || sent[0].Path != checkRuns {
				t.Errorf("%s: legacy CI sent %+v; want only GET %s", route.Name, sent, checkRuns)
			}
		}
	})
	t.Run("event", func(t *testing.T) {
		record := apitest.NewCIRecordRig(t)
		record.Attach(database.Pool)
		record.Webhook(repo, head, job, 24, "completed", "success", apitest.CiRunCompletedAt)
		cieventstest.ServeForTest(t, database.Pool)
		for _, route := range testserver.CiReadsRoutes {
			before := len(github.Requests())
			ci := route.Checks(t, handler, issue.Key)[block].CI
			if ci == nil || ci.State != model.CIStateUnread || ci.Case != core.CiCaseReadFailedForTest || ci.Commit != head || ci.Result != "" {
				t.Errorf("%s: event CI at the unproven head: %+v; want unread for read_failed with no result", route.Name, ci)
			}
			if sent := github.Requests()[before:]; len(sent) != 0 {
				t.Errorf("%s: event CI sent %+v; want no GitHub requests", route.Name, sent)
			}
		}
	})
}

func TestDurableCIAtAMergedHeadSurvivesListenerExpiry(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	listener := &apitest.ListenerBridgeFixture{}
	listener.Set(settledBridgeFixture(""), true, nil)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: listener, StagedCI: true})
	rig := apitest.NewCIRecordRig(t)
	rig.Attach(database.Pool)
	cieventstest.ServeForTest(t, database.Pool)
	issue := testserver.IssueInRepository(t, handler, "CIDURABLE", repo, "Keep complete event evidence after the listener expires")
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
	rig.Webhook(repo, apitest.HeadCommit, "lint", 21, "completed", "success", apitest.CiRunCompletedAt)
	response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record against proved absence: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	listener.Set(cistore.State{}, false, nil)
	rig.Webhook(repo, apitest.HeadCommit, job, 22, "completed", "failure", apitest.CiRunCompletedAt)
	settler := *api.NewCheckStatesSettlerForTest2(api.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: core.DepsCiEvidenceForTest(deps), Dispatch: deps.DispatchChecks})
	if _, err := api.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var marked int16
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id = $1::uuid`, id).Scan(&marked); err != nil || marked != int16(core.CiSupersededFailureForTest) {
		t.Fatalf("the settled failure did not supersede the fallback: marker=%d err=%v", marked, err)
	}
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "merged", issue.Key)
	assertVerdict := func(state, answer, result string) {
		t.Helper()
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
		if check.CI == nil || check.CI.State != state || check.CI.Result != result || check.PassStands.Answer != answer {
			t.Fatalf("durable evidence at the merged head: CI=%+v standing=%+v; want %s/%s from %s",
				check.CI, check.PassStands, state, answer, result)
		}
		body, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, api.NewCIGateForTest(repo, 70), nil)
		if err != nil || len(body.Checks) != 1 || body.Checks[0].CI == nil || body.Checks[0].CI.State != state ||
			body.Checks[0].PassStands.Answer != answer {
			t.Fatalf("gate at the merged head: %+v, err=%v; want %s/%s", body.Checks, err, state, answer)
		}
	}
	assertVerdict(model.CIStateFail, model.PassStandsNo, "ci-run:22")
	later := apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Hour)
	rig.W().Runs(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: job, ID: 23, SuiteID: 22,
		Conclusion: "success", StartedAt: later, CompletedAt: later.Add(time.Minute)})
	rig.W().Suite(cieventstest.Suite{Repo: repo, SHA: apitest.HeadCommit, ID: 22, Count: 1, RunID: 22,
		Attempt: 2, Starts: []time.Time{apitest.CiTime(t, apitest.CiAttemptStartedAt), later}})
	rig.W().Place(repo, apitest.HeadCommit, 22, 2, 23)
	assertVerdict(model.CIStatePass, model.PassStandsYes, "ci-run:23")
	apitest.WriteHead(t, database, repo, 71, apitest.HeadCommit, "open", issue.Key)
	if _, err := api.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var supersedingRun int64
	if err := database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`, id).Scan(&marked, &supersedingRun); err != nil ||
		marked != int16(core.CiSupersededPassForTest) || supersedingRun != 23 {
		t.Fatalf("the later pass did not replace the failure marker: marker=%d run=%d err=%v", marked, supersedingRun, err)
	}
	apitest.WriteHead(t, database, repo, 71, apitest.HeadCommit, "closed", issue.Key)
	if err := delivery.RecordMergedHeadCI(t.Context(), database.Pool, repo, 70, apitest.HeadCommit, settledBridgeFixture("success"), "settlement"); err != nil {
		t.Fatal(err)
	}
	rig.ActionsRun(repo, apitest.HeadCommit, job, 24, 24, "in_progress", "", later.Add(time.Hour).Format(time.RFC3339), "")
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), block)
	if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
		t.Errorf("an event gap was rescued by a stored pass marker: CI=%+v standing=%+v", check.CI, check.PassStands)
	}
}

func TestGateFallbackKeepsGapsDistinctFromReadErrors(t *testing.T) {
	t.Parallel()
	const repo, block, job = "acme/widgets", "fixture", "runme"
	t.Run("event", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
		testserver.HoldRole(t, r.handler, r.issue, "tester", "ses-tester")
		r.github.record.Webhook(repo, apitest.HeadCommit, "lint", 21, "completed", "success", apitest.CiRunCompletedAt)
		if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
			t.Fatalf("record fallback: %d %s", response.Code, response.Body.String())
		}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70)
		if err != nil || !got.Read || len(got.Failing) != 0 || len(got.RecordUndecided) != 0 || !got.DependsOnCI {
			t.Fatalf("verified absence at the gate: %+v (%v); want read and passing, resting on CI", got, err)
		}
		failed, _, _ := r.counted(errors.New("the database did not answer"))
		if got, err := failed.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("hard read error with fallback: %+v (%v); want Read=false, failing [%s], not record_undecided", got, err, block)
		}
		later := apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Hour)
		r.github.record.ActionsRun(repo, apitest.HeadCommit, job, 22, 202, "completed", "success", later.Format(time.RFC3339), later.Add(time.Minute).Format(time.RFC3339))
		r.github.record.WorkflowRun(repo, apitest.HeadCommit, 202, apitest.CiWorkflowPath, "pull_request", 2202, 1, apitest.CiAttemptStartedAt)
		r.github.record.ActionsRun(repo, apitest.HeadCommit, job, 23, 203, "completed", "failure", later.Format(time.RFC3339), later.Add(time.Minute).Format(time.RFC3339))
		r.github.record.WorkflowRun(repo, apitest.HeadCommit, 203, ".github/workflows/nightly.yaml", "pull_request", 2203, 1, apitest.CiAttemptStartedAt)
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("ambiguous runs with fallback: %+v (%v); want Read=true, failing [%s], no record_undecided", got, err, block)
		}
		if check := r.gateCheckAt(t, apitest.HeadCommit, block); check.CI == nil || check.CI.Case != cichecks.CaseAmbiguous {
			t.Errorf("ambiguous runs with fallback lost their CI case: %+v", check.CI)
		}
		r.github.record.ActionsRun(repo, apitest.HeadCommit, job, 24, 204, "in_progress", "", later.Add(time.Hour).Format(time.RFC3339), "")
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, apitest.HeadCommit, r.repo, r.base, 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("record gap with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		t.Parallel()
		f := &apitest.ListenerBridgeFixture{}
		f.Set(settledBridgeFixture(""), true, nil)
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
		issue := testserver.IssueInRepository(t, handler, "CIGATE", repo, "Gate keeps record gaps distinct from read errors")
		apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			apitest.CiCheckBlock(block, `negative_control="Make the fixture fail." ci_check="`+job+`"`))
		testserver.HoldRole(t, handler, issue.Key, "tester", "ses-tester")
		if response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
			t.Fatalf("record fallback: %d %s", response.Code, response.Body.String())
		}
		gate := api.NewGateReader((*api.ServerDepsForTest(served)), nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read || len(got.Failing) != 0 {
			t.Fatalf("verified absence at the legacy gate: %+v (%v); want read and passing", got, err)
		}
		f.Set(cistore.State{}, false, nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("missing listener record with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
		f.Set(cistore.State{}, false, &cistore.OverflowError{})
		if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || !slices.Equal(got.RecordUndecided, []string{block}) {
			t.Errorf("overflowed listener record with fallback: %+v (%v); want Read=true and record_undecided [%s]", got, err, block)
		}
		f.Set(cistore.State{}, false, errors.New("listener read interrupted"))
		if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("hard listener read error with fallback: %+v (%v); want Read=false, failing [%s], not record_undecided", got, err, block)
		}
		pending := settledBridgeFixture("")
		pending.Checks = map[string]cistore.Check{job: {
			Name: job, AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 25,
			Status: "in_progress", StartedAt: apitest.CiRunStartedAt, ObservedAt: apitest.CiRunCompletedAt,
		}}
		pending.SuiteFacts = apitest.BridgeSuiteFacts()
		pending.SettledHash = ""
		f.Set(pending, true, nil)
		if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read ||
			!slices.Equal(got.Failing, []string{block}) || len(got.RecordUndecided) != 0 {
			t.Errorf("pending run with fallback: %+v (%v); want Read=true, failing [%s], no record_undecided", got, err, block)
		}
		body, _, err := api.ServerReadIssueChecksForTest(served, t.Context(), issue.Key, apitest.HeadCommit, false, api.NewCIGateForTest(repo, 70), nil)
		if err != nil || len(body.Checks) != 1 || body.Checks[0].CI == nil || body.Checks[0].CI.Case != core.CiCaseNotCompletedForTest {
			t.Errorf("pending run with fallback lost its CI case: %+v (%v)", body.Checks, err)
		}
	})
}

func TestConfiguredAppSkippedFallbackAndLoadedMarkerCost(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, eventMode := range []bool{false, true} {
		name := "legacy"
		if eventMode {
			name = "event"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var eventView *savedHeadReader
			if eventMode {
				eventView = &savedHeadReader{}
			}
			statements := &requestStatements{}
			f := &apitest.ListenerBridgeFixture{}
			options := testserver.TestServerOptions{CiRecords: f, StagedCI: true, Tracer: statements}
			if eventMode {
				options.CiEvidence = eventView
			}
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
			if eventMode {
				eventView.inner = cievents.StoreReader{Queryer: database.Pool}
			}
			var rig *apitest.CiRecordRig
			if eventMode {
				rig = apitest.NewCIRecordRig(t)
				rig.Attach(database.Pool)
				cieventstest.ServeForTest(t, database.Pool)
			}
			apitest.StoreCIChecksMap(t, database, repo, "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", nil,
				map[string]int64{"CodeQL": ciCodeQLAppID}, map[string][]string{"old-codeql": {"CodeQL"}})
			issue := testserver.IssueInRepository(t, handler, "CIAPP", repo, "Configured App skipped job accepts agent fallback")
			apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue.Key)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("direct", `negative_control="Make CodeQL fail." ci_check="CodeQL"`)+
					apitest.CiCheckBlock("aliased", `negative_control="Make CodeQL fail." ci_check="old-codeql"`))
			testserver.HoldRole(t, handler, issue.Key, "tester", "ses-tester")
			if eventMode {
				rig.Webhook(repo, apitest.HeadCommit, "lint", 21, "completed", "success", apitest.CiRunCompletedAt)
				rig.W().Runs(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: "CodeQL", ID: 31, SuiteID: 301,
					AppID: ciCodeQLAppID, AppSlug: ciCodeQLAppSlug, Conclusion: "skipped",
					StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
				rig.W().Suite(cieventstest.Suite{Repo: repo, SHA: apitest.HeadCommit, ID: 301, AppID: ciCodeQLAppID,
					AppSlug: ciCodeQLAppSlug, Count: 1, StartedAt: apitest.CiTime(t, apitest.CiSuiteStartedAt)})
			} else {
				state := settledBridgeFixture("")
				state.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "301", CheckRunID: 31,
					Status: "completed", Conclusion: "skipped", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt,
				}}
				state.SettledHash = state.Hash()
				f.Set(state, true, nil)
			}
			for _, block := range []string{"direct", "aliased"} {
				preview := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results/dry-run",
					apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"}), "alice")
				if preview.Code != http.StatusOK {
					t.Fatalf("%s preview refused configured-App skip: %d %s", block, preview.Code, preview.Body.String())
				}
				response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(block, "pass", apitest.HeadCommit, map[string]any{"role": "tester"}))
				if response.Code != http.StatusCreated {
					t.Fatalf("%s write refused configured-App skip: %d %s", block, response.Code, response.Body.String())
				}
			}
			apitest.ReadResults(t, handler, issue.Key)
			unmarkedSince := statements.Mark()
			read := apitest.ReadResults(t, handler, issue.Key)
			for _, block := range []string{"direct", "aliased"} {
				if check := apitest.CheckOf(t, read, block); check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("%s results read did not count fallback on configured-App skip: %+v", block, check.PassStands)
				}
			}
			statements.Mu.Lock()
			unmarkedQueries := 0
			for _, stmt := range statements.Sent[unmarkedSince:] {
				if strings.Contains(stmt.Sql, "result.ci_superseded") ||
					strings.Contains(stmt.Sql, "select ci_superseded from check_results where") ||
					strings.Contains(stmt.Sql, "select distinct check_version, check_sha256 from check_results") {
					unmarkedQueries++
				}
			}
			statements.Mu.Unlock()
			if unmarkedQueries != 1 {
				t.Errorf("two unmarked configured-App skipped fallbacks sent %d authority queries, want one shared query", unmarkedQueries)
			}
			gate := api.NewGateReader((*api.ServerDepsForTest(served)), nil)
			if got, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read || len(got.Failing) != 0 {
				t.Errorf("gate did not pass configured-App skip fallbacks: %+v (%v)", got, err)
			}
			if eventMode {
				saved, err := eventView.inner.Read(t.Context(), repo, apitest.HeadCommit)
				if err != nil {
					t.Fatal(err)
				}
				rig.W().Runs(cieventstest.Run{Repo: repo, SHA: apitest.HeadCommit, Name: "CodeQL", ID: 32, SuiteID: 302,
					AppID: ciCodeQLAppID, AppSlug: ciCodeQLAppSlug, Conclusion: "failure",
					StartedAt: apitest.CiTime(t, apitest.CiRunCompletedAt).Add(time.Minute), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt).Add(2 * time.Minute)})
				rig.W().Suite(cieventstest.Suite{Repo: repo, SHA: apitest.HeadCommit, ID: 302, AppID: ciCodeQLAppID,
					AppSlug: ciCodeQLAppSlug, Count: 1, StartedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
				settler := *api.NewCheckStatesSettlerForTest2(api.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, Evidence: core.DepsCiEvidenceForTest(deps), Dispatch: deps.DispatchChecks})
				if _, err := api.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
				eventView.repo, eventView.sha, eventView.saved = repo, apitest.HeadCommit, &saved
			} else {
				failed := settledBridgeFixture("")
				failed.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "302", CheckRunID: 32,
					Status: "completed", Conclusion: "failure", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt,
				}}
				failed.SettledHash = failed.Hash()
				f.Set(failed, true, nil)
				settler := *api.NewCheckStatesSettlerForTest2(api.CheckStatesSettlerFieldsForTest{Pool: database.Pool, Docs: deps.Docs, Heads: deps.Attributor, CiRecords: f, StagedCI: true})
				if _, err := api.CheckStatesSettlerComputeForTest(&settler, t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
				skipped := settledBridgeFixture("")
				skipped.Checks = map[string]cistore.Check{"CodeQL": {
					Name: "CodeQL", AppID: "57789", SuiteID: "301", CheckRunID: 31,
					Status: "completed", Conclusion: "skipped", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt,
				}}
				skipped.SettledHash = skipped.Hash()
				f.Set(skipped, true, nil)
			}
			since := statements.Mark()
			after := apitest.ReadResults(t, handler, issue.Key)
			for _, block := range []string{"direct", "aliased"} {
				if check := apitest.CheckOf(t, after, block); check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("%s loaded supersession marker must veto without inventing a verdict: CI=%+v standing=%+v", block, check.CI, check.PassStands)
				}
			}
			statements.Mu.Lock()
			extra := 0
			for _, stmt := range statements.Sent[since:] {
				if strings.Contains(stmt.Sql, "result.ci_superseded") || strings.Contains(stmt.Sql, "select ci_superseded from check_results where") || strings.Contains(stmt.Sql, "select distinct check_version, check_sha256 from check_results") {
					extra++
				}
			}
			statements.Mu.Unlock()
			if extra != 0 {
				t.Errorf("already-loaded matching supersession markers sent %d extra supersession SQL queries, want 0", extra)
			}
			logs := &logtest.Buffer{}
			gateDeps := (*api.ServerDepsForTest(served))
			gateDeps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			if got, err := api.NewGateReader(gateDeps, nil).ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, "main", 70); err != nil || !got.Read ||
				!slices.Equal(got.Failing, []string{"direct", "aliased"}) {
				t.Errorf("loaded marker gate must refuse both fallbacks: %+v (%v)", got, err)
			}
			if !eventMode {
				if afterGapLog := logs.Lines("dispatch: merge gate: the listener's CI record cannot decide a check"); afterGapLog != "" {
					t.Errorf("a complete record with a marker veto logged a missing-record fact: %s", afterGapLog)
				}
			}
		})
	}
}

type savedHeadReader struct {
	inner     cievents.Reader
	repo, sha string
	saved     *cievents.Head
}

func (r *savedHeadReader) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if r.saved != nil && strings.EqualFold(repo, r.repo) && sha == r.sha {
		return *r.saved, nil
	}
	return r.inner.Read(ctx, repo, sha)
}
