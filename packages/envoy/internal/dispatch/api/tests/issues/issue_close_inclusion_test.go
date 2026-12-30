//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	inclusionTask = "ship"
	inclusionPull = 70
)

type inclusionCloseRig struct {
	testserver.CloseRig
	compares      atomic.Int32
	answer        atomic.Value
	finalizedHead atomic.Value
}

func newInclusionCloseRig(t *testing.T) *inclusionCloseRig {
	t.Helper()
	return newInclusionCloseRigWithCompare(t, nil, nil)
}

func newInclusionCloseRigWithCompare(t *testing.T, compare func(base, head string) (int, string), tracer pgx.QueryTracer) *inclusionCloseRig {
	t.Helper()
	rig := &inclusionCloseRig{}
	rig.answer.Store("behind")
	broker := ciphertokentest.NewStubBroker(t)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true, apitest.InclusionRepo: true}, nil, "main", func(base, head string) (int, string) {
		rig.compares.Add(1)
		if compare != nil {
			return compare(base, head)
		}
		if head != apitest.HeadCommit {
			t.Errorf("GitHub compare head = %s, want the reported commit %s", head, apitest.HeadCommit)
		}
		if base != rig.finalizedHead.Load() {
			return http.StatusOK, "diverged"
		}
		if answer := rig.answer.Load().(string); answer != "" {
			return http.StatusOK, answer
		}
		return http.StatusServiceUnavailable, ""
	})
	options.BrokerTokens, options.Tracer = apitest.StubBrokerTokens(t, broker), tracer
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	project := "VCINC"
	apitest.WantStatus(t, "create the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Merge inclusion"}, "alice"), http.StatusCreated)
	testserver.SetDefaultRepository(t, handler, project, apitest.CloseRepo)
	tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	caller := testserver.NewBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	rig.CloseRig = testserver.CloseRig{RouteTour: tour, Project: project, Daemon: testserver.TourCaller{Token: token, Broker: caller}}
	return rig
}

func (rig *inclusionCloseRig) Setup(t *testing.T, repo, head, merge string, number int) string {
	t.Helper()
	return rig.setupReport(t, repo, apitest.HeadCommit, head, merge, number)
}

func (rig *inclusionCloseRig) setupReport(t *testing.T, repo, reported, head, merge string, number int) string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": rig.Project, "title": fmt.Sprintf("Deliver pull request %d", number), "spec": "A spec\n", "force": true}, "alice")
	rig.Issue = apitest.DecodeBody[struct{ Key string }](t, apitest.WantStatus(t, "create the issue", response, http.StatusCreated)).Key
	apitest.SeedExec(t, rig.Database, "record the repository's default branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	plan := map[string]any{"tasks": []any{apitest.CloseTask(inclusionTask, map[string]any{"merges": true})}}
	apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	apitest.WriteHeadOnBase(t, rig.Database, repo, number, reported, "open", rig.Issue, "main")
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.SeedAttempt(t, inclusionTask, attempt, receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, number))
	if reported != apitest.HeadCommit {
		apitest.SeedExec(t, rig.Database, "accept the exact earlier report before the pull request finalizes",
			`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, reported)
	}
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, head, rig.Issue, "main", merge)
	// A protected merge delivers only from a head proven to be in the repository
	// (workflowstore.taskPullRepositoryProof), as closeRig.protectedMerge records.
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	rig.finalizedHead.Store(head)
	rig.setRepositoryID(t, repo, map[string]int64{apitest.CloseRepo: apitest.InclusionRepoID, apitest.InclusionRepo: apitest.InclusionRepoID + 1}[repo])
	return attempt
}

func (rig *inclusionCloseRig) setRepositoryID(t *testing.T, repo string, id int64) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "observe pull identities in the repository",
		`update pull_request_heads set pull_repository_id = $2, pull_request_id = $2::bigint * 1000000000 + number
		where repo = $1`, repo, id)
}

func (rig *inclusionCloseRig) requestClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
}

func (rig *inclusionCloseRig) requireDelivered(t *testing.T, attempt string, want bool) {
	t.Helper()
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflow.Attempt(attempt); got == nil || got.Delivered != want {
		t.Fatalf("attempt %s = %+v, want delivered %t", attempt, got, want)
	}
}

func (rig *inclusionCloseRig) requireCompares(t *testing.T, want int32) {
	t.Helper()
	if got := rig.compares.Load(); got != want {
		t.Fatalf("GitHub compares = %d, want %d", got, want)
	}
}

func TestAVerifiedCloseAcceptsAnEarlierCommitOfTheMergedPullRequest(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 1)
}

func TestAHeadThatIsNotAGitHubCommitIsNotComparedForClose(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRigWithCompare(t, func(_, _ string) (int, string) {
		return http.StatusOK, "behind"
	}, nil)
	attempt := rig.setupReport(t, apitest.CloseRepo, "main~1", apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	response := rig.requestClose(t)
	if got := rig.compares.Load(); got != 0 {
		t.Errorf("compared a stored revision that is not a commit: %d GitHub calls", got)
	}
	testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
	rig.requireDelivered(t, attempt, false)
}

func TestAVerifiedCloseWaitsForTheReportedCommitsInclusion(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	requestID, revision := uuid.NewString(), rig.Revision(t)
	first := rig.Close(t, rig.Daemon, requestID, revision)
	refusal := testserver.WantCloseRefused(t, first, apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit, "not yet known")
	if strings.Contains(refusal.Reason, "no delivered pull request") {
		t.Fatalf("pending inclusion was described as absent: %q", refusal.Reason)
	}
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
	rig.answer.Store("behind")
	if replay := rig.Close(t, rig.Daemon, requestID, revision); !sameCloseRecord(replay, first) {
		t.Fatalf("replayed close = %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	rig.requireCompares(t, 1)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 2)
}

func TestAVerifiedCloseRefusesAReportedCommitOutsideTheMerge(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("diverged")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"not part of the history of finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit)
	rig.requireDelivered(t, attempt, false)
	rig.answer.Store("behind")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"not part of the history of finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseNeedsNoCompareForTheReportedHead(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.HeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 0)
}

func TestAVerifiedCloseScopesInclusionToTheRepositoryHeadAndMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, repo, head, merge string }{
		{"repository", apitest.InclusionRepo, apitest.NearHeadCommit, apitest.MergeCommit},
		{"head", apitest.CloseRepo, apitest.IntegrationCommit, apitest.MergeCommit},
		{"merge", apitest.CloseRepo, apitest.NearHeadCommit, apitest.IntegrationCommit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
			rig.requireDelivered(t, first, true)
			rig.answer.Store("")
			attempt := rig.Setup(t, test.repo, test.head, test.merge, inclusionPull+1)
			testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
				"finalized pull request head "+test.head, "The protected merge is "+test.merge, "not yet known")
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 2)
		})
	}
}

func TestAVerifiedCloseUsesFinalPullHeadInclusionAndTheExactSquashForProduction(t *testing.T) {
	t.Parallel()
	const (
		passed    = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
		finalHead = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
		squash    = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
		check     = "c-replacement"
	)
	var finalComparisons, squashComparisons atomic.Int32
	rig := newInclusionCloseRigWithCompare(t, func(base, head string) (int, string) {
		switch {
		case base == finalHead && head == passed:
			finalComparisons.Add(1)
			return http.StatusOK, "behind"
		case base == squash && head == passed:
			squashComparisons.Add(1)
			return http.StatusOK, "diverged"
		case base == "main" && head == squash:
			return http.StatusOK, "behind"
		default:
			return http.StatusOK, "diverged"
		}
	}, nil)
	attempt := rig.setupReport(t, apitest.CloseRepo, passed, finalHead, squash, inclusionPull)
	rig.ApproveVerification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
	initial := rig.requestClose(t)
	if finalComparisons.Load() != 1 || squashComparisons.Load() != 0 {
		t.Errorf("the earlier report was compared with the final pull head %d times and the squash %d times, want 1 and 0",
			finalComparisons.Load(), squashComparisons.Load())
	}
	testserver.WantCloseRefused(t, initial, apicode.CloseCheckPending, check)
	rig.requireDelivered(t, attempt, true)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", finalHead)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseCheckPending, check)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", squash)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
}

func TestAVerifiedCloseDoesNotReuseAnotherPullRequestsInclusion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, head string
		number     int
		reusedName bool
	}{
		{name: "a different pull request with the same Git objects", head: apitest.NearHeadCommit, number: inclusionPull + 1},
		{name: "the finalized head changed", head: apitest.IntegrationCommit, number: inclusionPull + 1},
		{name: "the earlier repository name was assigned again", head: apitest.NearHeadCommit, number: inclusionPull, reusedName: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
			rig.requireDelivered(t, first, true)
			if test.reusedName {
				apitest.SeedExec(t, rig.Database, "the previous protected pull request moved to a new repository name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull, apitest.InclusionRepo)
			}
			rig.answer.Store("")
			attempt := rig.Setup(t, apitest.CloseRepo, test.head, apitest.MergeCommit, test.number)
			if test.reusedName {
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID+2)
			}
			testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
		})
	}
}

func TestAVerifiedCloseScopesInclusionToTheAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseChildOpen, child.Key)
	rig.requireDelivered(t, first, true)
	rig.requireCompares(t, 1)
	apitest.CloseIssue(t, rig.Handler, child.Key)

	second := uuid.NewString()
	rig.SeedAttempt(t, inclusionTask, second, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, inclusionPull))
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	prior, current := workflow.Attempt(first), workflow.Attempt(second)
	if prior == nil || prior.Current || current == nil || !current.Current {
		t.Fatalf("want attempt %s superseded and attempt %s current for the same slot", first, second)
	}
	if current.Delivered {
		t.Fatal("the current attempt was delivered by the superseded attempt's inclusion evidence")
	}
	rig.answer.Store("")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit, apitest.MergeCommit, "not yet known")
	rig.requireCompares(t, 2)

	rig.answer.Store("behind")
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, second, true)
	rig.requireCompares(t, 3)
}

func TestAVerifiedCloseIgnoresInclusionWithoutAnAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	apitest.SeedExec(t, rig.Database, "an answer written by the earlier build",
		`insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
		values ($1, $2, $3, $4, true) on conflict do nothing`, apitest.CloseRepo, apitest.HeadCommit, apitest.NearHeadCommit, apitest.MergeCommit)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit, apitest.MergeCommit, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseRecordsInclusionOnlyForTheLockedPull(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		which   string
		private bool
	}{{"repository id", false}, {"pull number", false}, {"repository id", true}, {"pull number", true}} {
		which := test.which
		t.Run(fmt.Sprintf("%s, private=%t", which, test.private), func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			if test.private {
				rig.MakePrivate(t, rig.Daemon)
			}
			(*api.ServerAfterIssueLoadForTest(rig.Served)) = func(_ context.Context, key string) {
				if key != rig.Issue {
					return
				}
				switch which {
				case "repository id":
					rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID+2)
				case "pull number":
					apitest.SeedExec(t, rig.Database, "replace the pull request before the locked reread",
						`update pull_request_heads set number = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						apitest.CloseRepo, inclusionPull, inclusionPull+1, apitest.TestPullID(apitest.InclusionRepoID, inclusionPull+1))
					apitest.SeedExec(t, rig.Database, "retarget the report before the locked reread",
						`update workflow_run_reports set result_pull_request = jsonb_build_object('repository', $2::text, 'number', $3::int)
						where run_id = $1`, attempt, apitest.CloseRepo, inclusionPull+1)
				}
			}
			response := rig.requestClose(t)
			rig.requireCompares(t, 1)
			var recorded bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_merge_inclusions
				where accepted_attempt = $1)`, attempt).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded {
				t.Error("saved an answer for a pull occurrence that changed before the locked reread")
			}
			testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
		})
	}
}

func TestAVerifiedClosePassesOverAnAttemptThatItsFirstReadMissed(t *testing.T) {
	t.Parallel()
	const attempts, placements, reviews, inputs = "from workflow_task_attempts a left join workflow_task_failure_rounds round",
		"imported.attempt->'prepared_placement'", "'legacy_review_id')::bigint", "from workflow_task_attempt_inputs"
	ofTheEdge := func(issue, second, first string, _ int64) []any { return []any{issue, second, first} }
	ofTheImport := func(issue, second, _ string, generation int64) []any { return []any{issue, second, generation} }
	for _, test := range []struct {
		name, before, record string
		args                 func(issue, second, first string, generation int64) []any
	}{
		{"with an input edge", inputs, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2, $3, true)`, ofTheEdge},
		{"with a prepared placement", placements, `insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
			select a.issue_key, gen_random_uuid(), a.plan_id::uuid, jsonb_build_object('plan', jsonb_build_object('generation', $3::bigint),
				'attempts', jsonb_build_array(jsonb_build_object('id', a.id, 'task', a.task_id, 'team_run', a.team_run, 'current', true,
					'prepared_placement', '{}'::jsonb)))
			from workflow_task_attempts a where a.issue_key = $1 and a.id = $2`, ofTheImport},
		{"with an imported review", reviews, `insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
			select a.issue_key, gen_random_uuid(), a.plan_id::uuid, jsonb_build_object('plan', jsonb_build_object('generation', $3::bigint),
				'attempts', jsonb_build_array(jsonb_build_object('id', a.id, 'task', a.task_id, 'team_run', a.team_run, 'legacy_review_id', 7)))
			from workflow_task_attempts a where a.issue_key = $1 and a.id = $2`, ofTheImport},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRigWithCompare(t, nil, &apitest.StatementCounter{})
			first, second := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull), uuid.NewString()
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
			if err != nil {
				t.Fatal(err)
			}
			rig.MakePrivate(t, rig.Daemon)
			var read, committed bool
			hook := func(query pgx.TraceQueryStartData) {
				read = read || strings.Contains(query.SQL, attempts)
				if committed || !read || !strings.Contains(query.SQL, test.before) {
					return
				}
				committed = true
				err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
					for _, step := range []struct {
						query string
						args  []any
					}{
						{`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
							select issue_key, $2, task_key, task_id, gen_random_uuid(), team_project, $4, 0, task
							from workflow_task_attempts where issue_key = $1 and id = $3`, []any{rig.Issue, second, first, workflow.Plan.ID}},
						{`update workflow_task_slots set attempt = $2 where issue_key = $1 and attempt = $3`, []any{rig.Issue, second, first}},
						{test.record, test.args(rig.Issue, second, first, workflow.Plan.Generation)},
					} {
						if _, err := tx.Exec(t.Context(), step.query, step.args...); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
			request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}}),
				testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)}}, "")
			response := rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.StatementCounterHookKey{}, hook)))
			if !committed {
				t.Fatal("the close read no attempts before the statement that the new attempt comes in front of")
			}
			testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
			var recorded int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_merge_inclusions`).Scan(&recorded); err != nil || recorded != 0 {
				t.Errorf("the refused close stores %d inclusions (%v), want none", recorded, err)
			}
		})
	}
}

func TestAVerifiedCloseWaitsForAnImmutableRepositoryID(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	apitest.SeedExec(t, rig.Database, "invalidate the observed pull request identity",
		`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`, apitest.CloseRepo)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 0)
}
